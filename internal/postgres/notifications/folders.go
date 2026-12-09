package notifications

import (
	"context"
	"fmt"

	"github.com/AtalayaLabs/OxiCloud/internal/operations"
	"github.com/jackc/pgx/v5"
)

// EnqueueFolderInvalidation covers mutations with no operation event (for
// example creating a folder). Call it on the same transaction as the write.
func EnqueueFolderInvalidation(ctx context.Context, tx pgx.Tx, mutationID string, folderIDs ...string) error {
	if !operations.ValidID(mutationID) || len(folderIDs) == 0 || len(folderIDs) > 64 {
		return fmt.Errorf("invalid folder invalidation: %w", operations.ErrInvalid)
	}
	for _, id := range folderIDs {
		if !operations.ValidID(id) {
			return fmt.Errorf("invalid invalidation topic: %w", operations.ErrInvalid)
		}
	}
	_, err := tx.Exec(ctx, `INSERT INTO oxi_go.notification_outbox(event_key,folder_id)
 SELECT 'mutation:' || $1,id FROM unnest($2::uuid[]) AS id ON CONFLICT DO NOTHING`, mutationID, folderIDs)
	return err
}
