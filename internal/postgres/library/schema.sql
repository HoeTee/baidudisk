CREATE EXTENSION IF NOT EXISTS pg_trgm WITH SCHEMA public;

CREATE INDEX oxi_library_name_contains ON oxi_go.nodes
  USING gin (lower(name COLLATE "default") public.gin_trgm_ops)
  WHERE NOT trashed AND parent_id IS NOT NULL;
CREATE INDEX oxi_library_name_prefix ON oxi_go.nodes
  (lower(name COLLATE "default") text_pattern_ops)
  WHERE NOT trashed AND parent_id IS NOT NULL;

CREATE TABLE oxi_go.library_marks (
  id uuid NOT NULL UNIQUE DEFAULT gen_random_uuid(),
  actor_id uuid NOT NULL REFERENCES oxi_go.users ON DELETE CASCADE,
  node_id uuid NOT NULL REFERENCES oxi_go.nodes ON DELETE CASCADE,
  collection text NOT NULL CHECK (collection IN ('favorites','recent')),
  marked_at timestamptz NOT NULL DEFAULT statement_timestamp(),
  PRIMARY KEY (actor_id,collection,node_id)
);
CREATE INDEX oxi_library_marks_time ON oxi_go.library_marks(actor_id,collection,marked_at DESC,node_id DESC);
CREATE INDEX oxi_library_marks_node ON oxi_go.library_marks(node_id);
