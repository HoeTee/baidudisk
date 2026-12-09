package team

// HandoffSchemaSQL is ledger revision 13: the enterprise offboarding layer. It
// is appended as independent DDL and never edits a frozen revision, so the
// fingerprints of revisions 1-12 stay as recorded.
//
// Three pieces:
//   - oxi_go.asset_handoffs is the durable record of one employee-offboarding
//     asset handoff. idempotency_key is unique: a replayed request returns the
//     stored result instead of moving the tree twice. status and cursor track
//     the batched move; the row is written in the same transaction as the move,
//     so a reader only ever sees 'completed'. The user and folder columns carry
//     no foreign key on purpose: the record must outlive the departing account
//     and the recipient may delete the handoff folder later.
//   - oxi_go.public_links.mode is the download-or-upload-only link kind. The
//     column lands here, with a constant default, so the next stage does not
//     have to mutate the ledger again; no reader depends on it yet.
//   - oxi_node_drive serves the whole-drive keyset scan the handoff moves by.
//     Without it every batch of the move would scan oxi_go.nodes.
//
// Cost at 10k users: the column takes a constant default and is metadata-only,
// the table is empty, and the index is one build over oxi_go.nodes.
const HandoffSchemaSQL = `CREATE TABLE oxi_go.asset_handoffs (
  id uuid PRIMARY KEY,
  idempotency_key text UNIQUE NOT NULL CHECK (length(btrim(idempotency_key)) BETWEEN 1 AND 255),
  source_user_id uuid NOT NULL,
  target_user_id uuid NOT NULL,
  handoff_folder_id uuid,
  status text NOT NULL CHECK (status IN ('running','completed')),
  cursor text,
  transferred_files bigint NOT NULL DEFAULT 0 CHECK (transferred_files >= 0),
  transferred_bytes bigint NOT NULL DEFAULT 0 CHECK (transferred_bytes >= 0),
  transferred_drives integer NOT NULL DEFAULT 0 CHECK (transferred_drives >= 0),
  created_by uuid NOT NULL,
  created_at timestamptz NOT NULL DEFAULT now(),
  updated_at timestamptz NOT NULL DEFAULT now(),
  CHECK (source_user_id <> target_user_id)
);
CREATE INDEX asset_handoffs_source ON oxi_go.asset_handoffs(source_user_id, created_at DESC);
CREATE INDEX oxi_node_drive ON oxi_go.nodes(drive_id, id) WHERE parent_id IS NOT NULL;
ALTER TABLE oxi_go.public_links ADD COLUMN mode text NOT NULL DEFAULT 'download' CHECK (mode IN ('download','upload_only'))`
