package team

// PoliciesSchemaSQL is ledger revision 12: the drive policy control plane.
// It is appended as independent DDL and never edits the frozen v2 SchemaSQL,
// whose fingerprint the migration ledger has already recorded.
//
// Three pieces:
//   - oxi_go.drive_policy_defaults holds one policy bag per drive kind. A
//     drive's effective policy is its kind's default overlaid with the drive's
//     own explicit overrides.
//   - oxi_go.drives.policy_overrides is that override bag. Four knobs were
//     already enforced through discrete columns before this revision
//     (writable, forbid_public_links, require_public_link_password,
//     max_public_link_days), and the code enforcing them still reads those
//     columns. The columns therefore stay the enforced truth and are derived
//     from the bag by trigger: override, else kind default, else column
//     default. Deriving in the database keeps every drive-creation path
//     consistent, including the ones outside the team package.
//   - oxi_go.drives.policy_effective is the resolved bag, maintained by the
//     same triggers. Readers reach it through to_jsonb(d), so a catalog
//     without this revision still lists drives.
//
// Cost at 10k users: both ADD COLUMNs take a constant default and are
// metadata-only, the backfill is one UPDATE over oxi_go.drives (about one row
// per user, no triggers on the table, no indexed column written), and the
// grants index is one scan.
const PoliciesSchemaSQL = `CREATE TABLE oxi_go.drive_policy_defaults (
  kind text PRIMARY KEY CHECK (kind IN ('personal','shared')),
  policies jsonb NOT NULL DEFAULT '{}'::jsonb,
  updated_at timestamptz NOT NULL DEFAULT statement_timestamp(),
  updated_by uuid
);
INSERT INTO oxi_go.drive_policy_defaults(kind,policies) VALUES ('personal','{}'),('shared','{}')
  ON CONFLICT (kind) DO NOTHING;

ALTER TABLE oxi_go.drives
  ADD COLUMN policy_overrides jsonb NOT NULL DEFAULT '{}'::jsonb,
  ADD COLUMN policy_effective jsonb NOT NULL DEFAULT '{}'::jsonb;

CREATE FUNCTION oxi_go.resolve_drive_policy(bag jsonb, links boolean, password boolean, days integer, writable boolean)
RETURNS jsonb LANGUAGE sql IMMUTABLE AS $$
  SELECT bag || jsonb_build_object('forbid_public_links', links, 'require_public_link_password', password, 'read_only', NOT writable)
         || CASE WHEN days IS NULL THEN '{}'::jsonb ELSE jsonb_build_object('max_public_link_days', days) END
$$;

-- A column that already left its default was a deliberate decision made
-- before the bag existed. Record it, or the next default change would
-- silently overwrite it.
UPDATE oxi_go.drives d SET
  policy_overrides = policy_overrides || jsonb_strip_nulls(jsonb_build_object(
    'forbid_public_links', CASE WHEN d.forbid_public_links THEN true END,
    'require_public_link_password', CASE WHEN d.require_public_link_password THEN true END,
    'max_public_link_days', d.max_public_link_days,
    'read_only', CASE WHEN NOT d.writable THEN true END)),
  policy_effective = oxi_go.resolve_drive_policy(
    coalesce((SELECT p.policies FROM oxi_go.drive_policy_defaults p WHERE p.kind = d.kind), '{}'::jsonb),
    d.forbid_public_links, d.require_public_link_password, d.max_public_link_days, d.writable);

CREATE FUNCTION oxi_go.derive_drive_policy() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
  bag jsonb;
BEGIN
  SELECT coalesce(policies, '{}'::jsonb) INTO bag FROM oxi_go.drive_policy_defaults WHERE kind = NEW.kind;
  bag = coalesce(bag, '{}') || coalesce(NEW.policy_overrides, '{}');
  NEW.forbid_public_links = coalesce((bag->>'forbid_public_links')::boolean, false);
  NEW.require_public_link_password = coalesce((bag->>'require_public_link_password')::boolean, false);
  NEW.max_public_link_days = (bag->>'max_public_link_days')::integer;
  NEW.writable = NOT coalesce((NEW.policy_overrides->>'read_only')::boolean, false);
  NEW.policy_effective = oxi_go.resolve_drive_policy(bag, NEW.forbid_public_links, NEW.require_public_link_password,
    NEW.max_public_link_days, NEW.writable);
  RETURN NEW;
END $$;

CREATE TRIGGER oxi_drive_policy_columns BEFORE INSERT OR UPDATE OF policy_overrides ON oxi_go.drives
  FOR EACH ROW EXECUTE FUNCTION oxi_go.derive_drive_policy();

CREATE FUNCTION oxi_go.apply_drive_policy_defaults() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
  WITH derived AS (
    SELECT k.*, oxi_go.resolve_drive_policy(NEW.policies || k.overrides, k.links, k.password, k.days, k.writable) AS effective
    FROM (
      SELECT d.id, d.writable, d.policy_overrides AS overrides,
        coalesce((d.policy_overrides->>'forbid_public_links')::boolean, (NEW.policies->>'forbid_public_links')::boolean, false) AS links,
        coalesce((d.policy_overrides->>'require_public_link_password')::boolean, (NEW.policies->>'require_public_link_password')::boolean, false) AS password,
        coalesce((d.policy_overrides->>'max_public_link_days')::integer, (NEW.policies->>'max_public_link_days')::integer) AS days
      FROM oxi_go.drives d WHERE d.kind = NEW.kind
    ) k
  )
  UPDATE oxi_go.drives d
     SET forbid_public_links = derived.links, require_public_link_password = derived.password,
         max_public_link_days = derived.days, policy_effective = derived.effective
    FROM derived WHERE d.id = derived.id
     AND (d.forbid_public_links, d.require_public_link_password, d.max_public_link_days, d.policy_effective)
         IS DISTINCT FROM (derived.links, derived.password, derived.days, derived.effective);
  RETURN NEW;
END $$;

CREATE TRIGGER oxi_drive_policy_defaults AFTER INSERT OR UPDATE OF policies ON oxi_go.drive_policy_defaults
  FOR EACH ROW EXECUTE FUNCTION oxi_go.apply_drive_policy_defaults();

CREATE INDEX oxi_grant_granter ON oxi_go.grants(granted_by, node_id) WHERE granted_by IS NOT NULL`
