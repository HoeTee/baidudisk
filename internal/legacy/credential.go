package legacy

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"

	"golang.org/x/crypto/argon2"
)

// Credential outcomes recorded by the importer report.
const (
	CredentialPreserved   = "preserved"
	CredentialResetNeeded = "reset_required"
	CredentialExternal    = "external"
)

// Argon2Params are the PHC cost parameters of one password hash.
type Argon2Params struct {
	Memory     uint32
	Iterations uint32
	Lanes      uint32
}

// GoUserPasswordParams match internal/postgres/core.HashPassword: the
// oxi_go.users column is 16 salt bytes followed by a 32-byte Argon2id digest.
var GoUserPasswordParams = Argon2Params{Memory: 64 * 1024, Iterations: 3, Lanes: 2}

// GoLinkPasswordParams match internal/postgres/sharing.passwordHash, the
// verifier behind oxi_go.public_links.password_hash.
var GoLinkPasswordParams = Argon2Params{Memory: 32 * 1024, Iterations: 2, Lanes: 1}

// ErrCredential marks a legacy hash that cannot be carried over verbatim.
var ErrCredential = errors.New("legacy credential cannot be preserved")

// Argon2idHash is one parsed PHC string.
type Argon2idHash struct {
	Params Argon2Params
	Salt   []byte
	Digest []byte
}

// Credential is the oxi_go.users password column plus its provenance.
type Credential struct {
	Password []byte
	Status   string
	// ForceChange asks the user to set a new password at next login.
	ForceChange bool
}

func VerifyArgon2id(password, encoded string) (bool, error) {
	hash, err := ParseArgon2id(encoded)
	if err != nil {
		return false, err
	}
	if len(password) > 4096 {
		return false, ErrLimit
	}
	actual := argon2.IDKey([]byte(password), hash.Salt, hash.Params.Iterations, hash.Params.Memory,
		uint8(hash.Params.Lanes), uint32(len(hash.Digest)))
	defer clear(actual)
	return subtle.ConstantTimeCompare(actual, hash.Digest) == 1, nil
}

// ParseArgon2id accepts a strict PHC argon2id v19 string and rejects any cost
// the verifier would refuse to compute.
func ParseArgon2id(encoded string) (Argon2idHash, error) {
	fields := strings.Split(encoded, "$")
	if len(fields) != 6 || fields[0] != "" || fields[1] != "argon2id" || fields[2] != "v=19" {
		return Argon2idHash{}, ErrUnsupported
	}
	var hash Argon2idHash
	p := &hash.Params
	if n, err := fmt.Sscanf(fields[3], "m=%d,t=%d,p=%d", &p.Memory, &p.Iterations, &p.Lanes); err != nil || n != 3 ||
		fmt.Sprintf("m=%d,t=%d,p=%d", p.Memory, p.Iterations, p.Lanes) != fields[3] {
		return Argon2idHash{}, ErrIntegrity
	}
	if p.Lanes == 0 || p.Lanes > 16 || p.Memory < 8*p.Lanes || p.Memory > 256*1024 ||
		p.Iterations == 0 || p.Iterations > 10 {
		return Argon2idHash{}, ErrLimit
	}
	encoding := base64.RawStdEncoding.Strict()
	if len(fields[4]) > 88 || len(fields[5]) > 88 {
		return Argon2idHash{}, ErrLimit
	}
	var saltErr, digestErr error
	hash.Salt, saltErr = encoding.DecodeString(fields[4])
	hash.Digest, digestErr = encoding.DecodeString(fields[5])
	if saltErr != nil || digestErr != nil || len(hash.Salt) < 8 || len(hash.Salt) > 64 ||
		len(hash.Digest) < 4 || len(hash.Digest) > 64 {
		return Argon2idHash{}, ErrIntegrity
	}
	return hash, nil
}

// PackGoPassword converts a PHC string into the salt||digest column layout
// without re-hashing, and only when every parameter matches the target
// verifier. Anything else wraps ErrCredential and must never be weakened.
func PackGoPassword(encoded string, params Argon2Params) ([]byte, error) {
	hash, err := ParseArgon2id(encoded)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrCredential, err)
	}
	if hash.Params != params || len(hash.Salt) != 16 || len(hash.Digest) != 32 {
		return nil, fmt.Errorf("%w: m=%d,t=%d,p=%d salt=%d digest=%d", ErrCredential,
			hash.Params.Memory, hash.Params.Iterations, hash.Params.Lanes, len(hash.Salt), len(hash.Digest))
	}
	return append(append(make([]byte, 0, 48), hash.Salt...), hash.Digest...), nil
}

// PlaceholderPassword derives a 48-byte credential from public data only. No
// password is ever known for it: signing in would need a preimage of the
// Argon2id digest, so the value cannot admit anyone. It is deterministic, so
// a repeated import writes identical bytes.
func PlaceholderPassword(userID string) []byte {
	salt := sha256.Sum256([]byte("oxicloud-legacy-import/credential-placeholder/v1\x00" + userID))
	digest := sha256.Sum256(append(salt[:], "digest"...))
	return append(salt[:16], digest[:]...)
}

// ImportCredential maps one legacy account to the Go column. Only a hash whose
// parameters equal the user verifier survives; the rest is replaced by the
// placeholder and flagged so the report shows what was not preserved.
func ImportCredential(phc *string, external bool, userID string) Credential {
	if external {
		return Credential{Password: PlaceholderPassword(userID), Status: CredentialExternal}
	}
	if phc != nil {
		if packed, err := PackGoPassword(*phc, GoUserPasswordParams); err == nil {
			return Credential{Password: packed, Status: CredentialPreserved}
		}
	}
	return Credential{Password: PlaceholderPassword(userID), Status: CredentialResetNeeded, ForceChange: true}
}
