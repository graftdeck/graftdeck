package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/graftdeck/graftdeck/internal/admin"
	"github.com/graftdeck/graftdeck/internal/audit"
	"github.com/graftdeck/graftdeck/internal/backend"
	"github.com/graftdeck/graftdeck/internal/config"
	"github.com/graftdeck/graftdeck/internal/identity"
	"github.com/graftdeck/graftdeck/internal/store"
)

type adminBackend struct {
	fake
	name        string
	installGate chan struct{}
	mu          sync.Mutex
	state       string
}

func (b *adminBackend) Name() string                                         { return b.name }
func (*adminBackend) Devices(context.Context) ([]backend.DeviceState, error) { return nil, nil }
func (*adminBackend) StartPool(context.Context)                              {}
func (*adminBackend) PoolStatus(context.Context) (backend.PoolStatus, error) {
	return backend.PoolStatus{Size: 2, Ready: 1}, nil
}

func (b *adminBackend) InstallXcode(ctx context.Context, file string, w io.Writer) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-b.installGate:
	}
	data, err := os.ReadFile(file)
	if err != nil {
		return err
	}
	fmt.Fprintf(w, "installed %s: %s\n", filepath.Base(file), data)
	return ctx.Err()
}

type archiveTransport struct{}

func (archiveTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.Method != http.MethodGet || r.URL.String() != "https://archives.example.org/Xcode_27.3.xip" {
		return nil, fmt.Errorf("unexpected archive request %s %s", r.Method, r.URL)
	}
	const archive = "downloaded archive"
	return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(archive)), ContentLength: int64(len(archive))}, nil
}

func (*adminBackend) AccountStatus(context.Context) (string, error) { return "signed in", nil }
func (*adminBackend) SignInHint() string                            { return "sign in on the engine" }
func (*adminBackend) DownloadXcode(_ context.Context, version string, w io.Writer) error {
	_, err := fmt.Fprintln(w, "downloaded Xcode", version)
	return err
}
func (*adminBackend) RuntimeCatalog(context.Context) ([]backend.RuntimeEntry, error) {
	return []backend.RuntimeEntry{{Build: "24B8117", Name: "iOS 27.2", Installed: true}}, nil
}
func (*adminBackend) FetchRuntime(_ context.Context, build string, w io.Writer) error {
	_, err := fmt.Fprintln(w, "fetched runtime", build)
	return err
}
func (*adminBackend) DeleteRuntime(_ context.Context, build string, dry bool, w io.Writer) error {
	_, err := fmt.Fprintf(w, "removed runtime %s (preview=%t)\n", build, dry)
	return err
}
func (*adminBackend) Toolchain(context.Context) (backend.ToolchainInfo, error) {
	return backend.ToolchainInfo{Host: backend.Host{FreeMB: 32 * 1024}}, nil
}
func (*adminBackend) ImageBuild() string               { return "test-build" }
func (*adminBackend) ImageFetchTimeout() time.Duration { return time.Second }
func (*adminBackend) FetchImage(_ context.Context, w io.Writer) error {
	_, err := fmt.Fprintln(w, "fetched test-build")
	return err
}
func (b *adminBackend) Pretranslation(context.Context) (backend.Pretranslation, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.state == "running" {
		return backend.Pretranslation{State: "running", ChunksTotal: 7, Actions: []string{"stop"}}, nil
	}
	return backend.Pretranslation{State: "idle", Actions: []string{"start"}}, nil
}
func (b *adminBackend) PretranslationAction(_ context.Context, action string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	switch action {
	case "start":
		b.state = "running"
	case "stop":
		b.state = "idle"
	default:
		return errors.New("unknown action")
	}
	return nil
}

type adminMCPFixture struct {
	server   *Server
	ops      *admin.Service
	admin    *Caller
	viewer   *Caller
	orgAdmin *Caller
	owner    identity.User
	org      identity.Org
}

func newAdminMCPFixture(t *testing.T) adminMCPFixture {
	t.Helper()
	server, manager, _ := newServer(t)
	dir := t.TempDir()
	ids, err := identity.Open(filepath.Join(dir, "identity.json"))
	if err != nil {
		t.Fatal(err)
	}
	owner, org, err := ids.Setup("owner@example.org", "Owner", "fixture password", "Team")
	if err != nil {
		t.Fatal(err)
	}
	adminCaller := &Caller{P: ids.ForToken(identity.Token{Kind: identity.Personal, Org: org.ID, User: owner.ID, Label: "admin MCP"}, &owner),
		IP: "192.0.2.30", PanelURL: "https://agent.example.org", Transport: "test"}
	_, teamAdminToken, err := ids.CreateToken(identity.Agent, org.ID, "", "Team Admin", identity.Admin, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	orgAdmin := &Caller{P: ids.ForToken(teamAdminToken, nil), Transport: "test"}
	viewer := agentTok("viewer", "Viewer", identity.Viewer)
	viewer.P.Org = org.ID
	configFile := filepath.Join(dir, "graftdeck.json")
	xips := filepath.Join(dir, "xcodes")
	if err := os.Mkdir(xips, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(configFile, []byte(`{"backend":{"kind":"x86sim","enabled":["x86sim"],"android":{"pool":{"size":0}}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	ops := &admin.Service{Manager: manager, Identity: ids, ConfigFile: configFile, XcodesDir: xips,
		Audit: &audit.Log{Path: filepath.Join(dir, "audit.jsonl")}, Refresh: 250 * time.Millisecond,
		Jobs: &admin.Jobs{}, Cache: &admin.Cache{}, Pools: &admin.PoolCache{}, Pretrans: &admin.PretranslationTracker{}}
	RegisterAdmin(server, func(Caller) (*admin.Service, error) { return ops, nil }, "https://fallback.example.org")
	return adminMCPFixture{server: server, ops: ops, admin: adminCaller, viewer: viewer, orgAdmin: orgAdmin, owner: owner, org: org}
}

func (f adminMCPFixture) check(t *testing.T, name string, allowed, refused *Caller, args map[string]any) {
	t.Helper()
	if _, exists := f.server.find(t.Context(), *refused, name); exists {
		t.Fatalf("%s was advertised to the refused caller", name)
	}
	requireToolError(t, f.server, refused, name, args, "unknown tool "+name)
	tool, exists := f.server.find(t.Context(), *allowed, name)
	if !exists {
		t.Fatalf("%s was missing for the authorized caller", name)
	}
	if tool.Admin {
		f.server.AllowAdmin = false
		defer func() { f.server.AllowAdmin = true }()
		requireToolError(t, f.server, allowed, name, args, "unknown tool "+name)
	}
}

func (f adminMCPFixture) text(t *testing.T, who *Caller, name string, args map[string]any) string {
	t.Helper()
	result, failed := toolText(t, callTool(t, f.server, who, name, args))
	if failed {
		t.Fatalf("%s failed: %s", name, result)
	}
	return result
}

func (f adminMCPFixture) job(t *testing.T, name, kind string, args map[string]any) admin.Job {
	t.Helper()
	f.check(t, name, f.admin, f.orgAdmin, args)
	var started admin.Job
	if err := json.Unmarshal([]byte(f.text(t, f.admin, name, args)), &started); err != nil || started.ID == "" || started.Kind != kind || started.State != "running" {
		t.Fatalf("%s returned job %+v (%v)", name, started, err)
	}
	return started
}

func (f adminMCPFixture) finished(t *testing.T, started admin.Job, line string) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		var finished admin.Job
		err := json.Unmarshal([]byte(f.text(t, f.admin, "job_get", map[string]any{"job": started.ID, "wait": true})), &finished)
		if err != nil || finished.ID != started.ID || finished.Kind != started.Kind {
			t.Fatalf("job_get returned %+v (%v)", finished, err)
		}
		if finished.State == "running" && time.Now().Before(deadline) {
			continue
		}
		if finished.State != "done" || !slices.Contains(finished.Log, line) || finished.Ended == nil {
			t.Fatalf("job_get returned %+v, want done with log line %q", finished, line)
		}
		return
	}
}

func (f adminMCPFixture) assertAudit(t *testing.T, expected ...string) {
	t.Helper()
	rows, err := f.ops.Audit.Query("", 100)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, row := range rows {
		got = append(got, row.Action+" "+row.Target)
		if row.IP != f.admin.IP || row.Actor == "" {
			t.Errorf("audit lost actor or IP: %+v", row)
		}
	}
	slices.Sort(got)
	slices.Sort(expected)
	if !slices.Equal(got, expected) {
		t.Fatalf("audit actions and targets = %v, want %v", got, expected)
	}
}

func TestAdminEngineTools(t *testing.T) {
	f := newAdminMCPFixture(t)
	engine := &adminBackend{name: "x86sim", installGate: make(chan struct{})}
	release := sync.OnceFunc(func() { close(engine.installGate) })
	t.Cleanup(release)
	f.ops.Manager.Default = "x86sim"
	f.ops.Manager.Backends = map[string]backend.Backend{"x86sim": engine, "android": &adminBackend{name: "android"}}
	const image = "system-images;android-36;google_apis;x86_64"
	ios := map[string]any{"engine": "x86sim"}
	for _, tc := range []struct {
		name string
		args map[string]any
		want []string
	}{
		{"engine_list", nil, []string{`"name": "x86sim"`, `"name": "android"`, `"overview"`, `"devices"`}},
		{"engine_settings_get", nil, []string{`"kinds"`, `"cuttlefish"`, `"defaults"`}},
		{"engine_settings_check", map[string]any{"kind": "emulator", "sdk_root": filepath.Join(t.TempDir(), "Missing SDK"), "system_image": image}, []string{`"checks"`, `"Android image"`, image}},
		{"engine_add", map[string]any{"kind": "cuttlefish", "build": "test-build"}, []string{`"saved": true`, `"restart_required": true`}},
		{"engine_switch_android", map[string]any{"kind": "emulator", "system_image": image}, []string{`"saved": true`}},
		{"engine_defaults_set", map[string]any{"ios_model": "iPhone 17 Pro"}, []string{`"saved": true`}},
		{"engine_pool_set", map[string]any{"engine": "x86sim", "size": 1}, []string{`"saved": true`}},
		{"engine_remove", map[string]any{"engine": "android"}, []string{`"saved": true`}},
		{"xcode_account", ios, []string{`"supported": true`, `"status": "signed in"`}},
		{"pretranslation_get", ios, []string{`"supported": true`, `"state": "idle"`, `"start"`}},
		{"pretranslation_start", ios, []string{`"state": "running"`, `"chunks_total": 7`}},
		{"pretranslation_stop", ios, []string{`"state": "idle"`}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f.check(t, tc.name, f.admin, f.orgAdmin, tc.args)
			got := f.text(t, f.admin, tc.name, tc.args)
			for _, part := range tc.want {
				if !strings.Contains(got, part) {
					t.Errorf("%s did not return %q: %s", tc.name, part, got)
				}
			}
		})
	}
	t.Run("engine_overview", func(t *testing.T) {
		f.check(t, "engine_overview", f.viewer, &Caller{}, ios)
		var got map[string]any
		err := json.Unmarshal([]byte(f.text(t, f.viewer, "engine_overview", ios)), &got)
		if err != nil || len(got) != 2 || got["name"] != "x86sim" || got["pool"].(map[string]any)["ready"] != float64(1) {
			t.Fatalf("viewer overview: %v (%v)", got, err)
		}
		if got := f.text(t, f.admin, "engine_overview", ios); !strings.Contains(got, `"devices"`) {
			t.Fatalf("installation admin overview: %s", got)
		}
	})
	cfg, _, err := config.Load(f.ops.ConfigFile)
	pool, _ := cfg.ResolvedX86SimPool()
	if err != nil || !slices.Equal(cfg.Backend.Enabled, []string{"x86sim"}) || !cfg.Backend.Android.IsEmulator() ||
		cfg.Backend.Android.Emulator.SystemImage != image || cfg.Backend.Android.Build != "test-build" || pool.Size != 1 || cfg.Session.DefaultDevice != "iPhone 17 Pro" {
		t.Fatalf("engine settings were not applied: enabled=%v android=%+v pool=%d defaults=%q (%v)",
			cfg.Backend.Enabled, cfg.Backend.Android, pool.Size, cfg.Session.DefaultDevice, err)
	}

	const file = "Xcode_27.2.xip"
	t.Run("xcode_add", func(t *testing.T) {
		src := filepath.Join(t.TempDir(), file)
		if err := os.WriteFile(src, []byte("archive"), 0o600); err != nil {
			t.Fatal(err)
		}
		f.finished(t, f.job(t, "xcode_add", "xcode.copy", map[string]any{"path": src}), "copied 0 MB")
		f.ops.HTTPClient = &http.Client{Transport: archiveTransport{}}
		f.finished(t, f.job(t, "xcode_add", "xcode.fetch", map[string]any{"url": "https://archives.example.org/Xcode_27.3.xip"}), "downloaded 0 MB")
		data, err := os.ReadFile(filepath.Join(f.ops.XcodesDir, "Xcode_27.3.xip"))
		if err != nil || string(data) != "downloaded archive" {
			t.Fatalf("downloaded archive = %q (%v)", data, err)
		}
	})
	t.Run("xcodes_list", func(t *testing.T) {
		f.check(t, "xcodes_list", f.admin, f.orgAdmin, nil)
		got := f.text(t, f.admin, "xcodes_list", nil)
		if !strings.Contains(got, file) || !strings.Contains(got, "Xcode_27.3.xip") || !strings.Contains(got, `"install_xcode": true`) {
			t.Fatalf("Xcode library: %s", got)
		}
	})
	t.Run("xcode_install", func(t *testing.T) {
		started := f.job(t, "xcode_install", "xcode.install", map[string]any{"engine": "x86sim", "file": file})
		jobArgs := map[string]any{"job": started.ID}
		f.check(t, "job_get", f.viewer, &Caller{}, jobArgs)
		requireToolError(t, f.server, f.viewer, "job_get", jobArgs, "no such job")
		if got := f.text(t, f.admin, "job_get", jobArgs); !strings.Contains(got, `"state": "running"`) {
			t.Fatalf("install did not return while its job was running: %s", got)
		}
		release()
		f.finished(t, started, "installed "+file+": archive")
	})
	t.Run("xcode_delete", func(t *testing.T) {
		args := map[string]any{"file": file}
		f.check(t, "xcode_delete", f.admin, f.orgAdmin, args)
		f.text(t, f.admin, "xcode_delete", args)
		if _, err := os.Stat(filepath.Join(f.ops.XcodesDir, file)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("deleted .xip: stat error %v", err)
		}
	})
	t.Run("runtime_list", func(t *testing.T) {
		f.check(t, "runtime_list", f.admin, f.orgAdmin, ios)
		f.text(t, f.admin, "runtime_list", map[string]any{"engine": "x86sim", "fresh": true})
		deadline := time.Now().Add(2 * time.Second)
		for {
			catalog := f.text(t, f.admin, "runtime_list", ios)
			if strings.Contains(catalog, "24B8117") && strings.Contains(catalog, `"installed": true`) {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("runtime catalogue never became ready: %s", catalog)
			}
			time.Sleep(time.Millisecond)
		}
	})
	requiredRuntime := map[string]any{"engine": "x86sim", "build": "24B8117"}
	for _, tc := range []struct {
		name, kind, line string
		args             map[string]any
	}{
		{"xcode_download", "xcode.download", "downloaded Xcode 27.2", map[string]any{"engine": "x86sim", "version": "27.2"}},
		{"runtime_fetch", "runtime.fetch", "fetched runtime 24B8117", requiredRuntime},
		{"runtime_check_delete", "runtime.check-delete", "removed runtime 24B8117 (preview=true)", requiredRuntime},
		{"runtime_delete", "runtime.delete", "removed runtime 24B8117 (preview=false)", requiredRuntime},
		{"android_image_fetch", "image.fetch", "fetched test-build", nil},
	} {
		t.Run(tc.name, func(t *testing.T) { f.finished(t, f.job(t, tc.name, tc.kind, tc.args), tc.line) })
	}
	f.assertAudit(t, "config.engine.add cuttlefish", "config.engine.switch emulator", "config.engine.remove android",
		"config.pool.set x86sim", "config.device.defaults session", "pretranslation.start x86sim", "pretranslation.stop x86sim",
		"xcode.add Xcode_27.2.xip", "xcode.add Xcode_27.3.xip", "xcode.install Xcode_27.2.xip", "xcode.delete Xcode_27.2.xip",
		"xcode.download 27.2", "runtime.fetch 24B8117", "runtime.delete 24B8117", "image.fetch test-build")
}

func TestAdminAccountTools(t *testing.T) {
	f := newAdminMCPFixture(t)
	ids := f.ops.Identity
	idsOwner, err := ids.CreateUser("org-owner@example.org", "Organization owner", "fixture password")
	if err != nil {
		t.Fatal(err)
	}
	if err := ids.AddMember(f.org.ID, idsOwner.ID, identity.Owner); err != nil {
		t.Fatal(err)
	}
	orgOwner := &Caller{P: ids.ForUser(idsOwner, f.org.ID), IP: f.admin.IP}
	f.orgAdmin.IP = f.admin.IP

	run := func(t *testing.T, tool string, caller, denied *Caller, args map[string]any) string {
		t.Helper()
		f.check(t, tool, caller, denied, args)
		return f.text(t, caller, tool, args)
	}
	var targetUser, targetOrg, inviteID string
	t.Run("org_list", func(t *testing.T) {
		got := run(t, "org_list", f.admin, f.orgAdmin, nil)
		if !strings.Contains(got, f.org.ID) || !strings.Contains(got, `"live_sessions"`) {
			t.Fatalf("organizations: %s", got)
		}
	})
	t.Run("org_create", func(t *testing.T) {
		args := map[string]any{"name": "Review"}
		var org identity.Org
		got := run(t, "org_create", f.admin, f.orgAdmin, args)
		err := json.Unmarshal([]byte(got), &org)
		if err != nil || org.ID == "" || org.Name != "Review" || ids.RoleIn(org.ID, f.owner.ID) != identity.Owner {
			t.Fatalf("new organization: %+v (%v)", org, err)
		}
		targetOrg = org.ID
		// The panel also requires a user to become the new organization's first owner.
		requireToolError(t, f.server, local("machine"), "org_create", args, "its first owner")
	})
	t.Run("org_rename", func(t *testing.T) {
		run(t, "org_rename", orgOwner, f.orgAdmin, map[string]any{"name": "Renamed Team"})
		o, err := ids.Org(f.org.ID)
		if err != nil || o.Name != "Renamed Team" {
			t.Fatalf("renamed organization: %+v (%v)", o, err)
		}
	})
	t.Run("org_limits_set", func(t *testing.T) {
		args := map[string]any{"org": targetOrg, "limits": map[string]any{"live_sessions": 2}}
		run(t, "org_limits_set", f.admin, f.orgAdmin, args)
		o, err := ids.Org(targetOrg)
		if err != nil || o.Limits.LiveSessions != 2 {
			t.Fatalf("organization limits: %+v (%v)", o, err)
		}
		requireToolError(t, f.server, f.admin, "org_limits_set", map[string]any{"org": targetOrg, "limits": map[string]any{}}, "must match")
	})
	t.Run("user_create", func(t *testing.T) {
		args := map[string]any{"email": "new@example.org", "name": "New User", "org": f.org.ID, "role": "developer"}
		var got struct{ User, URL string }
		err := json.Unmarshal([]byte(run(t, "user_create", f.admin, f.orgAdmin, args)), &got)
		if err != nil || got.User == "" || !strings.HasPrefix(got.URL, f.admin.PanelURL+"/#/reset/") {
			t.Fatalf("user creation did not return a valid set-password link (%v)", err)
		}
		u, err := ids.ResetUser(strings.TrimPrefix(got.URL, f.admin.PanelURL+"/#/reset/"))
		if err != nil || u.ID != got.User || u.Email != "new@example.org" || ids.RoleIn(f.org.ID, u.ID) != identity.Developer {
			t.Fatal("the set-password link did not resolve to the created user and membership")
		}
		targetUser = got.User
	})
	t.Run("user_list", func(t *testing.T) {
		got := run(t, "user_list", f.admin, f.orgAdmin, nil)
		if !strings.Contains(got, targetUser) || !strings.Contains(got, "new@example.org") || !strings.Contains(got, `"instance_admin": true`) {
			t.Fatalf("users did not include the new account and installation admin")
		}
	})
	t.Run("user_update", func(t *testing.T) {
		for _, tc := range []struct {
			field                  string
			value, admin, disabled bool
		}{
			{"instance_admin", true, true, false},
			{"instance_admin", false, false, false},
			{"disabled", true, false, true},
			{"disabled", false, false, false},
		} {
			run(t, "user_update", f.admin, f.orgAdmin, map[string]any{"user": targetUser, tc.field: tc.value})
			u, err := ids.User(targetUser)
			if err != nil || u.InstanceAdmin != tc.admin || u.Disabled != tc.disabled {
				t.Fatalf("updated user admin=%t disabled=%t (%v), want admin=%t disabled=%t", u.InstanceAdmin, u.Disabled, err, tc.admin, tc.disabled)
			}
		}
		requireToolError(t, f.server, f.admin, "user_update", map[string]any{"user": f.owner.ID, "instance_admin": false}, "at least one admin")
	})
	t.Run("user_reset", func(t *testing.T) {
		var got struct{ URL string }
		err := json.Unmarshal([]byte(run(t, "user_reset", f.admin, f.orgAdmin, map[string]any{"user": targetUser})), &got)
		if err != nil || !strings.HasPrefix(got.URL, f.admin.PanelURL+"/#/reset/") {
			t.Fatalf("user reset did not return a reset link (%v)", err)
		}
		u, err := ids.ResetUser(strings.TrimPrefix(got.URL, f.admin.PanelURL+"/#/reset/"))
		if err != nil || u.ID != targetUser {
			t.Fatal("reset link did not resolve to the requested user")
		}
	})
	t.Run("member_list", func(t *testing.T) {
		got := run(t, "member_list", f.viewer, &Caller{}, nil)
		if !strings.Contains(got, targetUser) || !strings.Contains(got, `"role": "developer"`) || !strings.Contains(got, f.org.ID) {
			t.Fatalf("members: %s", got)
		}
	})
	t.Run("member_role_set", func(t *testing.T) {
		run(t, "member_role_set", f.orgAdmin, f.viewer, map[string]any{"user": targetUser, "role": "viewer"})
		if got := ids.RoleIn(f.org.ID, targetUser); got != identity.Viewer {
			t.Fatalf("new role = %s", got)
		}
		requireToolError(t, f.server, f.orgAdmin, "member_role_set", map[string]any{"user": idsOwner.ID, "role": "viewer"}, "only an owner")
	})
	t.Run("member_remove", func(t *testing.T) {
		run(t, "member_remove", f.orgAdmin, f.viewer, map[string]any{"user": targetUser})
		if got := ids.RoleIn(f.org.ID, targetUser); got != "" {
			t.Fatalf("removed member retained role %s", got)
		}
		requireToolError(t, f.server, f.orgAdmin, "member_remove", map[string]any{"user": idsOwner.ID}, "only an owner")
	})
	t.Run("invite_create", func(t *testing.T) {
		args := map[string]any{"email": "invite@example.org", "role": "developer", "note": "CI", "ttl_days": 2}
		got := run(t, "invite_create", f.orgAdmin, f.viewer, args)
		var result struct {
			URL    string
			Invite struct{ ID string }
		}
		err := json.Unmarshal([]byte(got), &result)
		if err != nil || !strings.HasPrefix(result.URL, "https://fallback.example.org/#/invite/") || result.Invite.ID == "" {
			t.Fatalf("invite creation did not return the invited role and join link (%v)", err)
		}
		inviteID = result.Invite.ID
		records := ids.Invites(f.org.ID)
		if len(records) != 1 || records[0].ID != inviteID || records[0].Email != "invite@example.org" || records[0].Role != identity.Developer {
			t.Fatal("the invite record did not match the request")
		}
		requireToolError(t, f.server, f.orgAdmin, "invite_create", map[string]any{"role": "owner"}, "role above your own")
	})
	t.Run("invite_list", func(t *testing.T) {
		got := run(t, "invite_list", f.orgAdmin, f.viewer, nil)
		if !strings.Contains(got, inviteID) || !strings.Contains(got, "invite@example.org") || !strings.Contains(got, `"expires"`) || strings.Contains(got, "/#/invite/") {
			t.Fatal("invites list did not return the expected public record")
		}
	})
	t.Run("invite_revoke", func(t *testing.T) {
		run(t, "invite_revoke", f.orgAdmin, f.viewer, map[string]any{"invite": inviteID})
		if len(ids.Invites(f.org.ID)) != 0 {
			t.Fatal("revoked invite still listed")
		}
	})
	raw, agent, err := ids.CreateToken(identity.Agent, f.org.ID, "", "automation", identity.Developer, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	_, personal, err := ids.CreateToken(identity.Personal, f.org.ID, f.owner.ID, "private", "", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	_, other, err := ids.CreateToken(identity.Agent, targetOrg, "", "other organization", identity.Viewer, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	t.Run("token_list", func(t *testing.T) {
		got := run(t, "token_list", f.orgAdmin, &Caller{}, nil)
		if !strings.Contains(got, agent.ID) || strings.Contains(got, personal.ID) || strings.Contains(got, other.ID) || strings.Contains(got, raw) {
			t.Fatal("token listing omitted the agent record or exposed a private credential")
		}
		got = f.text(t, f.viewer, "token_list", nil)
		if !strings.Contains(got, `"agent": []`) || strings.Contains(got, agent.ID) {
			t.Fatal("viewer could list agent token records")
		}
		for name := range toolNames(t, f.server, f.admin) {
			if strings.HasPrefix(name, "token_") && name != "token_list" && name != "token_revoke" {
				t.Fatalf("unexpected token tool %s", name)
			}
		}
	})
	t.Run("token_revoke", func(t *testing.T) {
		args := map[string]any{"token": agent.ID}
		requireToolError(t, f.server, f.viewer, "token_revoke", args, "only the token's owner or an organization admin")
		requireToolError(t, f.server, f.orgAdmin, "token_revoke", map[string]any{"token": other.ID}, "no such token")
		requireToolError(t, f.server, f.admin, "token_revoke", map[string]any{"token": personal.ID}, "sign in with a browser")
		run(t, "token_revoke", f.orgAdmin, &Caller{}, args)
		if _, _, err := ids.CheckToken(raw); err == nil {
			t.Fatal("revoked token still authenticates")
		}
	})
	t.Run("org_delete", func(t *testing.T) {
		run(t, "org_delete", f.admin, f.orgAdmin, map[string]any{"org": targetOrg})
		if _, err := ids.Org(targetOrg); !errors.Is(err, identity.ErrNotFound) {
			t.Fatalf("organization still exists (%v)", err)
		}
	})
	f.assertAudit(t, "org.create Review", "org.rename Renamed Team", "org.limits "+targetOrg, "org.delete "+targetOrg,
		"user.create new@example.org", "user.admin "+targetUser, "user.admin "+targetUser,
		"user.disable "+targetUser, "user.disable "+targetUser, "user.reset_link "+targetUser,
		"member.role "+targetUser, "member.remove "+targetUser, "invite.create "+inviteID,
		"invite.revoke "+inviteID, "token.revoke "+agent.Label)
}

func TestAdminJobVisibility(t *testing.T) {
	f := newAdminMCPFixture(t)
	const id = "visible-session"
	if err := f.ops.Manager.Store.Create(&store.Session{ID: id, Org: f.org.ID, Backend: "fake", State: store.Ready}); err != nil {
		t.Fatal(err)
	}
	started := f.ops.Jobs.Start("up", id, "Ready a session", time.Second, func(context.Context, *admin.Job) (any, error) {
		return "ready", nil
	})
	args := map[string]any{"job": started.ID, "wait": true}
	foreign := agentTok("other", "Other", identity.Admin)
	requireToolError(t, f.server, foreign, "job_get", args, "no such job")
	if got := f.text(t, f.viewer, "job_get", args); !strings.Contains(got, `"result": "ready"`) {
		t.Fatalf("viewer did not read their session's job: %s", got)
	}
}

func TestStdioAdminUsesInstallationIdentity(t *testing.T) {
	f := newAdminMCPFixture(t)
	dir := filepath.Dir(f.ops.Identity.Path)
	file := filepath.Join(dir, "stdio.json")
	data, err := json.Marshal(map[string]any{"paths": map[string]any{"home": dir}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, data, 0o600); err != nil {
		t.Fatal(err)
	}
	s := New("graftdeck", "test", Instructions)
	s.AllowAdmin = true
	Register(s, Deps{Manager: f.ops.Manager, ConfigFile: file})
	input := strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"org_list","arguments":{}}}` + "\n")
	var output bytes.Buffer
	if err := s.ServeStdio(t.Context(), input, &output, identity.Local(f.org.ID, "stdio"), f.org.ID); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(output.String(), f.org.ID) || strings.Contains(output.String(), "isError") {
		t.Fatal("stdio did not read the configured installation identity")
	}
}

func TestAdminAndroidEmulatorImageTools(t *testing.T) {
	f := newAdminMCPFixture(t)
	root := t.TempDir()
	cfg := config.Default().Backend.Android
	cfg.Engine = config.AndroidEmulatorEngine
	cfg.Emulator.SDKRoot = filepath.Join(root, "SDK with spaces")
	f.ops.Manager.Backends["android"] = backend.NewAndroid(cfg, filepath.Join(root, "state"), false, 0)
	sdkmanager := filepath.Join(cfg.Emulator.SDKRoot, "cmdline-tools", "latest", "bin", "sdkmanager")
	if err := os.MkdirAll(filepath.Dir(sdkmanager), 0o700); err != nil {
		t.Fatal(err)
	}
	const spec = "system-images;android-34;google_apis;x86_64"
	if err := os.WriteFile(sdkmanager, []byte(`#!/bin/sh
set -eu
if [ "$1" = --version ]; then echo 22.0; exit 0; fi # tools that ask before accepting a licence
sdk=${1#--sdk_root=}
image="$sdk/system-images/android-34/google_apis/x86_64"
case "$2" in
--list)
  echo 'Available Packages:'
  echo 'system-images;android-34;google_apis;x86_64 | 1 | Android test image'
  ;;
--install)
  [ "$3" = 'system-images;android-34;google_apis;x86_64' ]
  mkdir -p "$image"
  cd "$image"
  for file in system.img ramdisk.img kernel-ranchu userdata.img; do echo test > "$file"; done
  printf 'SystemImage.Abi=x86_64\nAndroidVersion.ApiLevel=34\n' > source.properties
  echo "Installed Android API 34"
  ;;
--uninstall)
  [ "$3" = 'system-images;android-34;google_apis;x86_64' ]
  rm -rf -- "$image"
  echo "Removed Android API 34"
  ;;
*) exit 1 ;;
esac
`), 0o700); err != nil {
		t.Fatal(err)
	}

	f.check(t, "android_image_list", f.admin, f.orgAdmin, nil)
	deadline := time.Now().Add(5 * time.Second)
	for {
		var listed struct {
			Default   string
			Available struct{ Value []backend.Runtime }
		}
		got := f.text(t, f.admin, "android_image_list", nil)
		if err := json.Unmarshal([]byte(got), &listed); err != nil || listed.Default != cfg.Emulator.SystemImage {
			t.Fatalf("android_image_list: %s (%v)", got, err)
		}
		if len(listed.Available.Value) == 1 && listed.Available.Value[0].Build == spec {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("catalogue remained unavailable: %s", got)
		}
		time.Sleep(10 * time.Millisecond)
	}
	args := map[string]any{"package": spec}
	installed := f.job(t, "android_image_install", "image.install", args)
	requireToolError(t, f.server, f.orgAdmin, "job_get", map[string]any{"job": installed.ID}, "no such job")
	f.finished(t, installed, "Installed Android API 34")
	var listed struct{ Installed []backend.Runtime }
	got := f.text(t, f.admin, "android_image_list", nil)
	if err := json.Unmarshal([]byte(got), &listed); err != nil || len(listed.Installed) != 1 || listed.Installed[0].Build != spec {
		t.Fatalf("installed images: %s (%v)", got, err)
	}
	f.finished(t, f.job(t, "android_image_remove", "image.remove", args), "Removed Android API 34")
	got = f.text(t, f.admin, "android_image_list", nil)
	if err := json.Unmarshal([]byte(got), &listed); err != nil || len(listed.Installed) != 0 {
		t.Fatalf("installed images after remove: %s (%v)", got, err)
	}
	f.assertAudit(t, "image.install "+spec, "image.remove "+spec)
}
