package auth

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"golang.org/x/crypto/argon2"
)

const (
	argon2MemoryKiB uint32 = 65536
	argon2Time      uint32 = 3
	argon2Threads   uint8  = 2
	argon2SaltBytes        = 16
	argon2KeyBytes  uint32 = 32
	minPasswordLen         = 8
)

var (
	handleRegex = regexp.MustCompile(`^[a-zA-Z0-9_.-]{2,32}$`)
	emailRegex  = regexp.MustCompile(`^[^\s@]+@[^\s@]+\.[^\s@]+$`)
)

// HashPassword hashes password with Argon2id (m=65536,t=3,p=2) and returns a PHC-formatted string.
func HashPassword(password string) (string, error) {
	if len(password) < minPasswordLen {
		return "", newAuthError(ErrValidation.HTTPStatus, ErrValidation.Code, "password must be at least 8 characters", nil)
	}
	salt := make([]byte, argon2SaltBytes)
	if _, err := rand.Read(salt); err != nil {
		return "", fmt.Errorf("auth: generate argon2 salt: %w", err)
	}
	hash := argon2.IDKey([]byte(password), salt, argon2Time, argon2MemoryKiB, argon2Threads, argon2KeyBytes)
	b64Salt := base64.RawStdEncoding.EncodeToString(salt)
	b64Hash := base64.RawStdEncoding.EncodeToString(hash)
	return fmt.Sprintf("$argon2id$v=%d$m=%d,t=%d,p=%d$%s$%s",
		argon2.Version, argon2MemoryKiB, argon2Time, argon2Threads, b64Salt, b64Hash), nil
}

// VerifyPassword verifies a plaintext password against a PHC-encoded Argon2id string in constant time.
func VerifyPassword(password, phcHash string) (bool, error) {
	if password == "" || phcHash == "" {
		return false, nil
	}
	parts := strings.Split(phcHash, "$")
	if len(parts) != 6 || parts[0] != "" || parts[1] != "argon2id" {
		return false, errors.New("auth: invalid argon2id PHC format")
	}

	var version int
	if _, err := fmt.Sscanf(parts[2], "v=%d", &version); err != nil || version != argon2.Version {
		return false, errors.New("auth: unsupported argon2 version")
	}

	var mem, timeCost uint32
	var threads uint8
	for _, kv := range strings.Split(parts[3], ",") {
		pair := strings.SplitN(kv, "=", 2)
		if len(pair) != 2 {
			return false, errors.New("auth: malformed argon2 parameters")
		}
		v, err := strconv.ParseUint(pair[1], 10, 32)
		if err != nil {
			return false, errors.New("auth: invalid argon2 parameter value")
		}
		switch pair[0] {
		case "m":
			mem = uint32(v)
		case "t":
			timeCost = uint32(v)
		case "p":
			threads = uint8(v)
		default:
			return false, errors.New("auth: unknown argon2 parameter")
		}
	}
	if mem == 0 || timeCost == 0 || threads == 0 {
		return false, errors.New("auth: zero argon2 parameter")
	}

	salt, err := decodePHCBase64(parts[4])
	if err != nil || len(salt) == 0 {
		return false, errors.New("auth: invalid argon2 salt")
	}
	expectedHash, err := decodePHCBase64(parts[5])
	if err != nil || len(expectedHash) == 0 {
		return false, errors.New("auth: invalid argon2 hash")
	}

	computed := argon2.IDKey([]byte(password), salt, timeCost, mem, threads, uint32(len(expectedHash)))
	return subtle.ConstantTimeCompare(computed, expectedHash) == 1, nil
}

func decodePHCBase64(s string) ([]byte, error) {
	if b, err := base64.RawStdEncoding.DecodeString(s); err == nil {
		return b, nil
	}
	return base64.StdEncoding.DecodeString(s)
}

// ValidateHandle validates a user handle against ^[a-zA-Z0-9_.-]{2,32}$.
func ValidateHandle(handle string) error {
	if !handleRegex.MatchString(handle) {
		return newAuthError(ErrValidation.HTTPStatus, ErrValidation.Code, "handle must match ^[a-zA-Z0-9_.-]{2,32}$", nil)
	}
	return nil
}

// NormalizeAndValidateEmail trims and lowercases an email address and checks basic syntax.
func NormalizeAndValidateEmail(email string) (string, error) {
	normalized := strings.ToLower(strings.TrimSpace(email))
	if !emailRegex.MatchString(normalized) {
		return "", newAuthError(ErrValidation.HTTPStatus, ErrValidation.Code, "invalid email address", nil)
	}
	return normalized, nil
}

// ValidatePassword checks minimum password length (>= 8).
func ValidatePassword(password string) error {
	if len(password) < minPasswordLen {
		return newAuthError(ErrValidation.HTTPStatus, ErrValidation.Code, "password must be at least 8 characters", nil)
	}
	return nil
}

// NewOpaqueRefreshToken generates a cryptographically random opaque refresh token ("rt_" + 64 hex chars).
func NewOpaqueRefreshToken() (string, error) {
	var buf [32]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return "", fmt.Errorf("auth: generate refresh token: %w", err)
	}
	return "rt_" + hex.EncodeToString(buf[:]), nil
}

// HashRefreshToken computes the SHA-256 hex digest stored in auth_sessions.refresh_token_hash.
func HashRefreshToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}
