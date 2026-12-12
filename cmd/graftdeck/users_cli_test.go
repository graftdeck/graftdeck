package main

import (
	"errors"
	"strings"
	"testing"

	"github.com/graftdeck/graftdeck/internal/config"
	"github.com/graftdeck/graftdeck/internal/identity"
)

const (
	ownerEmail        = "owner@example.test"
	memberEmail       = "member@example.test"
	testUserPassword  = "a long initial test password 1"
	testResetPassword = "a different long test password 2"
)

func setupCLIAccounts(t *testing.T) (config.Config, *identity.Store, identity.User, identity.Org) {
	t.Helper()
	cfg := cliTestConfig(t)
	ids, err := openIdentity(cfg)
	if err != nil {
		t.Fatal(err)
	}
	_, org, err := ids.Setup(ownerEmail, "Test Owner", testUserPassword, "Test Team")
	if err != nil {
		t.Fatal(err)
	}
	user, err := ids.CreateUser(memberEmail, "Test Member", testUserPassword)
	if err != nil {
		t.Fatal(err)
	}
	return cfg, ids, user, org
}

func TestUsersWithoutAccountsPrintsSetupInstructions(t *testing.T) {
	cfg := cliTestConfig(t)
	out := commandOutput(t, cfg, cmdUsers)
	if !strings.Contains(out, "No accounts yet") || !strings.Contains(out, cfg.Panel.PublicURL) || !strings.Contains(out, cfg.Panel.TokenFile) {
		t.Fatalf("users setup instructions = %q", out)
	}
}

func TestUsersAdminPromotesAndDemotesAccount(t *testing.T) {
	cfg, ids, member, _ := setupCLIAccounts(t)
	for _, tc := range []struct {
		flag  string
		admin bool
	}{{"on", true}, {"off", false}} {
		if err := cmdUsers(cfg, []string{"admin", member.Email, tc.flag}); err != nil {
			t.Fatal(err)
		}
		got, err := ids.UserByEmail(member.Email)
		if err != nil || got.InstanceAdmin != tc.admin {
			t.Fatalf("admin %s left InstanceAdmin=%v, %v", tc.flag, got.InstanceAdmin, err)
		}
	}
}

func TestUsersCannotRemoveTheLastActiveAdmin(t *testing.T) {
	cfg, ids, _, _ := setupCLIAccounts(t)
	requireCLIError(t, cmdUsers(cfg, []string{"admin", ownerEmail, "off"}), "needs at least one admin")
	requireCLIError(t, cmdUsers(cfg, []string{"disable", ownerEmail}), "needs at least one active admin")
	owner, err := ids.Authenticate(ownerEmail, testUserPassword)
	if err != nil || !owner.InstanceAdmin || owner.Disabled {
		t.Fatalf("owner is no longer an active admin: admin=%v disabled=%v, %v", owner.InstanceAdmin, owner.Disabled, err)
	}
}

func TestUsersDisableAndEnableControlsSignIn(t *testing.T) {
	cfg, ids, member, _ := setupCLIAccounts(t)
	if err := cmdUsers(cfg, []string{"disable", member.Email}); err != nil {
		t.Fatal(err)
	}
	if _, err := ids.Authenticate(member.Email, testUserPassword); !errors.Is(err, identity.ErrUserDisabled) {
		t.Fatalf("sign-in after disable = %v, want disabled-account error", err)
	}
	out := commandOutput(t, cfg, cmdUsers, "list")
	table := strings.Join(strings.Fields(out), " ")
	if !strings.Contains(table, member.Email+" Test Member false disabled") ||
		!strings.Contains(table, ownerEmail+" Test Owner true active Test Team (owner)") {
		t.Fatalf("users list after disable = %q", out)
	}
	if err := cmdUsers(cfg, []string{"enable", member.Email}); err != nil {
		t.Fatal(err)
	}
	if got, err := ids.Authenticate(member.Email, testUserPassword); err != nil || got.ID != member.ID {
		t.Fatalf("sign-in after enable = %q, %v, want %q", got.ID, err, member.ID)
	}
}

func TestUsersResetPrintsAWorkingOneTimeLink(t *testing.T) {
	cfg, ids, member, _ := setupCLIAccounts(t)
	out := commandOutput(t, cfg, cmdUsers, "reset", strings.ToUpper(member.Email))
	_, token, ok := strings.Cut(strings.TrimSpace(out), "\n"+cfg.Panel.PublicURL+"/#/reset/")
	if !ok || token == "" || strings.ContainsAny(token, " /\n") {
		t.Fatalf("reset output has no usable URL: %q", out)
	}
	if got, err := ids.UseReset(token, testResetPassword); err != nil || got.ID != member.ID {
		t.Fatalf("use reset link = %q, %v; want %q", got.ID, err, member.ID)
	}
	if _, err := ids.UseReset(token, testUserPassword); !errors.Is(err, identity.ErrExpired) {
		t.Fatalf("reuse reset link = %v, want expired or used error", err)
	}
	if got, err := ids.Authenticate(member.Email, testResetPassword); err != nil || got.ID != member.ID {
		t.Fatalf("sign-in with new password = %q, %v; want %q", got.ID, err, member.ID)
	}
	if _, err := ids.Authenticate(member.Email, testUserPassword); !errors.Is(err, identity.ErrBadLogin) {
		t.Fatalf("sign-in with old password = %v, want invalid login", err)
	}
}

func TestUsersRejectsInvalidArguments(t *testing.T) {
	cfg := cliTestConfig(t)
	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{"unknown action", []string{"remove"}, `unknown users command "remove"`},
		{"reset missing email", []string{"reset"}, "usage: users reset EMAIL"},
		{"admin missing switch", []string{"admin", memberEmail}, "usage: users admin EMAIL on|off"},
		{"invalid switch", []string{"admin", memberEmail, "yes"}, "usage: users admin EMAIL on|off"},
		{"disable missing email", []string{"disable"}, "usage: users disable EMAIL"},
		{"unknown account", []string{"reset", memberEmail}, "no account " + memberEmail},
	} {
		t.Run(tc.name, func(t *testing.T) {
			requireCLIError(t, cmdUsers(cfg, tc.args), tc.want)
		})
	}
}
