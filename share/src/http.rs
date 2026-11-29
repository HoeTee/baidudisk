use std::path::Path;

use axum::body::Body;
use axum::extract::{Path as AxumPath, Query, State};
use axum::http::{header, HeaderMap, StatusCode};
use axum::response::{IntoResponse, Response};
use axum::routing::{get, post};
use axum::{Json, Router};
use chrono::{DateTime, Utc};
use serde::{Deserialize, Serialize};
use uuid::Uuid;

use crate::admit::{admit, Deny, ShareItem, UserId};
use crate::code::{code_matches, hash_code};
use crate::oxi::{Caller, OxiClient, Read, RemoteBody};
use crate::proxy;
use crate::store::{ShareRecord, Store};

#[derive(Clone)]
pub struct Config {
    pub database_password: String,
    pub oxicloud_base: String,
    pub admin_username: String,
    pub admin_password: String,
    pub reader_username: String,
    pub reader_password: String,
    pub listen: String,
}

impl Config {
    pub fn from_foundation(env_path: &Path) -> Result<Self, String> {
        let text = std::fs::read_to_string(env_path)
            .map_err(|_| format!("missing {}", env_path.display()))?;
        let mut values = std::collections::BTreeMap::new();
        for line in text.lines() {
            if line.is_empty() || line.starts_with('#') || !line.contains('=') {
                continue;
            }
            let (key, value) = line.split_once('=').unwrap();
            values.insert(key.to_string(), value.to_string());
        }
        let database_password = values
            .get("PGPASSWORD")
            .cloned()
            .filter(|value| !value.is_empty())
            .ok_or_else(|| "missing PGPASSWORD".to_string())?;
        let admin_password = values
            .get("ADMIN_PASSWORD")
            .cloned()
            .filter(|value| !value.is_empty())
            .ok_or_else(|| "missing ADMIN_PASSWORD".to_string())?;
        let admin_username = std::env::var("BAIDUDISK_ADMIN_USERNAME")
            .unwrap_or_else(|_| "foundation-admin".to_string());
        let reader_password = values
            .get("SHARE_READER_PASSWORD")
            .cloned()
            .filter(|value| !value.is_empty())
            .ok_or_else(|| "missing SHARE_READER_PASSWORD".to_string())?;
        let reader_username = std::env::var("BAIDUDISK_SHARE_READER_USERNAME")
            .unwrap_or_else(|_| "baidudisk-share-reader".to_string());
        let oxicloud_base = std::env::var("BAIDUDISK_OXICLOUD_UPSTREAM")
            .unwrap_or_else(|_| "http://127.0.0.1:18086".to_string());
        let listen =
            std::env::var("BAIDUDISK_LISTEN").unwrap_or_else(|_| "127.0.0.1:8091".to_string());
        Ok(Self {
            database_password,
            oxicloud_base,
            admin_username,
            admin_password,
            reader_username,
            reader_password,
            listen,
        })
    }
}

#[derive(Clone)]
pub struct AppState {
    store: Store,
    oxi: OxiClient,
    proxy: reqwest::Client,
}

impl AppState {
    pub async fn connect(config: Config) -> Result<Self, String> {
        let store = Store::connect(&config.database_password)
            .await
            .map_err(|_| "database connection failed".to_string())?;
        store
            .ensure_schema()
            .await
            .map_err(|_| "schema setup failed".to_string())?;
        let oxi = OxiClient::new(
            config.oxicloud_base,
            config.admin_username,
            config.admin_password,
            config.reader_username,
            config.reader_password,
        );
        let proxy = proxy::client().map_err(|_| "proxy client failed".to_string())?;
        Ok(Self { store, oxi, proxy })
    }

    pub fn oxi_base(&self) -> &str {
        self.oxi.base()
    }
}

pub fn router(state: AppState) -> Router {
    Router::new()
        .route("/api/baidudisk/shares", post(create_share))
        .route("/api/baidudisk/shares/:id/revoke", post(revoke))
        .route("/api/baidudisk/shares/:id/content", get(content))
        .route("/api/baidudisk/shares/:id/save", post(save_share))
        .route("/api/baidudisk/shares/:id", get(preview))
        .route("/baidudisk/share/:id/content", get(content))
        .route("/baidudisk/share/:id/save", post(save_share))
        .route("/baidudisk/share/:id", get(preview))
        .route("/api/baidudisk/share-dashboard", get(dashboard))
        .route("/baidudisk/share-dashboard", get(dashboard))
        .fallback(proxy_request)
        .with_state(state)
}

async fn proxy_request(State(state): State<AppState>, request: axum::extract::Request) -> Response {
    proxy::forward(&state.proxy, state.oxi.base(), request).await
}

#[derive(Deserialize)]
struct CreateBody {
    item_kind: String,
    item_id: Uuid,
    recipient_username: String,
    #[serde(default)]
    code: Option<String>,
    #[serde(default)]
    expires_at: Option<DateTime<Utc>>,
}

#[derive(Deserialize, Default)]
struct CodeQuery {
    #[serde(default)]
    code: Option<String>,
    #[serde(default)]
    child_id: Option<String>,
}

#[derive(Deserialize, Default)]
struct SaveBody {
    #[serde(default)]
    code: Option<String>,
    #[serde(default)]
    child_id: Option<String>,
}

#[derive(Serialize)]
struct IdBody {
    id: Uuid,
}

#[derive(Serialize)]
struct PreviewBody {
    id: Uuid,
    item_kind: &'static str,
    item_id: Uuid,
    owner_id: Uuid,
    expires_at: Option<DateTime<Utc>>,
    name: Option<String>,
    size: Option<u64>,
    children: Vec<ChildBody>,
}

#[derive(Serialize)]
struct ChildBody {
    id: Uuid,
    name: String,
    size: u64,
}

#[derive(Serialize)]
struct SaveOk {
    id: Uuid,
    name: String,
}

#[derive(Serialize)]
struct DashBody {
    shares: Vec<DashItem>,
}

#[derive(Serialize)]
struct DashItem {
    id: Uuid,
    owner_id: Uuid,
    item_kind: String,
    item_id: Uuid,
    preview_count: i64,
    download_count: i64,
    save_count: i64,
}

async fn create_share(
    State(state): State<AppState>,
    headers: HeaderMap,
    body: axum::body::Bytes,
) -> Response {
    let caller = match who(&state, &headers).await {
        Who::Known(caller) => caller,
        Who::Anonymous => return json_error(StatusCode::UNAUTHORIZED, "Unauthenticated"),
        Who::Down => return json_error(StatusCode::BAD_GATEWAY, "Upstream"),
    };
    let Ok(parsed) = serde_json::from_slice::<CreateBody>(&body) else {
        return json_error(StatusCode::BAD_REQUEST, "InvalidInput");
    };
    let Some(item) = parse_kind(&parsed.item_kind) else {
        return json_error(StatusCode::BAD_REQUEST, "InvalidInput");
    };
    if parsed.recipient_username.is_empty() {
        return json_error(StatusCode::BAD_REQUEST, "InvalidInput");
    }
    let bearer = match bearer_token(&headers) {
        Some(token) => token,
        None => return json_error(StatusCode::UNAUTHORIZED, "Unauthenticated"),
    };
    let can_read = match state
        .oxi
        .owner_can_read(&bearer, item, parsed.item_id)
        .await
    {
        Ok(value) => value,
        Err(_) => return json_error(StatusCode::BAD_GATEWAY, "Upstream"),
    };
    if !can_read {
        return json_error(StatusCode::FORBIDDEN, "Forbidden");
    }
    let recipient = match state
        .oxi
        .user_id_by_username(&parsed.recipient_username)
        .await
    {
        Ok(Some(id)) => id,
        Ok(None) => return json_error(StatusCode::BAD_REQUEST, "UnknownUser"),
        Err(_) => return json_error(StatusCode::BAD_GATEWAY, "Upstream"),
    };
    let code_hash = match parsed.code.as_deref().filter(|code| !code.is_empty()) {
        Some(code) => match hash_code(code) {
            Ok(hashed) => Some(hashed),
            Err(()) => return json_error(StatusCode::INTERNAL_SERVER_ERROR, "Store"),
        },
        None => None,
    };
    let reader = match state.oxi.ensure_reader().await {
        Ok(id) => id,
        Err(_) => return json_error(StatusCode::BAD_GATEWAY, "Upstream"),
    };
    let grant_id = match state
        .oxi
        .create_viewer_grant(&bearer, item, parsed.item_id, reader, None)
        .await
    {
        Ok(Read::Value(id)) => id,
        Ok(Read::Http(remote)) => return report_upstream(remote),
        Err(_) => return json_error(StatusCode::BAD_GATEWAY, "Upstream"),
    };
    match state
        .store
        .insert(
            caller.id,
            item,
            parsed.item_id,
            recipient,
            code_hash,
            parsed.expires_at,
            grant_id,
        )
        .await
    {
        Ok(id) => (StatusCode::CREATED, Json(IdBody { id })).into_response(),
        Err(_) => json_error(StatusCode::INTERNAL_SERVER_ERROR, "Store"),
    }
}

async fn revoke(
    State(state): State<AppState>,
    headers: HeaderMap,
    AxumPath(id): AxumPath<String>,
) -> Response {
    let Some(share_id) = parse_share_id(&id) else {
        return json_error(StatusCode::NOT_FOUND, "NotFound");
    };
    let loaded = match state.store.load(share_id).await {
        Ok(value) => value,
        Err(_) => return json_error(StatusCode::INTERNAL_SERVER_ERROR, "Store"),
    };
    let Some((share, _)) = loaded else {
        return json_error(StatusCode::NOT_FOUND, "NotFound");
    };
    let caller = match who(&state, &headers).await {
        Who::Known(caller) => caller,
        Who::Anonymous => return json_error(StatusCode::UNAUTHORIZED, "Unauthenticated"),
        Who::Down => return json_error(StatusCode::BAD_GATEWAY, "Upstream"),
    };
    if caller.id != share.owner_id {
        return json_error(StatusCode::FORBIDDEN, "Forbidden");
    }
    let bearer = match bearer_token(&headers) {
        Some(token) => token,
        None => return json_error(StatusCode::UNAUTHORIZED, "Unauthenticated"),
    };
    let keep_grant = match state.store.other_live(share.item_id, share_id).await {
        Ok(value) => value,
        Err(_) => return json_error(StatusCode::INTERNAL_SERVER_ERROR, "Store"),
    };
    if !keep_grant {
        if let Some(grant_id) = share.reader_grant_id {
            match state.oxi.delete_grant(&bearer, grant_id).await {
                Ok(remote) if remote.status == 204 || remote.status == 404 => {}
                Ok(remote) => return report_upstream(remote),
                Err(_) => return json_error(StatusCode::BAD_GATEWAY, "Upstream"),
            }
        }
    }
    match state.store.revoke(share_id, caller.id, Utc::now()).await {
        Ok(true) => (
            StatusCode::OK,
            Json(serde_json::json!({"id": share_id, "revoked": true})),
        )
            .into_response(),
        Ok(false) => json_error(StatusCode::FORBIDDEN, "Forbidden"),
        Err(_) => json_error(StatusCode::INTERNAL_SERVER_ERROR, "Store"),
    }
}

async fn preview(
    State(state): State<AppState>,
    headers: HeaderMap,
    AxumPath(id): AxumPath<String>,
    Query(query): Query<CodeQuery>,
) -> Response {
    let Some(share_id) = parse_share_id(&id) else {
        return json_error(StatusCode::NOT_FOUND, "NotFound");
    };
    let (caller, share, _) = match gate(&state, &headers, share_id, query.code.as_deref()).await {
        Ok(value) => value,
        Err(response) => return response,
    };
    let mut name = None;
    let mut size = None;
    let mut children = Vec::new();
    match share.item {
        ShareItem::File => match state.oxi.reader_file_meta(share.item_id).await {
            Ok(Read::Value(meta)) => {
                name = Some(meta.name);
                size = Some(meta.size);
            }
            Ok(Read::Http(_)) | Err(_) => {}
        },
        ShareItem::Folder => {
            if let Ok(Read::Value(folder_name)) = state.oxi.reader_folder_name(share.item_id).await
            {
                name = Some(folder_name);
            }
            if let Ok(Read::Value(files)) = state.oxi.reader_files_in_folder(share.item_id).await {
                children = files
                    .into_iter()
                    .map(|file| ChildBody {
                        id: file.id,
                        name: file.name,
                        size: file.size,
                    })
                    .collect();
            }
        }
    }
    let expires_at = match &share.life {
        crate::admit::ShareLife::Open { expires_at } => *expires_at,
        crate::admit::ShareLife::Revoked { .. } => None,
    };
    let body = PreviewBody {
        id: share.id,
        item_kind: kind_name(share.item),
        item_id: share.item_id,
        owner_id: share.owner_id.as_uuid(),
        expires_at,
        name,
        size,
        children,
    };
    if state
        .store
        .record_preview(share.id, caller.id, Utc::now())
        .await
        .is_err()
    {
        return json_error(StatusCode::INTERNAL_SERVER_ERROR, "Store");
    }
    (StatusCode::OK, Json(body)).into_response()
}

async fn content(
    State(state): State<AppState>,
    headers: HeaderMap,
    AxumPath(id): AxumPath<String>,
    Query(query): Query<CodeQuery>,
) -> Response {
    let Some(share_id) = parse_share_id(&id) else {
        return json_error(StatusCode::NOT_FOUND, "NotFound");
    };
    let (caller, share, _) = match gate(&state, &headers, share_id, query.code.as_deref()).await {
        Ok(value) => value,
        Err(response) => return response,
    };
    let target = match resolve_file(&state, &share, query.child_id.as_deref()).await {
        Ok(file) => file,
        Err(response) => return response,
    };
    serve_bytes(&state, &caller, share.id, target).await
}

async fn save_share(
    State(state): State<AppState>,
    headers: HeaderMap,
    AxumPath(id): AxumPath<String>,
    Query(query): Query<CodeQuery>,
    body: axum::body::Bytes,
) -> Response {
    let Some(share_id) = parse_share_id(&id) else {
        return json_error(StatusCode::NOT_FOUND, "NotFound");
    };
    let parsed = if body.is_empty() {
        SaveBody::default()
    } else {
        match serde_json::from_slice::<SaveBody>(&body) {
            Ok(value) => value,
            Err(_) => return json_error(StatusCode::BAD_REQUEST, "InvalidInput"),
        }
    };
    let code = parsed.code.as_deref().or(query.code.as_deref());
    let child = parsed.child_id.as_deref().or(query.child_id.as_deref());
    let (caller, share, _) = match gate(&state, &headers, share_id, code).await {
        Ok(value) => value,
        Err(response) => return response,
    };
    let target = match resolve_file(&state, &share, child).await {
        Ok(file) => file,
        Err(response) => return response,
    };
    let Some(bearer) = bearer_token(&headers) else {
        return json_error(StatusCode::UNAUTHORIZED, "Unauthenticated");
    };
    let remote = match state.oxi.reader_file_bytes(target.item_id).await {
        Ok(remote) => remote,
        Err(_) => return json_error(StatusCode::BAD_GATEWAY, "Upstream"),
    };
    if remote.status != 200 || remote.body.len() as u64 != target.size {
        return report_upstream(remote);
    }
    let folder = match state.oxi.personal_folder(&bearer).await {
        Ok(Read::Value(id)) => id,
        Ok(Read::Http(remote)) => return report_upstream(remote),
        Err(_) => return json_error(StatusCode::BAD_GATEWAY, "Upstream"),
    };
    let new_id = match state
        .oxi
        .upload_file(&bearer, folder, &target.name, &target.mime, remote.body)
        .await
    {
        Ok(Read::Value(id)) => id,
        Ok(Read::Http(remote)) => return report_upstream(remote),
        Err(_) => return json_error(StatusCode::BAD_GATEWAY, "Upstream"),
    };
    let listed = match state.oxi.folder_lists_file(&bearer, folder, new_id).await {
        Ok(Read::Value(true)) => true,
        Ok(Read::Value(false)) => false,
        Ok(Read::Http(remote)) => return report_upstream(remote),
        Err(_) => return json_error(StatusCode::BAD_GATEWAY, "Upstream"),
    };
    if !listed {
        return json_error(StatusCode::BAD_GATEWAY, "SaveNotListed");
    }
    if state
        .store
        .record_once(share.id, caller.id, "save", Utc::now())
        .await
        .is_err()
    {
        return json_error(StatusCode::INTERNAL_SERVER_ERROR, "Store");
    }
    (
        StatusCode::CREATED,
        Json(SaveOk {
            id: new_id,
            name: target.name,
        }),
    )
        .into_response()
}

async fn dashboard(State(state): State<AppState>, headers: HeaderMap) -> Response {
    let caller = match who(&state, &headers).await {
        Who::Known(caller) => caller,
        Who::Anonymous => return json_error(StatusCode::UNAUTHORIZED, "Unauthenticated"),
        Who::Down => return json_error(StatusCode::BAD_GATEWAY, "Upstream"),
    };
    let see_all = caller.role == "owner" || caller.role == "admin";
    match state.store.dashboard(caller.id, see_all).await {
        Ok(rows) => {
            let shares = rows
                .into_iter()
                .map(|row| DashItem {
                    id: row.id,
                    owner_id: row.owner_id,
                    item_kind: row.item_kind,
                    item_id: row.item_id,
                    preview_count: row.preview_count,
                    download_count: row.download_count,
                    save_count: row.save_count,
                })
                .collect();
            (StatusCode::OK, Json(DashBody { shares })).into_response()
        }
        Err(_) => json_error(StatusCode::INTERNAL_SERVER_ERROR, "Store"),
    }
}

struct ResolvedFile {
    item_id: Uuid,
    name: String,
    size: u64,
    mime: String,
}

async fn serve_bytes(
    state: &AppState,
    caller: &Caller,
    share_id: Uuid,
    target: ResolvedFile,
) -> Response {
    let remote = match state.oxi.reader_file_bytes(target.item_id).await {
        Ok(remote) => remote,
        Err(_) => return json_error(StatusCode::BAD_GATEWAY, "Upstream"),
    };
    if remote.status != 200 {
        return report_upstream(remote);
    }
    if remote.body.len() as u64 != target.size {
        return json_error(StatusCode::BAD_GATEWAY, "SizeMismatch");
    }
    if state
        .store
        .record_once(share_id, caller.id, "download", Utc::now())
        .await
        .is_err()
    {
        return json_error(StatusCode::INTERNAL_SERVER_ERROR, "Store");
    }
    let mime = safe_mime(&target.mime);
    Response::builder()
        .status(StatusCode::OK)
        .header(header::CONTENT_TYPE, mime)
        .header(header::CONTENT_LENGTH, remote.body.len())
        .body(Body::from(remote.body))
        .unwrap_or_else(|_| json_error(StatusCode::INTERNAL_SERVER_ERROR, "Store"))
}

async fn resolve_file(
    state: &AppState,
    share: &ShareRecord,
    child_id: Option<&str>,
) -> Result<ResolvedFile, Response> {
    let child = match child_id {
        None => None,
        Some(value) => match Uuid::parse_str(value) {
            Ok(id) => Some(id),
            Err(_) => return Err(json_error(StatusCode::BAD_REQUEST, "InvalidInput")),
        },
    };
    let file_id = match share.item {
        ShareItem::File => {
            if let Some(child) = child {
                if child != share.item_id {
                    return Err(json_error(StatusCode::FORBIDDEN, "Forbidden"));
                }
            }
            share.item_id
        }
        ShareItem::Folder => {
            let Some(child) = child else {
                return Err(json_error(StatusCode::BAD_REQUEST, "ChildRequired"));
            };
            if !child_inside(state, share.item_id, child).await? {
                return Err(json_error(StatusCode::FORBIDDEN, "Forbidden"));
            }
            child
        }
    };
    match state.oxi.reader_file_meta(file_id).await {
        Ok(Read::Value(meta)) => Ok(ResolvedFile {
            item_id: file_id,
            name: meta.name,
            size: meta.size,
            mime: meta.mime,
        }),
        Ok(Read::Http(remote)) => Err(report_upstream(remote)),
        Err(_) => Err(json_error(StatusCode::BAD_GATEWAY, "Upstream")),
    }
}

async fn child_inside(state: &AppState, folder_id: Uuid, child_id: Uuid) -> Result<bool, Response> {
    let meta = match state.oxi.reader_file_meta(child_id).await {
        Ok(Read::Value(meta)) => meta,
        Ok(Read::Http(remote)) if remote.status == 404 => return Ok(false),
        Ok(Read::Http(remote)) => return Err(report_upstream(remote)),
        Err(_) => return Err(json_error(StatusCode::BAD_GATEWAY, "Upstream")),
    };
    if meta.folder_id == Some(folder_id) {
        return Ok(true);
    }
    let Some(parent) = meta.folder_id else {
        return Ok(false);
    };
    match state.oxi.reader_ancestor_ids(parent).await {
        Ok(Read::Value(ids)) => Ok(ids
            .iter()
            .any(|id| Uuid::parse_str(id).ok() == Some(folder_id) || id == &folder_id.to_string())),
        Ok(Read::Http(remote)) => Err(report_upstream(remote)),
        Err(_) => Err(json_error(StatusCode::BAD_GATEWAY, "Upstream")),
    }
}

async fn gate(
    state: &AppState,
    headers: &HeaderMap,
    share_id: Uuid,
    code: Option<&str>,
) -> Result<(Caller, ShareRecord, Vec<UserId>), Response> {
    let loaded = match state.store.load(share_id).await {
        Ok(value) => value,
        Err(_) => return Err(json_error(StatusCode::INTERNAL_SERVER_ERROR, "Store")),
    };
    let Some((share, recipients)) = loaded else {
        return Err(json_error(StatusCode::NOT_FOUND, "NotFound"));
    };
    let caller = match bearer_token(headers) {
        None => None,
        Some(token) => match state.oxi.caller(&token).await {
            Ok(value) => value,
            Err(_) => return Err(json_error(StatusCode::BAD_GATEWAY, "Upstream")),
        },
    };
    let user = caller.as_ref().map(|caller| caller.id);
    let is_recipient = user
        .map(|id| id == share.owner_id || recipients.contains(&id))
        .unwrap_or(false);
    let code_ok = code_matches(share.code_hash.as_deref(), code);
    if let Err(deny) = admit(user, &share.life, is_recipient, code_ok, Utc::now()) {
        return Err(deny_response(deny));
    }
    let Some(caller) = caller else {
        return Err(json_error(StatusCode::UNAUTHORIZED, "Unauthenticated"));
    };
    Ok((caller, share, recipients))
}

enum Who {
    Known(Caller),
    Anonymous,
    Down,
}

async fn who(state: &AppState, headers: &HeaderMap) -> Who {
    let Some(token) = bearer_token(headers) else {
        return Who::Anonymous;
    };
    match state.oxi.caller(&token).await {
        Ok(Some(caller)) => Who::Known(caller),
        Ok(None) => Who::Anonymous,
        Err(_) => Who::Down,
    }
}

fn bearer_token(headers: &HeaderMap) -> Option<String> {
    let value = headers.get(header::AUTHORIZATION)?.to_str().ok()?;
    let token = value.strip_prefix("Bearer ")?;
    if token.is_empty() {
        None
    } else {
        Some(token.to_string())
    }
}

fn parse_share_id(value: &str) -> Option<Uuid> {
    Uuid::parse_str(value).ok()
}

fn parse_kind(value: &str) -> Option<ShareItem> {
    match value {
        "file" => Some(ShareItem::File),
        "folder" => Some(ShareItem::Folder),
        _ => None,
    }
}

fn kind_name(item: ShareItem) -> &'static str {
    match item {
        ShareItem::File => "file",
        ShareItem::Folder => "folder",
    }
}

fn deny_response(deny: Deny) -> Response {
    let (status, error_type) = match deny {
        Deny::Unauthenticated => (StatusCode::UNAUTHORIZED, "Unauthenticated"),
        Deny::Revoked => (StatusCode::FORBIDDEN, "Revoked"),
        Deny::Expired => (StatusCode::FORBIDDEN, "Expired"),
        Deny::Forbidden => (StatusCode::FORBIDDEN, "Forbidden"),
        Deny::BadCode => (StatusCode::FORBIDDEN, "BadCode"),
    };
    json_error(status, error_type)
}

fn json_error(status: StatusCode, error_type: &'static str) -> Response {
    (status, Json(serde_json::json!({"error_type": error_type}))).into_response()
}

fn report_upstream(remote: RemoteBody) -> Response {
    let status = StatusCode::from_u16(remote.status).unwrap_or(StatusCode::BAD_GATEWAY);
    let content_type = if remote.content_type.is_empty() {
        "application/octet-stream".to_string()
    } else {
        remote.content_type
    };
    let body = if content_type.split(';').next().unwrap_or("").trim() == "application/json" {
        remote.body
    } else if remote.status == 200 {
        Vec::new()
    } else {
        Vec::new()
    };
    Response::builder()
        .status(status)
        .header(header::CONTENT_TYPE, content_type)
        .body(Body::from(body))
        .unwrap_or_else(|_| json_error(StatusCode::BAD_GATEWAY, "Upstream"))
}

fn safe_mime(mime: &str) -> String {
    if mime.is_empty() || mime.bytes().any(|byte| byte == b'\r' || byte == b'\n') {
        "application/octet-stream".to_string()
    } else {
        mime.to_string()
    }
}
