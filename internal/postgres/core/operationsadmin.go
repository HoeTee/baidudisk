package core

import (
	"context"
	"crypto/sha256"
	"errors"
	"io"
	"io/fs"
	"time"

	"github.com/AtalayaLabs/OxiCloud/internal/contract"
	"github.com/AtalayaLabs/OxiCloud/internal/operations"
	admin "github.com/AtalayaLabs/OxiCloud/internal/operationsadmin"
	pgoperations "github.com/AtalayaLabs/OxiCloud/internal/postgres/operations"
	"github.com/jackc/pgx/v5"
)

func RecordOperationsAdmin(ctx context.Context, tx pgx.Tx, a admin.Access, action, name, id string) error {
	target := operations.Target{ID: id}
	var verb operations.Action
	switch action {
	case "trigger", "retry", "pause", "cancel":
		switch action {
		case "trigger":
			verb = operations.JobTriggered
		case "retry":
			verb = operations.JobResumed
		case "pause":
			verb = operations.JobPaused
		case "cancel":
			verb = operations.JobCancelled
		}
		target.Kind, target.Name = operations.JobTarget, &name
	case "banner_created", "banner_updated", "banner_deleted":
		verb, target.Kind = operations.Action(action), operations.BannerTarget
	case "theme_selected":
		verb, target.Kind = operations.ThemeSelected, operations.SettingTarget
		target.ID = "9b9f953b-b802-42c2-ad1f-fda17cec63b1"
	default:
		return operations.ErrInvalid
	}
	op := NewID()
	return pgoperations.Record(ctx, tx, operations.Append{
		Event: operations.Event{
			Actor:  operations.Actor{Kind: operations.UserActor, ID: string(a.Principal.UserID)},
			Action: verb, Target: target, OperationID: operations.OperationID(op),
		},
		Fingerprint: sha256.Sum256([]byte(string(verb) + ":" + target.ID + ":" + op)),
	})
}

// RequireOperationsAdmin uses the browser's current role, scopes and session
// under the same policy fence as other server administration.
func (s Store) RequireOperationsAdmin(ctx context.Context, tx pgx.Tx, p contract.Principal, write bool) error {
	if !s.BrowserIdentity {
		return ErrScope
	}
	_, err := s.teamGate(ctx, tx, p, teamPolicy{admin: true, write: write})
	return err
}

// PublishOperationsAdmin submits a commit-ordered invalidation to the shared
// realtime listener. A caller must still authorize topics before socket delivery.
func PublishOperationsAdmin(ctx context.Context, tx pgx.Tx, topic string) error {
	_, err := tx.Exec(ctx, "SELECT pg_notify('oxi_go_realtime',$1)", topic)
	return err
}

// OperationsStorageSample measures cataloged reachable generations. It runs
// without reading provider configuration or probing live storage credentials.
func (s Store) OperationsStorageSample(ctx context.Context, backend string) (admin.StorageSample, error) {
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	var sample admin.StorageSample
	err := s.Pool.QueryRow(ctx, `SELECT count(*),coalesce(sum(o.size),0)::bigint
		FROM oxi_go.objects o WHERE o.backend=$1 AND NOT o.deleting AND
		EXISTS (SELECT FROM oxi_go.versions v WHERE (v.backend,v.object_key)=(o.backend,o.key))`, backend).
		Scan(&sample.TotalBlobs, &sample.TotalBytes)
	return sample, err
}

const unusedObject = `NOT EXISTS (SELECT FROM oxi_go.versions WHERE (backend,object_key)=(o.backend,o.key))
    AND NOT EXISTS (SELECT FROM oxi_go.object_pins WHERE (backend,object_key)=(o.backend,o.key))`

// OperationsObjectJobs accepts only the backend this deployment owns.
// Mount its collector as the sole object-GC worker for that backend.
func OperationsObjectJobs(backend string, objects contract.ObjectStore) []admin.Job {
	if backend == "" || objects == nil {
		return nil
	}
	j := objectJobs{backend, objects}
	return []admin.Job{
		{Name: admin.ConsistencyJob, Description: "Checks reachable object generations and records missing or inconsistent data.", Mutates: "never",
			Parameters: []admin.Parameter{{Name: "deep", Type: "boolean", Default: false, Description: "Read and verify every byte."}}, Step: j.check},
		{Name: admin.CollectorJob, Description: "Reclaims unreferenced object generations on the local backend.", Mutates: "always",
			Parameters: []admin.Parameter{}, Step: j.collect},
	}
}

func HasOperationsGarbage(ctx context.Context, tx pgx.Tx, backend string) (pending bool, err error) {
	err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT FROM oxi_go.objects o WHERE backend=$1 AND `+unusedObject+`)`, backend).Scan(&pending)
	return
}

type objectJobs struct {
	backend string
	objects contract.ObjectStore
}

func (j objectJobs) collect(ctx context.Context, tx pgx.Tx, run admin.Run) (admin.Step, error) {
	if run.Staged != "" {
		// Recheck the registry fence before retrying a physical delete. The
		// staged key remains durable even if the delete or SQL commit failed.
		var eligible bool
		err := tx.QueryRow(ctx, `SELECT deleting AND `+unusedObject+` FROM oxi_go.objects o
			WHERE backend=$1 AND key=$2 FOR UPDATE`, j.backend, run.Staged).Scan(&eligible)
		if errors.Is(err, pgx.ErrNoRows) {
			return admin.Step{Cursor: run.Staged}, nil
		}
		if err != nil {
			return admin.Step{}, err
		}
		if !eligible {
			return admin.Step{}, admin.ErrUnavailable
		}
		if err := j.objects.Delete(ctx, contract.ObjectRef{Backend: j.backend, Key: run.Staged}); err != nil {
			return admin.Step{}, backendError(ctx)
		}
		_, err = tx.Exec(ctx, `DELETE FROM oxi_go.objects WHERE backend=$1 AND key=$2`, j.backend, run.Staged)
		return admin.Step{Cursor: run.Staged}, err
	}

	var key string
	err := tx.QueryRow(ctx, `SELECT key FROM oxi_go.objects o WHERE backend=$1 AND key>coalesce(nullif($2,'')::uuid,
		'00000000-0000-0000-0000-000000000000') AND `+unusedObject+`
		ORDER BY key LIMIT 1 FOR UPDATE`, j.backend, run.Cursor).Scan(&key)
	if errors.Is(err, pgx.ErrNoRows) {
		return admin.Step{Done: true}, nil
	}
	if err != nil {
		return admin.Step{}, err
	}
	tag, err := tx.Exec(ctx, `UPDATE oxi_go.objects o SET deleting=true WHERE backend=$1 AND key=$2 AND `+unusedObject, j.backend, key)
	if err == nil && tag.RowsAffected() == 0 {
		// The row acquired a committed reference while the claim waited.
		return admin.Step{Cursor: key}, nil
	}
	return admin.Step{Staged: key}, err
}

func (j objectJobs) check(ctx context.Context, tx pgx.Tx, run admin.Run) (admin.Step, error) {
	spec := contract.ObjectSpec{Ref: contract.ObjectRef{Backend: j.backend}}
	var digest []byte
	var deleting bool
	err := tx.QueryRow(ctx, `SELECT key,size,sha256,deleting FROM oxi_go.objects o
		WHERE backend=$1 AND key>coalesce(nullif($2,'')::uuid,'00000000-0000-0000-0000-000000000000')
		AND EXISTS (SELECT FROM oxi_go.versions v WHERE (v.backend,v.object_key)=(o.backend,o.key))
		ORDER BY key LIMIT 1 FOR SHARE`, j.backend, run.Cursor).
		Scan(&spec.Ref.Key, &spec.SizeBytes, &digest, &deleting)
	if errors.Is(err, pgx.ErrNoRows) {
		return admin.Step{Done: true}, nil
	}
	if err != nil {
		return admin.Step{}, err
	}
	if len(digest) != len(spec.SHA256) {
		return admin.Step{}, admin.ErrUnavailable
	}
	copy(spec.SHA256[:], digest)
	step := admin.Step{Cursor: spec.Ref.Key}
	if deleting {
		step.Finding = objectFinding("reachable_deleting_object", spec.Ref.Key)
		return step, nil
	}
	reader, err := j.objects.Open(ctx, spec.Ref)
	if errors.Is(err, fs.ErrNotExist) {
		step.Finding = objectFinding("missing_blob", spec.Ref.Key)
		return step, nil
	}
	if err != nil {
		return admin.Step{}, backendError(ctx)
	}
	defer reader.Close()
	if run.Params.Deep {
		hash := sha256.New()
		size, err := io.Copy(hash, contextReader{ctx, reader})
		if err != nil {
			return admin.Step{}, backendError(ctx)
		}
		if size != spec.SizeBytes || contract.SHA256(hash.Sum(nil)) != spec.SHA256 {
			step.Finding = objectFinding("blob_content_mismatch", spec.Ref.Key)
		}
	} else {
		size, err := reader.Seek(0, io.SeekEnd)
		if err != nil {
			return admin.Step{}, backendError(ctx)
		}
		if size != spec.SizeBytes {
			step.Finding = objectFinding("blob_size_mismatch", spec.Ref.Key)
		}
	}
	return step, nil
}

func objectFinding(kind, key string) *admin.Finding {
	return &admin.Finding{Kind: kind, Severity: "data_loss", ResourceID: key, Detail: map[string]any{"object_generation": key}}
}

func backendError(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return admin.ErrUnavailable
}

type contextReader struct {
	ctx context.Context
	io.Reader
}

func (r contextReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.Reader.Read(p)
}
