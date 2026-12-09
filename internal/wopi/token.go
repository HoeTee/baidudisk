package wopi

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"strings"
	"time"

	"github.com/AtalayaLabs/OxiCloud/internal/contract"
)

const lifetime = 30 * time.Minute

type claims struct {
	Session  contract.Principal
	File     string
	Base     contract.VersionID
	Launch   string
	Expires  int64
	Write    bool
	Callback bool
}

func (s *Service) sign(c claims) string {
	body, _ := json.Marshal(c)
	mac := hmac.New(sha256.New, s.secret[:])
	mac.Write(body)
	return base64.RawURLEncoding.EncodeToString(body) + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func (s *Service) verify(raw, file string, callback bool) (claims, bool) {
	var c claims
	if len(raw) > 4096 {
		return c, false
	}
	data, sig, ok := strings.Cut(raw, ".")
	if !ok {
		return c, false
	}
	body, err := base64.RawURLEncoding.DecodeString(data)
	signature, sigErr := base64.RawURLEncoding.DecodeString(sig)
	if err != nil || sigErr != nil {
		return c, false
	}
	mac := hmac.New(sha256.New, s.secret[:])
	mac.Write(body)
	ok = hmac.Equal(signature, mac.Sum(nil)) && json.Unmarshal(body, &c) == nil &&
		c.File == file && c.Callback == callback && time.Now().UnixMilli() < c.Expires
	return c, ok
}
