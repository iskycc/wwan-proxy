package store

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"
)

func TestAdminAndSessionPersistence(t *testing.T) {
	s := openTestStore(t)
	defer s.Close()
	ctx := context.Background()
	initialized, err := s.AdminInitialized(ctx)
	if err != nil || initialized {
		t.Fatalf("initialized=%v err=%v", initialized, err)
	}
	if err := s.CreateAdmin(ctx, "administrator", []byte("bcrypt-hash")); err != nil {
		t.Fatal(err)
	}
	if err := s.CreateAdmin(ctx, "other", []byte("hash")); !errors.Is(err, ErrAlreadyInitialized) {
		t.Fatalf("unexpected duplicate error %v", err)
	}
	admin, err := s.Admin(ctx)
	if err != nil || admin.Username != "administrator" {
		t.Fatalf("admin=%+v err=%v", admin, err)
	}
	if err := s.CreateSession(ctx, "token-hash", "127.0.0.1", "test", time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	username, valid, err := s.ValidateSession(ctx, "token-hash", time.Now())
	if err != nil || !valid || username != "administrator" {
		t.Fatalf("user=%q valid=%v err=%v", username, valid, err)
	}
	if err := s.DeleteSession(ctx, "token-hash"); err != nil {
		t.Fatal(err)
	}
	_, valid, err = s.ValidateSession(ctx, "token-hash", time.Now())
	if err != nil || valid {
		t.Fatalf("deleted session valid=%v err=%v", valid, err)
	}
}

func TestApplySessionLifetimeUpdatesAndExpiresExistingSessions(t *testing.T) {
	s := openTestStore(t)
	defer s.Close()
	ctx := context.Background()
	if err := s.CreateAdmin(ctx, "administrator", []byte("bcrypt-hash")); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	if err := s.CreateSession(ctx, "recent", "127.0.0.1", "test", now.Add(24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := s.CreateSession(ctx, "old", "127.0.0.1", "test", now.Add(24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE web_sessions SET created_at=? WHERE token_hash=?`, now.Add(-10*time.Minute).Format(time.RFC3339Nano), "old"); err != nil {
		t.Fatal(err)
	}
	if err := s.ApplySessionLifetime(ctx, now, 5*time.Minute); err != nil {
		t.Fatal(err)
	}
	_, recentExpiry, valid, err := s.ValidateSessionExpiry(ctx, "recent", now)
	if err != nil || !valid {
		t.Fatalf("recent valid=%v err=%v", valid, err)
	}
	if delta := recentExpiry.Sub(now); delta < 4*time.Minute || delta > 6*time.Minute {
		t.Fatalf("recent expiry delta=%v", delta)
	}
	if _, _, valid, err := s.ValidateSessionExpiry(ctx, "old", now); err != nil || valid {
		t.Fatalf("old valid=%v err=%v", valid, err)
	}
}

func TestUpdateAdminCommitsWithSessionRevocation(t *testing.T) {
	s := openTestStore(t)
	defer s.Close()
	ctx := context.Background()
	if err := s.CreateAdmin(ctx, "original", []byte("old hash")); err != nil {
		t.Fatal(err)
	}
	for _, token := range []string{"this", "other"} {
		if err := s.CreateSession(ctx, token, "", "", time.Now().Add(time.Hour)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.db.Exec(`CREATE TRIGGER fail_revoke BEFORE DELETE ON web_sessions BEGIN SELECT RAISE(ABORT,'storage unavailable'); END`); err != nil {
		t.Fatal(err)
	}
	if err := s.UpdateAdmin(ctx, "changed", []byte("new hash"), "this"); err == nil {
		t.Fatal("update succeeded when revoking sessions failed")
	}
	admin, err := s.Admin(ctx)
	if err != nil || admin.Username != "original" || string(admin.PasswordHash) != "old hash" {
		t.Fatalf("administrator changed after rollback: %+v, %v", admin, err)
	}
	sessions, err := s.ListSessions(ctx)
	if err != nil || len(sessions) != 2 {
		t.Fatalf("sessions after rollback = %+v, %v", sessions, err)
	}
	if _, err := s.db.Exec("DROP TRIGGER fail_revoke"); err != nil {
		t.Fatal(err)
	}
	if err := s.UpdateAdmin(ctx, "changed", []byte("new hash"), "this"); err != nil {
		t.Fatal(err)
	}
	admin, err = s.Admin(ctx)
	if err != nil || admin.Username != "changed" || string(admin.PasswordHash) != "new hash" {
		t.Fatalf("administrator after commit: %+v, %v", admin, err)
	}
	sessions, err = s.ListSessions(ctx)
	if err != nil || len(sessions) != 1 || sessions[0].TokenHash != "this" {
		t.Fatalf("sessions after commit = %+v, %v", sessions, err)
	}
	if err := s.UpdateAdmin(ctx, "other", []byte("hash"), "other"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("update from revoked session = %v", err)
	}
}
