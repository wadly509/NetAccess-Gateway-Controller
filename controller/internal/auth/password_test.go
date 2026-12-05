package auth

import (
	"strings"
	"testing"
)

func TestPassword(t *testing.T) {
	hash := HashPassword("correct horse battery")
	if !strings.HasPrefix(hash, "$argon2id$v=19$m=19456,t=2,p=1$") {
		t.Fatalf("hash %q does not use argon2id with the expected parameters", hash)
	}
	if ok, err := CheckPassword(hash, "correct horse battery"); !ok || err != nil {
		t.Fatalf("right password: %v, %v", ok, err)
	}
	if ok, err := CheckPassword(hash, "correct horse batterY"); ok || err != nil {
		t.Fatalf("wrong password: %v, %v", ok, err)
	}
	if HashPassword("correct horse battery") == hash {
		t.Fatal("two hashes of the same password are equal: the salt is not random")
	}
}

func TestCheckPasswordBadHash(t *testing.T) {
	for _, hash := range []string{
		"",
		"$2a$10$bcrypthash",
		"$argon2id$v=16$m=19456,t=2,p=1$c2FsdA$a2V5",
		"$argon2id$v=19$m=x$c2FsdA$a2V5",
		"$argon2id$v=19$m=19456,t=2,p=1$!!$a2V5",
	} {
		if ok, err := CheckPassword(hash, "x"); ok || err == nil {
			t.Errorf("CheckPassword(%q) = %v, %v, want an error", hash, ok, err)
		}
	}
}
