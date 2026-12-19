package master

import "testing"

func TestValidateNewPassword(t *testing.T) {
	if msg := validateNewPassword("old-pass-1", "new-pass-1"); msg != "" {
		t.Fatalf("valid new password rejected: %s", msg)
	}
	if msg := validateNewPassword("old-pass-1", ""); msg == "" {
		t.Fatalf("empty password accepted")
	}
	if msg := validateNewPassword("old-pass-1", "short"); msg == "" {
		t.Fatalf("short password accepted")
	}
	if msg := validateNewPassword("old-pass-1", "old-pass-1"); msg == "" {
		t.Fatalf("unchanged password accepted")
	}
	if msg := validateNewPassword("old-pass-1", "        "); msg == "" {
		t.Fatalf("blank password accepted")
	}
}
