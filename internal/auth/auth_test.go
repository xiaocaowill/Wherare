package auth

import (
	"encoding/base64"
	"fmt"
	"testing"

	"golang.org/x/crypto/argon2"
)

func TestPasswordHashAndVerify(t *testing.T) {
	hash, err := HashPassword("correct horse battery staple")
	if err != nil {
		t.Fatal(err)
	}
	if len(hash) < 20 || hash[:10] != "$argon2id$" {
		t.Fatalf("unexpected hash format: %q", hash)
	}
	ok, needsRehash, err := VerifyPassword(hash, "correct horse battery staple")
	if err != nil {
		t.Fatal(err)
	}
	if !ok || needsRehash {
		t.Fatalf("ok=%v needsRehash=%v", ok, needsRehash)
	}
	ok, _, err = VerifyPassword(hash, "wrong password")
	if err != nil {
		t.Fatal(err)
	}
	if ok {
		t.Fatal("wrong password verified")
	}
	if _, _, err := VerifyPassword("not-a-hash", "x"); err == nil {
		t.Fatal("expected malformed hash error")
	}
}

func TestVerifyPasswordNeedsRehash(t *testing.T) {
	salt := []byte("0123456789abcdef")
	sum := argon2.IDKey([]byte("password-password"), salt, 1, 32*1024, 1, 32)
	hash := fmt.Sprintf("$argon2id$v=%d$m=%d,t=%d,p=%d$%s$%s",
		argon2.Version, 32*1024, 1, 1,
		base64.RawStdEncoding.EncodeToString(salt),
		base64.RawStdEncoding.EncodeToString(sum))
	ok, needsRehash, err := VerifyPassword(hash, "password-password")
	if err != nil {
		t.Fatal(err)
	}
	if !ok || !needsRehash {
		t.Fatalf("ok=%v needsRehash=%v", ok, needsRehash)
	}
}

func TestValidatePassword(t *testing.T) {
	if err := ValidatePassword("123456789"); err == nil {
		t.Fatal("9 characters should be rejected")
	}
	if err := ValidatePassword("1234567890"); err != nil {
		t.Fatalf("10 characters should be accepted: %v", err)
	}
	if err := ValidatePassword("密码密码密码密码密码"); err != nil {
		t.Fatalf("10 unicode characters should be accepted: %v", err)
	}
	long := make([]rune, 129)
	for i := range long {
		long[i] = 'x'
	}
	if err := ValidatePassword(string(long)); err == nil {
		t.Fatal("129 characters should be rejected")
	}
}

func TestTokensAndIDs(t *testing.T) {
	token1, err := GenerateToken()
	if err != nil {
		t.Fatal(err)
	}
	token2, err := GenerateToken()
	if err != nil {
		t.Fatal(err)
	}
	if token1 == token2 || len(token1) != 43 {
		t.Fatalf("unexpected tokens: %q %q", token1, token2)
	}
	if HashToken(token1) != HashToken(token1) || HashToken(token1) == HashToken(token2) {
		t.Fatal("token hash is not stable or collides")
	}
	id, err := RandomID("run_")
	if err != nil {
		t.Fatal(err)
	}
	if len(id) != len("run_")+32 {
		t.Fatalf("unexpected random id: %q", id)
	}
}

func TestInviteCodes(t *testing.T) {
	code, err := GenerateInviteCode()
	if err != nil {
		t.Fatal(err)
	}
	if len(code) != 19 || code[4] != '-' || code[9] != '-' || code[14] != '-' {
		t.Fatalf("unexpected invite format: %q", code)
	}
	normalized := NormalizeInviteCode(" " + code[:4] + "-" + code[5:9] + " " + code[10:] + " ")
	if normalized != NormalizeInviteCode(code) {
		t.Fatalf("normalization mismatch: %q", normalized)
	}
	if HashInviteCode(code) != HashInviteCode(normalized) {
		t.Fatal("invite hashes differ after normalization")
	}
	other, err := GenerateInviteCode()
	if err != nil {
		t.Fatal(err)
	}
	if code != other && HashInviteCode(code) == HashInviteCode(other) {
		t.Fatal("different invite codes hash the same")
	}
}
