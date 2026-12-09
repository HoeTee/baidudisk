CREATE SCHEMA u1_fixture;
CREATE TABLE u1_fixture.policy (id integer PRIMARY KEY);
INSERT INTO u1_fixture.policy VALUES (1);
CREATE TABLE u1_fixture.sessions (
    id uuid PRIMARY KEY, owner_id uuid NOT NULL,
    expires_at timestamptz NOT NULL DEFAULT clock_timestamp() + interval '1 hour', revoked boolean NOT NULL DEFAULT false
);
CREATE TABLE u1_fixture.folders (id uuid PRIMARY KEY, denied_commit boolean NOT NULL DEFAULT false);
CREATE TABLE u1_fixture.grants (
    folder_id uuid REFERENCES u1_fixture.folders(id), owner_id uuid,
    can_upload boolean NOT NULL DEFAULT true, can_replace boolean NOT NULL DEFAULT true,
    expires_at timestamptz NOT NULL DEFAULT clock_timestamp() + interval '1 hour',
    PRIMARY KEY (folder_id, owner_id)
);
CREATE TABLE u1_fixture.quota (
    kind text, id uuid, usage bigint NOT NULL DEFAULT 0 CHECK (usage >= 0), capacity bigint NOT NULL,
    PRIMARY KEY (kind,id), CHECK (usage <= capacity)
);
CREATE TABLE u1_fixture.objects (
    backend text, key text, size bigint NOT NULL, digest bytea NOT NULL, preparing boolean NOT NULL DEFAULT true,
    PRIMARY KEY (backend,key)
);
CREATE TABLE u1_fixture.files (
    id uuid PRIMARY KEY, folder uuid NOT NULL REFERENCES u1_fixture.folders(id),
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(), current_version uuid
);
CREATE TABLE u1_fixture.versions (
    id uuid PRIMARY KEY, file_id uuid NOT NULL REFERENCES u1_fixture.files(id),
    backend text NOT NULL, object_key text NOT NULL, size bigint NOT NULL, mime text NOT NULL,
    modified_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    FOREIGN KEY (backend,object_key) REFERENCES u1_fixture.objects(backend,key),
    UNIQUE (file_id,id)
);
ALTER TABLE u1_fixture.files ADD FOREIGN KEY (id,current_version) REFERENCES u1_fixture.versions(file_id,id);
CREATE TABLE u1_fixture.slots (
    folder uuid REFERENCES u1_fixture.folders(id), name text, file_id uuid REFERENCES u1_fixture.files(id),
    PRIMARY KEY (folder,name)
);
CREATE TABLE u1_fixture.usage_events (
    version uuid PRIMARY KEY REFERENCES u1_fixture.versions(id), delta bigint NOT NULL
);
