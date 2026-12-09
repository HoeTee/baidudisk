// Command oxicloud-legacy-import copies a quiesced Rust OxiCloud snapshot
// into a fresh Go catalog. The legacy database is opened read-only behind
// the pinned snapshot identity and ledger; the target is written in one
// transaction that commits only after the built-in verifier accepts it.
package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"time"

	"github.com/AtalayaLabs/OxiCloud/internal/legacy"
	"github.com/AtalayaLabs/OxiCloud/internal/objectstore"
	"github.com/AtalayaLabs/OxiCloud/internal/postgres"
	catalog "github.com/AtalayaLabs/OxiCloud/internal/postgres/legacy"
	"github.com/AtalayaLabs/OxiCloud/internal/postgres/migrations"
)

// defaultLedger is the SQLx ledger digest of the pinned Rust L0 image.
const defaultLedger = "316cf02f4c631d0986ebd77cadab9e8bafd09a77bd4cff2fdca9c759892b2df6"

var sourceSHA = "development"

type config struct {
	legacyObjects  string
	spool          string
	targetObjects  string
	targetStaging  string
	targetArchives string
	snapshot       string
	ledger         string
	report         string
	verifyOnly     bool
}

type output struct {
	SourceSHA string          `json:"source_sha"`
	Report    *catalog.Report `json:"report"`
}

func main() {
	os.Exit(run(os.Args[1:], os.Getenv, os.Stdout, os.Stderr))
}

// run returns the process exit status so tests can drive it without a
// subprocess.
func run(args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	cfg, err := parseFlags(args)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	started := time.Now()
	emit := func(report *catalog.Report, err error) int {
		if report == nil {
			report = &catalog.Report{Status: "failed", Mode: mode(cfg), StartedAt: started, Errors: []string{}}
		}
		if err != nil {
			report.Status = "failed"
			report.Errors = append(report.Errors, err.Error())
			report.DurationMS = time.Since(started).Milliseconds()
		}
		data, encodeErr := json.MarshalIndent(output{SourceSHA: sourceSHA, Report: report}, "", "  ")
		if encodeErr != nil {
			fmt.Fprintln(stderr, encodeErr)
			return 1
		}
		if cfg.report != "" {
			if writeErr := os.WriteFile(cfg.report, append(data, '\n'), 0600); writeErr != nil && err == nil {
				err = writeErr
			}
		}
		fmt.Fprintln(stdout, string(data))
		if err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		return 0
	}
	dirs, err := resolveDirectories(cfg)
	if err != nil {
		return emit(nil, err)
	}
	legacyDSN, targetDSN := getenv("OXICLOUD_LEGACY_DSN"), getenv("OXICLOUD_TARGET_DSN")
	if legacyDSN == "" || targetDSN == "" {
		return emit(nil, errors.New("require OXICLOUD_LEGACY_DSN and OXICLOUD_TARGET_DSN"))
	}
	keys, err := parseKeys(getenv("OXICLOUD_LEGACY_KEYS"))
	if err != nil {
		return emit(nil, err)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()

	root, err := os.OpenRoot(dirs.legacyObjects)
	if err != nil {
		return emit(nil, err)
	}
	defer root.Close()
	snapshot, closeSnapshot, err := catalog.Open(ctx, legacyDSN, cfg.snapshot, cfg.ledger)
	if err != nil {
		return emit(nil, err)
	}
	defer func() { _ = closeSnapshot() }()
	pool, err := postgres.Open(ctx, targetDSN)
	if err != nil {
		return emit(&catalog.Report{Status: "failed", Mode: mode(cfg), StartedAt: started, Source: snapshot.Proof, Errors: []string{}}, err)
	}
	defer pool.Close()
	paths := migrations.Paths{Objects: cfg.targetObjects, Staging: cfg.targetStaging, Archives: cfg.targetArchives}
	apply := migrations.Apply
	if cfg.verifyOnly {
		apply = migrations.Ready
	}
	if err := apply(ctx, pool, paths); err != nil {
		return emit(&catalog.Report{Status: "failed", Mode: mode(cfg), StartedAt: started, Source: snapshot.Proof, Errors: []string{}}, err)
	}
	store, err := objectstore.New(dirs.targetObjects)
	if err != nil {
		return emit(&catalog.Report{Status: "failed", Mode: mode(cfg), StartedAt: started, Source: snapshot.Proof, Errors: []string{}}, err)
	}
	defer store.Close()
	opts := catalog.ImportOptions{Root: root, SpoolDir: dirs.spool, Keys: keys, Objects: store}
	var report *catalog.Report
	if cfg.verifyOnly {
		report, err = catalog.VerifyOnly(ctx, pool, snapshot, opts)
	} else {
		report, err = catalog.Import(ctx, pool, snapshot, opts)
	}
	if err == nil {
		err = spoolEmpty(dirs.spool)
	}
	return emit(report, err)
}

func mode(cfg config) string {
	if cfg.verifyOnly {
		return "verify"
	}
	return "import"
}

func parseFlags(args []string) (config, error) {
	var cfg config
	flags := flag.NewFlagSet("oxicloud-legacy-import", flag.ContinueOnError)
	flags.StringVar(&cfg.legacyObjects, "legacy-objects", "", "read-only legacy .blobs root")
	flags.StringVar(&cfg.spool, "spool", "", "private writable spool directory, disjoint from both object trees")
	flags.StringVar(&cfg.targetObjects, "target-objects", "", "target local-v1 object directory")
	flags.StringVar(&cfg.targetStaging, "target-staging", "", "target staging directory")
	flags.StringVar(&cfg.targetArchives, "target-archives", "", "target archive directory")
	flags.StringVar(&cfg.snapshot, "snapshot", "", "expected legacy database comment identity")
	flags.StringVar(&cfg.ledger, "ledger", defaultLedger, "expected SQLx ledger SHA-256")
	flags.StringVar(&cfg.report, "report", "", "also write the JSON report to this path")
	flags.BoolVar(&cfg.verifyOnly, "verify-only", false, "reconcile an imported target without writing")
	flags.SetOutput(io.Discard)
	if err := flags.Parse(args); err != nil {
		return cfg, errors.New("invalid arguments")
	}
	if flags.NArg() != 0 {
		return cfg, errors.New("unexpected positional arguments")
	}
	for name, value := range map[string]string{"-legacy-objects": cfg.legacyObjects, "-spool": cfg.spool,
		"-target-objects": cfg.targetObjects, "-target-staging": cfg.targetStaging, "-target-archives": cfg.targetArchives,
		"-snapshot": cfg.snapshot} {
		if value == "" {
			return cfg, fmt.Errorf("require %s", name)
		}
	}
	if len(cfg.ledger) != 64 || strings.ToLower(cfg.ledger) != cfg.ledger {
		return cfg, errors.New("-ledger must be a lowercase SHA-256 digest")
	}
	return cfg, nil
}

// parseKeys reads the comma-separated keyring; the item none marks an
// unencrypted capture, mirroring the probe.
func parseKeys(raw string) ([][]byte, error) {
	var keys [][]byte
	if raw == "" {
		return nil, nil
	}
	for _, item := range strings.Split(raw, ",") {
		if item == "none" {
			keys = append(keys, nil)
			continue
		}
		key, err := base64.StdEncoding.Strict().DecodeString(item)
		if err != nil || len(key) != 32 {
			return nil, errors.New("invalid legacy AES-256 key")
		}
		keys = append(keys, key)
	}
	return keys, nil
}

type directories struct {
	legacyObjects, spool, targetObjects, targetStaging, targetArchives string
}

// resolveDirectories requires existing directories and keeps the three
// object trees pairwise disjoint.
func resolveDirectories(cfg config) (directories, error) {
	var d directories
	for _, dir := range []struct {
		flag, path string
		target     *string
	}{
		{"-legacy-objects", cfg.legacyObjects, &d.legacyObjects}, {"-spool", cfg.spool, &d.spool},
		{"-target-objects", cfg.targetObjects, &d.targetObjects}, {"-target-staging", cfg.targetStaging, &d.targetStaging},
		{"-target-archives", cfg.targetArchives, &d.targetArchives},
	} {
		resolved, err := canonicalDirectory(dir.path)
		if err != nil {
			return d, fmt.Errorf("%s: %w", dir.flag, err)
		}
		*dir.target = resolved
	}
	for _, pair := range [][2]string{{d.legacyObjects, d.spool}, {d.legacyObjects, d.targetObjects},
		{d.spool, d.targetObjects}, {d.legacyObjects, d.targetStaging}, {d.legacyObjects, d.targetArchives},
		{d.spool, d.targetStaging}, {d.spool, d.targetArchives}} {
		if nested(pair[0], pair[1]) || nested(pair[1], pair[0]) {
			return d, fmt.Errorf("%s and %s must be disjoint", pair[0], pair[1])
		}
	}
	return d, nil
}

func canonicalDirectory(path string) (string, error) {
	absolute, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	resolved, err := filepath.EvalSymlinks(absolute)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(resolved)
	if err == nil && !info.IsDir() {
		return "", errors.New("expected an existing directory")
	}
	return resolved, err
}

func nested(root, path string) bool {
	rel, err := filepath.Rel(root, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// spoolEmpty fails loudly when the private workspace kept a decoded object.
func spoolEmpty(dir string) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	if len(entries) != 0 {
		return fmt.Errorf("%w: spool retained %d entries", legacy.ErrLimit, len(entries))
	}
	return nil
}
