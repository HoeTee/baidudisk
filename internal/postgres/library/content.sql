CREATE TABLE oxi_go.library_content_queue (
  node_id uuid PRIMARY KEY REFERENCES oxi_go.nodes ON DELETE CASCADE,
  source_version uuid NOT NULL,
  attempts integer NOT NULL DEFAULT 0,
  ready_at timestamptz NOT NULL DEFAULT statement_timestamp()
);
CREATE INDEX oxi_library_content_ready ON oxi_go.library_content_queue(ready_at,node_id);

CREATE TABLE oxi_go.library_content (
  node_id uuid PRIMARY KEY REFERENCES oxi_go.nodes ON DELETE CASCADE,
  source_version uuid NOT NULL,
  words tsvector NOT NULL,
  FOREIGN KEY(node_id,source_version) REFERENCES oxi_go.versions (file_id,id) ON DELETE CASCADE
);
CREATE INDEX oxi_library_content_words ON oxi_go.library_content USING gin(words);

CREATE FUNCTION oxi_go.library_queue_head() RETURNS trigger LANGUAGE plpgsql
SET search_path = pg_catalog AS $$
BEGIN
  IF TG_OP = 'UPDATE' THEN
    IF OLD.current_version IS NOT DISTINCT FROM NEW.current_version THEN
      RETURN NEW;
    END IF;
  END IF;
  IF NEW.current_version IS NOT NULL THEN
    INSERT INTO oxi_go.library_content_queue(node_id,source_version)
      VALUES(NEW.id,NEW.current_version)
      ON CONFLICT(node_id) DO UPDATE SET
        source_version=excluded.source_version, attempts=0, ready_at=excluded.ready_at;
  END IF;
  RETURN NEW;
END;
$$;

CREATE TRIGGER oxi_library_index_head AFTER INSERT OR UPDATE OF current_version
  ON oxi_go.nodes FOR EACH ROW EXECUTE FUNCTION oxi_go.library_queue_head();

INSERT INTO oxi_go.library_content_queue(node_id,source_version)
  SELECT id,current_version FROM oxi_go.nodes WHERE current_version IS NOT NULL;
