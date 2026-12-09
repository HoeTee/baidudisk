package main

import (
	"context"
	"crypto/sha256"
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

	"github.com/AtalayaLabs/OxiCloud/internal/contract"
	"github.com/AtalayaLabs/OxiCloud/internal/legacy"
	catalog "github.com/AtalayaLabs/OxiCloud/internal/postgres/legacy"
)

const ledger = "316cf02f4c631d0986ebd77cadab9e8bafd09a77bd4cff2fdca9c759892b2df6"

var sourceSHA = "development"

type span struct {
	Offset int64 `json:"offset"`
	Length int64 `json:"length"`
}

type fileCheck struct {
	Case string `json:"case"`
	ID   string `json:"id"`
	Mode string `json:"mode"`
	As   string `json:"as,omitempty"`
	Span *span  `json:"span,omitempty"`
}

type loginCheck struct {
	Login string `json:"login"`
	Wrong bool   `json:"wrong,omitempty"`
}

type input struct {
	Snapshot string       `json:"snapshot"`
	Files    []fileCheck  `json:"files"`
	Logins   []loginCheck `json:"logins"`
}

type fileResult struct {
	Case   string        `json:"case"`
	Status string        `json:"status"`
	Detail string        `json:"detail,omitempty"`
	File   *catalog.File `json:"file,omitempty"`
	Bytes  int64         `json:"bytes"`
	SHA256 string        `json:"sha256,omitempty"`
	Span   *span         `json:"span,omitempty"`
}

type loginResult struct {
	Login   string          `json:"login"`
	Wrong   bool            `json:"wrong"`
	Allowed bool            `json:"allowed"`
	Account catalog.Account `json:"account"`
	Error   string          `json:"error,omitempty"`
}

type output struct {
	SourceSHA string        `json:"source_sha"`
	Database  catalog.Proof `json:"database"`
	Files     []fileResult  `json:"files"`
	Logins    []loginResult `json:"logins"`
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run() (err error) {
	rootPath := flag.String("objects", "", "read-only local snapshot root")
	spoolPath := flag.String("spool", "", "private writable spool directory")
	flag.Parse()
	dsn := os.Getenv("OXICLOUD_LEGACY_DSN")
	if *rootPath == "" || *spoolPath == "" || dsn == "" || flag.NArg() != 0 {
		return errors.New("require -objects, -spool and OXICLOUD_LEGACY_DSN")
	}
	rootDir, err := canonicalDirectory(*rootPath)
	if err != nil {
		return err
	}
	spoolDir, err := canonicalDirectory(*spoolPath)
	if err != nil {
		return err
	}
	if nested(rootDir, spoolDir) || nested(spoolDir, rootDir) {
		return errors.New("object snapshot and spool must be disjoint")
	}
	var request input
	data, err := io.ReadAll(io.LimitReader(os.Stdin, (1<<20)+1))
	if err != nil {
		return err
	}
	if len(data) > 1<<20 {
		return legacy.ErrLimit
	}
	if err := json.Unmarshal(data, &request); err != nil {
		return err
	}
	if len(request.Files) > 128 || len(request.Logins) > 16 {
		return legacy.ErrLimit
	}
	if len(request.Logins) > 0 && os.Getenv("OXICLOUD_LEGACY_PASSWORD") == "" {
		return errors.New("login checks require OXICLOUD_LEGACY_PASSWORD")
	}

	var keys [][]byte
	if raw := os.Getenv("OXICLOUD_LEGACY_KEYS"); raw != "" {
		for _, item := range strings.Split(raw, ",") {
			if item == "none" {
				keys = append(keys, nil)
				continue
			}
			k, err := base64.StdEncoding.Strict().DecodeString(item)
			if err != nil || len(k) != 32 {
				return errors.New("invalid legacy AES-256 key")
			}
			keys = append(keys, k)
		}
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	root, err := os.OpenRoot(rootDir)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, root.Close()) }()
	snapshot, closeSnapshot, err := catalog.Open(ctx, dsn, request.Snapshot, ledger)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, closeSnapshot()) }()

	result := output{SourceSHA: sourceSHA, Database: snapshot.Proof}
	failed := false
	for _, check := range request.Files {
		item := fileResult{Case: check.Case, Span: check.Span, Status: "ok"}
		if err := probeFile(ctx, snapshot, root, spoolDir, keys, check, &item); err != nil {
			item.Status, item.Detail = status(err), err.Error()
			failed = failed || item.Status != "missing" || item.File != nil
		}
		result.Files = append(result.Files, item)
	}
	for _, check := range request.Logins {
		password := os.Getenv("OXICLOUD_LEGACY_PASSWORD")
		if check.Wrong {
			password += "-wrong"
		}
		account, allowed, err := snapshot.VerifyLogin(ctx, check.Login, password)
		item := loginResult{Login: check.Login, Wrong: check.Wrong, Allowed: allowed, Account: account}
		if err != nil {
			item.Error = status(err)
			failed = true
		}
		result.Logins = append(result.Logins, item)
	}
	if err := json.NewEncoder(os.Stdout).Encode(result); err != nil {
		return err
	}
	if failed {
		return errors.New("one or more legacy checks failed")
	}
	return nil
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

func probeFile(ctx context.Context, db *catalog.Snapshot, root *os.Root, spoolDir string, keys [][]byte,
	check fileCheck, result *fileResult) error {
	file, err := db.File(ctx, check.ID)
	if err != nil {
		return err
	}
	var visible bool
	switch check.Mode {
	case "catalog":
		visible = true
	case "user":
		visible, err = db.UserVisible(ctx, file, check.As)
	case "share":
		visible, err = db.ShareVisible(ctx, file, check.As)
	default:
		return legacy.ErrUnsupported
	}
	if err != nil {
		return err
	}
	if !visible {
		result.Status = "hidden"
		return nil
	}
	result.File = &file
	layout, err := db.Resolve(ctx, file.Layout)
	if err != nil {
		return err
	}
	file.Layout = layout
	reader, err := legacy.NewReader(root, spoolDir, layout, keys)
	if err != nil {
		return err
	}
	return digestStream(ctx, reader, layout, check.Span, result)
}

func digestStream(ctx context.Context, reader contract.ObjectReader, layout legacy.Layout, selection *span,
	result *fileResult) (err error) {
	stream, err := reader.Open(ctx, layout.Ref())
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, stream.Close()) }()
	if selection == nil {
		selection = &span{Length: layout.Size}
	}
	if selection.Offset < 0 || selection.Length < 0 || selection.Offset > layout.Size ||
		selection.Length > layout.Size-selection.Offset {
		return fmt.Errorf("%w: span outside original", legacy.ErrIntegrity)
	}
	if _, err := stream.Seek(selection.Offset, io.SeekStart); err != nil {
		return err
	}
	hash := sha256.New()
	n, err := io.CopyN(hash, stream, selection.Length)
	if err != nil {
		return err
	}
	result.Bytes, result.SHA256 = n, fmt.Sprintf("%x", hash.Sum(nil))
	return nil
}

func status(err error) string {
	switch {
	case errors.Is(err, legacy.ErrMissing):
		return "missing"
	case errors.Is(err, legacy.ErrIntegrity):
		return "integrity"
	case errors.Is(err, legacy.ErrLimit):
		return "limit"
	case errors.Is(err, legacy.ErrUnsupported):
		return "unsupported"
	default:
		return "unavailable"
	}
}
