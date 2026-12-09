ALTER TABLE oxi_go.users ALTER COLUMN password DROP NOT NULL;
ALTER TABLE oxi_go.users ADD CONSTRAINT identity_provider_password_policy
 CHECK (password IS NOT NULL OR (external AND role='user'));

CREATE TABLE oxi_go.identity_oidc_links (
 issuer text NOT NULL CHECK (char_length(issuer) BETWEEN 1 AND 1024),
 subject text NOT NULL CHECK (char_length(subject) BETWEEN 1 AND 255),
 user_id uuid NOT NULL UNIQUE REFERENCES oxi_go.users(id) ON DELETE CASCADE,
 generation uuid NOT NULL DEFAULT gen_random_uuid(),
 PRIMARY KEY (issuer,subject)
);

CREATE TABLE oxi_go.identity_mail_eligibility (
 user_id uuid PRIMARY KEY REFERENCES oxi_go.users(id) ON DELETE CASCADE,
 mailbox text NOT NULL UNIQUE CHECK (mailbox=lower(mailbox) AND char_length(mailbox) BETWEEN 3 AND 254)
);

CREATE TABLE oxi_go.identity_provider_sessions (
 session_id uuid PRIMARY KEY REFERENCES oxi_go.sessions(id) ON DELETE CASCADE,
 kind text NOT NULL CHECK (kind IN ('oidc','mail')),
 issuer text NOT NULL DEFAULT '',
 subject text NOT NULL DEFAULT '',
 sid text NOT NULL DEFAULT '',
 mailbox text NOT NULL DEFAULT '',
 issued_at timestamptz,
 CHECK ((kind='oidc' AND issuer<>'' AND subject<>'' AND mailbox='' AND issued_at IS NOT NULL) OR
        (kind='mail' AND mailbox<>'' AND issuer='' AND subject='' AND sid='' AND issued_at IS NULL))
);
CREATE INDEX identity_provider_subject ON oxi_go.identity_provider_sessions(issuer,subject) WHERE kind='oidc';
CREATE INDEX identity_provider_sid ON oxi_go.identity_provider_sessions(issuer,sid) WHERE kind='oidc' AND sid<>'';

CREATE TABLE oxi_go.identity_browser_flows (
 kind text NOT NULL CHECK (kind IN ('oidc_authorize','oidc_exchange','mail')),
 digest bytea NOT NULL CHECK (octet_length(digest)=32),
 browser bytea NOT NULL CHECK (octet_length(browser)=32),
 expires_at timestamptz NOT NULL,
 payload jsonb NOT NULL,
 PRIMARY KEY (kind,digest)
);
CREATE INDEX identity_browser_expiry ON oxi_go.identity_browser_flows(kind,expires_at);
CREATE UNIQUE INDEX identity_mail_pending ON oxi_go.identity_browser_flows((payload->>'User')) WHERE kind='mail';

CREATE TABLE oxi_go.identity_provider_logout (
 issuer text NOT NULL,
 jti text NOT NULL,
 subject text NOT NULL,
 sid text NOT NULL,
 issued_at timestamptz NOT NULL,
 expires_at timestamptz NOT NULL,
 PRIMARY KEY (issuer,jti)
);
CREATE INDEX identity_provider_logout_expiry ON oxi_go.identity_provider_logout(expires_at);
CREATE INDEX identity_provider_logout_targets ON oxi_go.identity_provider_logout(issuer,issued_at);

CREATE TABLE oxi_go.identity_mail_rate (
 hour_bucket bigint NOT NULL,
 peer text NOT NULL,
 sends integer NOT NULL CHECK (sends>0),
 PRIMARY KEY (hour_bucket,peer)
);