// Package auth hashes passwords and issues the bearer tokens the app keeps in
// the system's credential store.
//
// Passwords are hashed with PBKDF2-HMAC-SHA256, which the standard library
// provides, so the server does not need cgo or a C library to build. Tokens
// are random 32-byte values, given to the client once and stored here only as
// a SHA-256 digest: a leaked database yields no working token.
package auth

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"crypto/pbkdf2"
)

// Iterations of PBKDF2 for new hashes. 600000 is OWASP's recommendation for
// PBKDF2-HMAC-SHA256.
const Iterations = 600_000

// ErrMismatch is what Verify reports when a password does not match.
var ErrMismatch = errors.New("auth: password does not match")

// HashPassword hashes a password into a self-describing string of the form
//
//	pbkdf2-sha256$<iterations>$<salt>$<key>
//
// so that the cost can be raised later without invalidating old hashes.
func HashPassword(password string) (string, error) {
	if strings.TrimSpace(password) == "" {
		return "", errors.New("auth: empty password")
	}
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	key, err := pbkdf2.Key(sha256.New, password, salt, Iterations, 32)
	if err != nil {
		return "", err
	}
	enc := base64.RawStdEncoding
	return fmt.Sprintf("pbkdf2-sha256$%d$%s$%s", Iterations, enc.EncodeToString(salt), enc.EncodeToString(key)), nil
}

// Verify checks a password against a hash from HashPassword. It returns
// ErrMismatch when they differ and an error when the hash cannot be read.
func Verify(hash, password string) error {
	parts := strings.Split(hash, "$")
	if len(parts) != 4 || parts[0] != "pbkdf2-sha256" {
		return errors.New("auth: unsupported password hash")
	}
	iterations, err := strconv.Atoi(parts[1])
	if err != nil || iterations <= 0 {
		return errors.New("auth: bad iteration count")
	}
	enc := base64.RawStdEncoding
	salt, err := enc.DecodeString(parts[2])
	if err != nil {
		return errors.New("auth: bad salt")
	}
	want, err := enc.DecodeString(parts[3])
	if err != nil {
		return errors.New("auth: bad key")
	}
	got, err := pbkdf2.Key(sha256.New, password, salt, iterations, len(want))
	if err != nil {
		return err
	}
	if subtle.ConstantTimeCompare(got, want) != 1 {
		return ErrMismatch
	}
	return nil
}

// NewToken returns a fresh bearer token and the digest to store for it.
func NewToken() (token, digest string, err error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", "", err
	}
	token = base64.RawURLEncoding.EncodeToString(raw)
	return token, TokenDigest(token), nil
}

// TokenDigest is the digest the database keeps for a token.
func TokenDigest(token string) string {
	sum := sha256.Sum256([]byte(token))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

// NewID returns a random, URL-safe identifier of n bytes of entropy.
func NewID(n int) string {
	if n <= 0 {
		n = 16
	}
	raw := make([]byte, n)
	if _, err := rand.Read(raw); err != nil {
		// crypto/rand does not fail in practice; an identifier that is not
		// random would be worse than a panic at startup.
		panic(err)
	}
	return base64.RawURLEncoding.EncodeToString(raw)
}

// Sign signs a value with a secret, for short-lived links such as audio URLs.
// The result is "value.signature", both parts URL-safe.
func Sign(secret, value string) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(value))
	return value + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

// Unsign checks a value from Sign and returns the value without its signature.
func Unsign(secret, signed string) (string, error) {
	value, sig, ok := strings.Cut(signed, ".")
	if !ok {
		return "", errors.New("auth: malformed signature")
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(value))
	want := base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
	if subtle.ConstantTimeCompare([]byte(sig), []byte(want)) != 1 {
		return "", errors.New("auth: bad signature")
	}
	return value, nil
}

// Int64Bytes and BytesInt64 convert an identifier to the bytes a signature
// covers, which keeps signed payloads short.
func Int64Bytes(v int64) []byte {
	b := make([]byte, 8)
	binary.BigEndian.PutUint64(b, uint64(v))
	return b
}

// BytesInt64 reads what Int64Bytes wrote.
func BytesInt64(b []byte) (int64, error) {
	if len(b) != 8 {
		return 0, errors.New("auth: bad identifier")
	}
	return int64(binary.BigEndian.Uint64(b)), nil
}
