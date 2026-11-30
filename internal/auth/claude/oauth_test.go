package claude

import "testing"

func TestParseCodeInput(t *testing.T) {
	code, state := ParseCodeInput("abcdefghijabcdefghijabcdefghijabcdefghijabcdefgh#xyzstate")
	if code != "abcdefghijabcdefghijabcdefghijabcdefghijabcdefgh" {
		t.Fatalf("code=%q", code)
	}
	if state != "xyzstate" {
		t.Fatalf("state=%q", state)
	}

	code, state = ParseCodeInput("https://platform.claude.com/oauth/code/callback?code=abc123&state=st1")
	if code != "abc123" || state != "st1" {
		t.Fatalf("got %q %q", code, state)
	}
}
