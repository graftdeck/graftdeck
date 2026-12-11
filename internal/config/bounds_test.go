package config

import "testing"

func TestBoundedWorkSettings(t *testing.T) {
	for _, key := range []string{"BACKEND_XNULINUX_MAX_FRAME_BYTES", "BACKEND_XNULINUX_INPUT_CLEANUP", "PANEL_CONTROL_TTL", "PANEL_STREAM_RECHECK", "PANEL_PASSWORD_CHECKS", "AGENTS_LEGACY_TTL", "UPLOADS_INSPECT_BYTES", "UPLOADS_MAX_CLONES", "UPLOADS_CHECKOUT_BYTES", "UPLOADS_CHUNK_IDLE", "UPLOADS_CLONE_SIZE_CHECK"} {
		t.Run(key, func(t *testing.T) {
			t.Setenv("GRAFTDECK_"+key, "0")
			if _, err := Parse(nil); err == nil {
				t.Fatal("zero accepted")
			}
		})
	}
}

func TestGitSyncAndCheckoutSettings(t *testing.T) {
	if Default().Session.SyncGit {
		t.Fatal("unsafe default")
	}
	if _, err := Parse([]byte(`{"session":{"sync_git":"yes"}}`)); err == nil {
		t.Fatal("accepted non-boolean")
	}
	t.Setenv("GRAFTDECK_UPLOADS_CHECKOUT_BYTES", "17179869184")
	cfg, err := Parse([]byte(`{"session":{"sync_git":true}}`))
	if err != nil || !cfg.Session.SyncGit || cfg.Uploads.CheckoutBytes != 16<<30 {
		t.Fatal(err)
	}
}
