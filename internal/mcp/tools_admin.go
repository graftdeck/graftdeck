package mcp

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/graftdeck/graftdeck/internal/admin"
	"github.com/graftdeck/graftdeck/internal/audit"
	"github.com/graftdeck/graftdeck/internal/config"
	"github.com/graftdeck/graftdeck/internal/identity"
)

type adminArg struct {
	name, field string
	schema      map[string]any
	required    bool
	location    string // body (default), path, or query
}

func bodyArg(name, typ, description string, required bool) adminArg {
	return adminArg{name: name, field: name, schema: P(typ, description), required: required}
}

func pathArg(name, field, description string) adminArg {
	return adminArg{name: name, field: field, schema: P("string", description), location: "path", required: true}
}

func queryFlag(name, description string) adminArg {
	return adminArg{name: name, field: name, schema: P("boolean", description), location: "query"}
}

type adminTool struct {
	name, description     string
	route                 admin.Route
	readOnly, destructive bool
	arguments             []adminArg
	fixedPath             map[string]string
	fixedQuery            url.Values
	fixedBody             map[string]any
}

func adminToolList() []adminTool {
	engine := pathArg("engine", "name", "an enabled engine name from engine_list")
	build := pathArg("build", "build", "a runtime build from runtime_list")
	imagePackage := pathArg("package", "package", "an SDK system image package from android_image_list")
	backend := bodyArg("engine", "string", "enabled backend name, such as android or x86sim", true)
	backend.field = "backend"
	user := pathArg("user", "uid", "a user id")
	org := pathArg("org", "oid", "an organization id from org_list")
	invite := pathArg("invite", "iid", "an invite id from invite_list")
	token := pathArg("token", "tid", "a token id from token_list")
	name := bodyArg("name", "string", "the display name", true)
	engineKind := bodyArg("kind", "string", "the engine kind from engine_settings_get", true)
	engineOptions := []adminArg{
		bodyArg("build", "string", "Cuttlefish build", false),
		bodyArg("image_dir", "string", "Cuttlefish image directory on the host", false),
		bodyArg("sdk_dir", "string", "Android SDK directory used by Graftdeck", false),
		bodyArg("sdk_root", "string", "Google Android Emulator SDK root on the engine host", false),
		bodyArg("system_image", "string", "Google Android Emulator system image", false),
	}
	engineConnection := []adminArg{
		bodyArg("host", "string", "xnulinux SSH hostname", false),
		bodyArg("user", "string", "xnulinux SSH username", false),
		bodyArg("key_file", "string", "absolute path to the xnulinux SSH key on the host", false),
		bodyArg("jump", "string", "xnulinux SSH jump host", false),
		bodyArg("linux_host", "string", "xnulinux Linux host", false),
	}
	engineSettings := append(append([]adminArg{engineKind}, engineOptions...), engineConnection...)
	role := bodyArg("role", "string", "viewer, developer, admin or owner", false)
	memberRole := role
	memberRole.required = true
	limits := adminArg{name: "limits", field: "limits", required: true, schema: Object(map[string]any{
		"live_sessions": P("integer", "maximum live sessions, or 0 for unlimited"),
	}, "live_sessions")}

	return []adminTool{
		{name: "engine_list", description: "List enabled engines with their overviews, health and toolchains.", route: admin.EngineList, readOnly: true, fixedQuery: url.Values{"overview": {"1"}}},
		{name: "engine_overview", description: "Read one engine's overview. Viewers receive its name and aggregate pool counts. Installation admins also receive setup, health, toolchain, host and device details.", route: admin.EngineOverview, readOnly: true, arguments: []adminArg{engine}},
		{name: "engine_settings_get", description: "Read saved engine settings, supported engine kinds, pool sizes and device defaults.", route: admin.EngineSettings, readOnly: true},
		{name: "engine_settings_check", description: "Check a proposed engine configuration and return setup checks.", route: admin.EngineCheck, readOnly: true,
			arguments: append(append([]adminArg{}, engineSettings...), bodyArg("switch", "boolean", "check a switch of the Android engine", false))},
		{name: "engine_add", description: "Save a new engine or update an enabled engine's settings. Returns restart information.", route: admin.EngineAdd, arguments: engineSettings},
		{name: "engine_switch_android", description: "Save a switch to another Android engine and return restart information.", route: admin.EngineAdd, destructive: true,
			arguments: append([]adminArg{engineKind}, engineOptions...), fixedBody: map[string]any{"switch": true}},
		{name: "engine_remove", description: "Remove an idle engine from saved settings and return restart information.", route: admin.EngineRemove, destructive: true, arguments: []adminArg{backend}},
		{name: "engine_pool_set", description: "Save an engine's ready-device pool size and return restart information.", route: admin.EnginePool,
			arguments: []adminArg{backend, bodyArg("size", "integer", "number of ready devices, or 0 to turn the pool off", true)}},
		{name: "engine_defaults_set", description: "Save one or more session device defaults and return restart information.", route: admin.EngineDefaults,
			arguments: []adminArg{bodyArg("platform", "string", "default platform: ios or android", false), bodyArg("ios_engine", "string", "default iOS engine", false),
				bodyArg("ios_model", "string", "default iOS device model", false), bodyArg("android_model", "string", "default Android device model", false)}},
		{name: "xcodes_list", description: "List the .xip library and the Xcode capabilities and toolchains of the enabled engines.", route: admin.XcodeList, readOnly: true},
		{name: "xcode_add", description: "Add an Xcode .xip from an HTTPS URL or an absolute path on the Graftdeck host. Returns a job ID.", route: admin.XcodeAdd,
			arguments: []adminArg{bodyArg("url", "string", "HTTPS download URL", false), bodyArg("path", "string", "absolute path on the Graftdeck host", false),
				bodyArg("name", "string", "library filename, for example Xcode_27.2.xip; defaults to the source filename", false)}},
		{name: "xcode_delete", description: "Delete an .xip from the Xcode library. Returns whether it was deleted.", route: admin.XcodeDelete, destructive: true,
			arguments: []adminArg{pathArg("file", "file", "a library filename from xcodes_list")}},
		{name: "xcode_install", description: "Start installing an .xip from the library on an engine. Returns a job ID.", route: admin.XcodeInstall,
			arguments: []adminArg{engine, bodyArg("file", "string", "a library filename from xcodes_list", true)}},
		{name: "xcode_account", description: "Read whether an engine supports Apple Account downloads, its sign-in status and its sign-in hint.", route: admin.XcodeAccount, readOnly: true, arguments: []adminArg{engine}},
		{name: "xcode_download", description: "Start downloading Xcode on an engine using its Apple Account. Returns a job ID.", route: admin.XcodeDownload,
			arguments: []adminArg{engine, bodyArg("version", "string", "Xcode version; omit to use the engine's default", false)}},
		{name: "runtime_list", description: "Read an engine's iOS runtime catalogue with installed builds marked.", route: admin.RuntimeList, readOnly: true,
			arguments: []adminArg{engine, queryFlag("fresh", "refresh the cached catalogue")}},
		{name: "runtime_fetch", description: "Start downloading an iOS runtime on an engine. Returns a job ID.", route: admin.RuntimeAction,
			arguments: []adminArg{engine, build}, fixedPath: map[string]string{"action": "fetch"}},
		{name: "runtime_check_delete", description: "Check what deleting an iOS runtime would remove. Returns a job ID for the preview.", route: admin.RuntimeAction, readOnly: true,
			arguments: []adminArg{engine, build}, fixedPath: map[string]string{"action": "check-delete"}},
		{name: "runtime_delete", description: "Start deleting an iOS runtime from an engine. Returns a job ID.", route: admin.RuntimeAction, destructive: true,
			arguments: []adminArg{engine, build}, fixedPath: map[string]string{"action": "delete"}},
		{name: "android_image_fetch", description: "Fetch or update the Cuttlefish image and verify scrcpy. On the Emulator or physical engine, verify or fetch scrcpy. Returns a job ID.", route: admin.AndroidImageFetch,
			fixedPath: map[string]string{"name": "android"}},
		{name: "android_image_list", description: "List installed and available Android Emulator SDK images. Use an installed image's build as the runtime in session_open.", route: admin.AndroidImageList,
			readOnly: true, arguments: []adminArg{queryFlag("fresh", "refresh the available image catalogue")}, fixedPath: map[string]string{"name": "android"}},
		{name: "android_image_install", description: "Start installing an Android Emulator SDK image. Returns a job ID. The operator must accept SDK licences themselves.", route: admin.AndroidImageDo,
			arguments: []adminArg{imagePackage}, fixedPath: map[string]string{"name": "android", "action": "install"}},
		{name: "android_image_remove", description: "Start removing an Android Emulator SDK image. Returns a job ID. The default and in-use images are protected.", route: admin.AndroidImageDo,
			destructive: true, arguments: []adminArg{imagePackage}, fixedPath: map[string]string{"name": "android", "action": "remove"}},
		{name: "pretranslation_get", description: "Read an engine's pre-translation support, state, progress and available actions.", route: admin.Pretranslation, readOnly: true, arguments: []adminArg{engine}},
		{name: "pretranslation_start", description: "Start pre-translation on an engine and return its new state.", route: admin.PretranslationDo,
			arguments: []adminArg{engine}, fixedPath: map[string]string{"action": "start"}},
		{name: "pretranslation_stop", description: "Stop pre-translation on an engine and return its new state.", route: admin.PretranslationDo,
			arguments: []adminArg{engine}, fixedPath: map[string]string{"action": "stop"}},
		{name: "job_get", description: "Read a visible job's state, result and log tail. Installation jobs are visible to installation admins. Session jobs follow session visibility.", route: admin.JobDetail, readOnly: true,
			arguments: []adminArg{pathArg("job", "jid", "the ID returned by a tool that starts a job"), queryFlag("wait", "wait briefly for a running job to finish")}},
		{name: "user_list", description: "List installation users, their roles and whether their accounts are disabled.", route: admin.UserList, readOnly: true},
		{name: "user_create", description: "Create a user and return their user ID and one-time set-password link. Optionally add them to an organization.", route: admin.UserCreate,
			arguments: []adminArg{bodyArg("email", "string", "the user's email address", true), bodyArg("name", "string", "the user's display name", false),
				bodyArg("org", "string", "organization id from org_list", false), role}},
		{name: "user_update", description: "Enable or disable a user or change their installation admin flag. Returns whether the update succeeded.", route: admin.UserUpdate, destructive: true,
			arguments: []adminArg{user, bodyArg("disabled", "boolean", "true to disable the account, false to enable it", false),
				bodyArg("instance_admin", "boolean", "true to grant installation admin, false to remove it", false)}},
		{name: "user_reset", description: "Create a one-time password reset link for a user and return the link.", route: admin.UserReset, arguments: []adminArg{user}},
		{name: "org_list", description: "List all organizations with their live-session limits and counts.", route: admin.OrgList, readOnly: true},
		{name: "org_create", description: "Create an organization and return its record. The calling installation admin must be associated with a user account, which becomes the first owner.", route: admin.OrgCreate, arguments: []adminArg{name}},
		{name: "org_rename", description: "Rename the caller's current organization and return whether it succeeded.", route: admin.OrgRename, arguments: []adminArg{name}},
		{name: "org_limits_set", description: "Set an organization's live-session limit and return whether it succeeded.", route: admin.OrgLimits, arguments: []adminArg{org, limits}},
		{name: "org_delete", description: "Delete an organization after its live sessions are closed. Returns whether it was deleted.", route: admin.OrgDelete, destructive: true, arguments: []adminArg{org}},
		{name: "member_list", description: "List members of the caller's organization and return their roles and the live-session count.", route: admin.MemberList, readOnly: true},
		{name: "member_role_set", description: "Change a member's role in the caller's organization and return whether it succeeded. Owners manage owners, and callers can grant roles up to their own.", route: admin.MemberRole, arguments: []adminArg{user, memberRole}},
		{name: "member_remove", description: "Remove a member from the caller's organization and return whether it succeeded. Owners manage owners.", route: admin.MemberRemove, destructive: true, arguments: []adminArg{user}},
		{name: "invite_list", description: "List invites in the caller's organization with roles and expiration dates.", route: admin.InviteList, readOnly: true},
		{name: "invite_create", description: "Create an invitation in the caller's organization and return its ID and join link. Callers can invite up to their own role.", route: admin.InviteCreate,
			arguments: []adminArg{role, bodyArg("email", "string", "optional email to restrict who may accept", false), bodyArg("note", "string", "optional note for the invitation", false),
				bodyArg("ttl_days", "integer", "validity in days; omit for the installation default", false)}},
		{name: "invite_revoke", description: "Revoke an invitation in the caller's organization and return whether it succeeded.", route: admin.InviteRevoke, destructive: true, arguments: []adminArg{invite}},
		{name: "token_list", description: "List token records visible to the caller. Organization admins can list agent token records, which contain no token values.", route: admin.TokenList, readOnly: true},
		{name: "token_revoke", description: "Revoke a token by ID and return whether it succeeded. Organization admins can revoke agent tokens. Personal tokens follow the panel's browser and ownership rules.", route: admin.TokenRevoke, destructive: true, arguments: []adminArg{token}},
	}
}

func adminPermission(perm identity.Perm) string {
	switch perm {
	case identity.PermInstance:
		return "Installation admins may call this."
	case identity.PermOrg:
		return "Organization owners or installation admins may call this."
	case identity.PermMembers:
		return "Organization admins, owners or installation admins may call this."
	case identity.PermSignedIn:
		return "Signed-in callers may call this, subject to the token access rules."
	default:
		return "Organization viewers and higher roles, or installation admins, may call this."
	}
}

// RegisterAdmin binds the shared operations to MCP. The HTTP panel binds its own service
// so the tools use the exact identity store, runtime settings, and job queue of the panel.
func RegisterAdmin(s *Server, service func(Caller) (*admin.Service, error), panelURL string) {
	for _, spec := range adminToolList() {
		props := map[string]any{}
		var required []string
		for _, a := range spec.arguments {
			props[a.name] = a.schema
			if a.required {
				required = append(required, a.name)
			}
		}
		s.Add(Tool{
			Name: spec.name, Description: spec.description + " " + adminPermission(spec.route.Permission),
			Schema: Object(props, required...), ReadOnly: spec.readOnly, Destructive: spec.destructive,
			Admin: spec.route.Permission == identity.PermInstance, Permission: spec.route.Permission,
			Run: func(ctx context.Context, c Caller, args map[string]any) ([]Content, error) {
				input, err := spec.request(ctx, c, panelURL, args)
				if err != nil {
					return nil, err
				}
				ops, err := service(c)
				if err != nil {
					return nil, err
				}
				if ops.Identity == nil && spec.route.NeedsIdentity() {
					return nil, errors.New("the installation's identity store is unavailable")
				}
				result := spec.route.Run(ops, input)
				if result.Err != nil {
					return nil, result.Err
				}
				if result.Status == 0 {
					return nil, ctx.Err()
				}
				if spec.name == "xcodes_list" {
					if message, ok := result.Value.(map[string]any)["error"].(string); ok {
						return nil, errors.New(message)
					}
				}
				return []Content{JSON(result.Value)}, nil
			},
		})
	}
}

func (t adminTool) request(ctx context.Context, c Caller, fallbackURL string, args map[string]any) (admin.Request, error) {
	path := map[string]string{}
	for name, value := range t.fixedPath {
		path[name] = value
	}
	query := url.Values{}
	for name, value := range t.fixedQuery {
		query[name] = value
	}
	body := map[string]any{}
	for name, value := range t.fixedBody {
		body[name] = value
	}
	for _, a := range t.arguments {
		value, supplied := args[a.name]
		if !supplied {
			if a.required {
				return admin.Request{}, fmt.Errorf("argument %q is required", a.name)
			}
			continue
		}
		switch a.location {
		case "path":
			value, ok := value.(string)
			if !ok || value == "" {
				return admin.Request{}, fmt.Errorf("argument %q must be a nonempty string", a.name)
			}
			path[a.field] = value
		case "query":
			set, ok := value.(bool)
			if !ok {
				return admin.Request{}, fmt.Errorf("argument %q must be a boolean", a.name)
			}
			if set {
				query.Set(a.field, "1")
			}
		default:
			if !validAdminArgument(value, a.schema) {
				return admin.Request{}, fmt.Errorf("argument %q must match its %s schema", a.name, a.schema["type"])
			}
			body[a.field] = value
		}
	}
	data, err := json.Marshal(body)
	if err != nil {
		return admin.Request{}, err
	}
	if len(data) > admin.MaxJSONBytes {
		return admin.Request{}, errors.New("request body too large")
	}
	return admin.Request{Context: ctx, Principal: c.P, Path: func(name string) string { return path[name] }, Query: query,
		Body: bytes.NewReader(data), Base: strings.TrimRight(cmp.Or(c.PanelURL, fallbackURL), "/"), IP: c.IP}, nil
}

func validAdminArgument(value any, schema map[string]any) bool {
	switch schema["type"] {
	case "string":
		_, ok := value.(string)
		return ok
	case "boolean":
		_, ok := value.(bool)
		return ok
	case "integer":
		switch n := value.(type) {
		case float64:
			return !math.IsInf(n, 0) && n == math.Trunc(n)
		case int:
			return true
		}
	case "object":
		object, ok := value.(map[string]any)
		if !ok {
			return false
		}
		properties, _ := schema["properties"].(map[string]any)
		required, _ := schema["required"].([]string)
		for _, field := range required {
			child, _ := properties[field].(map[string]any)
			if !validAdminArgument(object[field], child) {
				return false
			}
		}
		return true
	}
	return false
}

func registerLocalAdmin(s *Server, d Deps, cfg config.Config, cfgLoaded bool, log *audit.Log) {
	service := &admin.Service{
		Manager: d.Manager, Audit: log, ConfigFile: d.ConfigFile, ActiveConfig: func() config.Config { return cfg },
		CanRestart: d.Restart != nil, Host: d.Host, XcodesDir: d.XcodesDir, CacheDir: d.CacheDir, MaxXipBytes: int64(cfg.Uploads.MaxXipMB) << 20,
		Refresh: config.Dur(cfg.Panel.Refresh), HealthEvery: config.Dur(cfg.Panel.HealthEvery), EngineTimeout: config.Dur(cfg.Panel.EngineTimeout),
		X86SimListen: cfg.Backend.X86Sim.Serve.Listen, PretranslationStall: config.Dur(cfg.Panel.PretranslationStall),
		Jobs: &admin.Jobs{}, Cache: &admin.Cache{Timeout: func() time.Duration { return config.Dur(cfg.Panel.EngineTimeout) }},
		Pools: &admin.PoolCache{}, Pretrans: &admin.PretranslationTracker{},
	}
	provider := sync.OnceValues(func() (*admin.Service, error) {
		local := *service
		if cfgLoaded {
			var err error
			local.Identity, err = admin.OpenIdentity(cfg)
			if err != nil {
				return nil, err
			}
		}
		return &local, nil
	})
	RegisterAdmin(s, func(c Caller) (*admin.Service, error) {
		if c.Transport == "stdio" {
			return provider()
		}
		return service, nil
	}, d.PanelURL)
}
