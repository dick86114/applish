package admin

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"golang.org/x/crypto/argon2"

	"github.com/dick86114/applish/server/internal/atomicfile"
)

// Password hashing parameters and upgrade-file constants.
const (
	PasswordHashAlgorithm       = "argon2id"
	passwordHashVersion         = 19
	PasswordUpgradeSchema       = 1
	PasswordUpgradeRelPath      = "admin/password.json"
	PasswordUpgradeMaxBytes     = 64 << 10 // max upgrade-file size read into memory
	UpgradeWarningInterval      = 30 * time.Second
	arithmeticSafeMaxEncodedLen = 1024
	argon2MinMemoryKiB          = 16 * 1024  // 16 MiB
	argon2MaxMemoryKiB          = 256 * 1024 // 256 MiB
	argon2MinIterations         = 2
	argon2MaxIterations         = 10
	argon2MinParallelism        = 1
	argon2MaxParallelism        = 8
	argon2MinSaltLen            = 8
	argon2MaxSaltLen            = 64
	argon2MinKeyLen             = 16
	argon2MaxKeyLen             = 64
)

// Argon2Params configures argon2id password hashing. Defaults are OWASP-style
// (64 MiB memory, 3 iterations, 4 lanes, 16-byte salt, 32-byte key).
type Argon2Params struct {
	MemoryKiB   uint32
	Iterations  uint32
	Parallelism uint8
	SaltLength  uint32
	KeyLength   uint32
}

// DefaultArgon2Params is used for transparent upgrades and the genhash helper.
var DefaultArgon2Params = Argon2Params{
	MemoryKiB:   64 * 1024,
	Iterations:  3,
	Parallelism: 4,
	SaltLength:  16,
	KeyLength:   32,
}

func validateArgon2Params(p Argon2Params) error {
	if p.MemoryKiB < argon2MinMemoryKiB || p.MemoryKiB > argon2MaxMemoryKiB {
		return fmt.Errorf("argon2 memory must be between %d and %d KiB", argon2MinMemoryKiB, argon2MaxMemoryKiB)
	}
	if p.Iterations < argon2MinIterations || p.Iterations > argon2MaxIterations {
		return fmt.Errorf("argon2 iterations must be between %d and %d", argon2MinIterations, argon2MaxIterations)
	}
	if p.Parallelism < argon2MinParallelism || p.Parallelism > argon2MaxParallelism {
		return fmt.Errorf("argon2 parallelism must be between %d and %d", argon2MinParallelism, argon2MaxParallelism)
	}
	if uint32(p.Parallelism)*8 > p.MemoryKiB {
		return errors.New("argon2 memory must be at least 8 KiB per parallel thread")
	}
	if p.SaltLength < argon2MinSaltLen || p.SaltLength > argon2MaxSaltLen {
		return fmt.Errorf("argon2 salt length must be between %d and %d bytes", argon2MinSaltLen, argon2MaxSaltLen)
	}
	if p.KeyLength < argon2MinKeyLen || p.KeyLength > argon2MaxKeyLen {
		return fmt.Errorf("argon2 key length must be between %d and %d bytes", argon2MinKeyLen, argon2MaxKeyLen)
	}
	return nil
}

// HashPassword returns a PHC-format argon2id string for password using
// DefaultArgon2Params.
func HashPassword(password string) (string, error) {
	return HashPasswordWithParams(password, DefaultArgon2Params)
}

// HashPasswordWithParams returns a PHC-format argon2id string
// ($argon2id$v=19$m=...,t=...,p=...$<salt>$<hash>) with a fresh random salt.
func HashPasswordWithParams(password string, params Argon2Params) (string, error) {
	if password == "" {
		return "", errors.New("password must not be empty")
	}
	if err := validateArgon2Params(params); err != nil {
		return "", err
	}
	salt := make([]byte, params.SaltLength)
	if _, err := rand.Read(salt); err != nil {
		return "", fmt.Errorf("generate salt: %w", err)
	}
	key := argon2.IDKey([]byte(password), salt, params.Iterations, params.MemoryKiB, params.Parallelism, params.KeyLength)
	return fmt.Sprintf("$%s$v=%d$m=%d,t=%d,p=%d$%s$%s",
		PasswordHashAlgorithm, passwordHashVersion,
		params.MemoryKiB, params.Iterations, params.Parallelism,
		base64.RawStdEncoding.EncodeToString(salt),
		base64.RawStdEncoding.EncodeToString(key),
	), nil
}

type parsedPasswordHash struct {
	params Argon2Params
	salt   []byte
	key    []byte
}

func decodePHCBase64(s string) ([]byte, error) {
	if s == "" {
		return nil, errors.New("empty base64 field")
	}
	if raw, err := base64.RawStdEncoding.DecodeString(s); err == nil {
		return raw, nil
	}
	// Accept padded standard base64 from third-party generators as well.
	raw, err := base64.StdEncoding.DecodeString(s)
	if err != nil {
		return nil, errors.New("invalid base64 field")
	}
	return raw, nil
}

// parsePasswordHash parses the strict PHC argon2id format accepted by
// DIST_ADMIN_PASSWORD_HASH. The error never includes the hash value.
func parsePasswordHash(encoded string) (parsedPasswordHash, error) {
	var out parsedPasswordHash
	if len(encoded) == 0 || len(encoded) > arithmeticSafeMaxEncodedLen {
		return out, errors.New("admin password hash must be a PHC argon2id string")
	}
	parts := strings.Split(encoded, "$")
	if len(parts) != 6 || parts[0] != "" {
		return out, errors.New("admin password hash must have the form $argon2id$v=19$m=...,t=...,p=...$salt$hash")
	}
	if parts[1] != PasswordHashAlgorithm {
		return out, errors.New("admin password hash must use argon2id")
	}
	if parts[2] != fmt.Sprintf("v=%d", passwordHashVersion) {
		return out, errors.New("admin password hash must use argon2id v=19")
	}

	var memory uint64
	var iterations uint64
	var parallelism uint64
	seen := map[string]bool{}
	for _, field := range strings.Split(parts[3], ",") {
		key, value, ok := strings.Cut(field, "=")
		if !ok || seen[key] {
			return out, errors.New("admin password hash has invalid argon2 parameters")
		}
		seen[key] = true
		n, err := strconv.ParseUint(value, 10, 32)
		if err != nil {
			return out, errors.New("admin password hash has invalid argon2 parameters")
		}
		switch key {
		case "m":
			memory = n
		case "t":
			iterations = n
		case "p":
			if n > 255 {
				return out, errors.New("admin password hash has invalid argon2 parameters")
			}
			parallelism = n
		default:
			return out, errors.New("admin password hash has unknown argon2 parameter")
		}
	}
	if len(seen) != 3 || !seen["m"] || !seen["t"] || !seen["p"] {
		return out, errors.New("admin password hash must specify m, t and p")
	}
	params := Argon2Params{
		MemoryKiB:   uint32(memory),
		Iterations:  uint32(iterations),
		Parallelism: uint8(parallelism),
	}
	salt, err := decodePHCBase64(parts[4])
	if err != nil {
		return out, errors.New("admin password hash has invalid salt encoding")
	}
	key, err := decodePHCBase64(parts[5])
	if err != nil {
		return out, errors.New("admin password hash has invalid verifier encoding")
	}
	params.SaltLength = uint32(len(salt))
	params.KeyLength = uint32(len(key))
	if err := validateArgon2Params(params); err != nil {
		return out, errors.New("admin password hash parameters out of range")
	}
	out = parsedPasswordHash{params: params, salt: salt, key: key}
	return out, nil
}

// ValidatePasswordHash reports whether encoded is a valid PHC argon2id string.
func ValidatePasswordHash(encoded string) error {
	_, err := parsePasswordHash(strings.TrimSpace(encoded))
	return err
}

// VerifyPassword checks password against a PHC argon2id string in constant
// time. A valid hash that does not match returns (false, nil); invalid hashes
// return an error.
func VerifyPassword(password, encoded string) (bool, error) {
	parsed, err := parsePasswordHash(strings.TrimSpace(encoded))
	if err != nil {
		return false, err
	}
	if password == "" {
		return false, nil
	}
	key := argon2.IDKey([]byte(password), parsed.salt, parsed.params.Iterations, parsed.params.MemoryKiB, parsed.params.Parallelism, uint32(len(parsed.key)))
	return subtle.ConstantTimeCompare(key, parsed.key) == 1, nil
}

// passwordUpgradeRecord is the JSON schema of <DataDir>/admin/password.json.
type passwordUpgradeRecord struct {
	SchemaVersion           int    `json:"schemaVersion"`
	Algorithm               string `json:"algorithm"`
	Hash                    string `json:"hash"`
	LegacySHA256Fingerprint string `json:"legacySHA256Fingerprint"`
	UpdatedAt               string `json:"updatedAt"`
}

// PasswordStore persists the transparently upgraded argon2id hash for the
// legacy DIST_ADMIN_TOKEN_SHA256 mode. The file contains only the argon2id
// PHC string and a fingerprint of the configured legacy hash, never passwords.
type PasswordStore struct {
	path string
}

// NewPasswordStore returns the store rooted at <dataDir>/admin/password.json.
// A blank dataDir returns nil (no persistence).
func NewPasswordStore(dataDir string) *PasswordStore {
	dataDir = strings.TrimSpace(dataDir)
	if dataDir == "" {
		return nil
	}
	return &PasswordStore{path: filepath.Join(dataDir, filepath.FromSlash(PasswordUpgradeRelPath))}
}

// Path returns the upgrade file path (empty for a nil store).
func (s *PasswordStore) Path() string {
	if s == nil {
		return ""
	}
	return s.path
}

func (s *PasswordStore) load() (passwordUpgradeRecord, bool, error) {
	var zero passwordUpgradeRecord
	if s == nil {
		return zero, false, nil
	}
	f, err := os.Open(s.path)
	if err != nil {
		if os.IsNotExist(err) {
			return zero, false, nil
		}
		return zero, false, fmt.Errorf("read admin password upgrade: %w", err)
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, PasswordUpgradeMaxBytes+1))
	if err != nil {
		return zero, false, fmt.Errorf("read admin password upgrade: %w", err)
	}
	if len(data) > PasswordUpgradeMaxBytes {
		return zero, false, fmt.Errorf("admin password upgrade file exceeds %d bytes", PasswordUpgradeMaxBytes)
	}
	var rec passwordUpgradeRecord
	if err := json.Unmarshal(data, &rec); err != nil {
		return zero, false, fmt.Errorf("decode admin password upgrade: %w", err)
	}
	if rec.SchemaVersion != PasswordUpgradeSchema {
		return zero, false, errors.New("admin password upgrade has unsupported schemaVersion")
	}
	if rec.Algorithm != PasswordHashAlgorithm {
		return zero, false, errors.New("admin password upgrade has unsupported algorithm")
	}
	if err := ValidatePasswordHash(rec.Hash); err != nil {
		return zero, false, fmt.Errorf("admin password upgrade hash invalid: %w", err)
	}
	if !isLowerHex64(rec.LegacySHA256Fingerprint) {
		return zero, false, errors.New("admin password upgrade has invalid legacy hash fingerprint")
	}
	return rec, true, nil
}

func (s *PasswordStore) save(rec passwordUpgradeRecord) error {
	if s == nil {
		return errors.New("password store is not configured")
	}
	data, err := json.Marshal(rec)
	if err != nil {
		return fmt.Errorf("encode admin password upgrade: %w", err)
	}
	dir := filepath.Dir(s.path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create admin directory: %w", err)
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return fmt.Errorf("secure admin directory: %w", err)
	}
	if err := atomicfile.WriteFile(s.path, data, 0o600); err != nil {
		return fmt.Errorf("write admin password upgrade: %w", err)
	}
	return nil
}

func isLowerHex64(s string) bool {
	if len(s) != sha256.Size*2 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

// legacyHashFingerprint returns a stable fingerprint of the normalized legacy
// SHA-256 hex hash so an env password change invalidates the upgrade file.
func legacyHashFingerprint(normalizedHex string) string {
	sum := sha256.Sum256([]byte("applish-admin-legacy-sha256:" + normalizedHex))
	return hex.EncodeToString(sum[:])
}

// AuthenticatorOptions configures password verification.
//
// PasswordHash (PHC argon2id) takes precedence when set. LegacySHA256 enables
// the old DIST_ADMIN_TOKEN_SHA256 mode; when Store is non-nil, a successful
// legacy login transparently stores an argon2id hash for subsequent logins.
type AuthenticatorOptions struct {
	LegacySHA256 string
	PasswordHash string
	Store        *PasswordStore
	Logger       *slog.Logger
	Params       Argon2Params
	Now          func() time.Time
}

func (a *Authenticator) UpgradePath() string {
	if a == nil || a.store == nil {
		return ""
	}
	return a.store.Path()
}

func (a *Authenticator) upgradeLegacy(token string) {
	if a.store == nil {
		return
	}
	now := a.now()
	if !a.beginUpgradeSave(now) {
		return
	}
	hash, err := HashPasswordWithParams(token, a.params)
	if err != nil {
		a.logger.Warn("admin password upgrade hashing failed; legacy SHA-256 remains active", "error", err)
		return
	}
	rec := passwordUpgradeRecord{
		SchemaVersion:           PasswordUpgradeSchema,
		Algorithm:               PasswordHashAlgorithm,
		Hash:                    hash,
		LegacySHA256Fingerprint: a.legacyFingerprint,
		UpdatedAt:               now.UTC().Format(time.RFC3339),
	}
	if err := a.store.save(rec); err != nil {
		a.logger.Warn("admin password upgrade could not be saved; legacy SHA-256 remains active", "error", err)
		return
	}
	a.noteUpgradeSaved()
	a.logger.Info("admin password upgraded to argon2id", "file", PasswordUpgradeRelPath)
}

func (a *Authenticator) verifyLegacyWithUpgrade(token string) bool {
	if a.store != nil {
		now := a.now()
		if a.beginUpgradeLoad(now) {
			rec, present, err := a.store.load()
			if err != nil {
				a.logger.Warn("admin password upgrade file unusable; falling back to legacy SHA-256", "error", err)
			} else {
				a.noteUpgradeLoadSuccess()
				if present {
					if subtle.ConstantTimeCompare([]byte(rec.LegacySHA256Fingerprint), []byte(a.legacyFingerprint)) == 1 {
						ok, verr := VerifyPassword(token, rec.Hash)
						if verr != nil {
							a.logger.Warn("admin password upgrade hash unusable; falling back to legacy SHA-256", "error", verr)
						} else if ok {
							return true
						}
					} else {
						a.logger.Info("ignoring admin password upgrade file from a previous legacy hash")
					}
				}
			}
		}
	}
	sum := sha256.Sum256([]byte(token))
	if subtle.ConstantTimeCompare(sum[:], a.legacyHash[:]) != 1 {
		return false
	}
	a.upgradeLegacy(token)
	return true
}

func (a *Authenticator) beginUpgradeLoad(now time.Time) bool {
	a.upgradeStateMu.Lock()
	defer a.upgradeStateMu.Unlock()
	if now.Before(a.upgradeLoadRetryAfter) {
		return false
	}
	a.upgradeLoadRetryAfter = now.Add(UpgradeWarningInterval)
	return true
}

func (a *Authenticator) noteUpgradeLoadSuccess() {
	a.upgradeStateMu.Lock()
	defer a.upgradeStateMu.Unlock()
	a.upgradeLoadRetryAfter = time.Time{}
}

func (a *Authenticator) beginUpgradeSave(now time.Time) bool {
	a.upgradeStateMu.Lock()
	defer a.upgradeStateMu.Unlock()
	if now.Before(a.upgradeSaveRetryAfter) {
		return false
	}
	a.upgradeSaveRetryAfter = now.Add(UpgradeWarningInterval)
	return true
}

func (a *Authenticator) noteUpgradeSaved() {
	a.upgradeStateMu.Lock()
	defer a.upgradeStateMu.Unlock()
	a.upgradeLoadRetryAfter = time.Time{}
	a.upgradeSaveRetryAfter = time.Time{}
}
