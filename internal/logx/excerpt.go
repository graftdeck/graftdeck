package logx

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
)

// Excerpt is part of a long log (a build or test log of many MB) small enough for an answer.
type Excerpt struct {
	Lines   []string // oldest first; with a text, each starts with its line number ("7499: …")
	Matched int      // with a text: how many lines contain it
	Cut     bool     // the byte budget left out lines that the line count would have shown
}

// excerptLineBytes cuts one line of an excerpt; excerptMatchWindow is how much of a line a text is looked for in.
const excerptLineBytes = 2000
const excerptMatchWindow = 64 << 10

// ReadExcerpt returns at most n lines of the log in at most maxBytes (lines joined by newlines): without a text its
// last lines, reading only its last maxBytes; with a text the last lines that contain it (case-insensitive), reading
// it once from the start without holding it. A line is cut to 2000 bytes around what was looked for.
func ReadExcerpt(f *os.File, text string, n, maxBytes int) (Excerpt, error) {
	if text == "" {
		return lastLines(f, n, maxBytes)
	}
	return grep(f, text, n, maxBytes)
}

func lastLines(f *os.File, n, maxBytes int) (Excerpt, error) {
	fi, err := f.Stat()
	if err != nil {
		return Excerpt{}, err
	}
	off := max(fi.Size()-int64(maxBytes), 0)
	buf := make([]byte, fi.Size()-off)
	if _, err := f.ReadAt(buf, off); err != nil && !errors.Is(err, io.EOF) {
		return Excerpt{}, err
	}
	buf = bytes.TrimSuffix(buf, []byte("\n"))
	cut := false
	if off > 0 { // the window starts inside a line
		cut = true
		if i := bytes.IndexByte(buf, '\n'); i >= 0 {
			buf = buf[i+1:]
		} else {
			buf = append([]byte("…"), buf...)
		}
	}
	var lines []string
	for line := range bytes.SplitSeq(buf, []byte("\n")) {
		lines = append(lines, clipAround(strings.TrimRight(string(line), "\r"), 0, excerptLineBytes))
	}
	if len(buf) == 0 {
		lines = nil
	}
	if len(lines) > n {
		lines, cut = lines[len(lines)-n:], false
	}
	lines, trimmed := fit(lines, maxBytes)
	return Excerpt{Lines: lines, Cut: cut || trimmed}, nil
}

func grep(r io.Reader, text string, n, maxBytes int) (Excerpt, error) {
	needle := bytes.ToLower([]byte(text))
	ring := make([]string, 0, min(n, 256))
	next, matched, number := 0, 0, 0
	br := bufio.NewReaderSize(r, 64<<10)
	line := make([]byte, 0, 4096)
	for {
		part, err := br.ReadSlice('\n')
		if room := excerptMatchWindow - len(line); room > 0 {
			line = append(line, part[:min(len(part), room)]...)
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue // a line longer than the reader's buffer: read on to its end
		}
		if len(part) > 0 || len(line) > 0 {
			number++
			l := bytes.TrimRight(line, "\r\n")
			if at := bytes.Index(bytes.ToLower(l), needle); at >= 0 {
				matched++
				s := fmt.Sprintf("%d: %s", number, clipAround(string(l), at, excerptLineBytes))
				if len(ring) < n {
					ring = append(ring, s)
				} else {
					ring[next] = s
					next = (next + 1) % n
				}
			}
		}
		line = line[:0]
		if err == io.EOF {
			break
		}
		if err != nil {
			return Excerpt{}, err
		}
	}
	lines := append(ring[next:len(ring):len(ring)], ring[:next]...)
	lines, cut := fit(lines, maxBytes)
	return Excerpt{Lines: lines, Matched: matched, Cut: cut}, nil
}

// fit keeps the newest lines that fit in maxBytes, joined by newlines.
func fit(lines []string, maxBytes int) ([]string, bool) {
	size := 0
	for i := len(lines) - 1; i >= 0; i-- {
		size += len(lines[i]) + 1
		if size-1 > maxBytes {
			return lines[i+1:], true
		}
	}
	return lines, false
}
