// Package dpop verifies browser cookie-session proofs. Cookie authentication,
// CSRF and route authorization remain the responsibility of the caller.
package dpop

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"math/big"
	"strings"
	"time"
)

var encoding = base64.RawURLEncoding.Strict()

type Thumbprint [sha256.Size]byte

func ParseThumbprint(value string) (Thumbprint, error) {
	var thumbprint Thumbprint
	if !decodeFixed(value, thumbprint[:]) {
		return thumbprint, InvalidThumbprint
	}
	return thumbprint, nil
}

func (t Thumbprint) String() string { return encoding.EncodeToString(t[:]) }

type Reason string

func (r Reason) Error() string { return string(r) }

const (
	InvalidThumbprint Reason = "invalid_jkt_format"
	Malformed         Reason = "malformed_jws"
	WrongType         Reason = "wrong_typ"
	WrongAlgorithm    Reason = "wrong_alg"
	InvalidKey        Reason = "wrong_jwk"
	InvalidSignature  Reason = "signature_invalid"
	WrongMethod       Reason = "wrong_htm"
	WrongTarget       Reason = "wrong_htu"
	MissingIssuedAt   Reason = "iat_missing"
	ExpiredIssuedAt   Reason = "iat_out_of_window"
	MissingID         Reason = "jti_missing"
	KeyMismatch       Reason = "jkt_mismatch"
	MissingProof      Reason = "proof_missing_on_bound_session"
	MissingNonce      Reason = "nonce_missing"
	StaleNonce        Reason = "nonce_stale"
	ReplayDetected    Reason = "replay_detected"
)

const maxProofBytes = 4096

type Proof struct {
	thumbprint Thumbprint
	id, nonce  string
}

// Verify checks the compact ES256 JWS and the stock browser's exact method and
// target. A caller must validate the returned nonce before trusting the proof.
func Verify(compact, method, target string, now time.Time) (Proof, Reason) {
	if len(compact) > maxProofBytes || strings.ContainsAny(compact, "\r\n") {
		return Proof{}, Malformed
	}
	header, rest, ok := strings.Cut(compact, ".")
	claims, signature, signed := strings.Cut(rest, ".")
	var rawSignature [64]byte
	if !ok || !signed || !decodeFixed(signature, rawSignature[:]) {
		return Proof{}, Malformed
	}
	protected, err := decodeObject(header)
	if err != "" {
		return Proof{}, err
	}
	if protected.string("typ") != "dpop+jwt" {
		return Proof{}, WrongType
	}
	if protected.string("alg") != "ES256" || protected["crit"] != nil || protected["b64"] != nil {
		return Proof{}, WrongAlgorithm
	}
	jwk, err := readObject(protected["jwk"])
	if err != "" || jwk.string("kty") != "EC" || jwk.string("crv") != "P-256" || jwk["d"] != nil {
		return Proof{}, InvalidKey
	}
	x, y := jwk.string("x"), jwk.string("y")
	var rawX, rawY [32]byte
	if !decodeFixed(x, rawX[:]) || !decodeFixed(y, rawY[:]) {
		return Proof{}, InvalidKey
	}
	key := ecdsa.PublicKey{Curve: elliptic.P256(), X: new(big.Int).SetBytes(rawX[:]), Y: new(big.Int).SetBytes(rawY[:])}
	if !key.Curve.IsOnCurve(key.X, key.Y) {
		return Proof{}, InvalidKey
	}
	digest := sha256.Sum256([]byte(compact[:len(header)+1+len(claims)]))
	if !ecdsa.Verify(&key, digest[:], new(big.Int).SetBytes(rawSignature[:32]), new(big.Int).SetBytes(rawSignature[32:])) {
		return Proof{}, InvalidSignature
	}
	payload, err := decodeObject(claims)
	if err != "" {
		return Proof{}, err
	}
	if payload.string("htm") != method {
		return Proof{}, WrongMethod
	}
	if payload.string("htu") != target {
		return Proof{}, WrongTarget
	}
	var issuedAt *int64
	if json.Unmarshal(payload["iat"], &issuedAt) != nil || issuedAt == nil {
		return Proof{}, MissingIssuedAt
	}
	id, nonce := payload.string("jti"), payload.string("nonce")
	if id == "" || len(id) > 128 {
		return Proof{}, MissingID
	}
	if payload["nonce"] != nil && nonce == "" {
		return Proof{}, Malformed
	}
	if nonce == "" && (*issuedAt < now.Unix()-30 || *issuedAt > now.Unix()+30) {
		return Proof{}, ExpiredIssuedAt
	}
	canonical := `{"crv":"P-256","kty":"EC","x":"` + x + `","y":"` + y + `"}`
	return Proof{thumbprint: sha256.Sum256([]byte(canonical)), id: id, nonce: nonce}, ""
}

func decodeFixed(value string, out []byte) bool {
	if len(value) != encoding.EncodedLen(len(out)) || strings.ContainsAny(value, "\r\n") {
		return false
	}
	n, err := encoding.Decode(out, []byte(value))
	return err == nil && n == len(out)
}

type object map[string]json.RawMessage

func (o object) string(key string) string {
	var value string
	_ = json.Unmarshal(o[key], &value)
	return value
}

func decodeObject(encoded string) (object, Reason) {
	data, err := encoding.DecodeString(encoded)
	if err != nil {
		return nil, Malformed
	}
	return readObject(data)
}

func readObject(data []byte) (object, Reason) {
	decoder := json.NewDecoder(bytes.NewReader(data))
	if start, err := decoder.Token(); err != nil || start != json.Delim('{') {
		return nil, Malformed
	}
	out := make(object)
	for decoder.More() {
		key, err := decoder.Token()
		name, ok := key.(string)
		if err != nil || !ok || out[name] != nil {
			return nil, Malformed
		}
		var value json.RawMessage
		if decoder.Decode(&value) != nil {
			return nil, Malformed
		}
		out[name] = value
	}
	if end, err := decoder.Token(); err != nil || end != json.Delim('}') {
		return nil, Malformed
	}
	if _, err := decoder.Token(); err != io.EOF {
		return nil, Malformed
	}
	return out, ""
}
