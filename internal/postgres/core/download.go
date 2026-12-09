package core

import (
	"context"
	"errors"

	"github.com/AtalayaLabs/OxiCloud/internal/contract"
	dl "github.com/AtalayaLabs/OxiCloud/internal/download"
	"github.com/jackc/pgx/v5"
)

func downloadError(err error) error {
	switch err {
	case ErrMissing:
		return dl.ErrNotFound
	case ErrDenied:
		return dl.ErrForbidden
	}
	return err
}

func (s Store) Roots(ctx context.Context, tx pgx.Tx, p contract.Principal, selection contract.CreateArchive) ([]dl.Node, error) {
	roots := make([]dl.Node, 0, len(selection.FileIDs)+len(selection.FolderIDs))
	for _, id := range selection.FileIDs {
		n, err := require(ctx, tx, p, string(id), "file", readLevel, true)
		if err != nil {
			return nil, downloadError(err)
		}
		roots = append(roots, dl.Node{Name: n.name, File: id})
	}
	for _, id := range selection.FolderIDs {
		n, err := require(ctx, tx, p, string(id), "folder", readLevel, true)
		if err != nil {
			return nil, downloadError(err)
		}
		roots = append(roots, dl.Node{Name: n.name, Folder: id})
	}
	return roots, nil
}

func (s Store) Children(ctx context.Context, tx pgx.Tx, p contract.Principal, id contract.FolderID, limit int) ([]dl.Node, error) {
	if _, err := require(ctx, tx, p, string(id), "folder", readLevel, true); err != nil {
		return nil, downloadError(err)
	}
	var locked string
	if err := tx.QueryRow(ctx, `SELECT id FROM oxi_go.nodes WHERE id=$1 FOR SHARE`, id).Scan(&locked); err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, `SELECT id,name,kind FROM oxi_go.nodes WHERE parent_id=$1 AND NOT trashed ORDER BY name LIMIT $2`, id, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []dl.Node{}
	for rows.Next() {
		var child, name, kind string
		if err = rows.Scan(&child, &name, &kind); err != nil {
			return nil, err
		}
		n := dl.Node{Name: name}
		if kind == "folder" {
			n.Folder = contract.FolderID(child)
		} else {
			n.File = contract.FileID(child)
		}
		result = append(result, n)
	}
	return result, rows.Err()
}

func lockedFiles(ctx context.Context, tx pgx.Tx, ids []string) error {
	rows, err := tx.Query(ctx, `SELECT id FROM oxi_go.nodes WHERE id=ANY($1::uuid[]) AND kind='file' ORDER BY id FOR SHARE`, ids)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
	}
	return rows.Err()
}

func currentVersion(ctx context.Context, tx pgx.Tx, n node) (v contract.Version, digest contract.SHA256, err error) {
	v.ID, v.FileID = contract.VersionID(n.version), contract.FileID(n.id)
	var bytes []byte
	err = tx.QueryRow(ctx, `SELECT v.backend,v.object_key,v.mime,o.size,o.sha256 FROM oxi_go.versions v
 JOIN oxi_go.objects o ON (o.backend,o.key)=(v.backend,v.object_key) WHERE v.id=$1 AND NOT o.deleting`, n.version).Scan(&v.Object.Backend, &v.Object.Key, &v.MIMEType, &v.SizeBytes, &bytes)
	if err == nil && copy(digest[:], bytes) != len(digest) {
		err = errors.New("invalid catalog digest")
	}
	return
}

func (s Store) CaptureSources(ctx context.Context, tx pgx.Tx, p contract.Principal, files []dl.SelectedFile) ([]dl.Entry, error) {
	ids := make([]string, 0, len(files))
	for _, file := range files {
		ids = append(ids, string(file.ID))
	}
	if err := lockedFiles(ctx, tx, ids); err != nil {
		return nil, err
	}
	result := make([]dl.Entry, 0, len(files))
	for _, file := range files {
		n, err := require(ctx, tx, p, string(file.ID), "file", readLevel, true)
		if err != nil {
			return nil, downloadError(err)
		}
		version, digest, err := currentVersion(ctx, tx, n)
		if err != nil {
			return nil, err
		}
		result = append(result, dl.Entry{Path: file.Path, Version: version, SHA256: digest})
	}
	return result, nil
}

func (s Store) AuthorizeSources(ctx context.Context, tx pgx.Tx, p contract.Principal, ids []contract.FileID) error {
	for _, id := range ids {
		if _, err := require(ctx, tx, p, string(id), "file", readLevel, true); err != nil {
			return downloadError(err)
		}
	}
	return nil
}

func (s Store) CaptureOriginal(ctx context.Context, tx pgx.Tx, p contract.Principal, id contract.FileID, pin string) (contract.Version, string, error) {
	if err := lockedFiles(ctx, tx, []string{string(id)}); err != nil {
		return contract.Version{}, "", err
	}
	n, err := require(ctx, tx, p, string(id), "file", readLevel, true)
	if err != nil {
		return contract.Version{}, "", downloadError(err)
	}
	v, _, err := currentVersion(ctx, tx, n)
	if err != nil {
		return v, "", err
	}
	return v, n.name, addPin(ctx, tx, "original", pin, v.Object)
}
