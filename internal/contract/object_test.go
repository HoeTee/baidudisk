package contract

import (
	"crypto/sha256"
	"encoding/json"
	"strings"
	"testing"
)

func TestSHA256WireEncoding(t *testing.T) {
	const canonical = "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad"
	var digest SHA256
	if err := json.Unmarshal([]byte(`"`+canonical+`"`), &digest); err != nil {
		t.Fatal(err)
	}
	if digest != SHA256(sha256.Sum256([]byte("abc"))) {
		t.Fatal("decoded SHA-256 differs from SHA-256 of abc")
	}
	wire, err := json.Marshal(digest)
	if err != nil || string(wire) != `"`+canonical+`"` {
		t.Fatalf("SHA-256 JSON = %s, %v", wire, err)
	}
	for _, invalid := range []string{strings.ToUpper(canonical), canonical + " ", "0x" + canonical, canonical[1:]} {
		if err := digest.UnmarshalText([]byte(invalid)); err == nil {
			t.Errorf("accepted noncanonical digest %q", invalid)
		}
	}
}
