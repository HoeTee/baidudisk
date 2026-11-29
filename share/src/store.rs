use std::sync::Arc;

use chrono::{DateTime, Duration, Utc};
use tokio::sync::Mutex;
use tokio_postgres::Client;
use uuid::Uuid;

use crate::admit::{ShareItem, ShareLife, UserId};

const SCHEMA: &str = r#"
CREATE SCHEMA IF NOT EXISTS baidudisk_share;

CREATE TABLE IF NOT EXISTS baidudisk_share.shares (
    id UUID PRIMARY KEY,
    owner_id UUID NOT NULL,
    item_kind TEXT NOT NULL CHECK (item_kind IN ('file', 'folder')),
    item_id UUID NOT NULL,
    code_hash TEXT,
    expires_at TIMESTAMPTZ,
    revoked_at TIMESTAMPTZ,
    reader_grant_id UUID,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

ALTER TABLE baidudisk_share.shares ADD COLUMN IF NOT EXISTS reader_grant_id UUID;

CREATE TABLE IF NOT EXISTS baidudisk_share.share_recipients (
    share_id UUID NOT NULL REFERENCES baidudisk_share.shares (id),
    user_id UUID NOT NULL,
    PRIMARY KEY (share_id, user_id)
);

CREATE TABLE IF NOT EXISTS baidudisk_share.share_events (
    id UUID PRIMARY KEY,
    share_id UUID NOT NULL REFERENCES baidudisk_share.shares (id),
    actor_id UUID NOT NULL,
    kind TEXT NOT NULL CHECK (kind IN ('preview', 'download', 'save')),
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
"#;

#[derive(Clone, Debug)]
pub struct ShareRecord {
    pub id: Uuid,
    pub owner_id: UserId,
    pub item: ShareItem,
    pub item_id: Uuid,
    pub code_hash: Option<String>,
    pub life: ShareLife,
    pub reader_grant_id: Option<Uuid>,
}

#[derive(Clone, Debug)]
pub struct DashRow {
    pub id: Uuid,
    pub owner_id: Uuid,
    pub item_kind: String,
    pub item_id: Uuid,
    pub preview_count: i64,
    pub download_count: i64,
    pub save_count: i64,
}

#[derive(Clone)]
pub struct Store {
    client: Arc<Mutex<Client>>,
}

impl Store {
    pub async fn connect(password: &str) -> Result<Self, tokio_postgres::Error> {
        let mut config = tokio_postgres::Config::new();
        config.host("127.0.0.1");
        config.port(5432);
        config.user("baidudisk");
        config.password(password);
        config.dbname("baidudisk");
        let (client, connection) = config.connect(tokio_postgres::NoTls).await?;
        tokio::spawn(async move {
            let _ = connection.await;
        });
        Ok(Self {
            client: Arc::new(Mutex::new(client)),
        })
    }

    pub async fn ensure_schema(&self) -> Result<(), tokio_postgres::Error> {
        let mut client = self.client.lock().await;
        let tx = client.transaction().await?;
        tx.batch_execute(&format!("SELECT pg_advisory_xact_lock(804020);\n{SCHEMA}"))
            .await?;
        tx.commit().await
    }

    pub async fn insert(
        &self,
        owner_id: UserId,
        item: ShareItem,
        item_id: Uuid,
        recipient_id: UserId,
        code_hash: Option<String>,
        expires_at: Option<DateTime<Utc>>,
        reader_grant_id: Uuid,
    ) -> Result<Uuid, tokio_postgres::Error> {
        let id = Uuid::new_v4();
        let mut client = self.client.lock().await;
        let tx = client.transaction().await?;
        tx.execute(
            "INSERT INTO baidudisk_share.shares
                (id, owner_id, item_kind, item_id, code_hash, expires_at, reader_grant_id)
             VALUES ($1, $2, $3, $4, $5, $6, $7)",
            &[
                &id,
                &owner_id.as_uuid(),
                &kind_str(item),
                &item_id,
                &code_hash,
                &expires_at,
                &reader_grant_id,
            ],
        )
        .await?;
        tx.execute(
            "INSERT INTO baidudisk_share.share_recipients (share_id, user_id) VALUES ($1, $2)",
            &[&id, &recipient_id.as_uuid()],
        )
        .await?;
        tx.commit().await?;
        Ok(id)
    }

    pub async fn load(&self, id: Uuid) -> Result<Option<(ShareRecord, Vec<UserId>)>, StoreError> {
        let client = self.client.lock().await;
        let row = client
            .query_opt(
                "SELECT id, owner_id, item_kind, item_id, code_hash, expires_at, revoked_at, reader_grant_id
                 FROM baidudisk_share.shares WHERE id = $1",
                &[&id],
            )
            .await
            .map_err(|_| StoreError::Postgres)?;
        let Some(row) = row else {
            return Ok(None);
        };
        let record = record_from_row(&row)?;
        let recipients = client
            .query(
                "SELECT user_id FROM baidudisk_share.share_recipients WHERE share_id = $1",
                &[&id],
            )
            .await
            .map_err(|_| StoreError::Postgres)?;
        let recipient_ids = recipients
            .iter()
            .map(|row| UserId::new(row.get(0)))
            .collect();
        Ok(Some((record, recipient_ids)))
    }

    pub async fn other_live(
        &self,
        item_id: Uuid,
        except: Uuid,
    ) -> Result<bool, tokio_postgres::Error> {
        let client = self.client.lock().await;
        let row = client
            .query_one(
                "SELECT EXISTS (
                    SELECT 1 FROM baidudisk_share.shares
                    WHERE item_id = $1 AND id <> $2 AND revoked_at IS NULL
                 )",
                &[&item_id, &except],
            )
            .await?;
        let exists: bool = row.get(0);
        Ok(exists)
    }

    /// Sets revoked_at once. A second call leaves the original timestamp.
    pub async fn revoke(
        &self,
        id: Uuid,
        owner_id: UserId,
        now: DateTime<Utc>,
    ) -> Result<bool, tokio_postgres::Error> {
        let client = self.client.lock().await;
        let updated = client
            .execute(
                "UPDATE baidudisk_share.shares
                 SET revoked_at = COALESCE(revoked_at, $3)
                 WHERE id = $1 AND owner_id = $2",
                &[&id, &owner_id.as_uuid(), &now],
            )
            .await?;
        Ok(updated == 1)
    }

    pub async fn record_preview(
        &self,
        share_id: Uuid,
        actor_id: UserId,
        now: DateTime<Utc>,
    ) -> Result<(), tokio_postgres::Error> {
        let cutoff = now - Duration::seconds(60);
        let mut client = self.client.lock().await;
        let tx = client.transaction().await?;
        tx.execute(
            "SELECT id FROM baidudisk_share.shares WHERE id = $1 FOR UPDATE",
            &[&share_id],
        )
        .await?;
        tx.execute(
            "INSERT INTO baidudisk_share.share_events (id, share_id, actor_id, kind, created_at)
             SELECT $1, $2, $3, 'preview', $4
             WHERE NOT EXISTS (
                 SELECT 1 FROM baidudisk_share.share_events
                 WHERE share_id = $2 AND actor_id = $3 AND kind = 'preview' AND created_at > $5
             )",
            &[
                &Uuid::new_v4(),
                &share_id,
                &actor_id.as_uuid(),
                &now,
                &cutoff,
            ],
        )
        .await?;
        tx.commit().await?;
        Ok(())
    }

    pub async fn record_once(
        &self,
        share_id: Uuid,
        actor_id: UserId,
        kind: &str,
        now: DateTime<Utc>,
    ) -> Result<(), tokio_postgres::Error> {
        let client = self.client.lock().await;
        client
            .execute(
                "INSERT INTO baidudisk_share.share_events (id, share_id, actor_id, kind, created_at)
                 VALUES ($1, $2, $3, $4, $5)",
                &[&Uuid::new_v4(), &share_id, &actor_id.as_uuid(), &kind, &now],
            )
            .await?;
        Ok(())
    }

    pub async fn dashboard(
        &self,
        caller: UserId,
        see_all: bool,
    ) -> Result<Vec<DashRow>, tokio_postgres::Error> {
        let client = self.client.lock().await;
        let rows = client
            .query(
                "SELECT s.id, s.owner_id, s.item_kind, s.item_id,
                        COUNT(e.id) FILTER (WHERE e.kind = 'preview'),
                        COUNT(e.id) FILTER (WHERE e.kind = 'download'),
                        COUNT(e.id) FILTER (WHERE e.kind = 'save')
                 FROM baidudisk_share.shares s
                 LEFT JOIN baidudisk_share.share_events e ON e.share_id = s.id
                 WHERE $1::bool OR s.owner_id = $2
                 GROUP BY s.id, s.owner_id, s.item_kind, s.item_id, s.created_at
                 ORDER BY s.created_at",
                &[&see_all, &caller.as_uuid()],
            )
            .await?;
        Ok(rows
            .iter()
            .map(|row| DashRow {
                id: row.get(0),
                owner_id: row.get(1),
                item_kind: row.get(2),
                item_id: row.get(3),
                preview_count: row.get(4),
                download_count: row.get(5),
                save_count: row.get(6),
            })
            .collect())
    }
}

#[derive(Debug)]
pub enum StoreError {
    Postgres,
    Kind,
}

fn kind_str(item: ShareItem) -> &'static str {
    match item {
        ShareItem::File => "file",
        ShareItem::Folder => "folder",
    }
}

fn record_from_row(row: &tokio_postgres::Row) -> Result<ShareRecord, StoreError> {
    let item_kind: String = row.get(2);
    let item = match item_kind.as_str() {
        "file" => ShareItem::File,
        "folder" => ShareItem::Folder,
        _ => return Err(StoreError::Kind),
    };
    let revoked_at: Option<DateTime<Utc>> = row.get(6);
    let expires_at: Option<DateTime<Utc>> = row.get(5);
    let life = match revoked_at {
        Some(at) => ShareLife::Revoked { at },
        None => ShareLife::Open { expires_at },
    };
    Ok(ShareRecord {
        id: row.get(0),
        owner_id: UserId::new(row.get(1)),
        item,
        item_id: row.get(3),
        code_hash: row.get(4),
        life,
        reader_grant_id: row.get(7),
    })
}
