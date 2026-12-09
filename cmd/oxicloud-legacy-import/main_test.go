package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/AtalayaLabs/OxiCloud/internal/postgres"
	"github.com/AtalayaLabs/OxiCloud/internal/postgres/legacy/legacytest"
	"github.com/AtalayaLabs/OxiCloud/internal/postgres/migrations"
)

func TestParseFlagsRequiresEveryInput(t *testing.T) {
	full := []string{"-legacy-objects", "a", "-spool", "b", "-target-objects", "c", "-target-staging", "d",
		"-target-archives", "e", "-snapshot", "s"}
	cfg, err := parseFlags(full)
	if err != nil || cfg.ledger != defaultLedger || cfg.verifyOnly {
		t.Fatalf("defaults: %v %+v", err, cfg)
	}
	cfg, err = parseFlags(append(full, "-ledger", strings.Repeat("ab", 32), "-verify-only", "-report", "r.json"))
	if err != nil || cfg.ledger != strings.Repeat("ab", 32) || !cfg.verifyOnly || cfg.report != "r.json" {
		t.Fatalf("explicit ledger: %v %+v", err, cfg)
	}
	for _, tc := range []struct {
		name string
		args []string
	}{
		{"missing snapshot", []string{"-legacy-objects", "a", "-spool", "b", "-target-objects", "c", "-target-staging", "d", "-target-archives", "e"}},
		{"missing spool", []string{"-legacy-objects", "a", "-target-objects", "c", "-target-staging", "d", "-target-archives", "e", "-snapshot", "s"}},
		{"short ledger", append(append([]string{}, full[:len(full)-0]...), "-ledger", "abc")},
		{"upper ledger", append(append([]string{}, full...), "-ledger", strings.ToUpper(strings.Repeat("ab", 32)))},
		{"positional", append(append([]string{}, full...), "extra")},
		{"unknown flag", append(append([]string{}, full...), "-objects", "x")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := parseFlags(tc.args); err == nil {
				t.Fatalf("accepted %v", tc.args)
			}
		})
	}
}

func TestParseKeys(t *testing.T) {
	key := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{1}, 32))
	if _, err := parseKeys("none"); err != nil {
		t.Fatal(err)
	}
	keys, err := parseKeys(key + ",none")
	if err != nil || len(keys) != 2 || keys[1] != nil || !bytes.Equal(keys[0], bytes.Repeat([]byte{1}, 32)) {
		t.Fatalf("keyring: %v %v", err, keys)
	}
	for _, bad := range []string{"not base64!", base64.StdEncoding.EncodeToString([]byte("short")), key + "," + key + ","} {
		if _, err := parseKeys(bad); err == nil {
			t.Fatalf("accepted %q", bad)
		}
	}
	if keys, err := parseKeys(""); err != nil || keys != nil {
		t.Fatalf("empty keyring: %v %v", err, keys)
	}
}

func TestResolveDirectoriesRejectsOverlappingTrees(t *testing.T) {
	base := t.TempDir()
	legacyDir, spoolDir, objects, staging, archives := filepath.Join(base, "legacy"), filepath.Join(base, "spool"),
		filepath.Join(base, "objects"), filepath.Join(base, "staging"), filepath.Join(base, "archives")
	for _, dir := range []string{legacyDir, spoolDir, objects, staging, archives} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	cfg := config{legacyObjects: legacyDir, spool: spoolDir, targetObjects: objects, targetStaging: staging,
		targetArchives: archives, snapshot: "s"}
	if _, err := resolveDirectories(cfg); err != nil {
		t.Fatalf("disjoint trees: %v", err)
	}
	nestedDir := filepath.Join(legacyDir, ".blobs")
	if err := os.MkdirAll(nestedDir, 0700); err != nil {
		t.Fatal(err)
	}
	cfg.spool = nestedDir
	if _, err := resolveDirectories(cfg); err == nil || !strings.Contains(err.Error(), "disjoint") {
		t.Fatalf("spool inside the legacy tree accepted: %v", err)
	}
	cfg.spool = spoolDir
	cfg.targetObjects = legacyDir
	if _, err := resolveDirectories(cfg); err == nil {
		t.Fatal("target objects on the legacy tree accepted")
	}
	cfg.targetObjects = filepath.Join(base, "missing")
	if _, err := resolveDirectories(cfg); err == nil {
		t.Fatal("a missing target directory was accepted")
	}
	cfg.targetObjects = objects
	cfg.snapshot = ""
	if _, err := parseFlags([]string{"-legacy-objects", legacyDir, "-spool", spoolDir, "-target-objects", objects,
		"-target-staging", staging, "-target-archives", archives}); err == nil {
		t.Fatal("missing -snapshot accepted")
	}
}

func TestRunRejectsMissingInputsBeforeTouchingAnything(t *testing.T) {
	var stdout, stderr bytes.Buffer
	code := run([]string{"-legacy-objects", "a"}, func(string) string { return "" }, &stdout, &stderr)
	if code != 2 || stdout.Len() != 0 {
		t.Fatalf("bad flags: %d %q", code, stdout.String())
	}
	base := t.TempDir()
	dirs := make([]string, 5)
	for i := range dirs {
		dirs[i] = filepath.Join(base, string(rune('a'+i)))
		if err := os.MkdirAll(dirs[i], 0700); err != nil {
			t.Fatal(err)
		}
	}
	args := []string{"-legacy-objects", dirs[0], "-spool", dirs[1], "-target-objects", dirs[2], "-target-staging", dirs[3],
		"-target-archives", dirs[4], "-snapshot", "s"}
	stdout.Reset()
	stderr.Reset()
	code = run(args, func(string) string { return "" }, &stdout, &stderr)
	if code != 1 || !strings.Contains(stderr.String(), "OXICLOUD_LEGACY_DSN") {
		t.Fatalf("missing DSNs: %d %s", code, stderr.String())
	}
	var failed struct {
		Report struct {
			Status string   `json:"status"`
			Errors []string `json:"errors"`
		} `json:"report"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &failed); err != nil || failed.Report.Status != "failed" || len(failed.Report.Errors) == 0 {
		t.Fatalf("failure report: %v %s", err, stdout.String())
	}
	env := map[string]string{"OXICLOUD_LEGACY_DSN": "x", "OXICLOUD_TARGET_DSN": "y", "OXICLOUD_LEGACY_KEYS": "nope"}
	stdout.Reset()
	if code = run(args, func(k string) string { return env[k] }, &stdout, &stderr); code != 1 {
		t.Fatalf("bad key accepted: %d", code)
	}
	env["OXICLOUD_LEGACY_KEYS"] = ""
	env["OXICLOUD_LEGACY_DSN"] = "postgres://invalid user@/nope"
	stdout.Reset()
	if code = run(args, func(k string) string { return env[k] }, &stdout, &stderr); code != 1 {
		t.Fatalf("unreachable legacy database accepted: %d %s", code, stdout.String())
	}
}

func TestRunImportsAndVerifies(t *testing.T) {
	fixture := legacytest.Build(t)
	target := fixture.TargetDatabase(t)
	t.Cleanup(func() { legacytest.DropDatabase(t, fixture.AdminDSN, target[strings.LastIndex(target, "/")+1:]) })
	objects, staging, archives, reportPath := t.TempDir(), t.TempDir(), t.TempDir(), filepath.Join(t.TempDir(), "report.json")
	env := map[string]string{"OXICLOUD_LEGACY_DSN": fixture.LegacyDSN, "OXICLOUD_TARGET_DSN": target,
		"OXICLOUD_LEGACY_KEYS": base64.StdEncoding.EncodeToString(fixture.Keys[0])}
	getenv := func(k string) string { return env[k] }
	args := []string{"-legacy-objects", fixture.Objects, "-spool", fixture.Spool, "-target-objects", objects,
		"-target-staging", staging, "-target-archives", archives, "-snapshot", fixture.Snapshot, "-ledger", fixture.Ledger}
	execute := func(extra ...string) (int, []byte) {
		var stdout, stderr bytes.Buffer
		code := run(append(append([]string{}, args...), extra...), getenv, &stdout, &stderr)
		if code != 0 {
			t.Logf("stderr: %s", stderr.String())
		}
		return code, stdout.Bytes()
	}
	type summary struct {
		Report struct {
			Status string            `json:"status"`
			Mode   string            `json:"mode"`
			Schema int               `json:"schema_version"`
			Files  []json.RawMessage `json:"files"`
			Counts struct {
				Users, Drives, Nodes, Versions, Objects, Grants, PublicLinks int
			} `json:"counts"`
			Errors []string `json:"errors"`
		} `json:"report"`
	}
	var first summary
	code, out := execute("-report", reportPath)
	if err := json.Unmarshal(out, &first); err != nil || code != 0 || first.Report.Status != "ok" || first.Report.Mode != "import" ||
		first.Report.Schema != 13 || first.Report.Counts.Users != 8 || first.Report.Counts.Objects != 8 {
		t.Fatalf("import: %d %v %s", code, err, out)
	}
	if _, err := os.Stat(reportPath); err != nil {
		t.Fatalf("report file: %v", err)
	}
	// A privileged legacy login, a wrong key and a spool inside the legacy
	// tree each stop before a row is written.
	env["OXICLOUD_LEGACY_DSN"] = fixture.AdminDSN
	if code, _ := execute(); code != 1 {
		t.Fatalf("privileged login exit %d", code)
	}
	env["OXICLOUD_LEGACY_DSN"] = fixture.LegacyDSN
	env["OXICLOUD_LEGACY_KEYS"] = base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{9}, 32))
	if code, _ := execute(); code != 1 {
		t.Fatalf("wrong key exit %d", code)
	}
	env["OXICLOUD_LEGACY_KEYS"] = base64.StdEncoding.EncodeToString(fixture.Keys[0])
	nestedSpool := filepath.Join(fixture.Objects, "spool")
	if err := os.Mkdir(nestedSpool, 0700); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	overlapping := append(append([]string{}, args...), "-spool", nestedSpool)
	if code := run(overlapping, getenv, &stdout, &stderr); code != 1 || !strings.Contains(stderr.String(), "disjoint") {
		t.Fatalf("overlapping spool: %d %s", code, stderr.String())
	}
	var second summary
	code, out = execute()
	if err := json.Unmarshal(out, &second); err != nil || code != 0 || second.Report.Counts != first.Report.Counts {
		t.Fatalf("re-run: %d %v %+v vs %+v", code, err, second.Report.Counts, first.Report.Counts)
	}
	var verified summary
	code, out = execute("-verify-only")
	if err := json.Unmarshal(out, &verified); err != nil || code != 0 || verified.Report.Mode != "verify" ||
		verified.Report.Counts != first.Report.Counts {
		t.Fatalf("verify-only: %d %v %s", code, err, out)
	}
	// The installation row binds the server to the directories as given.
	pool, err := postgres.Open(t.Context(), target)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if err := migrations.Ready(t.Context(), pool, migrations.Paths{Objects: objects, Staging: staging, Archives: archives}); err != nil {
		t.Fatalf("server readiness against the imported installation: %v", err)
	}
	if entries, _ := os.ReadDir(fixture.Spool); len(entries) != 0 {
		t.Fatalf("spool retained %d entries", len(entries))
	}
}
