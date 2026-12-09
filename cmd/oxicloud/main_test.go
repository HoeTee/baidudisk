package main

import (
	"testing"
)

// The default refusal predates the opt-in switch and existing security tests
// match it verbatim, so its text is a contract.
const sharingRefusal = "public sharing requires OXICLOUD_PUBLIC_ORIGIN outside loopback"

func TestPublicSharingOriginGate(t *testing.T) {
	for _, tc := range []struct {
		name, origin, host string
		allow              bool
		refused            bool
	}{
		{"loopback needs no origin", "", "127.0.0.1", false, false},
		{"IPv6 loopback needs no origin", "", "::1", false, false},
		{"an https origin covers any bind", "https://cloud.example.com", "0.0.0.0", false, false},
		{"a Docker bind is refused by default", "", "0.0.0.0", false, true},
		{"a hostname bind is refused by default", "", "oxicloud", false, true},
		{"the explicit opt-in admits a Docker bind", "", "0.0.0.0", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := publicSharingOriginGate(tc.origin, tc.host, tc.allow)
			switch {
			case !tc.refused && err != nil:
				t.Fatalf("refused: %v", err)
			case tc.refused && (err == nil || err.Error() != sharingRefusal):
				t.Fatalf("refusal = %v, want %q", err, sharingRefusal)
			}
		})
	}
}

func TestReadConfigAllowInsecureSharing(t *testing.T) {
	// Keep the switch's default independent of the developer's shell.
	for _, key := range []string{
		"OXICLOUD_PUBLIC_ORIGIN", "OXICLOUD_ALLOW_INSECURE_SHARING", "OXICLOUD_ENABLE_FILE_SHARING",
		"OXICLOUD_WOPI_EDITOR_ORIGIN", "OXICLOUD_WOPI_CALLBACK_ORIGIN", "OXICLOUD_METRICS_ADDRESS",
	} {
		t.Setenv(key, "")
	}
	t.Setenv("DATABASE_URL", "postgres://oxicloud@postgres/oxicloud")
	t.Setenv("OXICLOUD_JWT_SECRET", "test-secret")
	for _, tc := range []struct {
		raw     string
		allowed bool
		invalid bool
	}{
		{raw: "", allowed: false},
		{raw: "false", allowed: false},
		{raw: "true", allowed: true},
		{raw: "1", allowed: true},
		{raw: "yes", invalid: true},
	} {
		t.Setenv("OXICLOUD_ALLOW_INSECURE_SHARING", tc.raw)
		cfg, err := readConfig()
		switch {
		case tc.invalid:
			if err == nil || err.Error() != "invalid OXICLOUD_ALLOW_INSECURE_SHARING" {
				t.Fatalf("raw %q: err = %v, want the invalid-flag error", tc.raw, err)
			}
		case err != nil:
			t.Fatalf("raw %q: %v", tc.raw, err)
		case cfg.allowInsecureSharing != tc.allowed:
			t.Fatalf("raw %q: allowInsecureSharing = %v, want %v", tc.raw, cfg.allowInsecureSharing, tc.allowed)
		}
	}

	// The switch only lifts the origin requirement; sharing itself stays a
	// separate flag with its own default.
	t.Setenv("OXICLOUD_ALLOW_INSECURE_SHARING", "true")
	cfg, err := readConfig()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.publicShares {
		t.Fatal("OXICLOUD_ALLOW_INSECURE_SHARING turned public sharing on by itself")
	}
	if err := publicSharingOriginGate(cfg.origin, "0.0.0.0", cfg.allowInsecureSharing); err != nil {
		t.Fatalf("opted-in Docker bind was refused: %v", err)
	}
	if err := publicSharingOriginGate(cfg.origin, "0.0.0.0", false); err == nil || err.Error() != sharingRefusal {
		t.Fatalf("default Docker bind was not refused: %v", err)
	}
}
