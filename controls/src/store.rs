use std::collections::HashMap;
use std::sync::Arc;

use tokio::sync::Mutex;
use uuid::Uuid;

use crate::decide::ControlsSnapshot;

const MIGRATION: &str = r#"
CREATE SCHEMA IF NOT EXISTS controls;

CREATE TABLE IF NOT EXISTS controls.enterprise (
    watermark_enabled boolean NOT NULL DEFAULT false,
    downloads_enabled boolean NOT NULL DEFAULT true
);

CREATE UNIQUE INDEX IF NOT EXISTS enterprise_one_row ON controls.enterprise ((true));

INSERT INTO controls.enterprise (watermark_enabled, downloads_enabled)
VALUES (false, true)
ON CONFLICT DO NOTHING;

CREATE TABLE IF NOT EXISTS controls.user_rule (
    user_id uuid PRIMARY KEY,
    download_allowed boolean NOT NULL
);

CREATE TABLE IF NOT EXISTS controls.file_rule (
    file_id uuid PRIMARY KEY,
    download_allowed boolean NOT NULL DEFAULT true,
    max_downloads_per_user integer NULL CHECK (max_downloads_per_user IS NULL OR max_downloads_per_user >= 0)
);

CREATE TABLE IF NOT EXISTS controls.download_tally (
    user_id uuid,
    file_id uuid,
    count integer NOT NULL CHECK (count >= 0),
    PRIMARY KEY (user_id, file_id)
);
"#;

const RESERVE_SQL: &str = r#"
INSERT INTO controls.download_tally (user_id, file_id, count)
VALUES ($1, $2, 1)
ON CONFLICT (user_id, file_id)
DO UPDATE SET count = controls.download_tally.count + 1
WHERE controls.download_tally.count < $3
RETURNING count
"#;

#[derive(Debug)]
pub struct StoreError {
    message: String,
}

impl std::fmt::Display for StoreError {
    fn fmt(&self, formatter: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        formatter.write_str(&self.message)
    }
}

impl std::error::Error for StoreError {}

fn db_err(error: impl std::fmt::Display) -> StoreError {
    StoreError {
        message: error.to_string(),
    }
}

#[derive(Clone)]
pub struct Store {
    inner: StoreInner,
}

#[derive(Clone)]
enum StoreInner {
    Pg(deadpool_postgres::Pool),
    Mem(Arc<Mutex<MemDb>>),
}

#[derive(Debug)]
struct MemDb {
    watermark_enabled: bool,
    downloads_enabled: bool,
    users: HashMap<Uuid, bool>,
    files: HashMap<Uuid, (bool, Option<i32>)>,
    tally: HashMap<(Uuid, Uuid), i32>,
}

impl Store {
    pub async fn connect(url: &str) -> Result<Self, StoreError> {
        let config = url
            .parse::<tokio_postgres::Config>()
            .map_err(|_| StoreError {
                message: "invalid database url".to_string(),
            })?;
        let manager = deadpool_postgres::Manager::from_config(
            config,
            tokio_postgres::NoTls,
            deadpool_postgres::ManagerConfig {
                recycling_method: deadpool_postgres::RecyclingMethod::Fast,
            },
        );
        let pool = deadpool_postgres::Pool::builder(manager)
            .max_size(16)
            .build()
            .map_err(db_err)?;
        Ok(Self {
            inner: StoreInner::Pg(pool),
        })
    }

    pub fn memory() -> Self {
        Self {
            inner: StoreInner::Mem(Arc::new(Mutex::new(MemDb {
                watermark_enabled: false,
                downloads_enabled: true,
                users: HashMap::new(),
                files: HashMap::new(),
                tally: HashMap::new(),
            }))),
        }
    }

    pub async fn migrate(&self) -> Result<(), StoreError> {
        match &self.inner {
            StoreInner::Mem(_) => Ok(()),
            StoreInner::Pg(pool) => {
                let client = pool.get().await.map_err(db_err)?;
                client.batch_execute(MIGRATION).await.map_err(db_err)
            }
        }
    }

    pub async fn snapshot(
        &self,
        user: Option<Uuid>,
        file: Option<Uuid>,
    ) -> Result<ControlsSnapshot, StoreError> {
        let (watermark_enabled, downloads_enabled) = self.enterprise().await?;
        let user_download_allowed = match user {
            Some(id) => self.user_allowed(id).await?,
            None => true,
        };
        let (file_download_allowed, max) = match file {
            Some(id) => self.file_rule(id).await?,
            None => (true, None),
        };
        let downloads_used = match (user, file) {
            (Some(user_id), Some(file_id)) => self.tally(user_id, file_id).await?,
            _ => 0,
        };
        Ok(ControlsSnapshot {
            watermark_enabled,
            downloads_enabled,
            user_download_allowed,
            file_download_allowed,
            max_downloads_per_user: max.map(|value| value as u32),
            downloads_used: downloads_used as u32,
        })
    }

    pub async fn enterprise(&self) -> Result<(bool, bool), StoreError> {
        match &self.inner {
            StoreInner::Mem(mem) => {
                let db = mem.lock().await;
                Ok((db.watermark_enabled, db.downloads_enabled))
            }
            StoreInner::Pg(pool) => {
                let client = pool.get().await.map_err(db_err)?;
                let row = client
                    .query_one(
                        "SELECT watermark_enabled, downloads_enabled FROM controls.enterprise LIMIT 1",
                        &[],
                    )
                    .await
                    .map_err(db_err)?;
                Ok((row.get(0), row.get(1)))
            }
        }
    }

    pub async fn set_enterprise(&self, watermark: bool, downloads: bool) -> Result<(), StoreError> {
        match &self.inner {
            StoreInner::Mem(mem) => {
                let mut db = mem.lock().await;
                db.watermark_enabled = watermark;
                db.downloads_enabled = downloads;
                Ok(())
            }
            StoreInner::Pg(pool) => {
                let client = pool.get().await.map_err(db_err)?;
                client
                    .execute(
                        "UPDATE controls.enterprise SET watermark_enabled = $1, downloads_enabled = $2",
                        &[&watermark, &downloads],
                    )
                    .await
                    .map_err(db_err)?;
                Ok(())
            }
        }
    }

    pub async fn user_allowed(&self, user: Uuid) -> Result<bool, StoreError> {
        match &self.inner {
            StoreInner::Mem(mem) => Ok(*mem.lock().await.users.get(&user).unwrap_or(&true)),
            StoreInner::Pg(pool) => {
                let client = pool.get().await.map_err(db_err)?;
                let row = client
                    .query_opt(
                        "SELECT download_allowed FROM controls.user_rule WHERE user_id = $1",
                        &[&user],
                    )
                    .await
                    .map_err(db_err)?;
                Ok(row.map(|row| row.get(0)).unwrap_or(true))
            }
        }
    }

    pub async fn set_user(&self, user: Uuid, allowed: bool) -> Result<(), StoreError> {
        match &self.inner {
            StoreInner::Mem(mem) => {
                mem.lock().await.users.insert(user, allowed);
                Ok(())
            }
            StoreInner::Pg(pool) => {
                let client = pool.get().await.map_err(db_err)?;
                client
                    .execute(
                        "INSERT INTO controls.user_rule (user_id, download_allowed)
                         VALUES ($1, $2)
                         ON CONFLICT (user_id) DO UPDATE SET download_allowed = EXCLUDED.download_allowed",
                        &[&user, &allowed],
                    )
                    .await
                    .map_err(db_err)?;
                Ok(())
            }
        }
    }

    pub async fn delete_user(&self, user: Uuid) -> Result<(), StoreError> {
        match &self.inner {
            StoreInner::Mem(mem) => {
                mem.lock().await.users.remove(&user);
                Ok(())
            }
            StoreInner::Pg(pool) => {
                let client = pool.get().await.map_err(db_err)?;
                client
                    .execute(
                        "DELETE FROM controls.user_rule WHERE user_id = $1",
                        &[&user],
                    )
                    .await
                    .map_err(db_err)?;
                Ok(())
            }
        }
    }

    pub async fn file_rule(&self, file: Uuid) -> Result<(bool, Option<i32>), StoreError> {
        match &self.inner {
            StoreInner::Mem(mem) => Ok(mem
                .lock()
                .await
                .files
                .get(&file)
                .copied()
                .unwrap_or((true, None))),
            StoreInner::Pg(pool) => {
                let client = pool.get().await.map_err(db_err)?;
                let row = client
                    .query_opt(
                        "SELECT download_allowed, max_downloads_per_user FROM controls.file_rule WHERE file_id = $1",
                        &[&file],
                    )
                    .await
                    .map_err(db_err)?;
                Ok(match row {
                    Some(row) => (row.get(0), row.get(1)),
                    None => (true, None),
                })
            }
        }
    }

    pub async fn set_file(
        &self,
        file: Uuid,
        allowed: bool,
        max_downloads: Option<i32>,
    ) -> Result<(), StoreError> {
        match &self.inner {
            StoreInner::Mem(mem) => {
                mem.lock()
                    .await
                    .files
                    .insert(file, (allowed, max_downloads));
                Ok(())
            }
            StoreInner::Pg(pool) => {
                let client = pool.get().await.map_err(db_err)?;
                client
                    .execute(
                        "INSERT INTO controls.file_rule (file_id, download_allowed, max_downloads_per_user)
                         VALUES ($1, $2, $3)
                         ON CONFLICT (file_id) DO UPDATE
                         SET download_allowed = EXCLUDED.download_allowed,
                             max_downloads_per_user = EXCLUDED.max_downloads_per_user",
                        &[&file, &allowed, &max_downloads],
                    )
                    .await
                    .map_err(db_err)?;
                Ok(())
            }
        }
    }

    pub async fn delete_file_rule(&self, file: Uuid) -> Result<(), StoreError> {
        match &self.inner {
            StoreInner::Mem(mem) => {
                mem.lock().await.files.remove(&file);
                Ok(())
            }
            StoreInner::Pg(pool) => {
                let client = pool.get().await.map_err(db_err)?;
                client
                    .execute(
                        "DELETE FROM controls.file_rule WHERE file_id = $1",
                        &[&file],
                    )
                    .await
                    .map_err(db_err)?;
                Ok(())
            }
        }
    }

    pub async fn tally(&self, user: Uuid, file: Uuid) -> Result<i32, StoreError> {
        match &self.inner {
            StoreInner::Mem(mem) => Ok(*mem.lock().await.tally.get(&(user, file)).unwrap_or(&0)),
            StoreInner::Pg(pool) => {
                let client = pool.get().await.map_err(db_err)?;
                let row = client
                    .query_opt(
                        "SELECT count FROM controls.download_tally WHERE user_id = $1 AND file_id = $2",
                        &[&user, &file],
                    )
                    .await
                    .map_err(db_err)?;
                Ok(row.map(|row| row.get(0)).unwrap_or(0))
            }
        }
    }

    pub async fn reserve(&self, user: Uuid, file: Uuid, max: i32) -> Result<bool, StoreError> {
        match &self.inner {
            StoreInner::Mem(mem) => {
                let mut db = mem.lock().await;
                let count = db.tally.entry((user, file)).or_insert(0);
                if *count >= max {
                    return Ok(false);
                }
                *count += 1;
                Ok(true)
            }
            StoreInner::Pg(pool) => {
                let client = pool.get().await.map_err(db_err)?;
                let rows = client
                    .query(RESERVE_SQL, &[&user, &file, &max])
                    .await
                    .map_err(db_err)?;
                Ok(!rows.is_empty())
            }
        }
    }

    pub async fn release(&self, user: Uuid, file: Uuid) -> Result<(), StoreError> {
        match &self.inner {
            StoreInner::Mem(mem) => {
                if let Some(count) = mem.lock().await.tally.get_mut(&(user, file)) {
                    if *count > 0 {
                        *count -= 1;
                    }
                }
                Ok(())
            }
            StoreInner::Pg(pool) => {
                let client = pool.get().await.map_err(db_err)?;
                client
                    .execute(
                        "UPDATE controls.download_tally SET count = count - 1
                         WHERE user_id = $1 AND file_id = $2 AND count > 0",
                        &[&user, &file],
                    )
                    .await
                    .map_err(db_err)?;
                Ok(())
            }
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[tokio::test]
    async fn missing_rows_allow_and_reserve_stops_at_the_max() {
        let store = Store::memory();
        let user = Uuid::nil();
        let file = Uuid::from_u128(7);
        let snap = store.snapshot(Some(user), Some(file)).await.unwrap();
        assert!(snap.downloads_enabled);
        assert!(snap.user_download_allowed);
        assert!(snap.file_download_allowed);
        assert_eq!(snap.max_downloads_per_user, None);
        assert_eq!(snap.downloads_used, 0);

        store.set_file(file, true, Some(1)).await.unwrap();
        assert!(store.reserve(user, file, 1).await.unwrap());
        assert!(!store.reserve(user, file, 1).await.unwrap());
        assert_eq!(store.tally(user, file).await.unwrap(), 1);
        store.release(user, file).await.unwrap();
        assert_eq!(store.tally(user, file).await.unwrap(), 0);
        store.delete_file_rule(file).await.unwrap();
        assert_eq!(store.tally(user, file).await.unwrap(), 0);
        let (allowed, max) = store.file_rule(file).await.unwrap();
        assert!(allowed);
        assert_eq!(max, None);
    }
}
