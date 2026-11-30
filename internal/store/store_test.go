package store

import (
	"testing"
	"time"
)

func TestAuthErrorLifecycle(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	a := &Account{Provider: ProviderClaude, Label: "x", AccessToken: "a", RefreshToken: "r", Enabled: true, ExpiresAt: time.Now().Add(time.Hour)}
	if err := s.UpsertAccount(a); err != nil {
		t.Fatal(err)
	}

	if err := s.SetAuthError(a.ID, "credentials rejected"); err != nil {
		t.Fatal(err)
	}
	got, _ := s.GetAccount(a.ID)
	if got.AuthError == "" || got.Available(time.Now()) {
		t.Fatalf("flagged account should be unavailable, got %+v", got)
	}

	used := 10.0
	if err := s.UpdateAccountQuota(a.ID, &used, &used); err != nil {
		t.Fatal(err)
	}
	got, _ = s.GetAccount(a.ID)
	if got.AuthError != "" || !got.Available(time.Now()) {
		t.Fatalf("successful quota poll should clear auth error, got %+v", got)
	}

	// reconnect path: upsert of an existing row clears the flag too
	_ = s.SetAuthError(a.ID, "x")
	if err := s.UpsertAccount(got); err != nil {
		t.Fatal(err)
	}
	if got, _ = s.GetAccount(a.ID); got.AuthError != "" {
		t.Fatal("upsert should clear auth error")
	}

	// migration must be re-runnable on an existing db
	_ = s.Close()
	s2, err := Open(dir)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	_ = s2.Close()
}
