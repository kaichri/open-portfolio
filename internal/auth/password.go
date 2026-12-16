package auth

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"

	"golang.org/x/crypto/argon2"
)

const (
	// OWASP-recommended Argon2id baseline for a single-user, infrequent login flow.
	defaultMemoryKiB   uint32 = 64 * 1024
	defaultIterations  uint32 = 3
	defaultParallelism uint8  = 2
	defaultSaltLength         = 16
	defaultKeyLength   uint32 = 32
	minPasswordRunes          = 12
	maxPasswordBytes          = 1024
	minMemoryKiB       uint32 = 19 * 1024
	maxMemoryKiB       uint32 = 512 * 1024
	maxIterations      uint32 = 16
	maxParallelism     uint8  = 16
	maxSaltLength             = 64
	maxKeyLength       uint32 = 128
	phcVersion                = "19"
)

// PasswordHash is a parsed Argon2id PHC string.
type PasswordHash struct {
	Memory  uint32
	Time    uint32
	Threads uint8
	Salt    []byte
	Key     []byte
}

// ValidatePasswordPolicy enforces a minimum passphrase length without silently trimming input.
func ValidatePasswordPolicy(password string) error {
	if utf8.RuneCountInString(password) < minPasswordRunes {
		return fmt.Errorf("password must be at least %d characters long", minPasswordRunes)
	}
	if len(password) > maxPasswordBytes {
		return fmt.Errorf("password must not exceed %d bytes", maxPasswordBytes)
	}
	if strings.TrimSpace(password) == "" {
		return errors.New("password must not consist only of whitespace")
	}
	return nil
}

// HashPassword derives a new Argon2id PHC string with a fresh random salt.
func HashPassword(password string) (string, error) {
	if err := ValidatePasswordPolicy(password); err != nil {
		return "", err
	}
	salt := make([]byte, defaultSaltLength)
	if _, err := rand.Read(salt); err != nil {
		return "", fmt.Errorf("generate salt: %w", err)
	}
	h := &PasswordHash{
		Memory:  defaultMemoryKiB,
		Time:    defaultIterations,
		Threads: defaultParallelism,
		Salt:    salt,
	}
	h.Key = argon2.IDKey([]byte(password), h.Salt, h.Time, h.Memory, h.Threads, defaultKeyLength)
	return h.Encode(), nil
}

// Encode serializes the hash as a canonical PHC string.
func (h *PasswordHash) Encode() string {
	enc := base64.RawStdEncoding
	return fmt.Sprintf("$argon2id$v=%s$m=%d,t=%d,p=%d$%s$%s",
		phcVersion, h.Memory, h.Time, h.Threads,
		enc.EncodeToString(h.Salt), enc.EncodeToString(h.Key))
}

// ParsePasswordHash strictly parses a canonical Argon2id PHC string and bounds its cost parameters.
func ParsePasswordHash(encoded string) (*PasswordHash, error) {
	encoded = strings.TrimSpace(encoded)
	parts := strings.Split(encoded, "$")
	if len(parts) != 6 || parts[0] != "" || parts[1] != "argon2id" || parts[2] != "v="+phcVersion {
		return nil, errors.New("invalid Argon2id PHC string: expected $argon2id$v=19$m=...,t=...,p=...$salt$key")
	}
	params := map[string]string{}
	for _, part := range strings.Split(parts[3], ",") {
		kv := strings.SplitN(part, "=", 2)
		if len(kv) != 2 || kv[0] == "" || kv[1] == "" {
			return nil, errors.New("invalid Argon2id PHC parameters")
		}
		if _, dup := params[kv[0]]; dup {
			return nil, errors.New("duplicate Argon2id PHC parameter")
		}
		params[kv[0]] = kv[1]
	}
	if len(params) != 3 {
		return nil, errors.New("invalid Argon2id PHC parameter set")
	}
	mem, err := strconv.ParseUint(params["m"], 10, 32)
	if err != nil {
		return nil, errors.New("invalid Argon2id memory parameter")
	}
	iter, err := strconv.ParseUint(params["t"], 10, 32)
	if err != nil {
		return nil, errors.New("invalid Argon2id time parameter")
	}
	par, err := strconv.ParseUint(params["p"], 10, 8)
	if err != nil {
		return nil, errors.New("invalid Argon2id parallelism parameter")
	}
	if mem < uint64(minMemoryKiB) || mem > uint64(maxMemoryKiB) {
		return nil, errors.New("Argon2id memory parameter out of supported bounds")
	}
	if iter < 1 || iter > uint64(maxIterations) {
		return nil, errors.New("Argon2id time parameter out of supported bounds")
	}
	if par < 1 || par > uint64(maxParallelism) {
		return nil, errors.New("Argon2id parallelism parameter out of supported bounds")
	}
	enc := base64.RawStdEncoding.Strict()
	salt, err := enc.DecodeString(parts[4])
	if err != nil || len(salt) < 8 || len(salt) > maxSaltLength {
		return nil, errors.New("invalid Argon2id salt encoding or length")
	}
	key, err := enc.DecodeString(parts[5])
	if err != nil || len(key) < 16 || uint32(len(key)) > maxKeyLength {
		return nil, errors.New("invalid Argon2id key encoding or length")
	}
	return &PasswordHash{
		Memory:  uint32(mem),
		Time:    uint32(iter),
		Threads: uint8(par),
		Salt:    salt,
		Key:     key,
	}, nil
}

// VerifyPassword verifies a password against a PHC string in constant time for the derived key.
func VerifyPassword(encoded, password string) (bool, error) {
	h, err := ParsePasswordHash(encoded)
	if err != nil {
		return false, err
	}
	return verifyParsed(h, password), nil
}

func verifyParsed(h *PasswordHash, password string) bool {
	if h == nil || len(password) > maxPasswordBytes || len(password) == 0 {
		return false
	}
	derived := argon2.IDKey([]byte(password), h.Salt, h.Time, h.Memory, h.Threads, uint32(len(h.Key)))
	return subtle.ConstantTimeCompare(derived, h.Key) == 1
}

// CredentialFingerprint returns a stable SHA-256 hex fingerprint binding sessions to a credential.
func CredentialFingerprint(encoded string) (string, error) {
	h, err := ParsePasswordHash(encoded)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256([]byte(h.Encode()))
	return hex.EncodeToString(sum[:]), nil
}

func randomToken(numBytes int) (string, error) {
	raw := make([]byte, numBytes)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(raw), nil
}

func hashSessionToken(raw string) string {
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])
}
