ALTER TABLE oxi_go.nodes ADD COLUMN trashed_at timestamptz,
  ADD COLUMN trashed_by uuid REFERENCES oxi_go.users;
UPDATE oxi_go.nodes SET trashed_at=modified_at WHERE trashed;
ALTER TABLE oxi_go.nodes ADD CONSTRAINT oxi_trash_provenance CHECK (
  trashed = (trashed_at IS NOT NULL) AND (trashed OR trashed_by IS NULL)
);

CREATE INDEX oxi_node_children ON oxi_go.nodes(parent_id,id);
CREATE INDEX oxi_trash_drive ON oxi_go.nodes(drive_id,trashed_at,id) WHERE trashed;
CREATE INDEX oxi_trash_date ON oxi_go.nodes(trashed_at,id) WHERE trashed;
CREATE INDEX oxi_trash_name ON oxi_go.nodes(drive_id,name,id) WHERE trashed;
CREATE INDEX oxi_version_file ON oxi_go.versions(file_id);
CREATE INDEX oxi_fileops_grant_node ON oxi_go.grants(node_id);

-- Receipt references are identifiers rather than foreign keys. They
-- survive a later move or purge without retaining the resource or bytes.
CREATE TABLE oxi_go.file_copy_receipts (
  actor_id uuid NOT NULL REFERENCES oxi_go.users,
  request_key uuid NOT NULL,
  source_id uuid NOT NULL,
  destination_id uuid NOT NULL,
  copied_id uuid NOT NULL,
  result jsonb NOT NULL,
  PRIMARY KEY (actor_id,request_key,source_id)
);

CREATE TABLE oxi_go.trash_empty_receipts (
  actor_id uuid NOT NULL REFERENCES oxi_go.users,
  request_key uuid NOT NULL,
  drive_id uuid,
  PRIMARY KEY (actor_id,request_key)
);
