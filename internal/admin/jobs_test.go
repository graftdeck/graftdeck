package admin

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The list keeps 200 finished jobs, but never drops one still running, however many others start after it.
func TestJobsNeverDropARunningJob(t *testing.T) {
	j := &Jobs{}
	release := make(chan struct{})
	long := j.Start("xcode.install", "", "Install Xcode", time.Minute, func(ctx context.Context, _ *Job) (any, error) {
		<-release
		return nil, nil
	})
	for i := range maxFinishedJobs + 50 {
		_ = j.Start("runtime.check", "", "Preview", time.Minute, func(context.Context, *Job) (any, error) { return i, nil })
	}
	// Wait until every quick job has finished, so none finishes after the pruning Start below (under -race and load
	// some still ran when 200 had finished, and finished after the prune: "214 finished jobs kept", 15 Dec 2026).
	deadline := time.Now().Add(5 * time.Second)
	for {
		running := 0
		for _, x := range j.Snapshot("") {
			if x.State == "running" {
				running++
			}
		}
		if running == 1 { // the long job only
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d jobs still running", running)
		}
		time.Sleep(time.Millisecond)
	}
	// The pruning Start's own job runs until the count below: trimming happens at Start, so a job that finished in
	// between made 201 ("201 finished jobs kept", Security race job, 15 Dec 2026).
	oneMore := make(chan struct{})
	defer close(oneMore)
	_ = j.Start("runtime.check", "", "One more", time.Minute, func(context.Context, *Job) (any, error) { <-oneMore; return nil, nil })
	if got, ok := j.Get(long.ID); !ok || got.State != "running" {
		t.Fatalf("the running job was dropped (%v %+v)", ok, got)
	}
	j.mu.Lock()
	finished := 0
	for _, x := range j.list {
		if x.State != "running" {
			finished++
		}
	}
	j.mu.Unlock()
	if finished > maxFinishedJobs {
		t.Fatalf("%d finished jobs kept, at most %d", finished, maxFinishedJobs)
	}
	close(release)
}

// An Xcode download stays on https: a redirect to http is refused before anything is fetched over it.
func TestXcodeDownloadRefusesARedirectToHTTP(t *testing.T) {
	plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		t.Error("the http server was reached")
	}))
	defer plain.Close()
	tls := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/ok" {
			_, _ = w.Write([]byte("xip bytes"))
			return
		}
		http.Redirect(w, r, plain.URL+"/Xcode_27.2.xip", http.StatusFound)
	}))
	defer tls.Close()
	dir := t.TempDir()
	err := download(t.Context(), tls.Client(), tls.URL+"/Xcode_27.2.xip", filepath.Join(dir, "a.xip"), 1<<20, &bytes.Buffer{})
	if err == nil || !strings.Contains(err.Error(), "refused a redirect") {
		t.Fatalf("redirect to http: %v", err)
	}
	if err := download(t.Context(), tls.Client(), tls.URL+"/ok", filepath.Join(dir, "b.xip"), 1<<20, &bytes.Buffer{}); err != nil {
		t.Fatalf("a plain https download: %v", err)
	}
}
