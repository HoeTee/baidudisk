use std::sync::Arc;
use std::time::Duration;

use serde::Deserialize;
use tokio::sync::Mutex;
use uuid::Uuid;

use crate::admit::{ShareItem, UserId};

#[derive(Clone, Debug)]
pub struct Caller {
    pub id: UserId,
    pub role: String,
}

#[derive(Clone, Debug)]
pub struct RemoteBody {
    pub status: u16,
    pub content_type: String,
    pub body: Vec<u8>,
}

#[derive(Clone, Debug)]
pub struct FileMeta {
    pub name: String,
    pub size: u64,
    pub mime: String,
    pub folder_id: Option<Uuid>,
}

#[derive(Clone, Debug)]
pub struct ListedFile {
    pub id: Uuid,
    pub name: String,
    pub size: u64,
}

#[derive(Debug)]
pub enum Read<T> {
    Value(T),
    Http(RemoteBody),
}

#[derive(Debug)]
pub enum OxiError {
    Unauthorized,
    Transport,
    BadResponse,
}

#[derive(Clone)]
pub struct OxiClient {
    http: reqwest::Client,
    base: Arc<String>,
    admin_username: Arc<String>,
    admin_password: Arc<String>,
    admin_token: Arc<Mutex<Option<String>>>,
    reader_username: Arc<String>,
    reader_password: Arc<String>,
    reader_token: Arc<Mutex<Option<String>>>,
}

impl OxiClient {
    pub fn new(
        base: String,
        admin_username: String,
        admin_password: String,
        reader_username: String,
        reader_password: String,
    ) -> Self {
        let http = reqwest::Client::builder()
            .timeout(Duration::from_secs(120))
            .build()
            .unwrap_or_else(|_| reqwest::Client::new());
        Self {
            http,
            base: Arc::new(base.trim_end_matches('/').to_string()),
            admin_username: Arc::new(admin_username),
            admin_password: Arc::new(admin_password),
            admin_token: Arc::new(Mutex::new(None)),
            reader_username: Arc::new(reader_username),
            reader_password: Arc::new(reader_password),
            reader_token: Arc::new(Mutex::new(None)),
        }
    }

    pub fn base(&self) -> &str {
        &self.base
    }

    pub async fn caller(&self, bearer: &str) -> Result<Option<Caller>, OxiError> {
        let remote = self.fetch(bearer, "/api/auth/me").await?;
        if remote.status == 401 {
            return Ok(None);
        }
        if remote.status != 200 {
            return Err(OxiError::BadResponse);
        }
        let parsed: MeDto =
            serde_json::from_slice(&remote.body).map_err(|_| OxiError::BadResponse)?;
        caller_from_public(parsed.full.user)
    }

    pub async fn user_id_by_username(&self, username: &str) -> Result<Option<UserId>, OxiError> {
        let mut offset = 0i64;
        loop {
            let path = format!("/api/admin/users?limit=100&offset={offset}");
            let remote = self.admin_fetch(&path).await?;
            if remote.status == 401 || remote.status == 403 {
                return Err(OxiError::Unauthorized);
            }
            if remote.status != 200 {
                return Err(OxiError::BadResponse);
            }
            let page: UsersPage =
                serde_json::from_slice(&remote.body).map_err(|_| OxiError::BadResponse)?;
            let count = page.users.len() as i64;
            for row in page.users {
                if row.user.username.as_deref() == Some(username) {
                    let id = Uuid::parse_str(&row.user.id).map_err(|_| OxiError::BadResponse)?;
                    return Ok(Some(UserId::new(id)));
                }
            }
            offset += count;
            if count == 0 || offset >= page.total {
                return Ok(None);
            }
        }
    }

    pub async fn owner_can_read(
        &self,
        bearer: &str,
        item: ShareItem,
        item_id: Uuid,
    ) -> Result<bool, OxiError> {
        let path = match item {
            ShareItem::File => format!("/api/files/{item_id}?metadata=true"),
            ShareItem::Folder => format!("/api/folders/{item_id}"),
        };
        let remote = self.fetch(bearer, &path).await?;
        Ok(remote.status == 200 && is_json(&remote.content_type))
    }

    pub async fn ensure_reader(&self) -> Result<UserId, OxiError> {
        if let Some(id) = self.user_id_by_username(&self.reader_username).await? {
            return Ok(id);
        }
        let remote = self
            .admin_post(
                "/api/admin/users",
                serde_json::json!({
                    "username": self.reader_username.as_str(),
                    "password": self.reader_password.as_str(),
                    "role": "user",
                }),
            )
            .await?;
        if remote.status != 201 || !is_json(&remote.content_type) {
            return Err(OxiError::BadResponse);
        }
        let created: FullUserDto =
            serde_json::from_slice(&remote.body).map_err(|_| OxiError::BadResponse)?;
        let id = Uuid::parse_str(&created.user.id).map_err(|_| OxiError::BadResponse)?;
        Ok(UserId::new(id))
    }

    pub async fn create_viewer_grant(
        &self,
        owner_bearer: &str,
        item: ShareItem,
        item_id: Uuid,
        reader_id: UserId,
        expires_at: Option<chrono::DateTime<chrono::Utc>>,
    ) -> Result<Read<Uuid>, OxiError> {
        let kind = match item {
            ShareItem::File => "file",
            ShareItem::Folder => "folder",
        };
        let response = self
            .http
            .post(self.url("/api/grants"))
            .bearer_auth(owner_bearer)
            .json(&serde_json::json!({
                "subject": {"type": "user", "id": reader_id.as_uuid()},
                "resource": {"type": kind, "id": item_id},
                "role": "viewer",
                "expires_at": expires_at,
            }))
            .send()
            .await
            .map_err(|_| OxiError::Transport)?;
        let remote = remote_from(response).await?;
        if remote.status != 201 || !is_json(&remote.content_type) {
            return Ok(Read::Http(remote));
        }
        let created: GrantCreated =
            serde_json::from_slice(&remote.body).map_err(|_| OxiError::BadResponse)?;
        let Some(grant) = created.grants.first() else {
            return Err(OxiError::BadResponse);
        };
        Ok(Read::Value(grant.id))
    }

    pub async fn delete_grant(
        &self,
        owner_bearer: &str,
        grant_id: Uuid,
    ) -> Result<RemoteBody, OxiError> {
        let response = self
            .http
            .delete(self.url(&format!("/api/grants/{grant_id}")))
            .bearer_auth(owner_bearer)
            .send()
            .await
            .map_err(|_| OxiError::Transport)?;
        remote_from(response).await
    }

    pub async fn reader_file_meta(&self, id: Uuid) -> Result<Read<FileMeta>, OxiError> {
        let remote = self
            .reader_fetch(&format!("/api/files/{id}?metadata=true"))
            .await?;
        if remote.status != 200 || !is_json(&remote.content_type) {
            return Ok(Read::Http(remote));
        }
        let dto: FileDto =
            serde_json::from_slice(&remote.body).map_err(|_| OxiError::BadResponse)?;
        Ok(Read::Value(FileMeta {
            name: dto.name,
            size: dto.size,
            mime: dto.mime_type,
            folder_id: dto.folder_id,
        }))
    }

    pub async fn reader_file_bytes(&self, id: Uuid) -> Result<RemoteBody, OxiError> {
        self.reader_fetch(&format!("/api/files/{id}")).await
    }

    pub async fn reader_folder_name(&self, id: Uuid) -> Result<Read<String>, OxiError> {
        let remote = self.reader_fetch(&format!("/api/folders/{id}")).await?;
        if remote.status != 200 || !is_json(&remote.content_type) {
            return Ok(Read::Http(remote));
        }
        let dto: FolderDto =
            serde_json::from_slice(&remote.body).map_err(|_| OxiError::BadResponse)?;
        Ok(Read::Value(dto.name))
    }

    pub async fn reader_ancestor_ids(
        &self,
        folder_id: Uuid,
    ) -> Result<Read<Vec<String>>, OxiError> {
        let remote = self
            .reader_fetch(&format!("/api/folders/{folder_id}/ancestors"))
            .await?;
        if remote.status != 200 || !is_json(&remote.content_type) {
            return Ok(Read::Http(remote));
        }
        let dto: AncestorsDto =
            serde_json::from_slice(&remote.body).map_err(|_| OxiError::BadResponse)?;
        Ok(Read::Value(
            dto.ancestors.into_iter().map(|item| item.id).collect(),
        ))
    }

    pub async fn reader_files_in_folder(
        &self,
        folder_id: Uuid,
    ) -> Result<Read<Vec<ListedFile>>, OxiError> {
        let remote = self
            .reader_fetch(&format!("/api/files?folder_id={folder_id}"))
            .await?;
        if remote.status != 200 || !is_json(&remote.content_type) {
            return Ok(Read::Http(remote));
        }
        let files: Vec<FileDto> =
            serde_json::from_slice(&remote.body).map_err(|_| OxiError::BadResponse)?;
        let mut listed = Vec::new();
        for file in files {
            let id = Uuid::parse_str(&file.id).map_err(|_| OxiError::BadResponse)?;
            listed.push(ListedFile {
                id,
                name: file.name,
                size: file.size,
            });
        }
        Ok(Read::Value(listed))
    }

    pub async fn personal_folder(&self, bearer: &str) -> Result<Read<Uuid>, OxiError> {
        let remote = self.fetch(bearer, "/api/folders").await?;
        if remote.status != 200 || !is_json(&remote.content_type) {
            return Ok(Read::Http(remote));
        }
        let folders: Vec<FolderDto> =
            serde_json::from_slice(&remote.body).map_err(|_| OxiError::BadResponse)?;
        let Some(folder) = folders.into_iter().find(|folder| folder.name == "Personal") else {
            return Err(OxiError::BadResponse);
        };
        let id = Uuid::parse_str(&folder.id).map_err(|_| OxiError::BadResponse)?;
        Ok(Read::Value(id))
    }

    pub async fn upload_file(
        &self,
        bearer: &str,
        folder_id: Uuid,
        name: &str,
        mime: &str,
        bytes: Vec<u8>,
    ) -> Result<Read<Uuid>, OxiError> {
        let mime = if mime.is_empty() {
            "application/octet-stream"
        } else {
            mime
        };
        let part = reqwest::multipart::Part::bytes(bytes)
            .file_name(safe_filename(name))
            .mime_str(mime)
            .map_err(|_| OxiError::BadResponse)?;
        let form = reqwest::multipart::Form::new()
            .text("folder_id", folder_id.to_string())
            .part("file", part);
        let response = self
            .http
            .post(self.url("/api/files/upload"))
            .bearer_auth(bearer)
            .multipart(form)
            .send()
            .await
            .map_err(|_| OxiError::Transport)?;
        let remote = remote_from(response).await?;
        if remote.status != 201 || !is_json(&remote.content_type) {
            return Ok(Read::Http(remote));
        }
        let uploaded: UploadedDto =
            serde_json::from_slice(&remote.body).map_err(|_| OxiError::BadResponse)?;
        let id = Uuid::parse_str(&uploaded.id).map_err(|_| OxiError::BadResponse)?;
        Ok(Read::Value(id))
    }

    pub async fn folder_lists_file(
        &self,
        bearer: &str,
        folder_id: Uuid,
        file_id: Uuid,
    ) -> Result<Read<bool>, OxiError> {
        let remote = self
            .fetch(bearer, &format!("/api/files?folder_id={folder_id}"))
            .await?;
        if remote.status != 200 || !is_json(&remote.content_type) {
            return Ok(Read::Http(remote));
        }
        let files: Vec<FileDto> =
            serde_json::from_slice(&remote.body).map_err(|_| OxiError::BadResponse)?;
        Ok(Read::Value(
            files.iter().any(|file| file.id == file_id.to_string()),
        ))
    }

    async fn admin_post(
        &self,
        path: &str,
        body: serde_json::Value,
    ) -> Result<RemoteBody, OxiError> {
        let token = self.admin_bearer().await?;
        let response = self
            .http
            .post(self.url(path))
            .bearer_auth(token)
            .json(&body)
            .send()
            .await
            .map_err(|_| OxiError::Transport)?;
        remote_from(response).await
    }

    async fn reader_fetch(&self, path: &str) -> Result<RemoteBody, OxiError> {
        let token = self.reader_bearer().await?;
        let remote = self.fetch(&token, path).await?;
        if remote.status != 401 {
            return Ok(remote);
        }
        *self.reader_token.lock().await = None;
        let token = self.login_reader().await?;
        self.fetch(&token, path).await
    }

    async fn reader_bearer(&self) -> Result<String, OxiError> {
        if let Some(token) = self.reader_token.lock().await.clone() {
            return Ok(token);
        }
        self.login_reader().await
    }

    async fn login_reader(&self) -> Result<String, OxiError> {
        let response = self
            .http
            .post(self.url("/api/auth/login"))
            .json(&serde_json::json!({
                "username": self.reader_username.as_str(),
                "password": self.reader_password.as_str(),
            }))
            .send()
            .await
            .map_err(|_| OxiError::Transport)?;
        let remote = remote_from(response).await?;
        if remote.status != 200 {
            return Err(OxiError::Unauthorized);
        }
        let parsed: LoginDto =
            serde_json::from_slice(&remote.body).map_err(|_| OxiError::BadResponse)?;
        *self.reader_token.lock().await = Some(parsed.access_token.clone());
        Ok(parsed.access_token)
    }

    async fn admin_fetch(&self, path: &str) -> Result<RemoteBody, OxiError> {
        let token = self.admin_bearer().await?;
        let remote = self.fetch(&token, path).await?;
        if remote.status != 401 {
            return Ok(remote);
        }
        *self.admin_token.lock().await = None;
        let token = self.login_admin().await?;
        self.fetch(&token, path).await
    }

    async fn admin_bearer(&self) -> Result<String, OxiError> {
        if let Some(token) = self.admin_token.lock().await.clone() {
            return Ok(token);
        }
        self.login_admin().await
    }

    async fn login_admin(&self) -> Result<String, OxiError> {
        let response = self
            .http
            .post(self.url("/api/auth/login"))
            .json(&serde_json::json!({
                "username": self.admin_username.as_str(),
                "password": self.admin_password.as_str(),
            }))
            .send()
            .await
            .map_err(|_| OxiError::Transport)?;
        let remote = remote_from(response).await?;
        if remote.status != 200 {
            return Err(OxiError::Unauthorized);
        }
        let parsed: LoginDto =
            serde_json::from_slice(&remote.body).map_err(|_| OxiError::BadResponse)?;
        *self.admin_token.lock().await = Some(parsed.access_token.clone());
        Ok(parsed.access_token)
    }

    async fn fetch(&self, bearer: &str, path: &str) -> Result<RemoteBody, OxiError> {
        let response = self
            .http
            .get(self.url(path))
            .bearer_auth(bearer)
            .send()
            .await
            .map_err(|_| OxiError::Transport)?;
        remote_from(response).await
    }

    fn url(&self, path: &str) -> String {
        format!("{}{path}", self.base)
    }
}

#[derive(Deserialize)]
struct LoginDto {
    access_token: String,
}

#[derive(Deserialize)]
struct MeDto {
    full: FullUserDto,
}

#[derive(Deserialize)]
struct UsersPage {
    users: Vec<FullUserDto>,
    total: i64,
}

#[derive(Deserialize)]
struct FullUserDto {
    user: PublicUserDto,
}

#[derive(Deserialize)]
struct PublicUserDto {
    id: String,
    username: Option<String>,
    role: String,
}

#[derive(Deserialize)]
struct FileDto {
    id: String,
    name: String,
    size: u64,
    #[serde(default)]
    mime_type: String,
    #[serde(default)]
    folder_id: Option<Uuid>,
}

#[derive(Deserialize)]
struct FolderDto {
    id: String,
    name: String,
}

#[derive(Deserialize)]
struct AncestorsDto {
    ancestors: Vec<AncestorDto>,
}

#[derive(Deserialize)]
struct AncestorDto {
    id: String,
}

#[derive(Deserialize)]
struct UploadedDto {
    id: String,
}

#[derive(Deserialize)]
struct GrantCreated {
    grants: Vec<GrantIdDto>,
}

#[derive(Deserialize)]
struct GrantIdDto {
    id: Uuid,
}

fn caller_from_public(user: PublicUserDto) -> Result<Option<Caller>, OxiError> {
    let id = Uuid::parse_str(&user.id).map_err(|_| OxiError::BadResponse)?;
    Ok(Some(Caller {
        id: UserId::new(id),
        role: user.role,
    }))
}

async fn remote_from(response: reqwest::Response) -> Result<RemoteBody, OxiError> {
    let status = response.status().as_u16();
    let content_type = response
        .headers()
        .get(reqwest::header::CONTENT_TYPE)
        .and_then(|value| value.to_str().ok())
        .unwrap_or("")
        .to_string();
    let body = response
        .bytes()
        .await
        .map_err(|_| OxiError::Transport)?
        .to_vec();
    Ok(RemoteBody {
        status,
        content_type,
        body,
    })
}

fn is_json(content_type: &str) -> bool {
    content_type.split(';').next().unwrap_or("").trim() == "application/json"
}

fn safe_filename(name: &str) -> String {
    let cleaned: String = name
        .chars()
        .map(|ch| match ch {
            '"' | '\\' | '\r' | '\n' | '/' => '_',
            _ => ch,
        })
        .collect();
    if cleaned.is_empty() {
        "shared-file".to_string()
    } else {
        cleaned
    }
}
