package core

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/AtalayaLabs/OxiCloud/internal/contract"
	"github.com/jackc/pgx/v5"
)

const libraryContentBytes = 64 << 10

// IndexLibraryContent indexes at most limit queue entries. Each transaction
// processes one immutable head and commits its acknowledgement with the index.
func (s Store) IndexLibraryContent(ctx context.Context, objects contract.ObjectReader, limit int) (int, error) {
	if objects == nil || limit < 1 || limit > 64 {
		return 0, errors.New("invalid content indexing configuration")
	}
	var failures []error
	var processed int
	for range limit {
		itemCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		var found bool
		var readErr error
		err := pgx.BeginFunc(itemCtx, s.Pool, func(tx pgx.Tx) error {
			var locked bool
			if err := tx.QueryRow(itemCtx, `SELECT pg_try_advisory_xact_lock(442179564249)`).Scan(&locked); err != nil || !locked {
				return err
			}
			var nodeID, version string
			err := tx.QueryRow(itemCtx, `SELECT node_id,source_version FROM oxi_go.library_content_queue
			 WHERE ready_at<=statement_timestamp() ORDER BY ready_at,node_id LIMIT 1`).Scan(&nodeID, &version)
			if errors.Is(err, pgx.ErrNoRows) {
				return nil
			}
			if err != nil {
				return err
			}
			found = true
			// Publication takes the node before the object registry or queue.
			// SKIP LOCKED leaves a competing writer's work for the next pass.
			var head string
			err = tx.QueryRow(itemCtx, `SELECT current_version FROM oxi_go.nodes WHERE id=$1 FOR SHARE SKIP LOCKED`, nodeID).Scan(&head)
			if errors.Is(err, pgx.ErrNoRows) {
				found = false
				return nil
			}
			if err != nil || head != version {
				return err
			}
			var ref contract.ObjectRef
			var size int64
			var mime string
			var digest []byte
			err = tx.QueryRow(itemCtx, `SELECT v.backend,v.object_key,o.size,v.mime,o.sha256 FROM oxi_go.versions v
			 JOIN oxi_go.objects o ON (o.backend,o.key)=(v.backend,v.object_key)
			 WHERE v.id=$1 AND v.file_id=$2`, version, nodeID).Scan(&ref.Backend, &ref.Key, &size, &mime, &digest)
			if err != nil {
				return err
			}
			var words string
			if size > 0 && size <= libraryContentBytes && (strings.HasPrefix(mime, "text/") ||
				mime == "application/json" || mime == "application/xml" || mime == "application/javascript") {
				if err := lockObject(itemCtx, tx, ref); err != nil {
					return err
				}
				readCtx, cancelRead := context.WithTimeout(itemCtx, 3*time.Second)
				words, readErr = readLibraryText(readCtx, objects, ref, size, digest)
				cancelRead()
			}
			if readErr != nil {
				_, err = tx.Exec(itemCtx, `UPDATE oxi_go.library_content_queue SET attempts=least(attempts+1,16),
				 ready_at=statement_timestamp()+make_interval(secs=>least(300,1<<attempts))
				 WHERE node_id=$1 AND source_version=$2`, nodeID, version)
				return err
			}
			if words == "" {
				_, err = tx.Exec(itemCtx, `DELETE FROM oxi_go.library_content WHERE node_id=$1`, nodeID)
			} else {
				_, err = tx.Exec(itemCtx, `INSERT INTO oxi_go.library_content(node_id,source_version,words)
				 VALUES($1,$2,to_tsvector('simple',$3)) ON CONFLICT(node_id) DO UPDATE SET
				 source_version=excluded.source_version, words=excluded.words`, nodeID, version, words)
			}
			if err != nil {
				return err
			}
			_, err = tx.Exec(itemCtx, `DELETE FROM oxi_go.library_content_queue WHERE node_id=$1 AND source_version=$2`, nodeID, version)
			return err
		})
		cancel()
		if err != nil {
			return processed, errors.Join(append(failures, err)...)
		}
		if !found {
			break
		}
		if readErr != nil {
			failures = append(failures, readErr)
		} else {
			processed++
		}
	}
	return processed, errors.Join(failures...)
}

func readLibraryText(ctx context.Context, objects contract.ObjectReader, ref contract.ObjectRef, size int64, digest []byte) (string, error) {
	stream, err := objects.Open(ctx, ref)
	if err != nil {
		return "", fmt.Errorf("open content source: %w", err)
	}
	data, readErr := io.ReadAll(io.LimitReader(stream, size+1))
	if err := errors.Join(readErr, stream.Close()); err != nil {
		return "", fmt.Errorf("read content source: %w", err)
	}
	actual := sha256.Sum256(data)
	if int64(len(data)) != size || !bytes.Equal(actual[:], digest) {
		return "", errors.New("content source failed length or digest verification")
	}
	if !utf8.Valid(data) || bytes.IndexByte(data, 0) >= 0 {
		return "", nil
	}
	return string(data), ctx.Err()
}
