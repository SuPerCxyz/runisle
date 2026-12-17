package platform

import (
	"context"
	"crypto/rand"
	"io"
	"log/slog"
	"os"
	"testing"
	"time"
)

func TestWebPasswordPolicy(t *testing.T) {
	for _, bad := range []string{"short", "              ", "longpassword\u0000foo", "longpassword\nfoo"} {
		if validWebPassword(bad) {
			t.Fatal("invalid password accepted")
		}
	}
	if !validWebPassword("甲乙丙丁戊己庚辛壬癸子丑") {
		t.Fatal("Unicode password rejected")
	}
	for _, kind := range []string{"sandbox.exec", "sandbox.file.delete", "test.run", "repository.push", "sandbox.pty.close", "sandbox.debug.stop"} {
		if resourceOperation(kind) {
			t.Fatal(kind)
		}
	}
	for _, kind := range []string{"sandbox.start", "sandbox.kill", "volume.create", imageBuildOperation} {
		if !resourceOperation(kind) {
			t.Fatal(kind)
		}
	}
}

func TestPostgresWebExpiry(t *testing.T) {
	dsn := os.Getenv("RUNISLE_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires isolated PostgreSQL")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	s, err := Open(ctx, dsn, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err = s.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	actor, key, err := s.Bootstrap(ctx, NewID("tenant"), "Expiry", "Admin")
	if err != nil {
		t.Fatal(err)
	}
	var password string
	store := func(value string) error { password = value; return nil }
	if err = s.InitializeWebAdmin(ctx, actor.TenantID, NewID("user"), store); err == nil || password != "" {
		t.Fatal("incorrect administrator binding")
	}
	if err = s.InitializeWebAdmin(ctx, actor.TenantID, actor.UserID, store); err != nil {
		t.Fatal(err)
	}
	const origin = "https://studio.test:18899"
	session, cookie, err := s.WebLogin(ctx, actor.TenantID, origin, "admin", password, NewID("req"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.WebAuthenticate(ctx, actor.TenantID, origin+"0", cookie); err == nil {
		t.Fatal("origin mismatch")
	}
	if _, err = s.WebAuthenticate(ctx, NewID("tenant"), origin, cookie); err == nil {
		t.Fatal("tenant mismatch")
	}
	if _, err = s.pool.Exec(ctx, `UPDATE api_keys SET expires_at=clock_timestamp()-interval '1 second' WHERE tenant_id=$1 AND id=$2`, actor.TenantID, session.KeyID); err != nil {
		t.Fatal(err)
	}
	if _, err = s.WebAuthenticate(ctx, actor.TenantID, origin, cookie); err == nil {
		t.Fatal("expired session accepted")
	}
	if _, err = s.RevalidateActor(ctx, session.Actor); err == nil {
		t.Fatal("expired session renewed")
	}
	if _, err = s.GetUser(ctx, session.Actor, actor.UserID); err == nil {
		t.Fatal("expired read authorized")
	}
	if err = s.ChangeWebPassword(ctx, Command{Actor: session.Actor, RequestID: NewID("req")}, password, rand.Text()); err == nil {
		t.Fatal("expired write authorized")
	}
	if _, err = s.Authenticate(ctx, key); err != nil {
		t.Fatal("independent API key lost")
	}
}

func TestPostgresConsoleControls(t *testing.T) {
	dsn := os.Getenv("RUNISLE_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires isolated PostgreSQL")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	s, err := Open(ctx, dsn, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err = s.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	a, _, err := s.Bootstrap(ctx, NewID("tenant"), "Controls", "Admin")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		kind, state   string
		cancel, retry bool
	}{
		{"sandbox.exec", "pending", false, false}, {"sandbox.exec", "failed", false, false}, {"sandbox.start", "pending", true, false}, {"sandbox.create", "failed", false, true}, {"test.run", "pending", false, false}, {"sandbox.start", "succeeded", false, false},
	} {
		id := NewID("op")
		_, err = s.pool.Exec(ctx, `INSERT INTO operations(tenant_id,id,user_id,key_id,kind,status,request_id,payload,retryable,resource_id) VALUES($1,$2,$3,$4,$5,$6,$7,'{}',true,$8)`, a.TenantID, id, a.UserID, a.KeyID, tc.kind, tc.state, NewID("req"), NewID("sandbox"))
		if err != nil {
			t.Fatal(err)
		}
		op, err := s.GetOperation(ctx, a, id)
		if err != nil {
			t.Fatal(err)
		}
		stop, restart, err := s.ConsoleControls(ctx, a, op)
		if err != nil || stop != tc.cancel || restart != tc.retry {
			t.Fatalf("incorrect controls for %s/%s: %v", tc.kind, tc.state, err)
		}
		if tc.kind == "sandbox.exec" {
			_, err = s.ChangeOperation(ctx, Command{Actor: a, Console: true, RequestID: NewID("req"), Key: NewID("idem")}, id, nil, tc.state == "failed")
			if err == nil || err.Error() != Forbidden().Error() {
				t.Fatal("command action should be forbidden")
			}
		}
	}
}
