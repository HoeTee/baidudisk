CREATE TABLE oxi_go.notification_clocks (
  user_id uuid PRIMARY KEY REFERENCES oxi_go.users ON DELETE CASCADE,
  created_at timestamptz NOT NULL
);

CREATE TABLE oxi_go.notifications (
  id uuid PRIMARY KEY,
  user_id uuid NOT NULL REFERENCES oxi_go.users ON DELETE CASCADE,
  kind text NOT NULL,
  payload jsonb NOT NULL CHECK (jsonb_typeof(payload)='object'),
  created_at timestamptz NOT NULL,
  read_at timestamptz
);
CREATE UNIQUE INDEX oxi_notifications_page ON oxi_go.notifications(user_id,created_at DESC);
CREATE INDEX oxi_notifications_unread ON oxi_go.notifications(user_id,created_at DESC) WHERE read_at IS NULL;

CREATE TABLE oxi_go.notification_outbox (
  id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  event_key text NOT NULL,
  recipient_id uuid REFERENCES oxi_go.users ON DELETE CASCADE,
  folder_id uuid,
  grant_id uuid,
  granter_id uuid,
  ready_at timestamptz NOT NULL DEFAULT clock_timestamp(),
  attempts integer NOT NULL DEFAULT 0,
  CHECK ((folder_id IS NOT NULL AND recipient_id IS NULL AND grant_id IS NULL AND granter_id IS NULL)
      OR (recipient_id IS NOT NULL AND grant_id IS NOT NULL AND folder_id IS NULL AND granter_id IS NOT NULL))

);
CREATE UNIQUE INDEX oxi_outbox_recipient ON oxi_go.notification_outbox(event_key,recipient_id) WHERE recipient_id IS NOT NULL;
CREATE UNIQUE INDEX oxi_outbox_folder ON oxi_go.notification_outbox(event_key,folder_id) WHERE folder_id IS NOT NULL;
CREATE INDEX oxi_notification_outbox_ready ON oxi_go.notification_outbox(ready_at,id);

CREATE TABLE oxi_go.notification_receipts (
  event_key text NOT NULL,
  user_id uuid NOT NULL REFERENCES oxi_go.users ON DELETE CASCADE,
  settled_at timestamptz NOT NULL DEFAULT clock_timestamp(),
  outcome text NOT NULL CHECK (outcome IN ('delivered','ineligible')),
  PRIMARY KEY(event_key,user_id)
);

CREATE TABLE oxi_go.notification_throttles (
  grant_id uuid REFERENCES oxi_go.grants ON DELETE CASCADE,
  user_id uuid REFERENCES oxi_go.users ON DELETE CASCADE,
  last_enqueued_at timestamptz NOT NULL DEFAULT clock_timestamp(),
  PRIMARY KEY(grant_id,user_id)
);

CREATE TABLE oxi_go.realtime_tickets (
  digest bytea PRIMARY KEY CHECK (octet_length(digest)=32),
  session_id uuid NOT NULL REFERENCES oxi_go.sessions ON DELETE CASCADE,
  scopes text[] NOT NULL,
  expires_at timestamptz NOT NULL
);
CREATE INDEX oxi_realtime_tickets_expiry ON oxi_go.realtime_tickets(expires_at);
CREATE INDEX oxi_realtime_tickets_session ON oxi_go.realtime_tickets(session_id);

CREATE FUNCTION oxi_go.enqueue_folder_invalidation() RETURNS trigger
LANGUAGE plpgsql SET search_path=pg_catalog AS $$
BEGIN
  IF NEW.target_kind IN ('file','folder') AND NEW.action <> 'download_started' THEN
    INSERT INTO oxi_go.notification_outbox(event_key,folder_id)
      SELECT 'operation:' || NEW.event_id, id
      FROM (SELECT DISTINCT id FROM unnest(ARRAY[NEW.parent_before_id,NEW.parent_after_id]) AS id) AS parents
      WHERE id IS NOT NULL
      ON CONFLICT DO NOTHING;
  END IF;
  RETURN NEW;
END
$$;
CREATE TRIGGER operation_folder_invalidation AFTER INSERT ON oxi_go.operation_events
FOR EACH ROW EXECUTE FUNCTION oxi_go.enqueue_folder_invalidation();
