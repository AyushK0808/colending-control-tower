package authz

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"

	"golang.org/x/crypto/argon2"
)

// argon2id parameters. Memory-hard by design: the cost is deliberately paid on
// every login so that an offline attack against a leaked hash is expensive.
const (
	argonMemoryKiB  uint32 = 64 * 1024 // 64 MiB
	argonIterations uint32 = 3
	argonThreads    uint8  = 2
	argonSaltLen           = 16
	argonKeyLen     uint32 = 32
)

// ErrInvalidCredentials is returned for a wrong password, an unknown user, and
// a disabled user alike. Callers must not distinguish these to the client:
// doing so turns the login form into a user directory.
var ErrInvalidCredentials = errors.New("invalid credentials")

// dummyHash is verified against when no user matched, so that an unknown user
// and a wrong password take the same time. Without this, response latency
// enumerates valid user IDs.
var dummyHash string

func init() {
	h, err := HashPassword("timing-equalisation-placeholder")
	if err != nil {
		panic("authz: cannot initialise password hashing: " + err.Error())
	}
	dummyHash = h
}

// HashPassword returns a PHC-format argon2id hash with a fresh random salt.
func HashPassword(plaintext string) (string, error) {
	if plaintext == "" {
		return "", errors.New("authz: password must not be empty")
	}
	salt := make([]byte, argonSaltLen)
	if _, err := rand.Read(salt); err != nil {
		return "", fmt.Errorf("authz: generating salt: %w", err)
	}
	key := argon2.IDKey([]byte(plaintext), salt, argonIterations, argonMemoryKiB, argonThreads, argonKeyLen)

	b64 := base64.RawStdEncoding
	return fmt.Sprintf("$argon2id$v=%d$m=%d,t=%d,p=%d$%s$%s",
		argon2.Version, argonMemoryKiB, argonIterations, argonThreads,
		b64.EncodeToString(salt), b64.EncodeToString(key)), nil
}

// VerifyPassword checks a plaintext against a PHC-format argon2id hash in
// constant time. Parameters are read from the hash rather than assumed, so
// hashes written under older parameters keep verifying after a cost increase.
func VerifyPassword(encoded, plaintext string) error {
	salt, want, memory, iterations, threads, err := parsePHC(encoded)
	if err != nil {
		return err
	}
	got := argon2.IDKey([]byte(plaintext), salt, iterations, memory, threads, uint32(len(want)))
	if subtle.ConstantTimeCompare(got, want) != 1 {
		return ErrInvalidCredentials
	}
	return nil
}

// VerifyDummy burns the same work as a real verification. Call it when no user
// matched, so that timing does not reveal which user IDs exist.
func VerifyDummy(plaintext string) {
	_ = VerifyPassword(dummyHash, plaintext)
}

func parsePHC(encoded string) (salt, key []byte, memory, iterations uint32, threads uint8, err error) {
	parts := strings.Split(encoded, "$")
	// "", "argon2id", "v=19", "m=...,t=...,p=...", salt, key
	if len(parts) != 6 || parts[1] != "argon2id" {
		return nil, nil, 0, 0, 0, errors.New("authz: password hash is not in argon2id PHC format")
	}

	var version int
	if _, err := fmt.Sscanf(parts[2], "v=%d", &version); err != nil {
		return nil, nil, 0, 0, 0, fmt.Errorf("authz: unreadable hash version: %w", err)
	}
	if version != argon2.Version {
		return nil, nil, 0, 0, 0, fmt.Errorf("authz: unsupported argon2 version %d", version)
	}
	if _, err := fmt.Sscanf(parts[3], "m=%d,t=%d,p=%d", &memory, &iterations, &threads); err != nil {
		return nil, nil, 0, 0, 0, fmt.Errorf("authz: unreadable hash parameters: %w", err)
	}

	b64 := base64.RawStdEncoding
	if salt, err = b64.DecodeString(parts[4]); err != nil {
		return nil, nil, 0, 0, 0, fmt.Errorf("authz: unreadable salt: %w", err)
	}
	if key, err = b64.DecodeString(parts[5]); err != nil {
		return nil, nil, 0, 0, 0, fmt.Errorf("authz: unreadable key: %w", err)
	}
	return salt, key, memory, iterations, threads, nil
}
