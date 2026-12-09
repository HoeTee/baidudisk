package collab

import (
	"context"
	"errors"

	editor "github.com/AtalayaLabs/OxiCloud/internal/collab"
	"github.com/AtalayaLabs/OxiCloud/internal/contract"
	"github.com/jackc/pgx/v5"
)

type Documents struct{}

func (Documents) Get(ctx context.Context, tx pgx.Tx, file editor.File, lock bool) (editor.Document, error) {
	query := `SELECT id,snapshot,dirty FROM oxi_go.collab_documents WHERE file_id=$1 AND version_id=$2`
	if lock {
		query += " FOR UPDATE"
	}
	doc := editor.Document{Version: file.ID}
	err := tx.QueryRow(ctx, query, file.FileID, file.ID).Scan(&doc.ID, &doc.Snapshot, &doc.Dirty)
	if errors.Is(err, pgx.ErrNoRows) {
		err = nil
	}
	return doc, err
}

func (Documents) Create(ctx context.Context, tx pgx.Tx, file editor.File, snapshot []byte) (editor.Document, error) {
	_, err := tx.Exec(ctx, `INSERT INTO oxi_go.collab_documents(id,file_id,version_id,snapshot)
VALUES(gen_random_uuid(),$1,$2,$3) ON CONFLICT(file_id,version_id) DO NOTHING`, file.FileID, file.ID, snapshot)
	if err != nil {
		return editor.Document{}, err
	}
	return (Documents{}).Get(ctx, tx, file, false)
}

func (Documents) Save(ctx context.Context, tx pgx.Tx, doc editor.Document) error {
	tag, err := tx.Exec(ctx, `UPDATE oxi_go.collab_documents SET version_id=$2,snapshot=$3,dirty=$4 WHERE id=$1`,
		doc.ID, doc.Version, doc.Snapshot, doc.Dirty)
	if err == nil && tag.RowsAffected() != 1 {
		return editor.ErrConflict
	}
	return err
}

func (Documents) Dirty(ctx context.Context, tx pgx.Tx, file contract.FileID, epoch string) (bool, error) {
	if epoch == "" {
		return false, nil
	}
	var dirty bool
	err := tx.QueryRow(ctx, `SELECT dirty FROM oxi_go.collab_documents WHERE file_id=$1 AND id=$2`, file, epoch).Scan(&dirty)
	if errors.Is(err, pgx.ErrNoRows) {
		err = nil
	}
	return dirty, err
}
