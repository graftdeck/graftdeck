package backend

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/graftdeck/graftdeck/internal/store"
)

func logPoolTest(t *testing.T, f *poolFixture) *bytes.Buffer {
	t.Helper()
	var log bytes.Buffer
	f.log = slog.New(slog.NewTextHandler(&log, nil))
	return &log
}

func assertPoolReturned(t *testing.T, f *poolFixture, phone, holder string) {
	t.Helper()
	call := "pool|release|" + phone + "|--pool|gdprobe|--reset|erase"
	if !slices.Contains(f.calls(t), call) {
		t.Fatalf("missing %q in %q", call, f.calls(t))
	}
	before, err := os.ReadFile(filepath.Join(f.dir, phone+"-before-release"))
	if err != nil {
		t.Fatal(err)
	}
	var status x86simPoolStatus
	if err := json.Unmarshal(before, &status); err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(status.Members, func(m x86simPoolMember) bool {
		return m.Phone == phone && m.State == "leased" && m.Holder == holder
	}) {
		t.Fatalf("release for %s did not see holder %q: %+v", phone, holder, status.Members)
	}
}

// Start take on a fake that withholds its reply until killed. Wait for the
// fake to write its committed state before cancelling the open.
func cancelCommittedPoolTake(t *testing.T, f *poolFixture, roomWait time.Duration) error {
	t.Helper()
	f.write(t, "pause_take", "")
	deadline, stop := context.WithTimeout(t.Context(), 5*time.Second)
	defer stop()
	ctx, cancel := context.WithCancel(deadline)
	defer cancel()
	result := make(chan error, 1)
	go func() {
		_, _, err := f.CreateWithRoom(ctx, "probe", Target{Device: f.pool.Model}, roomWait, func(*store.RoomWaiting) {})
		result <- err
	}()
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for {
		if _, err := os.Stat(filepath.Join(f.dir, "take_committed")); err == nil {
			break
		} else if !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
		select {
		case err := <-result:
			t.Fatalf("open ended before fake take committed: %v", err)
		case <-deadline.Done():
			t.Fatal("fake take never committed")
		case <-tick.C:
		}
	}
	cancel()
	select {
	case err := <-result:
		return err
	case <-deadline.Done():
		t.Fatal("cancelled open did not finish")
		return nil
	}
}

func TestX86SimPoolRecoversCancelledTake(t *testing.T) {
	f := fakeX86SimPool(t)
	log := logPoolTest(t, f)
	f.markOwned(t)
	f.write(t, "status", freeProbePool)
	f.write(t, "after_take", leasedProbePool("probe"))
	if err := cancelCommittedPoolTake(t, f, 0); !errors.Is(err, context.Canceled) {
		t.Fatalf("open returned %v", err)
	}
	assertPoolReturned(t, f, "gdprobe-1", "graftdeck probe")
	if !strings.Contains(log.String(), "event=pool.take_recovered") ||
		!strings.Contains(log.String(), "reason=\"take: context canceled\"") {
		t.Fatalf("recovery was not logged with its cause: %s", log)
	}
}

func TestX86SimPoolRecoversCancellationBeforeLeaseConfirmation(t *testing.T) {
	f := fakeX86SimPool(t)
	log := logPoolTest(t, f)
	f.markOwned(t)
	f.write(t, "status", resettingProbePool)
	f.write(t, "after_take", leasedProbePool("probe"))
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	_, _, err := f.CreateWithRoom(ctx, "probe", Target{Device: f.pool.Model}, 3*time.Second, func(waiting *store.RoomWaiting) {
		if waiting == nil { // The monitor is stopped after take has replied.
			cancel()
		}
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("open returned %v", err)
	}
	assertPoolReturned(t, f, "gdprobe-1", "graftdeck probe")
	if !strings.Contains(log.String(), "reason=\"take could not confirm the new lease\"") {
		t.Fatalf("open did not report the confirmation miss: %s", log)
	}
}

func TestX86SimPoolRecoversTakeOnRoomDeadline(t *testing.T) {
	f := fakeX86SimPool(t)
	f.markOwned(t)
	f.write(t, "status", resettingProbePool)
	f.write(t, "after_take", leasedProbePool("probe"))
	f.write(t, "pause_take", "")
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	d, remaining, err := f.CreateWithRoom(ctx, "probe", Target{Device: f.pool.Model}, time.Second, func(*store.RoomWaiting) {})
	if err != nil || d.ID != "sprobe" || remaining != 0 {
		t.Fatalf("room timeout returned %+v with %v remaining and error %v", d, remaining, err)
	}
	assertPoolReturned(t, f, "gdprobe-1", "graftdeck probe")
}

func TestX86SimPoolCancelsQueueBeforeRecoveringTake(t *testing.T) {
	f := fakeX86SimPool(t)
	f.markOwned(t)
	f.write(t, "status", resettingProbePool)
	f.write(t, "limits_status", `{"waiting":[{"id":"foreign","holder":"graftdeck probe-other"},{"id":"native-probe-ticket","holder":"graftdeck probe"}]}`)
	// The grant wins the race with the cancel. The recovery's pool status
	// must see the grant that wasn't visible when the local take ended.
	f.write(t, "grant_on_cancel", leasedProbePool("probe"))
	if err := cancelCommittedPoolTake(t, f, 3*time.Second); !errors.Is(err, context.Canceled) {
		t.Fatalf("open returned %v", err)
	}
	assertPoolReturned(t, f, "gdprobe-1", "graftdeck probe")
	calls := f.calls(t)
	take := slices.IndexFunc(calls, func(c string) bool { return strings.HasPrefix(c, "pool|take|") })
	status := slices.Index(calls[take+1:], "pool|status|--pool|gdprobe|--json") + take + 1
	cancel := slices.Index(calls, "limits|cancel|native-probe-ticket")
	if take < 0 || cancel <= take || status <= cancel {
		t.Fatalf("queued take was not cancelled before checking leases: %q", calls)
	}
}

func TestX86SimPoolTakeRecoveryLeavesUncancelledTicketToRefill(t *testing.T) {
	f := fakeX86SimPool(t)
	log := logPoolTest(t, f)
	f.markOwned(t)
	f.write(t, "status", resettingProbePool)
	f.write(t, "limits_status", `{"waiting":[{"id":"native-probe-ticket","holder":"graftdeck probe"}]}`)
	f.write(t, "cancel_ticket_error", "")
	if err := cancelCommittedPoolTake(t, f, 3*time.Second); !errors.Is(err, context.Canceled) {
		t.Fatalf("open returned %v", err)
	}
	calls := f.calls(t)
	cancel := slices.Index(calls, "limits|cancel|native-probe-ticket")
	if cancel < 0 || slices.Contains(calls[cancel+1:], "pool|status|--pool|gdprobe|--json") {
		t.Fatalf("recovery checked leases with a ticket still in the queue: %q", calls)
	}
	if !strings.Contains(log.String(), "event=pool.take_recovery_failed") ||
		!strings.Contains(log.String(), "limits cancel exited 1") {
		t.Fatalf("queue cancellation failure was not logged: %s", log)
	}
	f.write(t, "status", leasedProbePool("probe"))
	f.refillPool(t.Context())
	assertPoolReturned(t, f, "gdprobe-1", "graftdeck probe")
}

func TestX86SimPoolTakeRecoveryKeepsOtherHolders(t *testing.T) {
	f := fakeX86SimPool(t)
	f.markOwned(t)
	f.write(t, "status", freeProbePool)
	// Populate several leases so a prefix match, manual-holder match or
	// early exit after the first return all change what the fake observes.
	var status x86simPoolStatus
	if err := json.Unmarshal([]byte(leasedProbePool("probe")), &status); err != nil {
		t.Fatal(err)
	}
	template := status.Members[0]
	for i, holder := range []string{"graftdeck probe-other", "manual", "graftdeck probe"} {
		m := template
		m.Phone = fmt.Sprintf("gdprobe-%d", i+2)
		m.ID = "device-a64-" + m.Phone
		m.Holder = holder
		status.Members = append(status.Members, m)
	}
	writeStatus := func(name string) {
		b, err := json.Marshal(status)
		if err != nil {
			t.Fatal(err)
		}
		f.write(t, name, string(b))
	}
	writeStatus("after_take")
	status.Members = status.Members[1:]
	writeStatus("gdprobe-1-after-release")
	status.Members = status.Members[:2]
	writeStatus("gdprobe-4-after-release")
	if err := cancelCommittedPoolTake(t, f, 0); !errors.Is(err, context.Canceled) {
		t.Fatalf("open returned %v", err)
	}
	for _, call := range f.calls(t) {
		if strings.HasPrefix(call, "pool|release|gdprobe-2|") || strings.HasPrefix(call, "pool|release|gdprobe-3|") {
			t.Fatalf("returned someone else's lease: %s", call)
		}
	}
	assertPoolReturned(t, f, "gdprobe-1", "graftdeck probe")
	assertPoolReturned(t, f, "gdprobe-4", "graftdeck probe")
}

func TestX86SimPoolTakeRecoveryStatusTimeout(t *testing.T) {
	f := fakeX86SimPool(t)
	log := logPoolTest(t, f)
	f.pool.quick = 500 * time.Millisecond
	f.markOwned(t)
	f.write(t, "status", freeProbePool)
	f.write(t, "after_take", leasedProbePool("probe"))
	f.write(t, "slow_recovery_status", "")
	if err := cancelCommittedPoolTake(t, f, 0); !errors.Is(err, context.Canceled) {
		t.Fatalf("open returned %v", err)
	}
	if !strings.Contains(log.String(), "level=WARN") ||
		!strings.Contains(log.String(), "event=pool.take_recovery_failed") ||
		!strings.Contains(log.String(), "x86sim pool status: context deadline exceeded") {
		t.Fatalf("status timeout was not logged: %s", log)
	}
}

func TestX86SimPoolTakeCleanupAfterConfirmation(t *testing.T) {
	for _, mode := range []string{"reset mismatch", "cancelled revocation", "previous weak reset", "revocation failure", "cancelled after link cleanup"} {
		t.Run(mode, func(t *testing.T) {
			f := fakeX86SimPool(t)
			f.markOwned(t)
			f.write(t, "status", freeProbePool)
			leased := leasedProbePool("probe")
			if mode == "reset mismatch" {
				leased = strings.Replace(leased, `"reset":"erase"`, `"reset":"apps"`, 1)
			}
			if mode == "previous weak reset" {
				if err := f.markPoolWeak("gdprobe-1", "previous"); err != nil {
					t.Fatal(err)
				}
			}
			f.write(t, "after_take", leased)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			f.Serve = &X86SimServe{URL: "http://engine.test", token: "test"}
			previous := http.DefaultTransport
			t.Cleanup(func() { http.DefaultTransport = previous })
			listed, revoked := 0, 0
			http.DefaultTransport = engineTransport(func(r *http.Request) (*http.Response, error) {
				w := httptest.NewRecorder()
				switch r.URL.Path {
				case "/api/links":
					listed++
					if revoked > 0 {
						fmt.Fprint(w, `[]`)
						break
					}
					if listed == 1 && mode != "revocation failure" && mode != "cancelled after link cleanup" {
						cancel()
					}
					if mode == "revocation failure" {
						w.WriteHeader(http.StatusBadGateway)
						break
					}
					if mode == "cancelled revocation" && listed == 1 {
						return nil, r.Context().Err()
					}
					if mode == "reset mismatch" && r.Context().Err() != nil {
						t.Error("reset mismatch cleanup was cancelled with the session")
					}
					fmt.Fprint(w, `[{"id":"old","phone":"gdprobe-1","label":"link:graftdeck-old"}]`)
				case "/api/links/revoke":
					revoked++
					if mode == "cancelled after link cleanup" {
						cancel()
					}
					if slices.ContainsFunc(f.calls(t), func(c string) bool { return strings.HasPrefix(c, "pool|release|") }) {
						t.Error("returned the phone before revoking its links")
					}
				default:
					t.Errorf("unexpected request %s", r.URL.Path)
					w.WriteHeader(http.StatusNotFound)
				}
				return w.Result(), nil
			})
			if d, ok := f.tryPool(ctx, "probe", Target{Device: f.pool.Model}, nil); ok {
				t.Fatalf("gave the open a phone: %+v", d)
			}
			if mode == "revocation failure" {
				if listed != 1 || revoked != 0 || slices.ContainsFunc(f.calls(t), func(c string) bool {
					return strings.HasPrefix(c, "pool|release|")
				}) {
					t.Fatalf("failed revocation did not quarantine the phone: %q", f.calls(t))
				}
				return
			}
			assertPoolReturned(t, f, "gdprobe-1", "graftdeck probe")
			if revoked != 1 {
				t.Fatalf("revoked the stale link %d times", revoked)
			}
			if mode == "previous weak reset" && listed != 1 {
				t.Fatalf("weak-reset erase needed another link cleanup after cancellation: %d lookups", listed)
			}
		})
	}
}

func TestX86SimPoolRefillRecoversOrphans(t *testing.T) {
	for _, tc := range []struct {
		name, holder string
		state        store.State
		wantReturn   bool
	}{
		{name: "closed", holder: "graftdeck probe", state: store.Closed, wantReturn: true},
		{name: "failed", holder: "graftdeck probe", state: store.Failed, wantReturn: true},
		{name: "unknown", holder: "graftdeck probe", wantReturn: true},
		{name: "ready", holder: "graftdeck probe", state: store.Ready},
		{name: "preparing", holder: "graftdeck probe", state: store.Preparing},
		{name: "unreadable", holder: "graftdeck probe"},
		{name: "manual holder", holder: "manual"},
		{name: "malformed holder", holder: "graftdeck probe other"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := fakeX86SimPool(t)
			f.markOwned(t)
			st := store.Store{Root: f.dir}
			if tc.state != "" {
				if err := st.Create(&store.Session{ID: "probe", State: tc.state}); err != nil {
					t.Fatal(err)
				}
			}
			if tc.name == "unreadable" {
				if err := os.Mkdir(st.Dir("probe"), 0o700); err != nil {
					t.Fatal(err)
				}
				writePoolFile(t, filepath.Join(st.Dir("probe"), "session.json"), "{", 0o600)
			}
			f.write(t, "status", strings.Replace(leasedProbePool("probe"), "graftdeck probe", tc.holder, 1))
			f.refillPool(t.Context())
			if tc.wantReturn {
				assertPoolReturned(t, f, "gdprobe-1", tc.holder)
			} else if slices.ContainsFunc(f.calls(t), func(c string) bool { return strings.HasPrefix(c, "pool|release|") }) {
				t.Fatalf("refill touched a lease that should stay in place: %q", f.calls(t))
			}
		})
	}
}
