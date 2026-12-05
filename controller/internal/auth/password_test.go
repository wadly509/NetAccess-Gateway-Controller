package auth

import (
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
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

func TestCheckPasswordParallelLimit(t *testing.T) {
	hash := HashPassword("correct horse battery")
	var running, most atomic.Int32
	real := idKey
	idKey = func(password, salt []byte, time_, memory uint32, threads uint8, keyLen uint32) []byte {
		n := running.Add(1)
		defer running.Add(-1)
		for m := most.Load(); n > m && !most.CompareAndSwap(m, n); m = most.Load() {
		}
		time.Sleep(20 * time.Millisecond)
		return real(password, salt, time_, memory, threads, keyLen)
	}
	defer func() { idKey = real }()

	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() { CheckPassword(hash, "wrong password") })
	}
	wg.Wait()
	if n := most.Load(); n != maxParallel {
		t.Fatalf("%d checks ran at once, want %d", n, maxParallel)
	}
}
