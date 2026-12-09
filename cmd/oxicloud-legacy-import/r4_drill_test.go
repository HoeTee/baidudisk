package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/AtalayaLabs/OxiCloud/internal/postgres"
	"github.com/AtalayaLabs/OxiCloud/internal/postgres/legacy/legacytest"
)

type r4DrillReport struct {
	StartedAt        string            `json:"started_at"`
	DurationMS       int64             `json:"duration_ms"`
	ImportPass1      string            `json:"import_pass1"`
	ImportPass2      string            `json:"import_pass2"`
	VerifyOnly       string            `json:"verify_only"`
	LegacyFilesCheck map[string]string `json:"legacy_files_sha256"`
	TrashedDenied    []string          `json:"trashed_denied_404"`
	PostCutoverFile  struct {
		ID     string `json:"id"`
		SHA256 string `json:"sha256"`
		Bytes  int    `json:"bytes"`
	} `json:"post_cutover_file"`
	BackupRestore struct {
		Executed            bool   `json:"executed"`
		DumpBytes           int    `json:"dump_bytes"`
		RestoredDB          string `json:"restored_db"`
		RestoredObjectCount int    `json:"restored_object_count"`
		AllHashesMatched    bool   `json:"all_hashes_matched"`
	} `json:"backup_restore"`
	GCLiveness struct {
		TotalObjects     int  `json:"total_objects"`
		DeletingObjects  int  `json:"deleting_objects"`
		PinnedObjects    int  `json:"pinned_objects"`
		AllDiskBlobsOK   bool `json:"all_disk_blobs_ok"`
	} `json:"gc_liveness"`
	Passed bool `json:"passed"`
}

func TestR4CutoverBackupRestoreGCDrill(t *testing.T) {
	binary := strings.TrimSpace(os.Getenv("OXICLOUD_R4_BINARY"))
	pgContainer := strings.TrimSpace(os.Getenv("OXICLOUD_R4_PG_CONTAINER"))
	if binary == "" || pgContainer == "" {
		t.Skip("set OXICLOUD_R4_BINARY and OXICLOUD_R4_PG_CONTAINER to run full R4 cutover/backup/restore drill")
	}
	started := time.Now().UTC()
	report := r4DrillReport{
		StartedAt:        started.Format(time.RFC3339),
		LegacyFilesCheck: make(map[string]string),
	}

	fixture := legacytest.Build(t)
	targetDSN := fixture.TargetDatabase(t)
	targetDB := strings.SplitN(targetDSN[strings.LastIndex(targetDSN, "/")+1:], "?", 2)[0]
	t.Cleanup(func() { legacytest.DropDatabase(t, fixture.AdminDSN, targetDB) })

	rootDir := t.TempDir()
	objects := filepath.Join(rootDir, "objects")
	staging := filepath.Join(rootDir, "staging")
	archives := filepath.Join(rootDir, "archives")
	backupObjects := filepath.Join(rootDir, "objects-backup")
	for _, d := range []string{objects, staging, archives} {
		if err := os.MkdirAll(d, 0700); err != nil {
			t.Fatal(err)
		}
	}

	envMap := map[string]string{
		"OXICLOUD_LEGACY_DSN":  fixture.LegacyDSN,
		"OXICLOUD_TARGET_DSN":  targetDSN,
		"OXICLOUD_LEGACY_KEYS": base64.StdEncoding.EncodeToString(fixture.Keys[0]),
	}
	getenv := func(k string) string { return envMap[k] }
	args := []string{
		"-legacy-objects", fixture.Objects,
		"-spool", fixture.Spool,
		"-target-objects", objects,
		"-target-staging", staging,
		"-target-archives", archives,
		"-snapshot", fixture.Snapshot,
		"-ledger", fixture.Ledger,
	}

	runCLI := func(label string, extra ...string) {
		var out, errBuf bytes.Buffer
		code := run(append(append([]string{}, args...), extra...), getenv, &out, &errBuf)
		if code != 0 {
			t.Fatalf("%s failed (exit %d): stderr=%s stdout=%s", label, code, errBuf.String(), out.String())
		}
	}

	runCLI("import-pass-1")
	report.ImportPass1 = "ok"
	runCLI("import-pass-2-idempotent")
	report.ImportPass2 = "ok"
	runCLI("verify-only", "-verify-only")
	report.VerifyOnly = "ok"

	// Helper to start real Go oxicloud binary against a given DB DSN and storage paths.
	startServer := func(dsn, objDir, stgDir, arcDir string) (string, func()) {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		port := ln.Addr().(*net.TCPAddr).Port
		_ = ln.Close()
		origin := fmt.Sprintf("http://127.0.0.1:%d", port)
		cmd := exec.Command(binary)
		cmd.Env = append(cleanEnv(os.Environ()),
			"DATABASE_URL="+dsn,
			"OXICLOUD_SERVER_HOST=127.0.0.1",
			fmt.Sprintf("OXICLOUD_SERVER_PORT=%d", port),
			"OXICLOUD_STORAGE_BACKEND=local",
			"OXICLOUD_STORAGE_PATH="+objDir,
			"OXICLOUD_STAGING_PATH="+stgDir,
			"OXICLOUD_ARCHIVE_PATH="+arcDir,
			"OXICLOUD_JWT_SECRET=r4-drill-synthetic-jwt-secret-0123456789abcdef",
			"OXICLOUD_AUTH_OPAQUE_MODE=off",
			"OXICLOUD_ENABLE_WOPI=false",
		)
		var logs bytes.Buffer
		cmd.Stdout = &logs
		cmd.Stderr = &logs
		if err := cmd.Start(); err != nil {
			t.Fatalf("start oxicloud: %v", err)
		}
		stop := func() {
			if cmd.Process != nil {
				_ = cmd.Process.Kill()
				_, _ = cmd.Process.Wait()
			}
		}
		deadline := time.Now().Add(30 * time.Second)
		for time.Now().Before(deadline) {
			resp, err := http.Get(origin + "/ready")
			if err == nil {
				_ = resp.Body.Close()
				if resp.StatusCode == 200 {
					return origin, stop
				}
			}
			time.Sleep(150 * time.Millisecond)
		}
		stop()
		t.Fatalf("oxicloud did not become ready on %s; logs:\n%s", origin, logs.String())
		return "", nil
	}

	loginClient := func(origin string) (*http.Client, string) {
		jar, _ := cookiejar.New(nil)
		client := &http.Client{Jar: jar, Timeout: 20 * time.Second}
		body, _ := json.Marshal(map[string]string{
			"username": "l0owner@example.test",
			"password": legacytest.Password,
		})
		req, _ := http.NewRequest("POST", origin+"/api/auth/login", bytes.NewReader(body))
		req.Header.Set("Origin", origin)
		req.Header.Set("Content-Type", "application/json")
		resp, err := client.Do(req)
		if err != nil {
			t.Fatalf("login failed: %v", err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != 200 {
			b, _ := io.ReadAll(resp.Body)
			t.Fatalf("login status %d: %s", resp.StatusCode, string(b))
		}
		var csrf string
		for _, c := range jar.Cookies(req.URL) {
			if c.Name == "oxicloud_csrf" {
				csrf = c.Value
			}
		}
		if csrf == "" {
			t.Fatal("missing oxicloud_csrf cookie after login")
		}
		return client, csrf
	}

	verifyLiveDownloads := func(origin string, client *http.Client, extra map[string][]byte) {
		liveFiles := []struct {
			label string
			id    string
		}{
			{"plain", legacytest.FilePlain},
			{"encrypted", legacytest.FileEncrypt},
			{"manifest", legacytest.FileManifest},
			{"empty", legacytest.FileEmpty},
			{"internal", legacytest.FileInternal},
			{"expired", legacytest.FileExpired},
		}
		for _, tc := range liveFiles {
			f, ok := fixture.Files[tc.id]
			if !ok {
				t.Fatalf("fixture missing expected live file %s (%s)", tc.label, tc.id)
			}
			resp, err := client.Get(origin + "/api/files/" + f.ID + "?original=true")
			if err != nil {
				t.Fatalf("download %s: %v", tc.label, err)
			}
			got, _ := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			if resp.StatusCode != 200 {
				t.Fatalf("download %s (%s): status %d body=%s", tc.label, f.ID, resp.StatusCode, string(got))
			}
			wantSum := sha256.Sum256(f.Plaintext)
			gotSum := sha256.Sum256(got)
			if wantSum != gotSum {
				t.Fatalf("SHA-256 mismatch for %s: want %x got %x", tc.label, wantSum, gotSum)
			}
			report.LegacyFilesCheck[tc.label] = hex.EncodeToString(gotSum[:])
		}
		trashedFiles := []struct {
			label string
			id    string
		}{
			{"trashed", legacytest.FileTrashed},
			{"in_trashed_dir", legacytest.FileInTrash},
		}
		for _, tc := range trashedFiles {
			f, ok := fixture.Files[tc.id]
			if !ok {
				t.Fatalf("fixture missing expected trashed file %s (%s)", tc.label, tc.id)
			}
			resp, err := client.Get(origin + "/api/files/" + f.ID + "?original=true")
			if err != nil {
				t.Fatalf("download trashed %s: %v", tc.label, err)
			}
			_ = resp.Body.Close()
			if resp.StatusCode != 404 {
				t.Fatalf("trashed file %s expected 404, got %d", tc.label, resp.StatusCode)
			}
			if extra == nil {
				report.TrashedDenied = append(report.TrashedDenied, tc.label)
			}
		}
		for id, wantBytes := range extra {
			resp, err := client.Get(origin + "/api/files/" + id + "?original=true")
			if err != nil {
				t.Fatalf("download post-cutover %s: %v", id, err)
			}
			got, _ := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			if resp.StatusCode != 200 {
				t.Fatalf("post-cutover file %s expected 200, got %d", id, resp.StatusCode)
			}
			if sha256.Sum256(got) != sha256.Sum256(wantBytes) {
				t.Fatalf("post-cutover SHA-256 mismatch for %s", id)
			}
		}
	}

	// Phase 1: Live Go server on imported DB + post-cutover Go write.
	origin1, stop1 := startServer(targetDSN, objects, staging, archives)
	client1, csrf1 := loginClient(origin1)
	verifyLiveDownloads(origin1, client1, nil)

	postBytes := []byte("R4 post-cutover Go write verification payload — 2026-12-08!\n")
	postSum := sha256.Sum256(postBytes)
	postHash := hex.EncodeToString(postSum[:])
	declBody, _ := json.Marshal(map[string]any{
		"folder_id":  legacytest.PersonalRoot,
		"name":       "r4-post-cutover.txt",
		"size_bytes": len(postBytes),
		"sha256":     postHash,
		"conflict":   "fail",
	})
	req, _ := http.NewRequest("POST", origin1+"/api/web/uploads", bytes.NewReader(declBody))
	req.Header.Set("Origin", origin1)
	req.Header.Set("X-CSRF-Token", csrf1)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Idempotency-Key", "77777777-7777-4777-8777-777777777777")
	resp, err := client1.Do(req)
	if err != nil || resp.StatusCode != 201 {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("post-cutover declare failed: err=%v status=%d body=%s", err, resp.StatusCode, string(b))
	}
	var decl struct {
		ID string `json:"id"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&decl)
	_ = resp.Body.Close()

	putReq, _ := http.NewRequest("PUT", origin1+"/api/web/uploads/"+decl.ID+"/parts/0", bytes.NewReader(postBytes))
	putReq.Header.Set("Origin", origin1)
	putReq.Header.Set("X-CSRF-Token", csrf1)
	putReq.Header.Set("Content-Type", "application/octet-stream")
	putReq.Header.Set("X-Part-SHA256", postHash)
	putResp, err := client1.Do(putReq)
	if err != nil || putResp.StatusCode != 200 {
		t.Fatalf("post-cutover part upload failed: err=%v status=%d", err, putResp.StatusCode)
	}
	_ = putResp.Body.Close()

	compReq, _ := http.NewRequest("POST", origin1+"/api/web/uploads/"+decl.ID+"/complete", nil)
	compReq.Header.Set("Origin", origin1)
	compReq.Header.Set("X-CSRF-Token", csrf1)
	compResp, err := client1.Do(compReq)
	if err != nil || compResp.StatusCode != 200 {
		b, _ := io.ReadAll(compResp.Body)
		t.Fatalf("post-cutover complete failed: err=%v status=%d body=%s", err, compResp.StatusCode, string(b))
	}
	var receipt struct {
		File struct {
			ID string `json:"id"`
		} `json:"file"`
		SHA256 string `json:"sha256"`
	}
	_ = json.NewDecoder(compResp.Body).Decode(&receipt)
	_ = compResp.Body.Close()
	if receipt.File.ID == "" || receipt.SHA256 != postHash {
		t.Fatalf("unexpected post-cutover receipt: %+v", receipt)
	}
	report.PostCutoverFile.ID = receipt.File.ID
	report.PostCutoverFile.SHA256 = receipt.SHA256
	report.PostCutoverFile.Bytes = len(postBytes)
	verifyLiveDownloads(origin1, client1, map[string][]byte{receipt.File.ID: postBytes})
	stop1()

	// Phase 2: Real pg_dump backup & restore into a brand-new DB + object directory backup & restore.
	dumpCmd := exec.Command("docker", "exec", pgContainer, "pg_dump", "-U", "postgres", "-d", targetDB)
	var dumpErr bytes.Buffer
	dumpCmd.Stderr = &dumpErr
	dumpBytes, err := dumpCmd.Output()
	if err != nil {
		t.Fatalf("pg_dump failed: %v stderr=%s", err, dumpErr.String())
	}
	restoredDSN := fixture.TargetDatabase(t)
	restoredDB := strings.SplitN(restoredDSN[strings.LastIndex(restoredDSN, "/")+1:], "?", 2)[0]
	t.Cleanup(func() { legacytest.DropDatabase(t, fixture.AdminDSN, restoredDB) })

	restoreCmd := exec.Command("docker", "exec", "-i", pgContainer, "psql", "-v", "ON_ERROR_STOP=1", "-U", "postgres", "-d", restoredDB)
	restoreCmd.Stdin = bytes.NewReader(dumpBytes)
	if out, err := restoreCmd.CombinedOutput(); err != nil {
		t.Fatalf("pg_restore via psql failed: %v\n%s", err, string(out))
	}

	// Copy objects -> objects-backup, wipe objects, restore objects-backup -> objects.
	if err := copyDir(objects, backupObjects); err != nil {
		t.Fatalf("backup objects: %v", err)
	}
	if err := os.RemoveAll(objects); err != nil {
		t.Fatal(err)
	}
	if err := copyDir(backupObjects, objects); err != nil {
		t.Fatalf("restore objects: %v", err)
	}
	entries, err := os.ReadDir(objects)
	if err != nil {
		t.Fatal(err)
	}
	report.BackupRestore.Executed = true
	report.BackupRestore.DumpBytes = len(dumpBytes)
	report.BackupRestore.RestoredDB = restoredDB
	report.BackupRestore.RestoredObjectCount = len(entries)

	// Phase 3: Restart Go server on restored DB + restored objects and re-verify ALL hashes.
	origin2, stop2 := startServer(restoredDSN, objects, staging, archives)
	defer stop2()
	client2, _ := loginClient(origin2)
	verifyLiveDownloads(origin2, client2, map[string][]byte{receipt.File.ID: postBytes})
	report.BackupRestore.AllHashesMatched = true

	// Phase 4: Verify GC / object reachability invariants on restored DB + objects.
	ctx := context.Background()
	pool, err := postgres.Open(ctx, restoredDSN)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()

	if err := pool.QueryRow(ctx, `SELECT count(*), count(*) FILTER (WHERE deleting) FROM oxi_go.objects`).
		Scan(&report.GCLiveness.TotalObjects, &report.GCLiveness.DeletingObjects); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM oxi_go.object_pins`).Scan(&report.GCLiveness.PinnedObjects); err != nil {
		t.Fatal(err)
	}
	if report.GCLiveness.DeletingObjects != 0 || report.GCLiveness.PinnedObjects != 0 {
		t.Fatalf("unexpected GC state: deleting=%d pins=%d", report.GCLiveness.DeletingObjects, report.GCLiveness.PinnedObjects)
	}
	rows, err := pool.Query(ctx, `SELECT key::text, size, encode(sha256, 'hex') FROM oxi_go.objects WHERE backend = 'local-v1'`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	checked := 0
	for rows.Next() {
		var key, wantHex string
		var size int64
		if err := rows.Scan(&key, &size, &wantHex); err != nil {
			t.Fatal(err)
		}
		raw, err := os.ReadFile(filepath.Join(objects, key+".object"))
		if err != nil {
			t.Fatalf("missing restored blob %s: %v", key, err)
		}
		got := sha256.Sum256(raw)
		if int64(len(raw)) != size || hex.EncodeToString(got[:]) != wantHex {
			t.Fatalf("restored blob %s corrupt: size %d/%d sha %x/%s", key, len(raw), size, got, wantHex)
		}
		checked++
	}
	if checked != report.GCLiveness.TotalObjects || checked == 0 {
		t.Fatalf("blob check count mismatch: checked=%d total=%d", checked, report.GCLiveness.TotalObjects)
	}
	report.GCLiveness.AllDiskBlobsOK = true
	report.DurationMS = time.Since(started).Milliseconds()
	report.Passed = true

	if outPath := strings.TrimSpace(os.Getenv("OXICLOUD_R4_REPORT")); outPath != "" {
		raw, _ := json.MarshalIndent(report, "", "  ")
		if err := os.WriteFile(outPath, append(raw, '\n'), 0644); err != nil {
			t.Fatalf("write R4 report: %v", err)
		}
	}
}

func cleanEnv(in []string) []string {
	out := make([]string, 0, len(in))
	for _, kv := range in {
		u := strings.ToUpper(kv)
		if strings.HasPrefix(u, "OXICLOUD_") || strings.HasPrefix(u, "DATABASE_URL=") {
			continue
		}
		out = append(out, kv)
	}
	return out
}

func copyDir(src, dst string) error {
	if err := os.MkdirAll(dst, 0700); err != nil {
		return err
	}
	entries, err := os.ReadDir(src)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		data, err := os.ReadFile(filepath.Join(src, entry.Name()))
		if err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(dst, entry.Name()), data, 0600); err != nil {
			return err
		}
	}
	return nil
}
