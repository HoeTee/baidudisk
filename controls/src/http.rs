use std::collections::HashSet;
use std::time::Duration;

use axum::body::Body;
use axum::extract::State;
use axum::http::{HeaderMap, HeaderValue, Method, StatusCode, Uri};
use axum::response::Response;
use axum::routing::Router;
use bytes::{Bytes, BytesMut};
use chrono::Utc;
use futures_util::StreamExt;
use http_body_util::BodyExt;
use hyper_util::client::legacy::connect::HttpConnector;
use hyper_util::client::legacy::Client;
use hyper_util::rt::TokioExecutor;
use serde::{Deserialize, Serialize};
use uuid::Uuid;

use crate::classify::classify_read;
use crate::classify::{push_ids, query_file_ids, Class, EgressOp, PolicyOp};
use crate::decide::{decide, DenialReason};
use crate::store::{Store, StoreError};
use crate::watermark::{
    body_plan, paint_image, shanghai_day, watermark_text, BodyPlan, MAX_PAINT_BYTES,
};

const JSON: &str = "application/json";
const HOP: &[&str] = &[
    "connection",
    "keep-alive",
    "proxy-authenticate",
    "proxy-authorization",
    "te",
    "trailer",
    "trailers",
    "transfer-encoding",
    "upgrade",
];

type ProxyClient = Client<HttpConnector, Body>;

#[derive(Clone)]
pub struct App {
    store: Store,
    upstream: String,
    archive: String,
    share: String,
    client: ProxyClient,
}

#[derive(Clone)]
struct Caller {
    id: Uuid,
    username: String,
    role: Role,
}

#[derive(Clone, Copy, PartialEq, Eq)]
enum Role {
    Owner,
    Admin,
    User,
}

impl Role {
    fn parse(value: &str) -> Self {
        match value {
            "owner" => Self::Owner,
            "admin" => Self::Admin,
            _ => Self::User,
        }
    }

    fn can_write(self) -> bool {
        matches!(self, Self::Owner | Self::Admin)
    }
}

struct SmallResponse {
    status: StatusCode,
    body: Bytes,
}

#[derive(Deserialize)]
struct MeBody {
    full: MeFull,
}

#[derive(Deserialize)]
struct MeFull {
    user: MeUser,
}

#[derive(Deserialize)]
struct MeUser {
    id: Uuid,
    username: Option<String>,
    role: String,
}

#[derive(Deserialize)]
struct PolicyIn {
    watermark_enabled: bool,
    downloads_enabled: bool,
}

#[derive(Serialize)]
struct PolicyOut {
    watermark_enabled: bool,
    downloads_enabled: bool,
    download_allowed: bool,
}

#[derive(Deserialize)]
struct UserIn {
    download_allowed: bool,
}

#[derive(Deserialize)]
struct FileIn {
    download_allowed: bool,
    max_downloads_per_user: Option<u32>,
}

#[derive(Serialize)]
struct FileOut {
    download_allowed: bool,
    max_downloads_per_user: Option<u32>,
    downloads_used: u32,
}

#[derive(Deserialize)]
struct BatchIn {
    #[serde(default)]
    file_ids: Vec<String>,
}

enum Buffered {
    Complete(Bytes),
    Partial {
        head: Bytes,
        extra: Bytes,
        rest: hyper::body::Incoming,
    },
}

impl App {
    pub fn new(store: Store, upstream: impl Into<String>) -> Self {
        Self::with_archive(store, upstream, "http://127.0.0.1:8090")
    }

    pub fn with_archive(
        store: Store,
        upstream: impl Into<String>,
        archive: impl Into<String>,
    ) -> Self {
        Self {
            store,
            upstream: upstream.into().trim_end_matches('/').to_string(),
            archive: archive.into().trim_end_matches('/').to_string(),
            share: "http://127.0.0.1:8091".to_string(),
            client: proxy_client(),
        }
    }

    pub fn with_share(mut self, share: impl Into<String>) -> Self {
        self.share = share.into().trim_end_matches('/').to_string();
        self
    }

    pub fn router(&self) -> Router {
        Router::new()
            .fallback(handle)
            .layer(axum::extract::DefaultBodyLimit::disable())
            .with_state(self.clone())
    }
}

fn proxy_client() -> ProxyClient {
    let mut connector = HttpConnector::new();
    connector.set_connect_timeout(Some(Duration::from_secs(5)));
    connector.enforce_http(true);
    Client::builder(TokioExecutor::new()).build(connector)
}

fn share_owned(method: &str, path: &str) -> bool {
    if path == "/api/baidudisk" || path.starts_with("/api/baidudisk/") {
        return true;
    }
    if path == "/baidudisk/share"
        || path.starts_with("/baidudisk/share/")
        || path == "/baidudisk/share-dashboard"
    {
        return true;
    }
    let shares = path == "/api/shares" || path.starts_with("/api/shares/");
    let public_token =
        path == "/api/s" || path.starts_with("/api/s/") || path == "/s" || path.starts_with("/s/");
    let write = matches!(method, "POST" | "PUT" | "PATCH");
    let token_method = matches!(method, "GET" | "POST");
    (write && shares) || (token_method && public_token)
}

async fn handle(State(app): State<App>, request: axum::extract::Request) -> Response {
    let method = request.method().as_str().to_string();
    let path = request.uri().path().to_string();
    let query = request.uri().query().map(str::to_string);
    if path == "/api/archives" || path.starts_with("/api/archives/") {
        return forward_base(&app, request, &app.archive).await;
    }
    if share_owned(&method, &path) {
        return forward_base(&app, request, &app.share).await;
    }
    let range = request
        .headers()
        .get("range")
        .and_then(|value| value.to_str().ok())
        .map(str::to_string);
    match classify_read(&method, &path, query.as_deref(), range.as_deref()) {
        Class::Forward => forward(&app, request, None).await,
        Class::Policy(op) => policy(&app, op, request).await,
        Class::Egress(op) => egress(&app, op, request).await,
    }
}

async fn policy(app: &App, op: PolicyOp, request: axum::extract::Request) -> Response {
    if matches!(op, PolicyOp::Reject) {
        return json_static(StatusCode::NOT_FOUND, r#"{"error_type":"NotFound"}"#);
    }
    let (parts, body) = request.into_parts();
    let caller = match identify(app, &parts.headers).await {
        Ok(Some(caller)) => caller,
        Ok(None) => {
            return json_static(StatusCode::UNAUTHORIZED, r#"{"error_type":"Unauthorized"}"#)
        }
        Err(response) => return response,
    };
    let writing = matches!(
        op,
        PolicyOp::PutPolicy
            | PolicyOp::PutUser(_)
            | PolicyOp::DeleteUser(_)
            | PolicyOp::PutFile(_)
            | PolicyOp::DeleteFile(_)
    );
    if writing && !caller.role.can_write() {
        return json_static(StatusCode::FORBIDDEN, r#"{"error_type":"Forbidden"}"#);
    }
    match op {
        PolicyOp::GetPolicy => policy_view(app, caller.id).await,
        PolicyOp::PutPolicy => {
            let input = match read_json::<PolicyIn>(body, 64 * 1024).await {
                Ok(input) => input,
                Err(response) => return response,
            };
            if let Err(error) = app
                .store
                .set_enterprise(input.watermark_enabled, input.downloads_enabled)
                .await
            {
                return internal(error);
            }
            policy_view(app, caller.id).await
        }
        PolicyOp::PutUser(id) => {
            let input = match read_json::<UserIn>(body, 64 * 1024).await {
                Ok(input) => input,
                Err(response) => return response,
            };
            if let Err(error) = app.store.set_user(id, input.download_allowed).await {
                return internal(error);
            }
            match app.store.user_allowed(id).await {
                Ok(download_allowed) => json_value(
                    StatusCode::OK,
                    &serde_json::json!({ "download_allowed": download_allowed }),
                ),
                Err(error) => internal(error),
            }
        }
        PolicyOp::DeleteUser(id) => match app.store.delete_user(id).await {
            Ok(()) => empty(StatusCode::NO_CONTENT),
            Err(error) => internal(error),
        },
        PolicyOp::GetFile(id) => file_view(app, &caller, &parts.headers, id).await,
        PolicyOp::PutFile(id) => {
            let input = match read_json::<FileIn>(body, 64 * 1024).await {
                Ok(input) => input,
                Err(response) => return response,
            };
            let max = match input.max_downloads_per_user {
                Some(value) if value > i32::MAX as u32 => {
                    return json_static(
                        StatusCode::BAD_REQUEST,
                        r#"{"error_type":"InvalidInput"}"#,
                    );
                }
                Some(value) => Some(value as i32),
                None => None,
            };
            if let Err(error) = app.store.set_file(id, input.download_allowed, max).await {
                return internal(error);
            }
            file_view(app, &caller, &parts.headers, id).await
        }
        PolicyOp::DeleteFile(id) => match app.store.delete_file_rule(id).await {
            Ok(()) => empty(StatusCode::NO_CONTENT),
            Err(error) => internal(error),
        },
        PolicyOp::Reject => json_static(StatusCode::NOT_FOUND, r#"{"error_type":"NotFound"}"#),
    }
}

async fn policy_view(app: &App, user: Uuid) -> Response {
    let enterprise = match app.store.enterprise().await {
        Ok(value) => value,
        Err(error) => return internal(error),
    };
    let download_allowed = match app.store.user_allowed(user).await {
        Ok(value) => value,
        Err(error) => return internal(error),
    };
    json_value(
        StatusCode::OK,
        &PolicyOut {
            watermark_enabled: enterprise.0,
            downloads_enabled: enterprise.1,
            download_allowed,
        },
    )
}

async fn file_view(app: &App, caller: &Caller, headers: &HeaderMap, file: Uuid) -> Response {
    if !caller.role.can_write() && !can_read_file(app, headers, file).await {
        return json_static(StatusCode::FORBIDDEN, r#"{"error_type":"Forbidden"}"#);
    }
    let (download_allowed, max) = match app.store.file_rule(file).await {
        Ok(value) => value,
        Err(error) => return internal(error),
    };
    let downloads_used = match app.store.tally(caller.id, file).await {
        Ok(value) => value,
        Err(error) => return internal(error),
    };
    json_value(
        StatusCode::OK,
        &FileOut {
            download_allowed,
            max_downloads_per_user: max.map(|value| value as u32),
            downloads_used: downloads_used.max(0) as u32,
        },
    )
}

async fn can_read_file(app: &App, headers: &HeaderMap, file: Uuid) -> bool {
    let path = format!("/api/files/{file}?metadata=true");
    let mut upstream_headers = HeaderMap::new();
    copy_credential(headers, &mut upstream_headers);
    match app
        .fetch("GET", &path, upstream_headers, Body::empty(), 1024 * 1024)
        .await
    {
        Ok(response) => response.status == StatusCode::OK,
        Err(_) => false,
    }
}

async fn egress(app: &App, op: EgressOp, request: axum::extract::Request) -> Response {
    let (parts, body) = request.into_parts();
    let caller = match identify(app, &parts.headers).await {
        Ok(caller) => caller,
        Err(response) => return response,
    };
    let user_id = caller.as_ref().map(|caller| caller.id);
    let org = match app.store.snapshot(user_id, None).await {
        Ok(snapshot) => decide(&snapshot),
        Err(error) => return internal(error),
    };
    if let Some(reason) = org.denial {
        return deny(reason);
    }
    match op {
        EgressOp::OrgUser => forward_parts(app, parts, body, &app.upstream, None).await,
        EgressOp::SingleFile(file) => single_file(app, caller, parts, body, file).await,
        EgressOp::Batch => batch(app, caller, parts, body).await,
        EgressOp::Folder(folder) => folder_zip(app, caller, parts, body, folder).await,
    }
}

async fn single_file(
    app: &App,
    caller: Option<Caller>,
    mut parts: axum::http::request::Parts,
    body: Body,
    file: Uuid,
) -> Response {
    let user_id = caller.as_ref().map(|caller| caller.id);
    let snapshot = match app.store.snapshot(user_id, Some(file)).await {
        Ok(snapshot) => snapshot,
        Err(error) => return internal(error),
    };
    let decision = decide(&snapshot);
    if let Some(reason) = decision.denial {
        return deny(reason);
    }
    let label = caller.as_ref().and_then(|caller| {
        decision
            .watermark
            .then(|| watermark_text(&caller.username, &shanghai_day(Utc::now())))
    });
    if label.is_some() && parts.method == Method::GET {
        for name in [
            "range",
            "if-range",
            "if-none-match",
            "if-modified-since",
            "accept-encoding",
        ] {
            parts.headers.remove(name);
        }
    }
    let reserved = match reserve_one(app, user_id, file, &decision).await {
        Ok(reserved) => reserved,
        Err(response) => return response,
    };
    let response = forward_parts(app, parts, body, &app.upstream, label).await;
    release_unless_counted(app, user_id, &reserved, response.status()).await;
    response
}

async fn batch(
    app: &App,
    caller: Option<Caller>,
    parts: axum::http::request::Parts,
    body: Body,
) -> Response {
    let query = parts.uri.query().unwrap_or("").to_string();
    let (ids, body) = if parts.method == Method::POST {
        let bytes = match read_limited(body, 1024 * 1024).await {
            Ok(bytes) => bytes,
            Err(response) => return response,
        };
        let parsed = match serde_json::from_slice::<BatchIn>(&bytes) {
            Ok(parsed) => parsed,
            Err(_) => {
                return json_static(StatusCode::BAD_REQUEST, r#"{"error_type":"InvalidInput"}"#)
            }
        };
        let mut ids = Vec::new();
        for id in parsed.file_ids {
            push_ids(&mut ids, &id);
        }
        (ids, Body::from(bytes))
    } else {
        (query_file_ids(&query), body)
    };
    let user_id = caller.as_ref().map(|caller| caller.id);
    let reserved = match guard_files(app, user_id, &ids).await {
        Ok(reserved) => reserved,
        Err(response) => return response,
    };
    let response = forward_parts(app, parts, body, &app.upstream, None).await;
    release_unless_counted(app, user_id, &reserved, response.status()).await;
    response
}

async fn folder_zip(
    app: &App,
    caller: Option<Caller>,
    parts: axum::http::request::Parts,
    body: Body,
    folder: Uuid,
) -> Response {
    let mut headers = HeaderMap::new();
    copy_credential(&parts.headers, &mut headers);
    let listed = match app
        .fetch(
            "GET",
            &format!("/api/files?folder_id={folder}"),
            headers,
            Body::empty(),
            32 * 1024 * 1024,
        )
        .await
    {
        Ok(response) => response,
        Err(_) => return json_static(StatusCode::FORBIDDEN, r#"{"error_type":"Forbidden"}"#),
    };
    if listed.status != StatusCode::OK {
        return json_static(StatusCode::FORBIDDEN, r#"{"error_type":"Forbidden"}"#);
    }
    let items = match serde_json::from_slice::<Vec<serde_json::Value>>(&listed.body) {
        Ok(items) => items,
        Err(_) => return json_static(StatusCode::FORBIDDEN, r#"{"error_type":"Forbidden"}"#),
    };
    let mut ids = Vec::new();
    for item in items {
        if let Some(id) = item.get("id").and_then(|value| value.as_str()) {
            push_ids(&mut ids, id);
        }
    }
    let user_id = caller.as_ref().map(|caller| caller.id);
    let reserved = match guard_files(app, user_id, &ids).await {
        Ok(reserved) => reserved,
        Err(response) => return response,
    };
    let response = forward_parts(app, parts, body, &app.upstream, None).await;
    release_unless_counted(app, user_id, &reserved, response.status()).await;
    response
}

async fn guard_files(app: &App, user: Option<Uuid>, files: &[Uuid]) -> Result<Vec<Uuid>, Response> {
    let mut plan = Vec::new();
    for file in files {
        let snapshot = match app.store.snapshot(user, Some(*file)).await {
            Ok(snapshot) => snapshot,
            Err(error) => return Err(internal(error)),
        };
        let decision = decide(&snapshot);
        if let Some(reason) = decision.denial {
            return Err(deny(reason));
        }
        if decision.counts {
            let max = snapshot.max_downloads_per_user.unwrap_or(0);
            if max > i32::MAX as u32 {
                return Err(json_static(
                    StatusCode::BAD_REQUEST,
                    r#"{"error_type":"InvalidInput"}"#,
                ));
            }
            plan.push((*file, max as i32));
        }
    }
    let mut reserved = Vec::new();
    for (file, max) in plan {
        let Some(user) = user else {
            continue;
        };
        match app.store.reserve(user, file, max).await {
            Ok(true) => reserved.push(file),
            Ok(false) => {
                release_all(app, Some(user), &reserved).await;
                return Err(deny(DenialReason::DownloadLimitReached));
            }
            Err(error) => return Err(internal(error)),
        }
    }
    Ok(reserved)
}

async fn reserve_one(
    app: &App,
    user: Option<Uuid>,
    file: Uuid,
    decision: &crate::decide::TransferDecision,
) -> Result<Vec<Uuid>, Response> {
    if !decision.counts {
        return Ok(Vec::new());
    }
    let Some(user) = user else {
        return Ok(Vec::new());
    };
    let snapshot = match app.store.snapshot(Some(user), Some(file)).await {
        Ok(snapshot) => snapshot,
        Err(error) => return Err(internal(error)),
    };
    let max = snapshot.max_downloads_per_user.unwrap_or(0);
    if max > i32::MAX as u32 {
        return Err(json_static(
            StatusCode::BAD_REQUEST,
            r#"{"error_type":"InvalidInput"}"#,
        ));
    }
    match app.store.reserve(user, file, max as i32).await {
        Ok(true) => Ok(vec![file]),
        Ok(false) => Err(deny(DenialReason::DownloadLimitReached)),
        Err(error) => Err(internal(error)),
    }
}

async fn release_unless_counted(
    app: &App,
    user: Option<Uuid>,
    reserved: &[Uuid],
    status: StatusCode,
) {
    if status == StatusCode::OK || status == StatusCode::PARTIAL_CONTENT {
        return;
    }
    release_all(app, user, reserved).await;
}

async fn release_all(app: &App, user: Option<Uuid>, reserved: &[Uuid]) {
    let Some(user) = user else {
        return;
    };
    for file in reserved {
        if let Err(error) = app.store.release(user, *file).await {
            eprintln!("controls release: {error}");
        }
    }
}

async fn forward(app: &App, request: axum::extract::Request, label: Option<String>) -> Response {
    let base = app.upstream.clone();
    forward_base_labeled(app, request, &base, label).await
}

async fn forward_base(app: &App, request: axum::extract::Request, base: &str) -> Response {
    forward_base_labeled(app, request, base, None).await
}

async fn forward_base_labeled(
    app: &App,
    request: axum::extract::Request,
    base: &str,
    label: Option<String>,
) -> Response {
    let (parts, body) = request.into_parts();
    forward_parts(app, parts, body, base, label).await
}

async fn forward_parts(
    app: &App,
    parts: axum::http::request::Parts,
    body: Body,
    base: &str,
    label: Option<String>,
) -> Response {
    let path = path_and_query(&parts.uri);
    let headers = forward_headers(&parts.headers);
    let method = parts.method;
    let upstream = match app
        .client
        .request(upstream_request(base, method.clone(), &path, headers, body))
        .await
    {
        Ok(response) => response,
        Err(error) => {
            eprintln!("controls upstream: {error}");
            return json_static(
                StatusCode::BAD_GATEWAY,
                r#"{"error_type":"UpstreamUnavailable"}"#,
            );
        }
    };
    adapt_response(upstream, method, label).await
}

fn upstream_request(
    base: &str,
    method: Method,
    path: &str,
    headers: HeaderMap,
    body: Body,
) -> hyper::Request<Body> {
    let uri: Uri = format!("{base}{path}")
        .parse()
        .unwrap_or_else(|_| Uri::from_static("http://127.0.0.1/"));
    let mut request = hyper::Request::builder()
        .method(method)
        .uri(uri)
        .body(body)
        .expect("upstream request");
    *request.headers_mut() = headers;
    request
}

async fn adapt_response(
    upstream: hyper::Response<hyper::body::Incoming>,
    method: Method,
    label: Option<String>,
) -> Response {
    let status = upstream.status();
    let content_type = header_str(upstream.headers(), "content-type")
        .unwrap_or("")
        .to_string();
    let length = header_str(upstream.headers(), "content-length")
        .and_then(|value| value.parse::<u64>().ok());
    let mut headers = copy_headers(upstream.headers(), &["x-baidudisk-watermark"]);
    if let Some(label) = label.as_deref() {
        if let Ok(value) = HeaderValue::from_str(label) {
            headers.insert("x-baidudisk-watermark", value);
        }
    }
    let paint = method == Method::GET
        && label.is_some()
        && status == StatusCode::OK
        && body_plan(&content_type, length) == BodyPlan::Paint;
    if !paint {
        let stream = upstream
            .into_body()
            .into_data_stream()
            .map(|item| item.map_err(|error| std::io::Error::other(error.to_string())));
        return finish(status, headers, Body::from_stream(stream));
    }
    let cap = usize::try_from(MAX_PAINT_BYTES)
        .unwrap_or(usize::MAX)
        .saturating_add(1);
    match buffer_some(upstream.into_body(), cap).await {
        Ok(Buffered::Complete(bytes)) if bytes.len() as u64 <= MAX_PAINT_BYTES => {
            if let Some(painted) =
                paint_image(&bytes, &content_type, label.as_deref().unwrap_or(""))
            {
                rewrite_image_headers(&mut headers, painted.len());
                finish(StatusCode::OK, headers, Body::from(painted))
            } else {
                headers.insert(
                    "content-length",
                    HeaderValue::from_str(&bytes.len().to_string())
                        .unwrap_or(HeaderValue::from_static("0")),
                );
                finish(status, headers, Body::from(bytes))
            }
        }
        Ok(Buffered::Complete(bytes)) => finish(status, headers, Body::from(bytes)),
        Ok(Buffered::Partial { head, extra, rest }) => {
            finish(status, headers, stream_parts(head, extra, rest))
        }
        Err(error) => {
            eprintln!("controls body: {error}");
            json_static(
                StatusCode::BAD_GATEWAY,
                r#"{"error_type":"UpstreamUnavailable"}"#,
            )
        }
    }
}

fn stream_parts(head: Bytes, extra: Bytes, rest: hyper::body::Incoming) -> Body {
    let prefix = futures_util::stream::iter([Ok::<Bytes, std::io::Error>(head), Ok(extra)]);
    let rest = rest
        .into_data_stream()
        .map(|item| item.map_err(|error| std::io::Error::other(error.to_string())));
    Body::from_stream(prefix.chain(rest))
}

fn rewrite_image_headers(headers: &mut HeaderMap, len: usize) {
    for name in [
        "content-length",
        "content-range",
        "content-encoding",
        "etag",
        "content-md5",
        "accept-ranges",
    ] {
        headers.remove(name);
    }
    if let Ok(value) = HeaderValue::from_str(&len.to_string()) {
        headers.insert("content-length", value);
    }
}

async fn buffer_some(mut body: hyper::body::Incoming, cap: usize) -> Result<Buffered, String> {
    let mut head = BytesMut::new();
    loop {
        match body.frame().await {
            None => return Ok(Buffered::Complete(head.freeze())),
            Some(Err(error)) => return Err(error.to_string()),
            Some(Ok(frame)) => {
                let Ok(data) = frame.into_data() else {
                    continue;
                };
                if head.len() + data.len() > cap {
                    return Ok(Buffered::Partial {
                        head: head.freeze(),
                        extra: data,
                        rest: body,
                    });
                }
                head.extend_from_slice(&data);
            }
        }
    }
}

fn finish(status: StatusCode, headers: HeaderMap, body: Body) -> Response {
    let mut response = Response::new(body);
    *response.status_mut() = status;
    *response.headers_mut() = headers;
    response
}

async fn identify(app: &App, headers: &HeaderMap) -> Result<Option<Caller>, Response> {
    if !headers.contains_key("authorization") && !headers.contains_key("cookie") {
        return Ok(None);
    }
    let mut upstream_headers = HeaderMap::new();
    copy_credential(headers, &mut upstream_headers);
    let response = match app
        .fetch(
            "GET",
            "/api/auth/me",
            upstream_headers,
            Body::empty(),
            1024 * 1024,
        )
        .await
    {
        Ok(response) => response,
        Err(_) => {
            return Err(json_static(
                StatusCode::BAD_GATEWAY,
                r#"{"error_type":"UpstreamUnavailable"}"#,
            ))
        }
    };
    if response.status == StatusCode::UNAUTHORIZED {
        return Ok(None);
    }
    if response.status != StatusCode::OK {
        return Err(json_static(
            StatusCode::BAD_GATEWAY,
            r#"{"error_type":"UpstreamUnavailable"}"#,
        ));
    }
    let me: MeBody = match serde_json::from_slice(&response.body) {
        Ok(me) => me,
        Err(_) => {
            return Err(json_static(
                StatusCode::BAD_GATEWAY,
                r#"{"error_type":"UpstreamUnavailable"}"#,
            ))
        }
    };
    Ok(Some(Caller {
        id: me.full.user.id,
        username: me.full.user.username.unwrap_or_default(),
        role: Role::parse(&me.full.user.role),
    }))
}

impl App {
    async fn fetch(
        &self,
        method: &str,
        path: &str,
        headers: HeaderMap,
        body: Body,
        limit: usize,
    ) -> Result<SmallResponse, ()> {
        let method = Method::from_bytes(method.as_bytes()).map_err(|_| ())?;
        let request = upstream_request(&self.upstream, method, path, headers, body);
        let response = self.client.request(request).await.map_err(|_| ())?;
        let status = response.status();
        let limited = http_body_util::Limited::new(response.into_body(), limit);
        let body = limited.collect().await.map_err(|_| ())?.to_bytes();
        Ok(SmallResponse { status, body })
    }
}

fn copy_credential(from: &HeaderMap, to: &mut HeaderMap) {
    if let Some(value) = from.get("authorization") {
        to.insert("authorization", value.clone());
    }
    if let Some(value) = from.get("cookie") {
        to.insert("cookie", value.clone());
    }
}

fn forward_headers(headers: &HeaderMap) -> HeaderMap {
    copy_headers(headers, &["host", "x-baidudisk-watermark"])
}

fn copy_headers(headers: &HeaderMap, drop_extra: &[&str]) -> HeaderMap {
    let mut blocked = HashSet::new();
    for name in HOP {
        blocked.insert((*name).to_string());
    }
    if let Some(value) = headers
        .get("connection")
        .and_then(|value| value.to_str().ok())
    {
        for part in value.split(',') {
            blocked.insert(part.trim().to_ascii_lowercase());
        }
    }
    let mut out = HeaderMap::new();
    for (name, value) in headers.iter() {
        let lower = name.as_str().to_ascii_lowercase();
        if blocked.contains(&lower) || drop_extra.iter().any(|item| *item == lower) {
            continue;
        }
        out.append(name, value.clone());
    }
    out
}

fn path_and_query(uri: &Uri) -> String {
    uri.path_and_query()
        .map(|value| value.as_str().to_string())
        .unwrap_or_else(|| uri.path().to_string())
}

fn header_str<'a>(headers: &'a HeaderMap, name: &str) -> Option<&'a str> {
    headers.get(name).and_then(|value| value.to_str().ok())
}

async fn read_json<T: for<'de> Deserialize<'de>>(body: Body, limit: usize) -> Result<T, Response> {
    let bytes = read_limited(body, limit).await?;
    serde_json::from_slice(&bytes)
        .map_err(|_| json_static(StatusCode::BAD_REQUEST, r#"{"error_type":"InvalidInput"}"#))
}

async fn read_limited(body: Body, limit: usize) -> Result<Bytes, Response> {
    let limited = http_body_util::Limited::new(body, limit);
    match limited.collect().await {
        Ok(collected) => Ok(collected.to_bytes()),
        Err(_) => Err(json_static(
            StatusCode::BAD_REQUEST,
            r#"{"error_type":"InvalidInput"}"#,
        )),
    }
}

fn deny(reason: DenialReason) -> Response {
    let body = match reason {
        DenialReason::OrgDownloadsDisabled => {
            r#"{"error_type":"DownloadDenied","reason":"org_downloads_disabled"}"#
        }
        DenialReason::UserDownloadsDisabled => {
            r#"{"error_type":"DownloadDenied","reason":"user_downloads_disabled"}"#
        }
        DenialReason::FileDownloadsDisabled => {
            r#"{"error_type":"DownloadDenied","reason":"file_downloads_disabled"}"#
        }
        DenialReason::DownloadLimitReached => {
            r#"{"error_type":"DownloadDenied","reason":"download_limit_reached"}"#
        }
    };
    json_static(StatusCode::FORBIDDEN, body)
}

fn json_static(status: StatusCode, body: &'static str) -> Response {
    Response::builder()
        .status(status)
        .header("content-type", JSON)
        .header("cache-control", "no-store")
        .body(Body::from(body))
        .expect("json response")
}

fn json_value(status: StatusCode, value: &impl Serialize) -> Response {
    let body =
        serde_json::to_vec(value).unwrap_or_else(|_| br#"{"error_type":"Internal"}"#.to_vec());
    let code = if body.starts_with(br#"{"error_type":"Internal"}"#) {
        StatusCode::INTERNAL_SERVER_ERROR
    } else {
        status
    };
    Response::builder()
        .status(code)
        .header("content-type", JSON)
        .header("cache-control", "no-store")
        .body(Body::from(body))
        .expect("json response")
}

fn empty(status: StatusCode) -> Response {
    Response::builder()
        .status(status)
        .body(Body::empty())
        .expect("empty response")
}

fn internal(error: StoreError) -> Response {
    eprintln!("controls store: {error}");
    json_static(
        StatusCode::INTERNAL_SERVER_ERROR,
        r#"{"error_type":"Internal"}"#,
    )
}

#[cfg(test)]
mod tests {
    use super::*;
    use axum::body::Body;
    use image::{codecs::png::PngEncoder, ColorType, ImageEncoder, ImageFormat, Rgba, RgbaImage};
    use std::sync::Arc;
    use tokio::net::TcpListener;
    use tokio::sync::{oneshot, Mutex};

    const OWNER_ID: &str = "aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa";
    const USER_ID: &str = "bbbbbbbb-bbbb-bbbb-bbbb-bbbbbbbbbbbb";
    const TEXT_ID: &str = "cccccccc-cccc-cccc-cccc-cccccccccccc";
    const IMAGE_ID: &str = "dddddddd-dddd-dddd-dddd-dddddddddddd";
    const SECRET_ID: &str = "eeeeeeee-eeee-eeee-eeee-eeeeeeeeeeee";
    const TEXT_BODY: &[u8] = b"stored-text";

    struct Stack {
        controls: std::net::SocketAddr,
        hits: Arc<Mutex<Vec<String>>>,
        release: oneshot::Sender<()>,
        client: ProxyClient,
        store: Store,
    }

    async fn boot(store: Store) -> Stack {
        let hits = Arc::new(Mutex::new(Vec::new()));
        let (release, release_rx) = oneshot::channel();
        let release_rx = Arc::new(Mutex::new(Some(release_rx)));
        let upstream = spawn(mock_router(hits.clone(), release_rx)).await;
        let app = App::new(store.clone(), format!("http://{upstream}"));
        let controls = spawn(app.router()).await;
        Stack {
            controls,
            hits,
            release,
            client: proxy_client(),
            store,
        }
    }

    async fn spawn(router: Router) -> std::net::SocketAddr {
        let listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
        let addr = listener.local_addr().unwrap();
        tokio::spawn(async move {
            axum::serve(listener, router).await.unwrap();
        });
        addr
    }

    fn mock_router(
        hits: Arc<Mutex<Vec<String>>>,
        release: Arc<Mutex<Option<oneshot::Receiver<()>>>>,
    ) -> Router {
        Router::new().fallback(move |request: axum::extract::Request| {
            let hits = hits.clone();
            let release = release.clone();
            async move {
                let path = request.uri().path().to_string();
                let query = request.uri().query().unwrap_or("").to_string();
                let method = request.method().clone();
                hits.lock().await.push(format!("{method} {path}"));
                if path == "/api/auth/me" {
                    return me(request
                        .headers()
                        .get("authorization")
                        .and_then(|value| value.to_str().ok())
                        .unwrap_or(""));
                }
                if path == "/slow" {
                    let rx = release.lock().await.take().unwrap();
                    let stream = futures_util::stream::once(async {
                        Ok::<Bytes, std::io::Error>(Bytes::from_static(b"HELLO"))
                    })
                    .chain(futures_util::stream::once(async move {
                        let _ = rx.await;
                        Ok(Bytes::from_static(b"WORLD"))
                    }));
                    return Response::builder()
                        .status(StatusCode::OK)
                        .header("content-type", "text/plain")
                        .body(Body::from_stream(stream))
                        .unwrap();
                }
                if path == "/api/files/upload" {
                    let bytes = request.into_body().collect().await.unwrap().to_bytes();
                    return Response::builder()
                        .status(StatusCode::CREATED)
                        .body(Body::from(bytes))
                        .unwrap();
                }
                if path.starts_with("/api/files/") && query.contains("metadata=true") {
                    if path.ends_with(SECRET_ID) {
                        return json_static(StatusCode::NOT_FOUND, r#"{"error_type":"NotFound"}"#);
                    }
                    return json_static(StatusCode::OK, r#"{"id":"ok"}"#);
                }
                if path == format!("/api/files/{TEXT_ID}") {
                    return Response::builder()
                        .status(StatusCode::OK)
                        .header("content-type", "text/plain")
                        .header("connection", "x-hop")
                        .header("x-hop", "secret")
                        .header("x-keep", "yes")
                        .body(Body::from(TEXT_BODY))
                        .unwrap();
                }
                if path == format!("/api/files/{IMAGE_ID}") {
                    return Response::builder()
                        .status(StatusCode::OK)
                        .header("content-type", "image/png")
                        .body(Body::from(white_png()))
                        .unwrap();
                }
                if path == "/api/batch/download" || path.contains("/download") {
                    return Response::builder()
                        .status(StatusCode::OK)
                        .header("content-type", "application/zip")
                        .body(Body::from("PK-zip"))
                        .unwrap();
                }
                Response::builder()
                    .status(StatusCode::OK)
                    .header("content-type", "application/json")
                    .body(Body::from(format!(r#"{{"path":"{path}"}}"#)))
                    .unwrap()
            }
        })
    }

    fn me(auth: &str) -> Response {
        let (id, username, role) = match auth {
            "Bearer owner" => (OWNER_ID, "owner", "owner"),
            "Bearer user-b" => (USER_ID, "user-b", "user"),
            "Bearer crlf" => (USER_ID, "a\r\nb", "user"),
            _ => return json_static(StatusCode::UNAUTHORIZED, r#"{"error_type":"Unauthorized"}"#),
        };
        json_value(
            StatusCode::OK,
            &serde_json::json!({
                "full": {"user": {"id": id, "username": username, "role": role}}
            }),
        )
    }

    fn white_png() -> Vec<u8> {
        let image = RgbaImage::from_pixel(32, 16, Rgba([255, 255, 255, 255]));
        let mut bytes = Vec::new();
        PngEncoder::new(&mut bytes)
            .write_image(image.as_raw(), 32, 16, ColorType::Rgba8)
            .unwrap();
        bytes
    }

    async fn call(
        stack: &Stack,
        method: &str,
        path: &str,
        token: Option<&str>,
        body: &[u8],
    ) -> (StatusCode, HeaderMap, Bytes) {
        call_range(stack, method, path, token, body, None).await
    }

    async fn call_range(
        stack: &Stack,
        method: &str,
        path: &str,
        token: Option<&str>,
        body: &[u8],
        range: Option<&str>,
    ) -> (StatusCode, HeaderMap, Bytes) {
        let uri: Uri = format!("http://{}{path}", stack.controls).parse().unwrap();
        let mut request = hyper::Request::builder()
            .method(method)
            .uri(uri)
            .body(Body::from(body.to_vec()))
            .unwrap();
        if let Some(token) = token {
            request.headers_mut().insert(
                "authorization",
                HeaderValue::from_str(&format!("Bearer {token}")).unwrap(),
            );
        }
        if let Some(range) = range {
            request
                .headers_mut()
                .insert("range", HeaderValue::from_str(range).unwrap());
        }
        let response = stack.client.request(request).await.unwrap();
        let status = response.status();
        let headers = response.headers().clone();
        let bytes = response.into_body().collect().await.unwrap().to_bytes();
        (status, headers, bytes)
    }

    #[tokio::test]
    async fn default_download_matches_upstream_bytes_and_strips_hop_headers() {
        let stack = boot(Store::memory()).await;
        let (status, headers, body) = call(
            &stack,
            "GET",
            &format!("/api/files/{TEXT_ID}"),
            Some("user-b"),
            b"",
        )
        .await;
        assert_eq!(status, StatusCode::OK);
        assert_eq!(body.as_ref(), TEXT_BODY);
        assert!(headers.get("x-baidudisk-watermark").is_none());
        assert!(headers.get("x-hop").is_none());
        assert_eq!(headers.get("x-keep").unwrap(), "yes");
        let (upload_status, _, upload_body) =
            call(&stack, "POST", "/api/files/upload", Some("user-b"), b"abc").await;
        assert_eq!(upload_status, StatusCode::CREATED);
        assert_eq!(upload_body.as_ref(), b"abc");
    }

    #[tokio::test]
    async fn org_denial_is_json_and_does_not_fetch_the_file() {
        let store = Store::memory();
        store.set_enterprise(false, false).await.unwrap();
        let stack = boot(store).await;
        let (status, headers, body) = call(
            &stack,
            "GET",
            &format!("/api/files/{TEXT_ID}"),
            Some("user-b"),
            b"",
        )
        .await;
        assert_eq!(status, StatusCode::FORBIDDEN);
        assert_eq!(headers.get("content-type").unwrap(), "application/json");
        assert_eq!(
            body.as_ref(),
            br#"{"error_type":"DownloadDenied","reason":"org_downloads_disabled"}"#
        );
        assert_ne!(body.as_ref(), TEXT_BODY);
        let hits = stack.hits.lock().await.clone();
        assert!(!hits.iter().any(|hit| hit.contains(TEXT_ID)));
    }

    #[tokio::test]
    async fn user_policy_write_is_forbidden_and_leaves_flags() {
        let stack = boot(Store::memory()).await;
        let (status, _, body) = call(
            &stack,
            "PUT",
            "/api/controls/policy",
            Some("user-b"),
            br#"{"watermark_enabled":true,"downloads_enabled":false}"#,
        )
        .await;
        assert_eq!(status, StatusCode::FORBIDDEN);
        assert_eq!(body.as_ref(), br#"{"error_type":"Forbidden"}"#);
        let (watermark, downloads) = stack.store.enterprise().await.unwrap();
        assert!(!watermark);
        assert!(downloads);
        let (status, _, _) = call(
            &stack,
            "PUT",
            "/api/controls/policy",
            Some("owner"),
            br#"{"watermark_enabled":true,"downloads_enabled":true}"#,
        )
        .await;
        assert_eq!(status, StatusCode::OK);
        let (watermark, downloads) = stack.store.enterprise().await.unwrap();
        assert!(watermark);
        assert!(downloads);
    }

    #[tokio::test]
    async fn watermark_keeps_text_and_darkens_png() {
        let store = Store::memory();
        store.set_enterprise(true, true).await.unwrap();
        let stack = boot(store).await;
        let (status, headers, body) = call(
            &stack,
            "GET",
            &format!("/api/files/{TEXT_ID}"),
            Some("user-b"),
            b"",
        )
        .await;
        assert_eq!(status, StatusCode::OK);
        assert_eq!(body.as_ref(), TEXT_BODY);
        let header = headers
            .get("x-baidudisk-watermark")
            .unwrap()
            .to_str()
            .unwrap();
        assert_eq!(header, watermark_text("user-b", &shanghai_day(Utc::now())));
        assert!(!header.contains('\r') && !header.contains('\n'));

        let (status, headers, body) = call(
            &stack,
            "GET",
            &format!("/api/files/{IMAGE_ID}"),
            Some("user-b"),
            b"",
        )
        .await;
        assert_eq!(status, StatusCode::OK);
        assert_eq!(
            headers
                .get("x-baidudisk-watermark")
                .unwrap()
                .to_str()
                .unwrap(),
            header
        );
        let original = white_png();
        assert_ne!(body.as_ref(), original.as_slice());
        let before = image::load_from_memory_with_format(&original, ImageFormat::Png)
            .unwrap()
            .to_rgba8();
        let after = image::load_from_memory_with_format(&body, ImageFormat::Png)
            .unwrap()
            .to_rgba8();
        assert!(before.pixels().zip(after.pixels()).any(|(src, dst)| {
            src[0] == 255 && (dst[0] < src[0] || dst[1] < src[1] || dst[2] < src[2])
        }));

        let (status, headers, _) = call(
            &stack,
            "GET",
            &format!("/api/files/{TEXT_ID}"),
            Some("crlf"),
            b"",
        )
        .await;
        assert_eq!(status, StatusCode::OK);
        let header = headers
            .get("x-baidudisk-watermark")
            .unwrap()
            .to_str()
            .unwrap();
        assert_eq!(header, watermark_text("a\r\nb", &shanghai_day(Utc::now())));
    }

    #[tokio::test]
    async fn limit_allows_one_then_denies_without_resetting_the_tally() {
        let store = Store::memory();
        let file = Uuid::parse_str(TEXT_ID).unwrap();
        store.set_file(file, true, Some(1)).await.unwrap();
        let stack = boot(store).await;
        let path = format!("/api/files/{TEXT_ID}");
        let (first, second) = tokio::join!(
            call(&stack, "GET", &path, Some("user-b"), b""),
            call(&stack, "GET", &path, Some("user-b"), b""),
        );
        let mut statuses = vec![first.0, second.0];
        statuses.sort();
        assert_eq!(statuses, vec![StatusCode::OK, StatusCode::FORBIDDEN]);
        let denied = if first.0 == StatusCode::FORBIDDEN {
            &first
        } else {
            &second
        };
        let allowed = if first.0 == StatusCode::OK {
            &first
        } else {
            &second
        };
        assert_eq!(allowed.2.as_ref(), TEXT_BODY);
        assert_eq!(
            denied.2.as_ref(),
            br#"{"error_type":"DownloadDenied","reason":"download_limit_reached"}"#
        );
        assert_ne!(denied.2.as_ref(), TEXT_BODY);
        let user = Uuid::parse_str(USER_ID).unwrap();
        assert_eq!(stack.store.tally(user, file).await.unwrap(), 1);

        store_set_zero(&stack).await;
    }

    async fn store_set_zero(stack: &Stack) {
        let fresh = Uuid::parse_str(IMAGE_ID).unwrap();
        stack.store.set_file(fresh, true, Some(0)).await.unwrap();
        let (status, _, body) = call(
            stack,
            "GET",
            &format!("/api/files/{IMAGE_ID}"),
            Some("user-b"),
            b"",
        )
        .await;
        assert_eq!(status, StatusCode::FORBIDDEN);
        assert_eq!(
            body.as_ref(),
            br#"{"error_type":"DownloadDenied","reason":"download_limit_reached"}"#
        );
        let user = Uuid::parse_str(USER_ID).unwrap();
        assert_eq!(stack.store.tally(user, fresh).await.unwrap(), 0);
    }

    #[tokio::test]
    async fn metadata_is_not_a_download_and_a_user_cannot_read_a_hidden_file_rule() {
        let stack = boot(Store::memory()).await;
        let (status, _, body) = call(
            &stack,
            "GET",
            &format!("/api/files/{TEXT_ID}?metadata=true"),
            Some("user-b"),
            b"",
        )
        .await;
        assert_eq!(status, StatusCode::OK);
        assert_eq!(body.as_ref(), br#"{"id":"ok"}"#);
        let user = Uuid::parse_str(USER_ID).unwrap();
        let file = Uuid::parse_str(TEXT_ID).unwrap();
        assert_eq!(stack.store.tally(user, file).await.unwrap(), 0);

        let (status, _, _) = call(
            &stack,
            "GET",
            &format!("/api/controls/files/{SECRET_ID}"),
            Some("user-b"),
            b"",
        )
        .await;
        assert_eq!(status, StatusCode::FORBIDDEN);
        let (status, _, body) = call(
            &stack,
            "GET",
            &format!("/api/controls/files/{SECRET_ID}"),
            Some("owner"),
            b"",
        )
        .await;
        assert_eq!(status, StatusCode::OK);
        let view: serde_json::Value = serde_json::from_slice(&body).unwrap();
        assert_eq!(view["download_allowed"], true);
        assert!(view["max_downloads_per_user"].is_null());
    }

    #[tokio::test]
    async fn batch_denial_reserves_nothing_and_serves_no_zip() {
        let store = Store::memory();
        let file = Uuid::parse_str(TEXT_ID).unwrap();
        store.set_file(file, false, None).await.unwrap();
        let stack = boot(store).await;
        let (status, _, body) = call(
            &stack,
            "POST",
            "/api/batch/download",
            Some("user-b"),
            format!(r#"{{"file_ids":["{TEXT_ID}"]}}"#).as_bytes(),
        )
        .await;
        assert_eq!(status, StatusCode::FORBIDDEN);
        assert_eq!(
            body.as_ref(),
            br#"{"error_type":"DownloadDenied","reason":"file_downloads_disabled"}"#
        );
        assert_ne!(body.as_ref(), b"PK-zip");
        let user = Uuid::parse_str(USER_ID).unwrap();
        assert_eq!(stack.store.tally(user, file).await.unwrap(), 0);
        let hits = stack.hits.lock().await.clone();
        assert!(!hits.iter().any(|hit| hit.contains("/api/batch/download")));
    }

    #[tokio::test]
    async fn folder_list_failure_returns_403_without_zip_bytes() {
        let stack = boot(Store::memory()).await;
        let folder = "22222222-2222-2222-2222-222222222222";
        let (status, _, body) = call(
            &stack,
            "GET",
            &format!("/api/folders/{folder}/download"),
            Some("user-b"),
            b"",
        )
        .await;
        assert_eq!(status, StatusCode::FORBIDDEN);
        assert_ne!(body.as_ref(), b"PK-zip");
        let hits = stack.hits.lock().await.clone();
        assert!(hits.iter().any(|hit| hit.contains("/api/files")));
        assert!(!hits.iter().any(|hit| hit.contains("/download")));
    }

    #[tokio::test]
    async fn plain_responses_start_before_the_upstream_body_ends() {
        let Stack {
            controls,
            client,
            release,
            ..
        } = boot(Store::memory()).await;
        let uri: Uri = format!("http://{controls}/slow").parse().unwrap();
        let request = hyper::Request::builder()
            .uri(uri)
            .body(Body::empty())
            .unwrap();
        let response = client.request(request).await.unwrap();
        assert_eq!(response.status(), StatusCode::OK);
        let mut body = response.into_body();
        let first = tokio::time::timeout(Duration::from_secs(2), body.frame())
            .await
            .expect("first chunk")
            .unwrap()
            .unwrap();
        assert_eq!(first.into_data().unwrap().as_ref(), b"HELLO");
        release.send(()).unwrap();
        let second = body.frame().await.unwrap().unwrap();
        assert_eq!(second.into_data().unwrap().as_ref(), b"WORLD");
    }

    #[tokio::test]
    async fn inline_preview_is_not_counted_or_blocked() {
        let store = Store::memory();
        store.set_enterprise(true, false).await.unwrap();
        let file = Uuid::parse_str(TEXT_ID).unwrap();
        store.set_file(file, true, Some(0)).await.unwrap();
        let stack = boot(store).await;
        let user = Uuid::parse_str(USER_ID).unwrap();
        let preview = format!("/api/files/{TEXT_ID}?inline=true&original=true");
        let (status, headers, body) =
            call(&stack, "GET", &preview, Some("user-b"), b"").await;
        assert_eq!(status, StatusCode::OK);
        assert_eq!(body.as_ref(), TEXT_BODY);
        assert!(headers.get("x-baidudisk-watermark").is_none());
        assert_eq!(stack.store.tally(user, file).await.unwrap(), 0);
        let (status, _, body) = call(
            &stack,
            "GET",
            &format!("/api/files/{TEXT_ID}"),
            Some("user-b"),
            b"",
        )
        .await;
        assert_eq!(status, StatusCode::FORBIDDEN);
        assert_ne!(body.as_ref(), TEXT_BODY);
        assert_eq!(stack.store.tally(user, file).await.unwrap(), 0);
        let hits = stack.hits.lock().await.clone();
        assert!(hits.iter().any(|hit| hit == &format!("GET /api/files/{TEXT_ID}")));
    }

    #[tokio::test]
    async fn range_read_is_not_counted_or_watermarked() {
        let store = Store::memory();
        store.set_enterprise(true, false).await.unwrap();
        let file = Uuid::parse_str(TEXT_ID).unwrap();
        store.set_file(file, false, Some(0)).await.unwrap();
        let stack = boot(store).await;
        let user = Uuid::parse_str(USER_ID).unwrap();
        let (status, headers, body) = call_range(
            &stack,
            "GET",
            &format!("/api/files/{TEXT_ID}"),
            Some("user-b"),
            b"",
            Some("bytes=0-3"),
        )
        .await;
        assert_eq!(status, StatusCode::OK);
        assert_eq!(body.as_ref(), TEXT_BODY);
        assert!(headers.get("x-baidudisk-watermark").is_none());
        assert_eq!(stack.store.tally(user, file).await.unwrap(), 0);
        stack.store.set_enterprise(true, true).await.unwrap();
        stack.store.set_file(file, true, Some(1)).await.unwrap();
        let (status, headers, _) = call_range(
            &stack,
            "GET",
            &format!("/api/files/{TEXT_ID}"),
            Some("user-b"),
            b"",
            Some("bytes=0-1023"),
        )
        .await;
        assert_eq!(status, StatusCode::OK);
        assert!(headers.get("x-baidudisk-watermark").is_none());
        assert_eq!(stack.store.tally(user, file).await.unwrap(), 0);
        let (status, _, body) = call(
            &stack,
            "GET",
            &format!("/api/files/{TEXT_ID}"),
            Some("user-b"),
            b"",
        )
        .await;
        assert_eq!(status, StatusCode::OK);
        assert_eq!(body.as_ref(), TEXT_BODY);
        assert_eq!(stack.store.tally(user, file).await.unwrap(), 1);
    }

    #[test]
    fn denial_reasons_use_the_wire_names() {
        for (reason, wire) in [
            (DenialReason::OrgDownloadsDisabled, "org_downloads_disabled"),
            (
                DenialReason::UserDownloadsDisabled,
                "user_downloads_disabled",
            ),
            (
                DenialReason::FileDownloadsDisabled,
                "file_downloads_disabled",
            ),
            (DenialReason::DownloadLimitReached, "download_limit_reached"),
        ] {
            let response = deny(reason);
            let body = response.into_body();
            let bytes = tokio::runtime::Builder::new_current_thread()
                .build()
                .unwrap()
                .block_on(async { body.collect().await.unwrap().to_bytes() });
            assert_eq!(
                bytes.as_ref(),
                format!(r#"{{"error_type":"DownloadDenied","reason":"{wire}"}}"#).as_bytes()
            );
        }
    }
}
