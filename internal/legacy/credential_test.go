package legacy

import (
	"bytes"
	"encoding/base64"
	"errors"
	"fmt"
	"testing"

	"golang.org/x/crypto/argon2"
)

func phc(password string, memory, iterations, lanes uint32, salt, digest int) string {
	raw := base64.RawStdEncoding.Strict()
	s := bytes.Repeat([]byte{7}, salt)
	sum := argon2.IDKey([]byte(password), s, iterations, memory, uint8(lanes), uint32(digest))
	return fmt.Sprintf("$argon2id$v=19$m=%d,t=%d,p=%d$%s$%s", memory, iterations, lanes,
		raw.EncodeToString(s), raw.EncodeToString(sum))
}

func TestPackGoPasswordPreservesOnlyMatchingParameters(t *testing.T) {
	encoded := phc("L0-Synthetic-Password-2026!", 65536, 3, 2, 16, 32)
	packed, err := PackGoPassword(encoded, GoUserPasswordParams)
	if err != nil || len(packed) != 48 {
		t.Fatalf("pack: %v %d", err, len(packed))
	}
	hash, _ := ParseArgon2id(encoded)
	if !bytes.Equal(packed[:16], hash.Salt) || !bytes.Equal(packed[16:], hash.Digest) {
		t.Fatal("packed layout must be salt||digest")
	}
	if sum := argon2.IDKey([]byte("L0-Synthetic-Password-2026!"), packed[:16], 3, 64*1024, 2, 32); !bytes.Equal(sum, packed[16:]) {
		t.Fatal("Go verifier parameters must reproduce the digest")
	}
	ok, err := VerifyArgon2id("L0-Synthetic-Password-2026!", encoded)
	if err != nil || !ok {
		t.Fatalf("verify after refactor: %v %v", ok, err)
	}
	if ok, err := VerifyArgon2id("incorrect", encoded); err != nil || ok {
		t.Fatalf("wrong password accepted: %v %v", ok, err)
	}

	for _, incompatible := range []string{
		phc("x", 32768, 2, 1, 16, 32),
		phc("x", 65536, 3, 1, 16, 32),
		phc("x", 65536, 2, 2, 16, 32),
		phc("x", 65536, 3, 2, 8, 32),
		phc("x", 65536, 3, 2, 16, 64),
	} {
		if _, err := PackGoPassword(incompatible, GoUserPasswordParams); !errors.Is(err, ErrCredential) {
			t.Fatalf("incompatible %s accepted: %v", incompatible, err)
		}
	}
	link := phc("share-secret", 32768, 2, 1, 16, 32)
	if _, err := PackGoPassword(link, GoLinkPasswordParams); err != nil {
		t.Fatalf("link parameters: %v", err)
	}
	if _, err := PackGoPassword(link, GoUserPasswordParams); !errors.Is(err, ErrCredential) {
		t.Fatal("link hash must not pass the user verifier")
	}
}

func TestParseArgon2idRejectsMalformedHashes(t *testing.T) {
	if _, err := PackGoPassword("$argon2i$v=19$m=65536,t=3,p=2$AAAA$AAAA", GoUserPasswordParams); !errors.Is(err, ErrCredential) {
		t.Fatalf("unsupported variant: %v", err)
	}
	for _, tc := range []struct {
		in   string
		want error
	}{
		{"", ErrUnsupported}, {"$argon2id$v=18$m=65536,t=3,p=2$a$b", ErrUnsupported},
		{"$argon2id$v=19$m=65536,t=3$a$b", ErrIntegrity},
		{"$argon2id$v=19$m=65536,t=3,p=2,extra$a$b", ErrIntegrity},
		{"$argon2id$v=19$m=65536,t=3,p=17$a$b", ErrLimit},
		{"$argon2id$v=19$m=65536,t=11,p=2$a$b", ErrLimit},
		{"$argon2id$v=19$m=65536,t=3,p=2$!!!!$AAAA", ErrIntegrity},
		{"$argon2id$v=19$m=65536,t=3,p=2$AAAAAAAAAAAAAAAAAAAA$AAAA", ErrIntegrity},
		{"$argon2id$v=19$m=65536,t=3,p=2$AAAAAAAAAAAAAAAAAAAA$AAAAAAAAAAA", nil},
	} {
		_, err := ParseArgon2id(tc.in)
		if tc.want == nil {
			if err != nil {
				t.Fatalf("%q: %v", tc.in, err)
			}
			continue
		}
		if !errors.Is(err, tc.want) {
			t.Fatalf("%q: got %v want %v", tc.in, err, tc.want)
		}
	}
	if _, err := VerifyArgon2id(string(bytes.Repeat([]byte("x"), 4097)),
		phc("x", 65536, 3, 2, 16, 32)); !errors.Is(err, ErrLimit) {
		t.Fatalf("over-long password: %v", err)
	}
}

func TestImportCredentialNeverWeakensAnAccount(t *testing.T) {
	id := "6f1c2a3e-0000-4000-8000-000000000001"
	preserved := phc("kept", 65536, 3, 2, 16, 32)
	got := ImportCredential(&preserved, false, id)
	if got.Status != CredentialPreserved || got.ForceChange || len(got.Password) != 48 {
		t.Fatalf("preserved: %+v", got)
	}
	incompatible := phc("other-params", 32768, 2, 1, 16, 32)
	got = ImportCredential(&incompatible, false, id)
	if got.Status != CredentialResetNeeded || !got.ForceChange || len(got.Password) != 48 {
		t.Fatalf("incompatible: %+v", got)
	}
	malformed := "not-a-phc-string"
	if got := ImportCredential(&malformed, false, id); got.Status != CredentialResetNeeded || !got.ForceChange {
		t.Fatalf("malformed: %+v", got)
	}
	got = ImportCredential(nil, false, id)
	if got.Status != CredentialResetNeeded || !got.ForceChange {
		t.Fatalf("opaque or absent hash: %+v", got)
	}
	external := ImportCredential(&preserved, true, id)
	if external.Status != CredentialExternal || external.ForceChange {
		t.Fatalf("external: %+v", external)
	}
	placeholder := PlaceholderPassword(id)
	if len(placeholder) != 48 || !bytes.Equal(placeholder, PlaceholderPassword(id)) {
		t.Fatal("placeholder must be deterministic and 48 bytes")
	}
	if bytes.Equal(placeholder, PlaceholderPassword("6f1c2a3e-0000-4000-8000-000000000002")) {
		t.Fatal("placeholder must be bound to the account")
	}
	for _, c := range []Credential{ImportCredential(&incompatible, false, id), external} {
		if sum := argon2.IDKey([]byte(""), c.Password[:16], 3, 64*1024, 2, 32); bytes.Equal(sum, c.Password[16:]) {
			t.Fatal("empty password matched a placeholder")
		}
	}
}
