package logx

import "io"

// Tail retains the last Limit bytes written to it.
type Tail struct {
	Limit int
	data  []byte
	next  int
}

func (t *Tail) Write(p []byte) (int, error) {
	n := len(p)
	if t.Limit == 0 {
		return n, nil
	}
	if n >= t.Limit {
		t.data = append(t.data[:0], p[n-t.Limit:]...)
		t.next = 0
		return n, nil
	}
	if len(t.data) < t.Limit {
		k := min(n, t.Limit-len(t.data))
		t.data = append(t.data, p[:k]...)
		p = p[k:]
	}
	if len(p) > 0 {
		k := copy(t.data[t.next:], p)
		copy(t.data, p[k:])
		t.next = (t.next + len(p)) % t.Limit
	}
	return n, nil
}

func (t *Tail) String() string {
	return string(t.data[t.next:]) + string(t.data[:t.next])
}

// Len is how many bytes it holds.
func (t *Tail) Len() int { return len(t.data) }

// WriteTo writes the bytes it holds, oldest first, without copying them.
func (t *Tail) WriteTo(w io.Writer) (int64, error) {
	n, err := w.Write(t.data[t.next:])
	if err != nil {
		return int64(n), err
	}
	m, err := w.Write(t.data[:t.next])
	return int64(n + m), err
}
