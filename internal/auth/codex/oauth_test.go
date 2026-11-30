package codex

import "testing"

func TestParseCodeInput(t *testing.T) {
	code, state := ParseCodeInput("http://localhost:1455/auth/callback?code=abc&state=xyz")
	if code != "abc" || state != "xyz" {
		t.Fatalf("got %q %q", code, state)
	}
}
