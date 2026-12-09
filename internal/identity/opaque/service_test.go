package opaque

import (
	"bytes"
	"errors"
	"testing"
	"time"

	pake "github.com/bytemare/opaque"
)

func TestExpiredLoginConsumesState(t *testing.T) {
	server, err := pake.NewServer(nil)
	if err != nil {
		t.Fatal(err)
	}
	mac := bytes.Repeat([]byte{1}, 64)
	s := &Service{
		config: Config{Mode: Migrate},
		server: server,
		exchanges: map[string]exchange{
			"expired": {
				envelope: Envelope{User: "expired_user"},
				mac:      mac,
				expires:  time.Now().Add(-time.Second),
			},
		},
	}
	// Even a matching KE3 cannot reach the issuer once the exchange has expired.
	if _, err := s.LoginFinish(t.Context(), "expired", bytes.Clone(mac), nil); !errors.Is(err, ErrCredentials) {
		t.Fatal("expired login did not fail with invalid credentials")
	}
	if _, ok := s.exchanges["expired"]; ok {
		t.Fatal("expired login remained available to retry")
	}
}
