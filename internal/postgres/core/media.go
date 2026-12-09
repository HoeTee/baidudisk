package core

import (
	"context"

	"github.com/AtalayaLabs/OxiCloud/internal/contract"
	"github.com/AtalayaLabs/OxiCloud/internal/download"
	"github.com/AtalayaLabs/OxiCloud/internal/objectstore"
	"github.com/jackc/pgx/v5"
)

// CapturePreview uses the live namespace and the same generation pin as the
// original route. The read grant does not imply original-download authority.
func (s Store) CapturePreview(ctx context.Context, tx pgx.Tx, p contract.Principal, id contract.FileID, pin string) (contract.Version, string, error) {
	if err := lockedFiles(ctx, tx, []string{string(id)}); err != nil {
		return contract.Version{}, "", err
	}
	n, err := require(ctx, tx, p, string(id), "file", readLevel, false)
	if err != nil {
		return contract.Version{}, "", downloadError(err)
	}
	version, _, err := currentVersion(ctx, tx, n)
	if err != nil {
		return version, "", err
	}
	// A legacy adapter being able to read a generation does not admit it
	// through the browser media surface.
	if version.Object.Backend != objectstore.Backend {
		return version, "", download.ErrNotFound
	}
	return version, n.name, addPin(ctx, tx, "original", pin, version.Object)
}
