package admin

import (
	"strings"

	"github.com/graftdeck/graftdeck/internal/identity"
)

// Route names the operation and its panel permission. MCP uses the same permission for discovery and invocation.
type Route struct {
	Pattern    string
	Permission identity.Perm
	Run        func(*Service, Request) Result
	StrictBody bool
}

var (
	EngineList        = Route{"GET /api/backends", identity.PermInstance, (*Service).Backends, false}
	EngineOverview    = Route{"GET /api/engines/{name}/overview", identity.PermView, (*Service).EngineOverview, false}
	EngineSettings    = Route{"GET /api/engine-settings", identity.PermInstance, (*Service).EngineSettings, false}
	EngineCheck       = Route{"POST /api/engine-settings/check", identity.PermInstance, (*Service).CheckEngineSettings, true}
	EngineAdd         = Route{"POST /api/engine-settings", identity.PermInstance, (*Service).AddEngine, true}
	EngineRemove      = Route{"POST /api/engine-settings/remove", identity.PermInstance, (*Service).RemoveEngine, true}
	EnginePool        = Route{"PUT /api/engine-settings/pools", identity.PermInstance, (*Service).SetPoolSize, true}
	EngineDefaults    = Route{"PUT /api/engine-settings/defaults", identity.PermInstance, (*Service).SetDeviceDefaults, true}
	XcodeList         = Route{"GET /api/xcodes", identity.PermInstance, (*Service).Xcodes, false}
	XcodeAdd          = Route{"POST /api/xcodes/add", identity.PermInstance, (*Service).XcodeAdd, false}
	XcodeDelete       = Route{"DELETE /api/xcodes/files/{file}", identity.PermInstance, (*Service).XcodeDelete, false}
	XcodeInstall      = Route{"POST /api/engines/{name}/xcode/install", identity.PermInstance, (*Service).XcodeInstall, false}
	XcodeAccount      = Route{"GET /api/engines/{name}/account", identity.PermInstance, (*Service).AppleAccount, false}
	XcodeDownload     = Route{"POST /api/engines/{name}/xcode/download", identity.PermInstance, (*Service).XcodeDownload, false}
	RuntimeList       = Route{"GET /api/engines/{name}/runtimes", identity.PermInstance, (*Service).Runtimes, false}
	RuntimeAction     = Route{"POST /api/engines/{name}/runtimes/{build}/{action}", identity.PermInstance, (*Service).RuntimeAction, false}
	AndroidImageFetch = Route{"POST /api/engines/{name}/image/fetch", identity.PermInstance, (*Service).FetchImage, false}
	AndroidImageList  = Route{"GET /api/engines/{name}/images", identity.PermInstance, (*Service).AndroidImages, false}
	AndroidImageDo    = Route{"POST /api/engines/{name}/images/{package}/{action}", identity.PermInstance, (*Service).AndroidImageAction, false}
	Pretranslation    = Route{"GET /api/engines/{name}/pretranslation", identity.PermInstance, (*Service).Pretranslation, false}
	PretranslationDo  = Route{"POST /api/engines/{name}/pretranslation/{action}", identity.PermInstance, (*Service).PretranslationAction, false}
	JobDetail         = Route{"GET /api/jobs/{jid}", identity.PermView, (*Service).JobDetail, false}
	UserList          = Route{"GET /api/admin/users", identity.PermInstance, (*Service).Users, false}
	UserCreate        = Route{"POST /api/admin/users", identity.PermInstance, (*Service).CreateUser, false}
	UserUpdate        = Route{"PUT /api/admin/users/{uid}", identity.PermInstance, (*Service).UpdateUser, false}
	UserReset         = Route{"POST /api/admin/users/{uid}/reset", identity.PermInstance, (*Service).ResetUser, false}
	OrgList           = Route{"GET /api/admin/orgs", identity.PermInstance, (*Service).Orgs, false}
	OrgCreate         = Route{"POST /api/admin/orgs", identity.PermInstance, (*Service).CreateOrg, false}
	OrgRename         = Route{"PUT /api/org", identity.PermOrg, (*Service).RenameOrg, false}
	OrgLimits         = Route{"PUT /api/admin/orgs/{oid}", identity.PermInstance, (*Service).SetOrgLimits, false}
	OrgDelete         = Route{"DELETE /api/admin/orgs/{oid}", identity.PermInstance, (*Service).DeleteOrg, false}
	MemberList        = Route{"GET /api/org", identity.PermView, (*Service).OrgInfo, false}
	MemberRole        = Route{"PUT /api/org/members/{uid}", identity.PermMembers, (*Service).SetMemberRole, false}
	MemberRemove      = Route{"DELETE /api/org/members/{uid}", identity.PermMembers, (*Service).RemoveMember, false}
	InviteList        = Route{"GET /api/org/invites", identity.PermMembers, (*Service).Invites, false}
	InviteCreate      = Route{"POST /api/org/invites", identity.PermMembers, (*Service).CreateInvite, false}
	InviteRevoke      = Route{"POST /api/org/invites/{iid}/revoke", identity.PermMembers, (*Service).RevokeInvite, false}
	TokenList         = Route{"GET /api/tokens", identity.PermSignedIn, (*Service).Tokens, false}
	TokenRevoke       = Route{"POST /api/tokens/{tid}/revoke", identity.PermSignedIn, (*Service).RevokeToken, false}
)

// NeedsIdentity reports whether an operation requires the account store.
func (r Route) NeedsIdentity() bool {
	_, path, _ := strings.Cut(r.Pattern, " ")
	return strings.HasPrefix(path, "/api/admin/") || strings.HasPrefix(path, "/api/org") || strings.HasPrefix(path, "/api/tokens")
}
