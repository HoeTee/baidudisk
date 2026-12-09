package library

import (
	"context"
	"log/slog"
	"time"

	"github.com/AtalayaLabs/OxiCloud/internal/contract"
)

// RunContentWorker runs until ctx is canceled. Start only when ContentSchema
// is admitted and content search is enabled.
func (s Store) RunContentWorker(ctx context.Context, objects contract.ObjectReader) {
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	for ctx.Err() == nil {
		if _, err := s.IndexLibraryContent(ctx, objects, 16); err != nil && ctx.Err() == nil {
			slog.Warn("library content indexing will retry", "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
