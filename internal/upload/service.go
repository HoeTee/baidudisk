package upload

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"time"

	"github.com/AtalayaLabs/OxiCloud/internal/contract"
)

type Config struct {
	PartSize, MaxFileBytes, MaxParts int64
	SessionTTL, AttemptTTL           time.Duration
	PartTimeout                      time.Duration
	ConcurrentIO                     int
}

func DefaultConfig() Config {
	return Config{
		PartSize: 8 << 20, MaxFileBytes: 16 << 30, MaxParts: 2048,
		SessionTTL: 24 * time.Hour, AttemptTTL: 30 * time.Minute, PartTimeout: 10 * time.Minute,
		ConcurrentIO: 32,
	}
}

type Service struct {
	repository Repository
	objects    contract.ObjectStore
	staging    staging
	config     Config
	ioSlots    chan struct{}
}

func NewService(repository Repository, objects contract.ObjectStore, stagePath string, cfg Config) (*Service, error) {
	if repository == nil || objects == nil || cfg.PartSize <= 0 || cfg.PartSize > MaxSafeSize ||
		cfg.MaxFileBytes < 0 || cfg.MaxFileBytes > MaxSafeSize || cfg.MaxParts <= 0 || cfg.MaxParts > 131072 ||
		cfg.SessionTTL < time.Second || cfg.AttemptTTL < time.Second || cfg.PartTimeout <= 0 ||
		cfg.ConcurrentIO <= 0 || cfg.ConcurrentIO > 4096 {
		return nil, errors.New("invalid upload service configuration")
	}
	stage, err := openStaging(stagePath)
	if err != nil {
		return nil, err
	}
	return &Service{repository, objects, stage, cfg, make(chan struct{}, cfg.ConcurrentIO)}, nil
}

func (s *Service) Create(ctx context.Context, principal contract.Principal, key string, input contract.CreateUpload) (contract.UploadStatus, bool, error) {
	if err := requirePrincipal(principal); err != nil {
		return contract.UploadStatus{}, false, err
	}
	if !IsUUID(key) {
		return contract.UploadStatus{}, false, ErrInvalid
	}
	cfg := s.config
	declaration, err := validateDeclaration(input, cfg.PartSize)
	if err != nil {
		return contract.UploadStatus{}, false, err
	}
	session, created, err := s.repository.Create(ctx, principal, CreateRequest{
		ID: newID(), Key: key, Declaration: declaration, TTL: cfg.SessionTTL,
		WithinLimits: declaration.SizeBytes <= cfg.MaxFileBytes && declaration.PartCount() <= cfg.MaxParts,
	})
	if err != nil {
		return contract.UploadStatus{}, false, err
	}
	return session.Status(), created, nil
}

func sessionRequest(principal contract.Principal, id string) error {
	if err := requirePrincipal(principal); err != nil {
		return err
	}
	if !IsUUID(id) {
		return ErrInvalid
	}
	return nil
}

func (s *Service) Status(ctx context.Context, principal contract.Principal, id string) (contract.UploadStatus, error) {
	if err := sessionRequest(principal, id); err != nil {
		return contract.UploadStatus{}, err
	}
	session, err := s.repository.Status(ctx, principal, id)
	if err != nil {
		return contract.UploadStatus{}, err
	}
	return session.Status(), nil
}

func (s *Service) Cancel(ctx context.Context, principal contract.Principal, id string) (contract.UploadStatus, error) {
	if err := sessionRequest(principal, id); err != nil {
		return contract.UploadStatus{}, err
	}
	session, err := s.repository.Cancel(ctx, principal, id)
	if err != nil {
		return contract.UploadStatus{}, err
	}
	return session.Status(), nil
}

func (s *Service) takeIO() bool {
	select {
	case s.ioSlots <- struct{}{}:
		return true
	default:
		return false
	}
}

func (s *Service) PutPart(ctx context.Context, principal contract.Principal, id string, index int64, digest contract.SHA256, length int64, body io.Reader) (contract.Part, error) {
	if err := sessionRequest(principal, id); err != nil {
		return contract.Part{}, err
	}
	if !s.takeIO() {
		return contract.Part{}, ErrBusy
	}
	defer func() { <-s.ioSlots }()
	ctx, cancel := context.WithTimeout(ctx, s.config.PartTimeout)
	defer cancel()
	sessionGate, err := s.staging.gate(ctx, "s"+id, false, true)
	if err != nil {
		return contract.Part{}, err
	}
	defer sessionGate.Close()
	partGate, err := s.staging.gate(ctx, "p"+id+"/"+strconv.FormatInt(index, 10), true, true)
	if err != nil {
		return contract.Part{}, err
	}
	defer partGate.Close()
	expected, previous, err := s.repository.InspectPart(ctx, principal, id, index)
	if err != nil {
		return contract.Part{}, err
	}
	if length >= 0 && length != expected {
		return contract.Part{}, ErrDigest
	}
	part := contract.Part{Index: index, SizeBytes: expected, SHA256: digest}
	if previous != nil {
		if err := consume(ctx, io.Discard, body, part); err != nil {
			return contract.Part{}, err
		}
		if *previous != part {
			return contract.Part{}, ErrPartConflict
		}
	} else if err := s.staging.write(ctx, id, part, body); err != nil {
		return contract.Part{}, err
	}
	// Authorization and terminal state can change during a slow request body.
	if err := s.repository.AcknowledgePart(ctx, principal, id, part); err != nil {
		return contract.Part{}, err
	}
	return part, nil
}

func (s *Service) Complete(ctx context.Context, principal contract.Principal, id string) (contract.UploadStatus, *contract.UploadReceipt, error) {
	if err := sessionRequest(principal, id); err != nil {
		return contract.UploadStatus{}, nil, err
	}
	gate, err := s.staging.gate(ctx, "s"+id, false, true)
	if err != nil {
		return contract.UploadStatus{}, nil, err
	}
	defer gate.Close()
	if !s.takeIO() {
		current, err := s.Status(ctx, principal, id)
		if err != nil || current.Receipt != nil || current.State == contract.Committing {
			return current, current.Receipt, err
		}
		if current.State == contract.UploadCancelled {
			return contract.UploadStatus{}, nil, ErrCancelled
		}
		return contract.UploadStatus{}, nil, ErrBusy
	}
	defer func() { <-s.ioSlots }()
	completion, err := s.repository.Claim(ctx, principal, id, newID(), s.config.AttemptTTL)
	if err != nil {
		return contract.UploadStatus{}, nil, err
	}
	if completion.Attempt == nil {
		return completion.Status(), completion.Receipt, nil
	}
	preparing, stopPreparing := context.WithTimeout(ctx, s.config.AttemptTTL)
	mime, err := s.staging.verify(preparing, completion.Session)
	if err == nil {
		reader := &manifestReader{staging: s.staging, session: completion.Session}
		err = errors.Join(s.objects.Put(preparing, completion.Attempt.Object, contextReader{preparing, reader}), reader.Close())
		if err != nil {
			err = fmt.Errorf("prepare immutable upload object: %v", err)
		}
	}
	stopPreparing()
	if err == nil {
		var receipt contract.UploadReceipt
		receipt, err = s.repository.Finalize(ctx, principal, completion, mime)
		if err == nil {
			return contract.UploadStatus{}, &receipt, nil
		}
	}
	recovery, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	if errors.Is(err, ErrUncertainCommit) {
		current, lookupErr := s.Status(recovery, principal, id)
		if lookupErr == nil && current.Receipt != nil {
			return current, current.Receipt, nil
		}
		return contract.UploadStatus{}, nil, errors.Join(ErrUnavailable, err, lookupErr)
	}
	if cleanupErr := s.repository.Abandon(recovery, id, completion.Attempt.Token); cleanupErr != nil {
		// The durable attempt remains visible to the sweeper if this DB call fails.
		return contract.UploadStatus{}, nil, errors.Join(err, cleanupErr)
	}
	return contract.UploadStatus{}, nil, err
}

func sniff(first []byte) string {
	if len(first) == 0 {
		return "application/octet-stream"
	}
	return http.DetectContentType(first)
}

// Sweep may run on each application instance that shares this staging root.
func (s *Service) Sweep(ctx context.Context, limit int) error {
	if limit <= 0 || limit > 1000 {
		return errors.New("upload cleanup limit must be between 1 and 1000")
	}
	ids, err := s.repository.CleanupCandidates(ctx, limit)
	if err != nil {
		return err
	}
	var failures []error
	for _, id := range ids {
		if err := s.cleanup(ctx, id); err != nil {
			failures = append(failures, fmt.Errorf("clean up upload %s: %w", id, err))
		}
	}
	return errors.Join(failures...)
}

func (s *Service) cleanup(ctx context.Context, id string) error {
	gate, err := s.staging.gate(ctx, "s"+id, true, false)
	if err != nil || gate == nil {
		return err
	}
	defer gate.Close()
	remove, err := s.repository.PrepareCleanup(ctx, id)
	if err != nil || !remove {
		return err
	}
	if err := s.staging.remove(id); err != nil {
		return err
	}
	return s.repository.ReleaseStaging(ctx, id)
}
