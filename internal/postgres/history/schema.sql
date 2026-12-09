-- Keep dates unknown for pre-history rows. Importers can supply proven dates.
ALTER TABLE oxi_go.versions ADD COLUMN created_at timestamptz;
ALTER TABLE oxi_go.versions ALTER COLUMN created_at SET DEFAULT clock_timestamp();
CREATE INDEX oxi_history_order ON oxi_go.versions (file_id, (coalesce(created_at, '-infinity'::timestamptz)) DESC, id DESC);
