package main

import (
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"fmt"
	"strconv"
	"strings"
)

// Passwords are stored as tasko-cloudflare stores them, so its hashes (the
// seed's, and any real user's) keep working:
// `pbkdf2_sha256$<iterations>$<salt>$<hash>`, salt and hash in base64.
const passwordIterations = 100_000

func hashPassword(password string) (string, error) {
	salt := make([]byte, 16)
	rand.Read(salt)
	key, err := pbkdf2.Key(sha256.New, password, salt, passwordIterations, 32)
	if err != nil {
		return "", err
	}
	b64 := base64.StdEncoding.EncodeToString
	return fmt.Sprintf("pbkdf2_sha256$%d$%s$%s", passwordIterations, b64(salt), b64(key)), nil
}

// verifyPassword is false, not an error, for a malformed stored hash, so a bad
// row is a failed login and not a 500.
func verifyPassword(password, stored string) bool {
	parts := strings.Split(stored, "$")
	if len(parts) != 4 || parts[0] != "pbkdf2_sha256" {
		return false
	}
	iterations, err := strconv.Atoi(parts[1])
	// Workers' PBKDF2 refuses more than 100,000 iterations, so a hash with
	// more never verified in tasko-cloudflare; it doesn't here either.
	if err != nil || iterations < 1 || iterations > passwordIterations {
		return false
	}
	salt, err1 := base64.StdEncoding.DecodeString(parts[2])
	want, err2 := base64.StdEncoding.DecodeString(parts[3])
	if err1 != nil || err2 != nil || len(want) == 0 {
		return false
	}
	got, err := pbkdf2.Key(sha256.New, password, salt, iterations, len(want))
	return err == nil && subtle.ConstantTimeCompare(got, want) == 1
}
