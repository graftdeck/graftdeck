package webdriver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/graftdeck/graftdeck/internal/logx"
)

func TestDeleteAndAttachedSessions(t *testing.T) {
	for _, tc := range []struct {
		name, body, wantID string
		attached           bool
	}{
		{"allocated", androidRequest, "outer-1", false},
		{"attached", `{"capabilities":{"alwaysMatch":{"platformName":"Android","graftdeck:session":"attached-id"}}}`, "attached-id", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			inner := startInner(t, func(w http.ResponseWriter, r *http.Request) bool {
				if r.Method != http.MethodDelete {
					return false
				}
				w.WriteHeader(http.StatusNoContent)
				return true
			})
			b := inner.broker()
			b.onClose = func(_ context.Context, d Driven) error {
				requests := inner.requests()
				if len(requests) != 2 || requests[1].method != http.MethodDelete || requests[1].uri != "/session/inner-1" {
					t.Errorf("broker.Close was called before inner DELETE: %+v", requests)
				}
				if d.Attached != tc.attached {
					t.Errorf("attached = %v, want %v", d.Attached, tc.attached)
				}
				return nil
			}
			s := testServer(t, b, Options{})
			id := create(t, s, "/wd/hub/session", tc.body)
			if id != tc.wantID {
				t.Errorf("session ID = %q, want %q", id, tc.wantID)
			}
			if tc.attached {
				assertError(t, call(s, http.MethodPost, "/session", tc.body, "Bearer alpha"), 500, "session not created")
			}
			if strings.Contains(inner.requests()[0].body, "graftdeck:session") {
				t.Error("broker attachment capability leaked to device")
			}
			w := call(s, http.MethodDelete, "/wd/hub/session/"+id+"/", "", "Bearer alpha")
			if w.Code != http.StatusOK {
				t.Fatalf("DELETE got %d: %s", w.Code, w.Body)
			}
			assertJSON(t, w.Body.String(), `{"value":null}`)
			assertError(t, call(s, http.MethodGet, "/session/"+id+"/source", "", "Bearer alpha"), 404, "invalid session id")
			assertError(t, call(s, http.MethodDelete, "/session/"+id, "", "Bearer alpha"), 404, "invalid session id")
			if len(b.closes) != 1 || b.closes[0].Session != id || !reflect.DeepEqual(b.closeBy, []Caller{"leader"}) {
				t.Errorf("Close calls = %+v by %v", b.closes, b.closeBy)
			}
			if len(b.records) != 1 || b.records[0].method != http.MethodDelete || b.records[0].status != 200 {
				t.Errorf("DELETE records = %+v", b.records)
			}
		})
	}
}

func TestInnerCreateFailureTriesNextCandidate(t *testing.T) {
	var first atomic.Bool
	inner := startInner(t, func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path == "/session" && !first.Swap(true) {
			fmt.Fprint(w, `{"value":{"capabilities":{}}}`)
			return true
		}
		return false
	})
	b := inner.broker()
	s := testServer(t, b, Options{})
	body := `{"capabilities":{"firstMatch":[{"platformName":"iOS"},{"platformName":"Android"}]}}`
	if id := create(t, s, "/session", body); id != "outer-2" {
		t.Errorf("created %q, want outer-2", id)
	}
	if len(b.closes) != 1 || b.closes[0].Session != "outer-1" || len(inner.requests()) != 2 {
		t.Errorf("inner creation failure did not release allocation: %+v", b.closes)
	}
}

func TestCandidatesShareOpenDeadline(t *testing.T) {
	inner := startInner(t, nil)
	b := inner.broker()
	var deadlines []time.Time
	b.onOpen = func(ctx context.Context, caps Capabilities) error {
		deadline, _ := ctx.Deadline()
		deadlines = append(deadlines, deadline)
		if caps["platformName"] == "iOS" {
			return errors.New("first choice unavailable")
		}
		return nil
	}
	s := testServer(t, b, Options{})
	started := time.Now()
	create(t, s, "/session", `{"capabilities":{"firstMatch":[{"platformName":"iOS"},{"platformName":"Android"}]}}`)
	if len(deadlines) != 2 || !deadlines[0].Equal(deadlines[1]) ||
		deadlines[0].Before(started) || deadlines[0].After(time.Now().Add(30*time.Minute)) {
		t.Fatalf("candidates did not share a bounded open deadline: %v", deadlines)
	}
}

func TestReattachDuringFinishedBrokerCleanup(t *testing.T) {
	inner := startInner(t, nil)
	b := inner.broker()
	freed, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	resume := func() { once.Do(func() { close(release) }) }
	defer resume()
	var closes atomic.Int32
	b.afterClose = func() {
		if closes.Add(1) == 1 {
			close(freed)
			select {
			case <-release:
			case <-time.After(3 * time.Second):
				t.Error("test did not release broker close")
			}
		}
	}
	s := testServer(t, b, Options{})
	body := `{"desiredCapabilities":{"platformName":"iOS","graftdeck:session":"attached-id"}}`
	id := create(t, s, "/session", body)
	deleted := make(chan *httptest.ResponseRecorder, 1)
	go func() { deleted <- call(s, http.MethodDelete, "/session/"+id, "", "Bearer alpha") }()
	waitFor(t, freed)
	if newID := create(t, s, "/session", body); newID != id {
		t.Errorf("reattached ID = %q, want %q", newID, id)
	}
	resume()
	if w := waitFor(t, deleted); w.Code != http.StatusOK {
		t.Errorf("DELETE status %d: %s", w.Code, w.Body)
	}
	if w := call(s, http.MethodGet, "/session/"+id+"/source", "", "Bearer alpha"); w.Code != http.StatusOK {
		t.Fatalf("reattached source got %d: %s", w.Code, w.Body)
	}
	requests := inner.requests()
	if len(requests) != 4 || requests[3].uri != "/session/inner-2/source" {
		t.Errorf("reattached session used wrong inner allocation: %+v", requests)
	}
}

func waitFor[T any](t *testing.T, ch <-chan T) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for test event")
		var zero T
		return zero
	}
}

func TestIdleExpiryWaitsForCommand(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	releaseCommand := func() { once.Do(func() { close(release) }) }
	defer releaseCommand()
	inner := startInner(t, func(w http.ResponseWriter, r *http.Request) bool {
		if !strings.HasSuffix(r.URL.Path, "/slow") {
			return false
		}
		close(started)
		select {
		case <-release:
		case <-r.Context().Done():
		case <-time.After(3 * time.Second):
			t.Error("test command never got released")
		}
		fmt.Fprint(w, `{"value":"done"}`)
		return true
	})
	b := inner.broker()
	closed := make(chan Driven, 1)
	b.onClose = func(_ context.Context, d Driven) error { closed <- d; return nil }
	s := testServer(t, b, Options{})
	id := create(t, s, "/session", `{"desiredCapabilities":{"platformName":"iOS","newCommandTimeout":0.2}}`)
	responses := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		responses <- call(s, http.MethodGet, "/session/"+id+"/slow", "", "Bearer alpha")
	}()
	waitFor(t, started)
	select {
	case <-closed:
		t.Fatal("idle timeout closed a session while its command was running")
	case <-time.After(300 * time.Millisecond):
	}
	releaseCommand()
	if w := waitFor(t, responses); w.Code != http.StatusOK {
		t.Fatalf("slow command got %d: %s", w.Code, w.Body)
	}
	if d := waitFor(t, closed); d.Session != id {
		t.Errorf("expired %q, want %q", d.Session, id)
	}
	requests := inner.requests()
	if len(requests) != 3 || requests[2].method != http.MethodDelete || requests[2].uri != "/session/inner-1" {
		t.Errorf("idle cleanup requests = %+v", requests)
	}
	assertError(t, call(s, http.MethodGet, "/session/"+id+"/source", "", "Bearer alpha"), 404, "invalid session id")
}

func TestIdleAndDeleteShareTeardown(t *testing.T) {
	deleting, release := make(chan struct{}), make(chan struct{})
	defer close(release)
	var deletes atomic.Int32
	inner := startInner(t, func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method != http.MethodDelete {
			return false
		}
		if deletes.Add(1) == 1 {
			close(deleting)
		}
		select {
		case <-release:
		case <-r.Context().Done():
		case <-time.After(3 * time.Second):
			t.Error("test DELETE never got released")
		}
		fmt.Fprint(w, `{"value":null}`)
		return true
	})
	b := inner.broker()
	s := testServer(t, b, Options{})
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	id := create(t, s, "/session", `{"desiredCapabilities":{"platformName":"iOS","newCommandTimeout":0.03}}`)
	waitFor(t, deleting)
	assertError(t, call(s, http.MethodDelete, "/session/"+id, "", "Bearer alpha"), 404, "invalid session id")
	// Let the automatic DELETE complete, then wait for any cleanup still in flight.
	select {
	case release <- struct{}{}:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if err := s.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	if deletes.Load() != 1 || len(b.closes) != 1 {
		t.Errorf("inner DELETE attempts = %d, broker closes = %d", deletes.Load(), len(b.closes))
	}
}

func TestIdleTimeoutValues(t *testing.T) {
	for _, tc := range []struct {
		caps Capabilities
		want time.Duration
	}{
		{Capabilities{}, 300 * time.Second},
		{Capabilities{"appium:newCommandTimeout": nil}, 300 * time.Second},
		{Capabilities{"appium:newCommandTimeout": float64(0)}, time.Hour}, // never off on a shared farm
		{Capabilities{"appium:newCommandTimeout": float64(10000)}, time.Hour},
		{Capabilities{"newCommandTimeout": 2.5}, 2500 * time.Millisecond},
	} {
		if got, err := idleTimeout(tc.caps); err != nil || got != tc.want {
			t.Errorf("idleTimeout(%v) = %s, %v; want %s", tc.caps, got, err, tc.want)
		}
	}
}

func TestShutdown(t *testing.T) {
	commandStarted, opening := make(chan struct{}), make(chan struct{})
	inner := startInner(t, func(w http.ResponseWriter, r *http.Request) bool {
		if !strings.HasSuffix(r.URL.Path, "/slow") {
			return false
		}
		close(commandStarted)
		select {
		case <-r.Context().Done():
		case <-time.After(3 * time.Second):
			t.Error("shutdown did not cancel device request")
		}
		return true
	})
	b := inner.broker()
	b.onOpen = func(ctx context.Context, caps Capabilities) error {
		if caps["appium:deviceName"] != "pending" {
			return nil
		}
		close(opening)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(3 * time.Second):
			t.Error("shutdown did not cancel device allocation")
			return errors.New("test timeout")
		}
	}
	s := testServer(t, b, Options{})
	id := create(t, s, "/session", iosRequest)
	create(t, s, "/session", androidRequest)
	command, pending := make(chan *httptest.ResponseRecorder, 1), make(chan *httptest.ResponseRecorder, 1)
	go func() {
		command <- call(s, http.MethodGet, "/session/"+id+"/slow", "", "Bearer alpha")
	}()
	go func() {
		pending <- call(s, http.MethodPost, "/session",
			`{"capabilities":{"alwaysMatch":{"platformName":"Android","appium:deviceName":"pending"}}}`, "Bearer alpha")
	}()
	waitFor(t, commandStarted)
	waitFor(t, opening)
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	if err := s.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	assertError(t, waitFor(t, command), 500, "unknown error")
	assertError(t, waitFor(t, pending), 500, "session not created")
	assertError(t, call(s, http.MethodPost, "/session", iosRequest, "Bearer alpha"), 500, "session not created")
	assertError(t, call(s, http.MethodGet, "/session/"+id+"/source", "", "Bearer alpha"), 404, "invalid session id")
	w := call(s, http.MethodGet, "/status", "", "Bearer alpha")
	assertJSON(t, w.Body.String(), `{"value":{"ready":false,"message":"Graftdeck WebDriver gateway","build":{"version":"dev"}}}`)
	var deletes []string
	for _, request := range inner.requests() {
		if request.method == http.MethodDelete {
			deletes = append(deletes, request.uri)
		}
	}
	slices.Sort(deletes)
	if !slices.Equal(deletes, []string{"/session/inner-1", "/session/inner-2"}) || len(b.closes) != 2 || len(b.opens) != 3 {
		t.Errorf("shutdown DELETEs = %v, closes = %+v, opens = %v", deletes, b.closes, b.opens)
	}
}

func TestShutdownDeadline(t *testing.T) {
	inner := startInner(t, nil)
	b := inner.broker()
	brokerDeadline := make(chan time.Time, 1)
	brokerCanceled := make(chan error, 1)
	release := make(chan struct{})
	defer close(release)
	b.onClose = func(ctx context.Context, _ Driven) error {
		deadline, _ := ctx.Deadline()
		brokerDeadline <- deadline
		<-ctx.Done()
		brokerCanceled <- ctx.Err()
		select {
		case <-release:
		case <-time.After(3 * time.Second):
			t.Error("test did not release broker close")
		}
		return nil
	}
	s := newTestGateway(b, Options{})
	create(t, s, "/session", iosRequest)
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	wantDeadline, _ := ctx.Deadline()
	if err := s.Shutdown(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("Shutdown error = %v", err)
	}
	if got := waitFor(t, brokerDeadline); !got.Equal(wantDeadline) {
		t.Errorf("broker deadline = %v, want %v", got, wantDeadline)
	}
	if err := waitFor(t, brokerCanceled); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("broker cancellation = %v", err)
	}
	release <- struct{}{}
	cleanup, stop := context.WithTimeout(t.Context(), 2*time.Second)
	defer stop()
	if err := s.Shutdown(cleanup); err != nil {
		t.Fatal(err)
	}
}

func TestConcurrentSessions(t *testing.T) {
	const count = 16
	inner := startInner(t, func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method == http.MethodGet {
			_, id, _ := strings.Cut(r.URL.Path, "/session/")
			id, _, _ = strings.Cut(id, "/")
			fmt.Fprintf(w, `{"sessionId":%q,"value":"source"}`, id)
			return true
		}
		return false
	})
	b := inner.broker()
	s := testServer(t, b, Options{})
	var opened, workers sync.WaitGroup
	opened.Add(count)
	workers.Add(count)
	allOpened := make(chan struct{})
	for i := range count {
		go func() {
			defer workers.Done()
			platform := iosRequest
			if i%2 != 0 {
				platform = androidRequest
			}
			created := call(s, http.MethodPost, "/session", platform, "Bearer alpha")
			opened.Done()
			if created.Code != 200 {
				t.Errorf("create: %d %s", created.Code, created.Body)
				return
			}
			var envelope struct {
				Value struct{ SessionID string }
			}
			// The response helper checks the complete envelope in the creation tests.
			if err := json.Unmarshal(created.Body.Bytes(), &envelope); err != nil || envelope.Value.SessionID == "" {
				t.Errorf("create response: %s (%v)", created.Body, err)
				return
			}
			select {
			case <-allOpened:
			case <-time.After(3 * time.Second):
				t.Error("session pool did not fill")
				return
			}
			path := "/session/" + envelope.Value.SessionID
			w := call(s, http.MethodGet, path+"/source", "", "Bearer alpha")
			if w.Code != 200 || !strings.Contains(w.Body.String(), fmt.Sprintf(`"sessionId":%q`, envelope.Value.SessionID)) {
				t.Errorf("source for %s: %d %s", path, w.Code, w.Body)
			}
			w = call(s, http.MethodDelete, path, "", "Bearer alpha")
			if w.Code != 200 {
				t.Errorf("delete for %s: %d %s", path, w.Code, w.Body)
			}
		}()
	}
	go func() {
		opened.Wait()
		close(allOpened)
	}()
	done := make(chan struct{})
	go func() {
		workers.Wait()
		close(done)
	}()
	waitFor(t, done)
	if len(b.closes) != count || len(b.checks) != count*3 || len(b.records) != count*2 || len(inner.requests()) != count*3 {
		t.Errorf("closes = %d, checks = %d, records = %d, inner requests = %d",
			len(b.closes), len(b.checks), len(b.records), len(inner.requests()))
	}
}

func TestEndStopsTheAutomationOfAnEndingSession(t *testing.T) {
	inner := startInner(t, nil)
	b := inner.broker()
	s := testServer(t, b, Options{})
	id := create(t, s, "/session", iosRequest)
	if !s.End(t.Context(), id) {
		t.Fatal("End found no WebDriver session")
	}
	b.mu.Lock()
	closes := slices.Clone(b.closes)
	b.mu.Unlock()
	if len(closes) != 1 || closes[0].Session != id || !closes[0].Attached {
		t.Fatalf("broker closes %+v: want one, as attached, so the ending session is not taken down twice", closes)
	}
	if s.End(t.Context(), id) {
		t.Error("a second End found the session again")
	}
	assertError(t, call(s, http.MethodGet, "/session/"+id+"/source", "", "Bearer alpha"), 404, "invalid session id")
	if s.End(t.Context(), "unknown") {
		t.Error("End of an unknown session answered true")
	}
}

func TestEndCancelsAndWaitsForAnOpeningSession(t *testing.T) {
	for _, stage := range []string{"broker", "inner"} {
		t.Run(stage, func(t *testing.T) {
			started, cancelled, cleaning := make(chan struct{}), make(chan struct{}), make(chan struct{})
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			allowClose := make(chan struct{})
			defer cancel()
			pauseOpen := func(requestCtx context.Context) error {
				close(started)
				select {
				case <-requestCtx.Done():
					close(cancelled)
					return requestCtx.Err()
				case <-ctx.Done():
					return ctx.Err()
				}
			}
			inner := startInner(t, func(w http.ResponseWriter, r *http.Request) bool {
				if stage != "inner" || r.URL.Path != "/session" {
					return false
				}
				_ = pauseOpen(r.Context())
				return true
			})
			b := inner.broker()
			if stage == "broker" {
				b.onOpening = pauseOpen
			}
			b.onClose = func(stopCtx context.Context, d Driven) error {
				if !d.Attached {
					t.Error("opening allocation tried to release the ending Graftdeck session")
				}
				if deadline, ok := stopCtx.Deadline(); !ok || time.Until(deadline) < 15*time.Second {
					t.Error("broker close did not have time for automation cleanup")
				}
				close(cleaning)
				select {
				case <-allowClose:
					return nil
				case <-ctx.Done():
					return ctx.Err()
				}
			}
			s := testServer(t, b, Options{})
			created := make(chan *httptest.ResponseRecorder, 1)
			go func() { created <- call(s, http.MethodPost, "/session", iosRequest, "Bearer alpha") }()
			waitFor(t, started)
			ended := make(chan bool, 1)
			go func() { ended <- s.End(ctx, "outer-1") }()
			waitFor(t, cancelled)
			waitFor(t, cleaning)
			select {
			case <-ended:
				t.Error("End returned before the automation stopped")
			default:
			}
			close(allowClose)
			if !waitFor(t, ended) {
				t.Error("End did not find the opening session")
			}
			assertError(t, waitFor(t, created), 500, "session not created")
			if len(b.closes) != 1 {
				t.Errorf("broker closes = %+v", b.closes)
			}
		})
	}
}

func TestBrokerCloseCanReenterEnd(t *testing.T) {
	for _, stage := range []string{"opening", "ready"} {
		t.Run(stage, func(t *testing.T) {
			inner := startInner(t, nil)
			b := inner.broker()
			s := testServer(t, b, Options{})
			b.onClose = func(ctx context.Context, d Driven) error {
				ctx, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
				defer cancel()
				if s.End(ctx, d.Session) {
					t.Error("End joined its own cleanup")
				}
				return nil
			}
			if stage == "opening" {
				b.onOpening = func(context.Context) error { return errors.New("could not start automation") }
				assertError(t, call(s, http.MethodPost, "/session", iosRequest, "Bearer alpha"), 500, "session not created")
			} else {
				id := create(t, s, "/session", iosRequest)
				w := call(s, http.MethodDelete, "/session/"+id, "", "Bearer alpha")
				if w.Code != http.StatusOK {
					t.Fatalf("DELETE = %d %s", w.Code, w.Body)
				}
			}
			if len(b.closes) != 1 {
				t.Fatalf("broker closed %d times", len(b.closes))
			}
		})
	}
}

func TestOpeningRechecksReadinessBeforePublishing(t *testing.T) {
	var b *fakeBroker
	inner := startInner(t, func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path == "/session" {
			b.mu.Lock()
			b.unready["outer-1"] = true
			b.mu.Unlock()
		}
		return false
	})
	b = inner.broker()
	s := testServer(t, b, Options{})
	assertError(t, call(s, http.MethodPost, "/session", iosRequest, "Bearer alpha"), 500, "session not created")
	if len(b.closes) != 1 || !b.closes[0].Attached || len(inner.requests()) != 1 {
		t.Fatalf("failed publication cleanup: broker=%+v, inner=%+v", b.closes, inner.requests())
	}
}

func TestUnreadyCommandEndsTheAutomationSession(t *testing.T) {
	inner := startInner(t, nil)
	b := inner.broker()
	s := testServer(t, b, Options{})
	id := create(t, s, "/session", iosRequest)
	b.mu.Lock()
	b.unready[id] = true
	b.mu.Unlock()
	assertError(t, call(s, http.MethodGet, "/session/"+id+"/source", "", "Bearer alpha"), 404, "invalid session id")
	if len(b.closes) != 1 || !b.closes[0].Attached || len(inner.requests()) != 1 {
		t.Fatalf("stale allocation cleanup: broker=%+v, inner=%+v", b.closes, inner.requests())
	}
}

// A failed close answers the client a generic 500, and the log says why: on the Windows test PC (15 Dec 2026) a
// DELETE answered 500 after 10 s and nothing in the log said what failed.
func TestCloseFailureLogsItsCause(t *testing.T) {
	logs := t.TempDir()
	if err := logx.Init(logs, "info", "json"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = logx.Init("", "info", "text") })
	inner := startInner(t, func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method != http.MethodDelete {
			return false
		}
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"value":{"error":"unknown error","message":"app did not terminate"}}`))
		return true
	})
	b := inner.broker()
	b.onClose = func(context.Context, Driven) error { return errors.New("release: x86sim device delete exited 1") }
	s := testServer(t, b, Options{})
	id := create(t, s, "/session", iosRequest)
	w := call(s, http.MethodDelete, "/session/"+id, "", "Bearer alpha")
	assertError(t, w, 500, "unknown error")
	if strings.Contains(w.Body.String(), "x86sim") {
		t.Fatalf("the client saw the internal cause: %s", w.Body)
	}
	raw, _ := os.ReadFile(filepath.Join(logs, "graftdeck.jsonl"))
	var found map[string]any
	for _, line := range strings.Split(string(raw), "\n") {
		var e map[string]any
		if json.Unmarshal([]byte(line), &e) == nil && e["event"] == "webdriver.close_failed" {
			found = e
		}
	}
	cause, _ := found["err"].(string)
	if found["session_id"] != id || !strings.Contains(cause, "(HTTP 500)") || !strings.Contains(cause, "broker did not close the session: release: x86sim device delete exited 1") {
		t.Fatalf("close failure log: %v\n%s", found, raw)
	}
}
