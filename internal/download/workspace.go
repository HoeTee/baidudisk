package download

import (
	"archive/zip"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/AtalayaLabs/OxiCloud/internal/contract"
)

type Service struct {
	allowedPrincipal        func(contract.Principal, *http.Request) bool
	auth                    Authenticate
	pin                     PinOriginal
	objects                 contract.ObjectReader
	jobs                    ArchiveStore
	limits                  Limits
	root                    *os.Root
	lock                    *os.File
	wake                    chan struct{}
	originals, archiveReads chan struct{}
	admit                   DeliveryAdmission
	// Cleanup and registration of a response lease share this lock. The
	// response itself holds no mutex and releases only after Close.
	mu      sync.Mutex
	readers map[string]int
}

func (s *Service) AllowPrincipal(allow func(contract.Principal, *http.Request) bool) {
	s.allowedPrincipal = allow
}

func (s *Service) SetDeliveryAdmission(admit DeliveryAdmission) {
	s.admit = admit
}

// Open requires a dedicated, persistent local directory paired with this
// database. It takes an OS lock that survives requests and releases on process
// exit. Call Run once, then drain it and HTTP handlers before calling Close.
func Open(ctx context.Context, path string, a Authenticate, p PinOriginal, objects contract.ObjectReader, jobs ArchiveStore, limits Limits) (*Service, error) {
	if err := limits.validate(); err != nil {
		return nil, err
	}
	if path == "" || a == nil || p == nil || objects == nil || jobs == nil {
		return nil, errors.New("missing download dependencies")
	}
	if err := os.MkdirAll(path, 0700); err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(path)
	if err != nil {
		return nil, err
	}
	lock, err := root.OpenFile("workspace.lock", os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		root.Close()
		return nil, err
	}
	s := &Service{
		auth: a, pin: p, objects: objects, jobs: jobs, limits: limits, root: root, lock: lock,
		wake: make(chan struct{}, 1), originals: make(chan struct{}, limits.MaxOriginals),
		archiveReads: make(chan struct{}, limits.MaxArchiveReads), readers: make(map[string]int),
	}
	if err = lockWorkspace(lock); err != nil {
		s.Close()
		return nil, fmt.Errorf("archive workspace lock: %w", err)
	}
	if err = jobs.Recover(ctx); err != nil {
		s.Close()
		return nil, fmt.Errorf("recover archive queue: %w", err)
	}
	if err = s.reconcilePaths(ctx); err != nil {
		s.Close()
		return nil, fmt.Errorf("reconcile archive workspace: %w", err)
	}
	return s, nil
}

func (s *Service) reconcilePaths(ctx context.Context) error {
	dir, err := s.root.Open(".")
	if err != nil {
		return err
	}
	defer dir.Close()
	for {
		names, err := dir.Readdirnames(32)
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		for _, name := range names {
			if name == "workspace.lock" {
				continue
			}
			id, ext, ok := strings.Cut(name, ".")
			if !ok || !uuidPattern.MatchString(id) || ext != "part" && ext != "zip" {
				return errors.New("unexpected archive workspace entry")
			}
			if err := s.jobs.ReconcilePath(ctx, id); err != nil {
				return err
			}
		}
	}
}

func (s *Service) Close() error { return errors.Join(s.root.Close(), s.lock.Close()) }

func (s *Service) wakeWorker() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

func (s *Service) Run(ctx context.Context) {
	timer := time.NewTicker(time.Second)
	defer timer.Stop()
	for ctx.Err() == nil {
		cleanErr := s.cleanup(ctx)
		jobErr := s.prepare(ctx)
		for _, err := range []error{cleanErr, jobErr} {
			if err != nil && !errors.Is(err, ErrNoWork) && ctx.Err() == nil {
				slog.Error("archive worker operation failed", "error", err)
			}
		}
		if cleanErr == nil || jobErr == nil {
			continue
		}
		select {
		case <-ctx.Done():
		case <-s.wake:
		case <-timer.C:
		}
	}
}

func (s *Service) prepare(ctx context.Context) error {
	job, err := s.jobs.Claim(ctx)
	if err != nil {
		return err
	}
	if !uuidPattern.MatchString(job.ID) {
		return errors.New("invalid stored archive ID")
	}
	jobCtx, cancel := context.WithTimeout(ctx, job.BuildFor)
	artifact, buildErr := s.build(jobCtx, job)
	cancel()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if buildErr != nil {
		slog.Warn("archive preparation failed", "archive_id", job.ID, "error", buildErr)
	}
	// A failed/ambiguous commit must not delete a possibly published ZIP.
	// Capture the result once and retry the transaction with the same bytes.
	for {
		err = s.jobs.Finish(ctx, job.ID, artifact)
		if err == nil {
			return nil
		}
		timer := time.NewTimer(time.Second)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
			slog.Error("archive publication will retry", "archive_id", job.ID, "error", err)
		}
	}
}

func (s *Service) build(ctx context.Context, job Job) (*Artifact, error) {
	if err := job.Manifest.validate(s.limits); err != nil {
		return nil, err
	}
	if err := s.jobs.CheckSources(ctx, job); err != nil {
		return nil, err
	}
	f, err := s.root.OpenFile(job.ID+".part", os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return nil, err
	}
	digest := sha256.New()
	output := &boundedWriter{ctx: ctx, target: io.MultiWriter(f, digest), remaining: s.limits.MaxArtifactBytes}
	archive := zip.NewWriter(output)
	for _, entry := range job.Manifest.Entries {
		if err = s.writeEntry(ctx, archive, entry); err != nil {
			return nil, errors.Join(err, f.Close())
		}
	}
	if err = archive.Close(); err != nil {
		return nil, errors.Join(err, f.Close())
	}
	if err = errors.Join(f.Sync(), f.Close()); err != nil {
		return nil, err
	}
	if err = promote(s.root, job.ID+".part", job.ID+".zip"); err != nil {
		return nil, err
	}
	artifact := &Artifact{Size: s.limits.MaxArtifactBytes - output.remaining}
	copy(artifact.Digest[:], digest.Sum(nil))
	return artifact, nil
}

func (s *Service) writeEntry(ctx context.Context, z *zip.Writer, entry Entry) error {
	stream, err := s.objects.Open(ctx, entry.Version.Object)
	if err != nil {
		return err
	}
	output, err := z.CreateHeader(&zip.FileHeader{Name: entry.Path, Method: zip.Store})
	if err != nil {
		return errors.Join(err, stream.Close())
	}
	hash := sha256.New()
	writer := &boundedWriter{ctx: ctx, target: io.MultiWriter(output, hash), remaining: entry.Version.SizeBytes}
	_, copyErr := io.Copy(writer, stream)
	if err = errors.Join(copyErr, stream.Close()); err != nil {
		return err
	}
	var actual contract.SHA256
	copy(actual[:], hash.Sum(nil))
	if writer.remaining != 0 || actual != entry.SHA256 {
		return errors.New("archive source length or checksum mismatch")
	}
	return nil
}

type boundedWriter struct {
	ctx       context.Context
	target    io.Writer
	remaining int64
}

func (w *boundedWriter) Write(data []byte) (int, error) {
	if err := w.ctx.Err(); err != nil {
		return 0, err
	}
	if int64(len(data)) > w.remaining {
		return 0, ErrLimit
	}
	n, err := w.target.Write(data)
	w.remaining -= int64(n)
	return n, err
}

func (s *Service) cleanup(ctx context.Context) error {
	s.mu.Lock()
	active := make([]string, 0, len(s.readers))
	for id := range s.readers {
		active = append(active, id)
	}
	s.mu.Unlock()
	id, err := s.jobs.CleanupCandidate(ctx, active)
	if err != nil {
		return err
	}
	if !uuidPattern.MatchString(id) {
		return errors.New("invalid stored archive ID")
	}
	s.mu.Lock()
	if s.readers[id] != 0 {
		s.mu.Unlock()
		return ErrNoWork
	}
	err = s.removeArchive(id)
	s.mu.Unlock()
	if err != nil {
		return err
	}
	return s.jobs.Cleaned(ctx, id)
}

func (s *Service) removeArchive(id string) error {
	for _, suffix := range []string{".part", ".zip"} {
		if err := s.root.Remove(id + suffix); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	return syncDeletion(s.root)
}

func (s *Service) retain(id string) func() {
	s.mu.Lock()
	s.readers[id]++
	s.mu.Unlock()
	return func() {
		s.mu.Lock()
		s.readers[id]--
		if s.readers[id] == 0 {
			delete(s.readers, id)
		}
		s.mu.Unlock()
		s.wakeWorker()
	}
}
