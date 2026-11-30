package pkce

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
)

func RandomURLSafe(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

func ChallengeS256(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

func NewPair() (verifier, challenge, state string, err error) {
	verifier, err = RandomURLSafe(32)
	if err != nil {
		return "", "", "", err
	}
	// Claude.ai requires state = base64url(32 random bytes) (~43 chars).
	state, err = RandomURLSafe(32)
	if err != nil {
		return "", "", "", err
	}
	challenge = ChallengeS256(verifier)
	return verifier, challenge, state, nil
}
