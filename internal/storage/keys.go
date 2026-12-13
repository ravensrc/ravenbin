package storage

import (
	"crypto/rand"
	"encoding/base64"
	"fmt"
)

const (
	alphabet = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"
	keyLen   = 12 // 12 * log2(62) ≈ 71 bits
)

// ValidKey is the allocation-free equivalent of ^[a-zA-Z0-9_-]{8,24}$.
func ValidKey(k string) bool {
	if len(k) < 8 || len(k) > 24 {
		return false
	}
	for i := 0; i < len(k); i++ {
		switch c := k[i]; {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '_', c == '-':
		default:
			return false
		}
	}
	return true
}

// newKey returns a uniformly random base62 key (rejection sampling).
func newKey() (string, error) {
	const limit = 256 - 256%len(alphabet)
	out := make([]byte, 0, keyLen)
	var r [keyLen * 2]byte
	for len(out) < keyLen {
		if _, err := rand.Read(r[:]); err != nil {
			return "", fmt.Errorf("random: %w", err)
		}
		for _, b := range r {
			if int(b) < limit && len(out) < keyLen {
				out = append(out, alphabet[int(b)%len(alphabet)])
			}
		}
	}
	return string(out), nil
}

// newToken returns a 256-bit delete token.
func newToken() (string, error) {
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("random: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(b[:]), nil
}
