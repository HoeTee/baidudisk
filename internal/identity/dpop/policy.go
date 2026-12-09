package dpop

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/AtalayaLabs/OxiCloud/internal/contract"
)

type Mode string

const (
	Off           Mode = "off"
	Opportunistic Mode = "opportunistic"
	Required      Mode = "required"
)

type Route uint8

const (
	Excluded       Route = iota
	BrowserSession       // Access cookie, including protected password recovery and ticket minting.
	BrowserRefresh       // Refresh cookie, including logout in the Go cookie flow.
)

const (
	nonceRotation = 2 * time.Minute
	nonceLifetime = 5 * time.Minute
	NonceCookie   = "oxicloud_dpop_nonce"
	nonceHeader   = "DPoP-Nonce"
)

var ErrAlreadyBound = errors.New("session already bound")

type Gate struct {
	mode   Mode
	origin string
	key    [32]byte
}

// New takes the trusted browser origin in its serialized form and a dedicated
// nonce key. All instances accepting the same cookies must share that key.
func New(mode Mode, origin string, key [32]byte) (Gate, error) {
	if mode == Off || mode == "" {
		return Gate{}, nil
	}
	if mode != Opportunistic && mode != Required {
		return Gate{}, errors.New("invalid DPoP mode")
	}
	u, err := url.Parse(origin)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil ||
		origin != "https://"+u.Host || u.Host != strings.ToLower(u.Host) || u.Port() == "443" || key == [32]byte{} {
		return Gate{}, errors.New("DPoP requires a canonical HTTPS public origin and a dedicated nonce key")
	}
	return Gate{mode: mode, origin: origin, key: key}, nil
}

func (g Gate) Enabled(route Route) bool {
	return g.mode != "" && (route == BrowserSession || route == BrowserRefresh)
}

// Consume atomically records a proof identity until the supplied deadline.
// It returns false if the proof identity was already recorded.
type Consume func(context.Context, [32]byte, time.Time) (bool, error)

type Decision struct {
	Reason Reason
	Nonce  string
}

// Check runs after cookie authentication and the existing CSRF checks with the
// session binding and replay writer from the same live-session transaction.
func (g Gate) Check(r *http.Request, route Route, p contract.Principal, bound *Thumbprint, consume Consume, now time.Time) (Decision, error) {
	if !g.Enabled(route) {
		return Decision{}, nil
	}
	if route == BrowserRefresh && bound == nil {
		return Decision{}, nil
	}
	decision := Decision{Nonce: g.currentNonce(now)}
	headers := r.Header.Values("DPoP")
	switch len(headers) {
	case 0:
		if bound != nil && g.mode == Required {
			decision.Reason = MissingProof
		} else if bound != nil {
			audit(r, p, "dpop.header_missing_but_session_bound", MissingProof)
		}
	case 1:
		proof, reason := Verify(headers[0], r.Method, g.origin+r.URL.EscapedPath(), now)
		switch {
		case reason != "":
			decision.Reason = reason
		case bound != nil && !hmac.Equal(bound[:], proof.thumbprint[:]):
			decision.Reason = KeyMismatch
		case proof.nonce == "":
			decision.Reason = MissingNonce
		case !g.validNonce(proof.nonce, now):
			decision.Reason = StaleNonce
		default:
			id := sha256.New()
			id.Write(proof.thumbprint[:])
			id.Write([]byte(proof.id))
			accepted, err := consume(r.Context(), [32]byte(id.Sum(nil)), now.Add(nonceLifetime))
			if err != nil {
				return Decision{}, err
			}
			if !accepted {
				decision.Reason = ReplayDetected
			}
		}
	default:
		decision.Reason = Malformed
	}
	if decision.Reason != "" {
		event := "dpop.verify_failed"
		if decision.Reason == MissingProof {
			event = "dpop.proof_missing"
		} else if decision.Reason == MissingNonce {
			event = "dpop.nonce_challenged"
		}
		audit(r, p, event, decision.Reason)
	}
	return decision, nil
}

func audit(r *http.Request, p contract.Principal, event string, reason Reason) {
	slog.Info("browser session DPoP decision", "target", "audit", "event", event, "reason", reason,
		"caller_id", p.UserID, "session_id", p.SessionID, "method", r.Method, "route", r.Pattern)
}

// Apply stamps the nonce and writes the stock error envelope on rejection.
// Call before writing the response. A false result means stop dispatch.
func (d Decision) Apply(w http.ResponseWriter) bool {
	if d.Nonce != "" {
		w.Header().Set(nonceHeader, d.Nonce)
	}
	if d.Reason == "" {
		return true
	}
	auth := `DPoP error="invalid_dpop_proof"`
	message := "DPoP proof verification failed"
	switch d.Reason {
	case MissingProof, MissingNonce, StaleNonce:
		auth = `DPoP error="use_dpop_nonce"`
		message = "DPoP nonce required"
	}
	w.Header().Set("WWW-Authenticate", auth)
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusUnauthorized)
	_ = json.NewEncoder(w).Encode(map[string]string{"error_type": "DpopVerificationFailed", "message": message})
	return false
}

// LoginNonceCookie seeds the stock page signer after any successful browser
// login. The page consumes and clears it. The worker uses its own challenge.
func (g Gate) LoginNonceCookie(now time.Time) *http.Cookie {
	if !g.Enabled(BrowserSession) {
		return nil
	}
	return &http.Cookie{Name: NonceCookie, Value: g.currentNonce(now), Path: "/", Secure: true,
		SameSite: http.SameSiteStrictMode, MaxAge: 60}
}

func (g Gate) currentNonce(now time.Time) string { return g.nonce(now.Truncate(nonceRotation)) }

func (g Gate) nonce(issued time.Time) string {
	var raw [32]byte
	binary.BigEndian.PutUint64(raw[:8], uint64(issued.Unix()))
	mac := hmac.New(sha256.New, g.key[:])
	mac.Write([]byte("oxicloud-dpop-nonce-v1:" + g.origin))
	mac.Write(raw[:8])
	copy(raw[8:], mac.Sum(nil))
	return encoding.EncodeToString(raw[:])
}

func (g Gate) validNonce(value string, now time.Time) bool {
	var raw [32]byte
	if !decodeFixed(value, raw[:]) {
		return false
	}
	issued := time.Unix(int64(binary.BigEndian.Uint64(raw[:8])), 0)
	return !now.Before(issued) && now.Before(issued.Add(nonceLifetime)) && hmac.Equal([]byte(value), []byte(g.nonce(issued)))
}
