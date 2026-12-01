package password

import (
	"bytes"
	"crypto/sha1" //nolint:gosec // Required for imported Dovecot SSHA hashes only.
	"crypto/sha256"
	"crypto/sha512"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"hash"
	"strings"

	"golang.org/x/crypto/argon2"
	"golang.org/x/crypto/bcrypt"
)

// MaxVerifyBytes bounds imported login input independently of the rules for
// creating a new password. Short and non-ASCII legacy passwords are supported.
const MaxVerifyBytes = 1024

// Verify checks a supported stored hash. A mismatch returns false, nil; invalid
// input returns a fixed error containing neither the password nor stored hash.
// The caller must serialize expensive work and retain admission until it returns.
// bcrypt deliberately retains Dovecot's first-72-byte comparison semantics.
func Verify(stored string, pw []byte) (bool, error) {
	scheme, err := ValidateStored(stored)
	if err != nil {
		return false, err
	}
	if len(pw) == 0 || len(pw) > MaxVerifyBytes || bytes.IndexByte(pw, 0) >= 0 {
		return false, errors.New("password input must contain 1 to 1024 bytes without NUL")
	}
	_, body, _ := strings.Cut(stored, "}")
	switch scheme {
	case SchemeArgon2ID:
		a, err := ParseArgon2ID(stored)
		if err != nil {
			return false, err
		}
		key := argon2.IDKey(pw, a.Salt, a.Time, a.Memory, a.Threads, uint32(len(a.Key))) // #nosec G115 -- validated 16..64 bytes
		return subtle.ConstantTimeCompare(key, a.Key) == 1, nil
	case SchemeBlfCrypt:
		return bcrypt.CompareHashAndPassword([]byte(body), pw) == nil, nil
	case SchemeSHA256Crypt:
		return sha256Check(body, pw), nil
	case SchemeSHA512Crypt:
		return sha512Check(body, pw), nil
	default:
		var h hash.Hash
		switch scheme {
		case SchemeSSHA:
			h = sha1.New() //nolint:gosec // Verification of imported SSHA only.
		case SchemeSSHA256:
			h = sha256.New()
		case SchemeSSHA512:
			h = sha512.New()
		}
		encoded, _ := base64.StdEncoding.Strict().DecodeString(body) // ValidateStored checked this.
		_, _ = h.Write(pw)
		_, _ = h.Write(encoded[h.Size():])
		return subtle.ConstantTimeCompare(h.Sum(nil), encoded[:h.Size()]) == 1, nil
	}
}

// NeedsRehash reports whether a valid imported hash differs from the current
// Argon2id parameters and lengths. It never authorizes or performs a write.
func NeedsRehash(stored string) (bool, error) {
	scheme, err := ValidateStored(stored)
	if err != nil {
		return false, err
	}
	if scheme != SchemeArgon2ID {
		return true, nil
	}
	a, err := ParseArgon2ID(stored)
	if err != nil {
		return false, err
	}
	return a.Memory != argonMemory || a.Time != argonTime || a.Threads != argonThreads || len(a.Salt) != argonSalt || len(a.Key) != argonKey, nil
}
