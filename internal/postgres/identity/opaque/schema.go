package opaque

const SchemaSQL = `
CREATE TABLE oxi_go.opaque_envelopes (
    user_id uuid PRIMARY KEY REFERENCES oxi_go.users(id) ON DELETE CASCADE,
    revision uuid NOT NULL,
    record bytea NOT NULL CHECK (octet_length(record)=192),
    ksf_memory bigint,
    ksf_iterations bigint,
    ksf_parallelism bigint,
    migrated boolean NOT NULL DEFAULT false,
    CHECK (num_nonnulls(ksf_memory, ksf_iterations, ksf_parallelism) IN (0,3)),
    CHECK (ksf_memory BETWEEN 8 * ksf_parallelism AND 2097152
      AND ksf_iterations BETWEEN 1 AND 20 AND ksf_parallelism BETWEEN 1 AND 16)
);
CREATE TABLE oxi_go.opaque_registrations (
    session_id uuid PRIMARY KEY REFERENCES oxi_go.sessions(id) ON DELETE CASCADE,
    user_id uuid NOT NULL REFERENCES oxi_go.users(id) ON DELETE CASCADE,
    expires_at timestamptz NOT NULL
);
CREATE INDEX oxi_opaque_registration_user ON oxi_go.opaque_registrations(user_id);

CREATE FUNCTION oxi_go.clear_opaque_on_password_change() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    DELETE FROM oxi_go.opaque_registrations WHERE user_id = NEW.id;
    DELETE FROM oxi_go.opaque_envelopes WHERE user_id = NEW.id;
    RETURN NEW;
END
$$;
CREATE TRIGGER oxi_opaque_credential_changed
AFTER UPDATE OF password ON oxi_go.users
FOR EACH ROW WHEN (OLD.password IS DISTINCT FROM NEW.password)
EXECUTE FUNCTION oxi_go.clear_opaque_on_password_change();
`
