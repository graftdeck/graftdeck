package webdriver

import (
	"net/http"
	"slices"
	"testing"
	"time"
)

// Describe is built from the routing tables themselves: every command the gateway serves on a platform is listed.
func TestDescribeListsTheGatewaysOwnTables(t *testing.T) {
	c := Describe()
	for name := range iosAppium {
		if !slices.Contains(c.IOS, name) {
			t.Errorf("iOS command %s is served but not described", name)
		}
	}
	for name := range androidAppium {
		if !slices.Contains(c.Android, name) {
			t.Errorf("Android command %s is served but not described", name)
		}
	}
	if len(c.Routes) != len(appiumRoutes) || !slices.IsSortedFunc(c.Routes, func(a, b Route) int {
		return compareRoute(a, b)
	}) {
		t.Errorf("routes %d (sorted %v), want %d", len(c.Routes), slices.IsSortedFunc(c.Routes, compareRoute), len(appiumRoutes))
	}
	if !slices.Contains(c.Routes, Route{Method: "GET", Path: "/contexts", Command: "contexts"}) ||
		c.Unsupported["pushFile"] == "" || c.Biometric["ios: mobile: sendBiometricMatch"] == "" || c.PassThrough == "" {
		t.Errorf("description misses known entries: %+v", c)
	}
	if !slices.IsSorted(c.IOS) || !slices.IsSorted(c.Android) {
		t.Error("command names are not sorted")
	}
}

func compareRoute(a, b Route) int {
	switch {
	case a.Path+" "+a.Method < b.Path+" "+b.Method:
		return -1
	case a.Path+" "+a.Method > b.Path+" "+b.Method:
		return 1
	}
	return 0
}

// Sessions shows each open WebDriver session with its last command and idle deadline; an ended one is gone.
func TestSessionsListsOpenSessions(t *testing.T) {
	inner := startInner(t, nil)
	s := testServer(t, inner.broker(), Options{})
	before := time.Now()
	id := create(t, s, "/session", androidRequest)
	if w := call(s, http.MethodGet, "/session/"+id+"/source", "", "Bearer alpha"); w.Code != http.StatusOK {
		t.Fatalf("source: %d %s", w.Code, w.Body)
	}
	got := s.Sessions()
	if len(got) != 1 {
		t.Fatalf("sessions %+v, want one", got)
	}
	g := got[0]
	if g.Session != id || g.Platform != "android" || !g.Ready || g.Closing || g.Commands != 1 || g.Active != 0 ||
		g.LastCommand != "GET /source" || g.Opened.Before(before) || g.IdleUntil.IsZero() || g.IdleTimeout != 300 {
		t.Fatalf("session info %+v", g)
	}
	if !s.End(t.Context(), id) || len(s.Sessions()) != 0 {
		t.Fatalf("after End: %+v", s.Sessions())
	}
}
