package access

import (
	"strings"
	"testing"
)

func testHasher() PasswordHasher {
	return PasswordHasher{Params: Argon2Params{Memory: 1024, Iterations: 1, Parallelism: 1, SaltLen: 16, KeyLen: 32}}
}

func TestPasswordHashAndVerify(t *testing.T) {
	h := testHasher()
	encoded, err := h.Hash("correct horse battery staple")
	if err != nil {
		t.Fatalf("Hash: %v", err)
	}
	if !strings.HasPrefix(encoded, "$argon2id$v=19$m=1024,t=1,p=1$") {
		t.Fatalf("unexpected encoding: %s", encoded)
	}
	ok, err := h.Verify(encoded, "correct horse battery staple")
	if err != nil || !ok {
		t.Fatalf("Verify correct = %v, %v", ok, err)
	}
	ok, err = h.Verify(encoded, "wrong")
	if err != nil || ok {
		t.Fatalf("Verify wrong = %v, %v", ok, err)
	}
	// Verification uses parameters encoded in the hash, not current defaults.
	ok, err = NewPasswordHasher().Verify(encoded, "correct horse battery staple")
	if err != nil || !ok {
		t.Fatalf("Verify with default hasher = %v, %v", ok, err)
	}
	// Different salts yield different hashes for the same password.
	second, err := h.Hash("correct horse battery staple")
	if err != nil || second == encoded {
		t.Fatalf("hashes should differ by salt: %v", err)
	}
}

func TestPasswordHashRejectsBadInput(t *testing.T) {
	h := testHasher()
	if _, err := h.Hash(""); err == nil {
		t.Fatalf("empty password should be rejected")
	}
	for _, bad := range []string{"", "plain", "$argon2i$v=19$m=1,t=1,p=1$AA$AA", "$argon2id$v=18$m=1024,t=1,p=1$AA$AA", "$argon2id$v=19$m=0,t=1,p=1$AA$AA", "$argon2id$v=19$m=1024,t=1,p=1$!!!$AA"} {
		if _, err := h.Verify(bad, "x"); err == nil {
			t.Errorf("malformed hash %q accepted", bad)
		}
	}
}
