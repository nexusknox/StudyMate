package service_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/nexusknox/studymate/internal/service"
)

func TestUpdateDisplayName(t *testing.T) {
	f := newFixture(t)
	id := f.register(t)
	ctx := context.Background()

	if err := f.account.UpdateDisplayName(ctx, id, "  Amina W.  "); err != nil {
		t.Fatal(err)
	}
	u, _ := f.users.GetByID(ctx, id)
	if u.DisplayName != "Amina W." {
		t.Errorf("display name = %q", u.DisplayName)
	}
	for _, bad := range []string{"", "   ", strings.Repeat("a", 101)} {
		if fieldErrors(t, f.account.UpdateDisplayName(ctx, id, bad))["display_name"] == "" {
			t.Errorf("%q should be rejected", bad)
		}
	}
}

func TestChangePasswordRevokesOtherSessions(t *testing.T) {
	f := newFixture(t)
	id := f.register(t)
	ctx := context.Background()
	current := f.login(t)
	other := f.login(t)

	err := f.account.ChangePassword(ctx, id, current.Session.ID, service.PasswordInput{
		Current: "secret123", New: "newsecret456", Confirm: "newsecret456",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.auth.Authenticate(ctx, current.Token); err != nil {
		t.Errorf("current session should survive: %v", err)
	}
	if _, _, err := f.auth.Authenticate(ctx, other.Token); !errors.Is(err, service.ErrSessionInvalid) {
		t.Errorf("other session should be revoked: %v", err)
	}
	if _, err := f.auth.Login(ctx, "amina@example.com", "secret123", service.ClientInfo{}); !errors.Is(err, service.ErrInvalidCredentials) {
		t.Error("old password should no longer work")
	}
	if _, err := f.auth.Login(ctx, "amina@example.com", "newsecret456", service.ClientInfo{}); err != nil {
		t.Errorf("new password should work: %v", err)
	}
}

func TestChangePasswordValidation(t *testing.T) {
	f := newFixture(t)
	id := f.register(t)
	ctx := context.Background()
	cases := map[string]service.PasswordInput{
		"current_password": {Current: "wrong1234", New: "newsecret456", Confirm: "newsecret456"},
		"new_password":     {Current: "secret123", New: "short", Confirm: "short"},
		"confirm_password": {Current: "secret123", New: "newsecret456", Confirm: "different789"},
	}
	for field, in := range cases {
		if fieldErrors(t, f.account.ChangePassword(ctx, id, 0, in))[field] == "" {
			t.Errorf("expected error on %s", field)
		}
	}
	same := service.PasswordInput{Current: "secret123", New: "secret123", Confirm: "secret123"}
	if fieldErrors(t, f.account.ChangePassword(ctx, id, 0, same))["new_password"] == "" {
		t.Error("reusing the current password should be rejected")
	}
}
