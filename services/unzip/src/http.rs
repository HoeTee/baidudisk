use std::io::{Read, Seek, SeekFrom};
use std::sync::Arc;

use axum::body::Body;
use axum::extract::{Path, State};
use axum::http::{header, HeaderMap, StatusCode};
use axum::response::{IntoResponse, Response};
use axum::routing::{get, post};
use axum::{Json, Router};
use serde::{Deserialize, Serialize};
use tokio::sync::Semaphore;

use crate::service::{
    detect_format, extract_to_file, list_archive, ArchiveError, ArchiveFormat, Limits, Listing,
};

const RANGE_WINDOW: u64 = 1024 * 1024;

#[derive(Clone)]
pub struct App {
    file_upstream: String,
    proxy_upstream: String,
    permits: Arc<Semaphore>,
}

impl App {
    pub fn new(upstream: impl Into<String>) -> Self {
        let upstream = upstream.into().trim_end_matches('/').to_string();
        Self::split(upstream.clone(), upstream)
    }

    pub fn split(file_upstream: impl Into<String>, proxy_upstream: impl Into<String>) -> Self {
        Self {
            file_upstream: file_upstream.into().trim_end_matches('/').to_string(),
            proxy_upstream: proxy_upstream.into().trim_end_matches('/').to_string(),
            permits: Arc::new(Semaphore::new(2)),
        }
    }

    pub fn router(self) -> Router {
        Router::new()
            .route("/api/archives/health", get(health))
            .route("/api/archives/{file_id}", get(list_route))
            .route("/api/archives/{file_id}/entries/{index}", get(entry_route))
            .route("/api/archives/{file_id}/extract", post(extract_route))
            .fallback(proxy)
            .layer(axum::extract::DefaultBodyLimit::disable())
            .with_state(self)
    }
}

async fn health() -> Json<serde_json::Value> {
    Json(serde_json::json!({"ok": true}))
}

async fn list_route(
    State(app): State<App>,
    Path(file_id): Path<String>,
    headers: HeaderMap,
) -> Response {
    let permit = match app.permits.clone().acquire_owned().await {
        Ok(permit) => permit,
        Err(_) => return error_response(&ArchiveError::ResourceLimit("busy")),
    };
    let upstream = app.file_upstream.clone();
    let token = match bearer(&headers) {
        Ok(token) => token.to_string(),
        Err(error) => return error_response(&error),
    };
    let joined = tokio::task::spawn_blocking(move || {
        let _permit = permit;
        list_blocking(&upstream, &token, &file_id)
    })
    .await;
    match joined {
        Ok(Ok(listing)) => Json(listing).into_response(),
        Ok(Err(error)) => error_response(&error),
        Err(_) => error_response(&ArchiveError::Read),
    }
}

async fn entry_route(
    State(app): State<App>,
    Path((file_id, index)): Path<(String, u32)>,
    headers: HeaderMap,
) -> Response {
    stream_entry(app, file_id, index, headers, None).await
}

#[derive(Debug, Deserialize)]
struct ExtractBody {
    index: u32,
    folder_id: String,
}

async fn extract_route(
    State(app): State<App>,
    Path(file_id): Path<String>,
    headers: HeaderMap,
    Json(body): Json<ExtractBody>,
) -> Response {
    let permit = match app.permits.clone().acquire_owned().await {
        Ok(permit) => permit,
        Err(_) => return error_response(&ArchiveError::ResourceLimit("busy")),
    };
    let upstream = app.file_upstream.clone();
    let token = match bearer(&headers) {
        Ok(token) => token.to_string(),
        Err(error) => return error_response(&error),
    };
    let joined = tokio::task::spawn_blocking(move || {
        let _permit = permit;
        extract_blocking(&upstream, &token, &file_id, body.index, &body.folder_id)
    })
    .await;
    match joined {
        Ok(Ok(saved)) => (StatusCode::CREATED, Json(saved)).into_response(),
        Ok(Err(error)) => error_response(&error),
        Err(_) => error_response(&ArchiveError::Read),
    }
}

async fn stream_entry(
    app: App,
    file_id: String,
    index: u32,
    headers: HeaderMap,
    _folder: Option<String>,
) -> Response {
    let permit = match app.permits.clone().acquire_owned().await {
        Ok(permit) => permit,
        Err(_) => return error_response(&ArchiveError::ResourceLimit("busy")),
    };
    let upstream = app.file_upstream.clone();
    let token = match bearer(&headers) {
        Ok(token) => token.to_string(),
        Err(error) => return error_response(&error),
    };
    let joined = tokio::task::spawn_blocking(move || {
        let _permit = permit;
        materialize_entry(&upstream, &token, &file_id, index)
    })
    .await;
    let materialized = match joined {
        Ok(Ok(value)) => value,
        Ok(Err(error)) => return error_response(&error),
        Err(_) => return error_response(&ArchiveError::Read),
    };
    let file = match tokio::fs::File::open(&materialized.path).await {
        Ok(file) => file,
        Err(_) => {
            let _ = tokio::fs::remove_file(&materialized.path).await;
            return error_response(&ArchiveError::Read);
        }
    };
    let _ = tokio::fs::remove_file(&materialized.path).await;
    let stream = tokio_util::io::ReaderStream::new(file);
    let disposition = content_disposition(&materialized.name);
    Response::builder()
        .status(StatusCode::OK)
        .header(header::CONTENT_TYPE, "application/octet-stream")
        .header(header::CONTENT_LENGTH, materialized.bytes)
        .header(header::CONTENT_DISPOSITION, disposition)
        .body(Body::from_stream(stream))
        .unwrap_or_else(|_| error_response(&ArchiveError::Read))
}

#[derive(Debug, Serialize)]
struct SavedFile {
    id: String,
    name: String,
    size: u64,
}

fn list_blocking(upstream: &str, token: &str, file_id: &str) -> Result<Listing, ArchiveError> {
    let meta = fetch_meta(upstream, token, file_id)?;
    let format = open_format(upstream, token, &meta)?;
    let reader = HttpRangeReader::new(upstream, token, &meta.id, meta.size)?;
    list_archive(format, reader, meta.size, &Limits::PRODUCTION)
}

fn materialize_entry(
    upstream: &str,
    token: &str,
    file_id: &str,
    index: u32,
) -> Result<crate::service::ExtractedFile, ArchiveError> {
    let meta = fetch_meta(upstream, token, file_id)?;
    let format = open_format(upstream, token, &meta)?;
    let reader = HttpRangeReader::new(upstream, token, &meta.id, meta.size)?;
    let temp = tempfile::NamedTempFile::new().map_err(|_| ArchiveError::Read)?;
    let path = temp.path().to_path_buf();
    let extracted = extract_to_file(
        format,
        reader,
        meta.size,
        index,
        &path,
        &Limits::PRODUCTION,
    )?;
    temp.keep().map_err(|_| ArchiveError::Read)?;
    Ok(extracted)
}

fn extract_blocking(
    upstream: &str,
    token: &str,
    file_id: &str,
    index: u32,
    folder_id: &str,
) -> Result<SavedFile, ArchiveError> {
    if !id_ok(folder_id) {
        return Err(ArchiveError::NotFound);
    }
    let extracted = materialize_entry(upstream, token, file_id, index)?;
    let _remove_extracted = RemoveOnDrop(extracted.path.clone());
    let upload_name = extracted
        .name
        .rsplit('/')
        .next()
        .filter(|name| !name.is_empty())
        .ok_or(ArchiveError::PathTraversal)?;
    let client = blocking_client()?;
    let url = format!("{upstream}/api/files/upload");
    let part = reqwest::blocking::multipart::Part::file(&extracted.path)
        .map_err(|_| ArchiveError::Read)?
        .file_name(upload_name.to_string());
    let form = reqwest::blocking::multipart::Form::new()
        .text("folder_id", folder_id.to_string())
        .part("file", part);
    let response = client
        .post(url)
        .bearer_auth(token)
        .multipart(form)
        .send()
        .map_err(|_| ArchiveError::Upstream(502))?;
    let status = response.status();
    if status.as_u16() != 201 {
        return Err(match status.as_u16() {
            401 => ArchiveError::Unauthorized,
            403 => ArchiveError::Forbidden,
            404 => ArchiveError::NotFound,
            other => ArchiveError::Upstream(other),
        });
    }
    let body: serde_json::Value = response.json().map_err(|_| ArchiveError::Read)?;
    Ok(SavedFile {
        id: body
            .get("id")
            .and_then(|value| value.as_str())
            .unwrap_or("")
            .to_string(),
        name: body
            .get("name")
            .and_then(|value| value.as_str())
            .unwrap_or(upload_name)
            .to_string(),
        size: body.get("size").and_then(|value| value.as_u64()).unwrap_or(extracted.bytes),
    })
}

struct RemoteFile {
    id: String,
    name: String,
    size: u64,
}

fn fetch_meta(upstream: &str, token: &str, file_id: &str) -> Result<RemoteFile, ArchiveError> {
    if !id_ok(file_id) {
        return Err(ArchiveError::NotFound);
    }
    let client = blocking_client()?;
    let url = format!("{upstream}/api/files/{file_id}?metadata=true");
    let response = client
        .get(url)
        .bearer_auth(token)
        .send()
        .map_err(|_| ArchiveError::Upstream(502))?;
    let status = response.status();
    if status.as_u16() != 200 {
        return Err(match status.as_u16() {
            401 => ArchiveError::Unauthorized,
            403 => ArchiveError::Forbidden,
            404 => ArchiveError::NotFound,
            other => ArchiveError::Upstream(other),
        });
    }
    let body: serde_json::Value = response.json().map_err(|_| ArchiveError::Read)?;
    let name = body
        .get("name")
        .and_then(|value| value.as_str())
        .ok_or(ArchiveError::Read)?
        .to_string();
    let size = body
        .get("size")
        .and_then(|value| value.as_u64())
        .ok_or(ArchiveError::Read)?;
    Ok(RemoteFile {
        id: file_id.to_string(),
        name,
        size,
    })
}

fn open_format(upstream: &str, token: &str, meta: &RemoteFile) -> Result<ArchiveFormat, ArchiveError> {
    crate::service::check_archive_len(meta.size, &Limits::PRODUCTION)?;
    let reader = HttpRangeReader::new(upstream, token, &meta.id, meta.size)?;
    let mut magic = [0u8; 8];
    let mut reader = reader;
    let got = reader.read(&mut magic).map_err(|_| ArchiveError::Read)?;
    detect_format(&meta.name, &magic[..got])
}

fn blocking_client() -> Result<reqwest::blocking::Client, ArchiveError> {
    reqwest::blocking::Client::builder()
        .timeout(std::time::Duration::from_secs(60 * 60))
        .build()
        .map_err(|_| ArchiveError::Read)
}

fn bearer(headers: &HeaderMap) -> Result<&str, ArchiveError> {
    let value = headers
        .get(header::AUTHORIZATION)
        .ok_or(ArchiveError::Unauthorized)?
        .to_str()
        .map_err(|_| ArchiveError::Unauthorized)?;
    value
        .strip_prefix("Bearer ")
        .filter(|token| !token.is_empty() && !token.contains([' ', '\n', '\r']))
        .ok_or(ArchiveError::Unauthorized)
}

fn id_ok(value: &str) -> bool {
    !value.is_empty()
        && value.len() <= 128
        && value
            .bytes()
            .all(|byte| byte.is_ascii_alphanumeric() || byte == b'-' || byte == b'_')
}

struct HttpRangeReader {
    client: reqwest::blocking::Client,
    url: String,
    token: String,
    len: u64,
    pos: u64,
    window: Vec<u8>,
    window_start: u64,
}

impl HttpRangeReader {
    fn new(upstream: &str, token: &str, file_id: &str, len: u64) -> Result<Self, ArchiveError> {
        Ok(Self {
            client: blocking_client()?,
            url: format!("{upstream}/api/files/{file_id}"),
            token: token.to_string(),
            len,
            pos: 0,
            window: Vec::new(),
            window_start: 0,
        })
    }

    fn fill(&mut self) -> io::Result<()> {
        if self.pos >= self.len {
            self.window.clear();
            return Ok(());
        }
        if !self.window.is_empty()
            && self.pos >= self.window_start
            && self.pos < self.window_start + self.window.len() as u64
        {
            return Ok(());
        }
        let end = (self.pos + RANGE_WINDOW - 1).min(self.len - 1);
        let response = self
            .client
            .get(&self.url)
            .bearer_auth(&self.token)
            .header(header::RANGE, format!("bytes={}-{}", self.pos, end))
            .send()
            .map_err(|error| io::Error::other(error.to_string()))?;
        let status = response.status();
        let bytes = response
            .bytes()
            .map_err(|error| io::Error::other(error.to_string()))?;
        if status == reqwest::StatusCode::PARTIAL_CONTENT {
            self.window = bytes.to_vec();
            self.window_start = self.pos;
            return Ok(());
        }
        if status.is_success() && self.pos == 0 && bytes.len() as u64 == self.len {
            self.window = bytes.to_vec();
            self.window_start = 0;
            return Ok(());
        }
        Err(io::Error::other(format!("range status {}", status.as_u16())))
    }
}

impl Read for HttpRangeReader {
    fn read(&mut self, buf: &mut [u8]) -> io::Result<usize> {
        if buf.is_empty() || self.pos >= self.len {
            return Ok(0);
        }
        self.fill()?;
        if self.window.is_empty() {
            return Ok(0);
        }
        let offset = (self.pos - self.window_start) as usize;
        if offset >= self.window.len() {
            return Ok(0);
        }
        let n = (self.window.len() - offset).min(buf.len());
        buf[..n].copy_from_slice(&self.window[offset..offset + n]);
        self.pos += n as u64;
        Ok(n)
    }
}

impl Seek for HttpRangeReader {
    fn seek(&mut self, pos: SeekFrom) -> io::Result<u64> {
        let next = match pos {
            SeekFrom::Start(value) => value as i64,
            SeekFrom::Current(delta) => self.pos as i64 + delta,
            SeekFrom::End(delta) => self.len as i64 + delta,
        };
        if next < 0 {
            return Err(io::Error::new(io::ErrorKind::InvalidInput, "seek"));
        }
        self.pos = next as u64;
        Ok(self.pos)
    }
}

use std::io;

fn content_disposition(name: &str) -> String {
    let base = name.rsplit('/').next().unwrap_or("entry");
    let encoded = urlencoding_minimal(base);
    format!("attachment; filename*=UTF-8''{encoded}")
}

fn urlencoding_minimal(value: &str) -> String {
    let mut out = String::new();
    for byte in value.bytes() {
        if byte.is_ascii_alphanumeric() || matches!(byte, b'.' | b'-' | b'_') {
            out.push(byte as char);
        } else {
            out.push_str(&format!("%{byte:02X}"));
        }
    }
    out
}

struct RemoveOnDrop(std::path::PathBuf);

impl Drop for RemoveOnDrop {
    fn drop(&mut self) {
        let _ = std::fs::remove_file(&self.0);
    }
}

fn error_response(error: &ArchiveError) -> Response {
    let (status, code) = match error {
        ArchiveError::Unauthorized => (StatusCode::UNAUTHORIZED, "unauthorized"),
        ArchiveError::Forbidden => (StatusCode::FORBIDDEN, "forbidden"),
        ArchiveError::NotFound | ArchiveError::EntryNotFound => (StatusCode::NOT_FOUND, "not_found"),
        ArchiveError::Unsupported => (StatusCode::UNSUPPORTED_MEDIA_TYPE, "unsupported"),
        ArchiveError::Encrypted => (StatusCode::BAD_REQUEST, "encrypted"),
        ArchiveError::ArchiveTooLarge { .. } => (StatusCode::PAYLOAD_TOO_LARGE, "archive_too_large"),
        ArchiveError::TooManyFiles { .. } => (StatusCode::PAYLOAD_TOO_LARGE, "too_many_files"),
        ArchiveError::PathTraversal => (StatusCode::BAD_REQUEST, "path_traversal"),
        ArchiveError::Symlink => (StatusCode::BAD_REQUEST, "symlink"),
        ArchiveError::Directory => (StatusCode::BAD_REQUEST, "directory"),
        ArchiveError::EntryTooLarge { .. } => (StatusCode::PAYLOAD_TOO_LARGE, "entry_too_large"),
        ArchiveError::ResourceLimit(_) => (StatusCode::PAYLOAD_TOO_LARGE, "resource_limit"),
        ArchiveError::Upstream(code) => (
            StatusCode::from_u16(*code).unwrap_or(StatusCode::BAD_GATEWAY),
            "upstream",
        ),
        ArchiveError::Read => (StatusCode::BAD_GATEWAY, "read"),
    };
    let mut body = serde_json::json!({"error": code});
    if let ArchiveError::ArchiveTooLarge { size, limit } = error {
        body["size"] = serde_json::json!(size);
        body["limit_bytes"] = serde_json::json!(limit);
    }
    if let ArchiveError::TooManyFiles { count, limit } = error {
        body["file_count"] = serde_json::json!(count);
        body["limit_files"] = serde_json::json!(limit);
    }
    (status, Json(body)).into_response()
}

async fn proxy(State(app): State<App>, request: axum::extract::Request) -> Response {
    let path = request
        .uri()
        .path_and_query()
        .map(|value| value.as_str())
        .unwrap_or("/");
    let url = format!("{}{path}", app.proxy_upstream);
    let method = request.method().clone();
    let headers = request.headers().clone();
    let stream = request.into_body().into_data_stream();
    let mapped = stream.map(|item| item.map_err(|error| std::io::Error::other(error.to_string())));
    let client = match reqwest::Client::builder()
        .timeout(std::time::Duration::from_secs(60 * 60))
        .build()
    {
        Ok(client) => client,
        Err(_) => return error_response(&ArchiveError::Read),
    };
    let mut builder = client.request(method, &url);
    for (key, value) in headers.iter() {
        if key == header::HOST || key == header::CONNECTION || key == header::TRANSFER_ENCODING {
            continue;
        }
        builder = builder.header(key, value);
    }
    let sent = builder.body(reqwest::Body::wrap_stream(mapped)).send().await;
    let upstream = match sent {
        Ok(response) => response,
        Err(_) => return error_response(&ArchiveError::Upstream(502)),
    };
    let status = StatusCode::from_u16(upstream.status().as_u16()).unwrap_or(StatusCode::BAD_GATEWAY);
    let mut response = Response::builder().status(status);
    for (key, value) in upstream.headers().iter() {
        if key == header::TRANSFER_ENCODING || key == header::CONNECTION {
            continue;
        }
        response = response.header(key, value);
    }
    let stream = upstream.bytes_stream().map(|item| {
        item.map_err(|error| std::io::Error::other(error.to_string()))
    });
    response
        .body(Body::from_stream(stream))
        .unwrap_or_else(|_| error_response(&ArchiveError::Read))
}

use futures::StreamExt;
