package auth

import "testing"

func TestHashAndVerify(t *testing.T) {
	hash, err := HashPassword("correct horse battery staple")
	if err != nil {
		t.Fatal(err)
	}
	if err := Verify(hash, "correct horse battery staple"); err != nil {
		t.Fatalf("verify: %v", err)
	}
	if err := Verify(hash, "wrong"); err == nil {
		t.Fatal("expected a mismatch")
	} else if err != ErrMismatch {
		t.Fatalf("verify: %v", err)
	}
	if err := Verify("nonsense", "x"); err == nil {
		t.Fatal("expected an unsupported hash error")
	}
	if _, err := HashPassword("   "); err == nil {
		t.Fatal("expected an empty password error")
	}
}

func TestHashIsSalted(t *testing.T) {
	a, err := HashPassword("same password")
	if err != nil {
		t.Fatal(err)
	}
	b, err := HashPassword("same password")
	if err != nil {
		t.Fatal(err)
	}
	if a == b {
		t.Fatal("two hashes of the same password should differ")
	}
}

func TestTokens(t *testing.T) {
	token, digest, err := NewToken()
	if err != nil {
		t.Fatal(err)
	}
	if token == digest {
		t.Fatal("the stored digest must differ from the token")
	}
	if TokenDigest(token) != digest {
		t.Fatal("digest should be the sha-256 of the token")
	}
	if TokenDigest(token+"x") == digest {
		t.Fatal("a changed token should change its digest")
	}
}

func TestSign(t *testing.T) {
	signed := Sign("secret", "user-123")
	value, err := Unsign("secret", signed)
	if err != nil {
		t.Fatal(err)
	}
	if value != "user-123" {
		t.Fatalf("value = %q", value)
	}
	if _, err := Unsign("other", signed); err == nil {
		t.Fatal("expected a bad signature")
	}
	if _, err := Unsign("secret", "tampered-123.garbage"); err == nil {
		t.Fatal("expected a bad signature")
	}
	if _, err := Unsign("secret", "nosignature"); err == nil {
		t.Fatal("expected a malformed signature")
	}
}

func TestIDsAreDistinct(t *testing.T) {
	seen := map[string]bool{}
	for range 100 {
		id := NewID(16)
		if seen[id] {
			t.Fatal("ids should not repeat")
		}
		seen[id] = true
		if len(id) < 20 {
			t.Fatalf("id too short: %q", id)
		}
	}
}
