package media

import (
	"context"

	"github.com/AtalayaLabs/OxiCloud/internal/contract"
	"github.com/AtalayaLabs/OxiCloud/internal/download"
	"github.com/AtalayaLabs/OxiCloud/internal/postgres/core"
	pgdownload "github.com/AtalayaLabs/OxiCloud/internal/postgres/download"
	"github.com/jackc/pgx/v5"
)

type previewCatalog struct{ core.Store }

func (s previewCatalog) CaptureOriginal(ctx context.Context, tx pgx.Tx, p contract.Principal, id contract.FileID, pin string) (contract.Version, string, error) {
	return s.CapturePreview(ctx, tx, p, id, pin)
}

// PreviewPins reuses original-pin transaction and cleanup semantics while
// applying the live read grant used by the inline representation.
func PreviewPins(s core.Store) download.PinOriginal {
	return pgdownload.Originals(s.Pool, previewCatalog{s})
}
