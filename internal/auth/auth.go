// Package auth creates API keys and hashes them for storage.
package auth

import (
	"crypto/rand"
	"crypto/sha256"
)

const keyPrefix = "prk_"

// NewAPIKey returns a random key with about 256 bits of entropy.
func NewAPIKey() string {
	return keyPrefix + rand.Text() + rand.Text()
}

// HashAPIKey returns the value stored in the database. A fast hash is enough,
// because the keys are random and cannot be guessed like passwords.
func HashAPIKey(key string) []byte {
	sum := sha256.Sum256([]byte(key))
	return sum[:]
}
