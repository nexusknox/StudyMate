package service

import (
	"context"
	"log/slog"
	"strings"
	"time"

	"github.com/nexusknox/studymate/internal/auth"
	"github.com/nexusknox/studymate/internal/validation"
)

// AccountService implements self-service account settings.
type AccountService struct {
	users    UserStore
	sessions SessionStore
	hasher   *auth.PasswordHasher
	now      func() time.Time
	logger   *slog.Logger
}

func NewAccountService(users UserStore, sessions SessionStore, hasher *auth.PasswordHasher,
	logger *slog.Logger, opts ...Option) *AccountService {
	o := applyOptions(opts)
	return &AccountService{users: users, sessions: sessions, hasher: hasher, now: o.now, logger: logger}
}

// UpdateDisplayName validates and saves the user's display name.
func (s *AccountService) UpdateDisplayName(ctx context.Context, userID int64, name string) error {
	name = strings.TrimSpace(name)
	if !validation.LengthBetween(name, 1, 100) {
		return fieldError("display_name", "Enter your name (up to 100 characters).")
	}
	return s.users.UpdateDisplayName(ctx, userID, name)
}

// PasswordInput is the change-password form.
type PasswordInput struct {
	Current string
	New     string
	Confirm string
}

// ChangePassword verifies the current password, stores the new one and
// signs out every other session of the user, keeping currentSessionID so the
// user stays signed in on the device they used.
func (s *AccountService) ChangePassword(ctx context.Context, userID, currentSessionID int64, in PasswordInput) error {
	u, err := s.users.GetByID(ctx, userID)
	if err != nil {
		return err
	}
	if !s.hasher.Verify(u.PasswordHash, in.Current) {
		return fieldError("current_password", "Current password is incorrect.")
	}

	v := validation.New()
	if p := validation.PasswordProblem(in.New); p != "" {
		v.Add("new_password", p)
	}
	v.Check(in.New != in.Current, "new_password", "New password must be different from the current one.")
	v.Check(in.New == in.Confirm, "confirm_password", "Passwords do not match.")
	if !v.Valid() {
		return &ValidationError{Fields: v.Errors}
	}

	hash, err := s.hasher.Hash(in.New)
	if err != nil {
		return err
	}
	if err := s.users.UpdatePassword(ctx, userID, hash, s.now()); err != nil {
		return err
	}
	n, err := s.sessions.DeleteOthers(ctx, userID, currentSessionID)
	if err != nil {
		return err
	}
	s.logger.InfoContext(ctx, "password changed", "user_id", userID, "sessions_revoked", n)
	return nil
}
