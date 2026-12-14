package webdriver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const maxBodyBytes int64 = 64 << 20

var errBodyTooLarge = errors.New("body exceeds size limit")

func newInnerClient() *http.Client {
	return &http.Client{
		Transport: &http.Transport{
			DialContext:            (&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
			TLSHandshakeTimeout:    10 * time.Second,
			IdleConnTimeout:        90 * time.Second,
			MaxIdleConns:           128,
			MaxIdleConnsPerHost:    8,
			MaxResponseHeaderBytes: 1 << 20,
		},
		Timeout: 10 * time.Minute,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

func readBody(reader io.Reader, size, limit int64) ([]byte, error) {
	if size > limit {
		return nil, errBodyTooLarge
	}
	body, err := io.ReadAll(io.LimitReader(reader, limit+1))
	if int64(len(body)) > limit {
		return nil, errBodyTooLarge
	}
	return body, err
}

func cleanHeaders(source http.Header) http.Header {
	headers := source.Clone()
	for _, line := range headers.Values("Connection") {
		for _, name := range strings.Split(line, ",") {
			headers.Del(strings.TrimSpace(name))
		}
	}
	for _, name := range []string{
		"Connection", "Keep-Alive", "Proxy-Authenticate", "Proxy-Authorization",
		"Proxy-Connection", "TE", "Trailer", "Transfer-Encoding", "Upgrade", "Content-Length",
	} {
		headers.Del(name)
	}
	return headers
}

func innerBase(raw string) (*url.URL, error) {
	base, err := url.Parse(raw)
	if err != nil || base.Host == "" || (base.Scheme != "http" && base.Scheme != "https") ||
		base.User != nil || base.RawQuery != "" || base.ForceQuery || base.Fragment != "" {
		return nil, errors.New("invalid device automation URL")
	}
	return base, nil
}

func innerURL(base *url.URL, path, query string) string {
	target := *base
	target.RawPath = strings.TrimRight(base.EscapedPath(), "/") + path
	target.Path, _ = url.PathUnescape(target.RawPath)
	target.RawQuery = query
	return target.String()
}

type innerResponse struct {
	status  int
	headers http.Header
	body    []byte
	object  map[string]any
}

func (s *Server) sendInner(ctx context.Context, method, target string, headers http.Header, body []byte) (innerResponse, error) {
	req, err := http.NewRequestWithContext(ctx, method, target, bytes.NewReader(body))
	if err != nil {
		return innerResponse{}, err
	}
	req.Header = cleanHeaders(headers)
	if req.Header == nil {
		req.Header = make(http.Header)
	}
	// The bearer token or Basic password belongs to the gateway. Let the
	// Transport negotiate compression so the limit applies after decompression.
	req.Header.Del("Authorization")
	req.Header.Del("Accept-Encoding")
	if len(body) != 0 && req.Header.Get("Content-Type") == "" {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := s.client.Do(req)
	if err != nil {
		return innerResponse{}, err
	}
	defer res.Body.Close()
	payload, err := readBody(res.Body, res.ContentLength, s.opts.MaxBodyBytes)
	if err != nil {
		return innerResponse{}, err
	}
	reply := innerResponse{status: res.StatusCode, headers: cleanHeaders(res.Header), body: payload}
	if res.StatusCode == http.StatusNoContent && len(payload) == 0 {
		reply.status = http.StatusOK
		reply.body = []byte(`{"value":null}`)
	}
	decoder := json.NewDecoder(bytes.NewReader(reply.body))
	decoder.UseNumber()
	if decoder.Decode(&reply.object) != nil || decoder.Decode(new(any)) != io.EOF {
		return innerResponse{}, errors.New("device automation server returned invalid JSON")
	}
	value, ok := reply.object["value"]
	if !ok {
		return innerResponse{}, errors.New("device automation server response has no value")
	}
	if reply.status >= http.StatusBadRequest {
		failure, _ := value.(map[string]any)
		code, _ := failure["error"].(string)
		if code == "" {
			return innerResponse{}, errors.New("device automation server returned an invalid error")
		}
		reply.status = errorStatus(code, reply.status)
	} else if reply.status < 200 || reply.status >= 300 {
		return innerResponse{}, errors.New("device automation server returned an unexpected HTTP status")
	}
	return reply, nil
}

func (res innerResponse) sessionID() string {
	if value, ok := res.object["value"].(map[string]any); ok {
		if id, ok := value["sessionId"].(string); ok && id != "" {
			return id
		}
	}
	id, _ := res.object["sessionId"].(string)
	return id
}

// rewriteSessionIDs preserves element IDs, strings, numbers and other values.
func rewriteSessionIDs(value any, inner, outer string) bool {
	changed := false
	switch object := value.(type) {
	case map[string]any:
		for key, child := range object {
			if key == "sessionId" && child == inner {
				object[key] = outer
				changed = true
			} else if rewriteSessionIDs(child, inner, outer) {
				changed = true
			}
		}
	case []any:
		for _, child := range object {
			if rewriteSessionIDs(child, inner, outer) {
				changed = true
			}
		}
	}
	return changed
}

func (s *Server) proxy(w http.ResponseWriter, r *http.Request, d *session, suffix string, body []byte) int {
	target := innerURL(d.base, d.innerPath+suffix, r.URL.RawQuery)
	reply, err := s.sendInner(r.Context(), r.Method, target, r.Header, body)
	return s.writeInner(w, d, reply, err)
}

func (s *Server) writeInner(w http.ResponseWriter, d *session, reply innerResponse, err error) int {
	if err != nil {
		return writeError(w, "unknown error", "device automation command failed")
	}
	changed := rewriteSessionIDs(reply.object, d.innerID, d.driven.Session)
	if reply.status >= http.StatusBadRequest {
		failure := reply.object["value"].(map[string]any)
		if _, ok := failure["message"].(string); !ok {
			failure["message"] = "device automation command failed"
			changed = true
		}
		if _, ok := failure["stacktrace"].(string); !ok {
			trace, _ := failure["traceback"].(string)
			failure["stacktrace"] = trace
			delete(failure, "traceback")
			changed = true
		}
	}
	if changed {
		reply.body, err = json.Marshal(reply.object)
		if err != nil || int64(len(reply.body)) > s.opts.MaxBodyBytes {
			return writeError(w, "unknown error", "could not translate device automation response")
		}
		reply.headers.Del("ETag")
		reply.headers.Del("Digest")
		reply.headers.Del("Content-Digest")
	}
	for name, values := range reply.headers {
		w.Header()[name] = values
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(reply.status)
	_, _ = w.Write(reply.body)
	return reply.status
}
