CREATE TABLE oxi_go.operator_runs (
  id uuid PRIMARY KEY,
  name text NOT NULL,
  owner_id uuid REFERENCES oxi_go.users,
  state text NOT NULL CHECK (state IN ('Running','Paused','Completed','Cancelled')),
  started_at timestamptz NOT NULL DEFAULT clock_timestamp(),
  progress_at timestamptz NOT NULL DEFAULT clock_timestamp(),
  staged_at timestamptz,
  finished_at timestamptz,
  params jsonb NOT NULL,
  cursor text NOT NULL DEFAULT '',
  staged text NOT NULL DEFAULT '',
  scanned bigint NOT NULL DEFAULT 0 CHECK (scanned >= 0),
  failures bigint NOT NULL DEFAULT 0 CHECK (failures >= 0),
  error_reason text NOT NULL DEFAULT '',
  severities jsonb NOT NULL DEFAULT '{}',
  CHECK (owner_id IS NOT NULL OR name = 'dedup_gc'),
  CHECK ((staged <> '') = (staged_at IS NOT NULL)),
  CHECK ((state IN ('Completed','Cancelled')) = (finished_at IS NOT NULL))
);
CREATE UNIQUE INDEX operator_runs_one_active ON oxi_go.operator_runs(owner_id,name) WHERE state IN ('Running','Paused');
CREATE UNIQUE INDEX operator_runs_gc_active ON oxi_go.operator_runs(name) WHERE name='dedup_gc' AND state IN ('Running','Paused');
CREATE INDEX operator_runs_gc_history ON oxi_go.operator_runs(started_at DESC,id DESC) WHERE name='dedup_gc';
CREATE INDEX operator_runs_owner_history ON oxi_go.operator_runs(owner_id,name,started_at DESC,id DESC);
CREATE INDEX operator_runs_queue ON oxi_go.operator_runs(progress_at,id) WHERE state='Running';
CREATE INDEX operator_runs_owner_retention ON oxi_go.operator_runs(owner_id,id) WHERE state IN ('Completed','Cancelled');

CREATE TABLE oxi_go.operator_findings (
  id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  run_id uuid NOT NULL REFERENCES oxi_go.operator_runs ON DELETE CASCADE,
  kind text NOT NULL,
  severity text NOT NULL,
  resource_id text NOT NULL,
  detail jsonb NOT NULL,
  created_at timestamptz NOT NULL DEFAULT clock_timestamp()
);
CREATE INDEX operator_findings_run ON oxi_go.operator_findings(run_id,id);

CREATE TABLE oxi_go.operator_banners (
  id uuid PRIMARY KEY,
  severity text NOT NULL CHECK (severity IN ('warning','notification')),
  body jsonb NOT NULL,
  starts_at timestamptz,
  expires_at timestamptz,
  created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
  created_by uuid NOT NULL REFERENCES oxi_go.users,
  CHECK (expires_at IS NULL OR starts_at IS NULL OR expires_at > starts_at)
);

CREATE TABLE oxi_go.operator_appearance (
  singleton boolean PRIMARY KEY DEFAULT true CHECK (singleton),
  theme_id text NOT NULL
);
