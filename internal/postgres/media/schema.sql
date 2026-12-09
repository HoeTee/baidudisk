CREATE INDEX oxi_media_drive_modified ON oxi_go.nodes(drive_id,modified_at,id) WHERE kind='file' AND NOT trashed;
CREATE INDEX oxi_media_drive_created ON oxi_go.nodes(drive_id,created_at,id) WHERE kind='file' AND NOT trashed;

CREATE TABLE oxi_go.media_playlists (
  id uuid PRIMARY KEY,
  owner_id uuid NOT NULL REFERENCES oxi_go.users ON DELETE CASCADE,
  name text NOT NULL,
  description text,
  cover_file_id uuid REFERENCES oxi_go.nodes ON DELETE SET NULL,
  created_at timestamptz NOT NULL DEFAULT statement_timestamp(),
  updated_at timestamptz NOT NULL DEFAULT statement_timestamp()
);
CREATE INDEX oxi_media_playlist_owner ON oxi_go.media_playlists(owner_id,id);

CREATE TABLE oxi_go.media_playlist_tracks (
  id uuid PRIMARY KEY,
  playlist_id uuid NOT NULL REFERENCES oxi_go.media_playlists ON DELETE CASCADE,
  file_id uuid NOT NULL REFERENCES oxi_go.nodes ON DELETE CASCADE,
  position bigint NOT NULL CHECK (position >= 0),
  added_at timestamptz NOT NULL DEFAULT statement_timestamp(),
  UNIQUE (playlist_id,file_id),
  UNIQUE (playlist_id,position) DEFERRABLE INITIALLY DEFERRED
);
CREATE INDEX oxi_media_playlist_track_file ON oxi_go.media_playlist_tracks(file_id);

CREATE TABLE oxi_go.media_playlist_shares (
  playlist_id uuid NOT NULL REFERENCES oxi_go.media_playlists ON DELETE CASCADE,
  user_id uuid NOT NULL REFERENCES oxi_go.users ON DELETE CASCADE,
  can_write boolean NOT NULL,
  PRIMARY KEY (playlist_id,user_id)
);
CREATE INDEX oxi_media_playlist_recipient ON oxi_go.media_playlist_shares(user_id,playlist_id);
