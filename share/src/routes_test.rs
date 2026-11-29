use std::collections::HashMap;
use std::path::Path;
use std::sync::atomic::{AtomicUsize, Ordering};
use std::sync::Arc;

use axum::extract::{Multipart, Path as AxumPath, Query, State};
use axum::http::{header, HeaderMap, StatusCode};
use axum::response::IntoResponse;
use axum::routing::{get, post, put};
use axum::{Json, Router};
use chrono::{Duration, Utc};
use serde_json::{json, Value};
use tokio::net::TcpListener;
use tokio::sync::Mutex;
use uuid::Uuid;

use crate::{router, AppState, Config};

const MARKER: &[u8] = b"file-bytes-marker";
const CHILD: &[u8] = b"child-bytes-marker";
const OUTSIDE: &[u8] = b"outside-bytes-marker";

fn database_password() -> String {
    let path = Path::new(env!("CARGO_MANIFEST_DIR")).join("../.foundation/local.env");
    let text = std::fs::read_to_string(&path).expect("foundation local.env");
    for line in text.lines() {
        if let Some(value) = line.strip_prefix("PGPASSWORD=") {
            assert!(!value.is_empty());
            return value.to_string();
        }
    }
    panic!("missing PGPASSWORD");
}

struct Person {
    token: &'static str,
    id: Uuid,
    username: &'static str,
    role: &'static str,
    folder: Uuid,
}

struct People {
    owner: Person,
    recipient: Person,
    other: Person,
    enterprise_admin: Person,
    enterprise_owner: Person,
}

fn people() -> People {
    People {
        owner: person("token-owner", 1, "user-a", "user"),
        recipient: person("token-recipient", 2, "user-b", "user"),
        other: person("token-other", 3, "user-c", "user"),
        enterprise_admin: person("token-enterprise-admin", 4, "enterprise-admin", "admin"),
        enterprise_owner: person("token-enterprise-owner", 5, "enterprise-owner", "owner"),
    }
}

fn person(token: &'static str, n: u128, username: &'static str, role: &'static str) -> Person {
    Person {
        token,
        id: Uuid::from_u128(n),
        username,
        role,
        folder: Uuid::from_u128(100 + n),
    }
}

struct FileRec {
    folder_id: Uuid,
    name: String,
    mime: String,
    bytes: Vec<u8>,
    owner_token: String,
}

struct MockInner {
    admin_can_read: bool,
    files: Mutex<HashMap<Uuid, FileRec>>,
    ancestors: HashMap<Uuid, Vec<Uuid>>,
    byte_hits: AtomicUsize,
    grants: Mutex<Vec<(Uuid, Uuid)>>,
    file_id: Uuid,
    child_id: Uuid,
    outside_id: Uuid,
    shared_folder: Uuid,
}

#[derive(Clone)]
struct Mock {
    inner: Arc<MockInner>,
}

async fn boot(admin_can_read: bool) -> (String, String, Mock) {
    let people = people();
    let file_id = Uuid::from_u128(1000);
    let child_id = Uuid::from_u128(1001);
    let outside_id = Uuid::from_u128(1002);
    let shared_folder = Uuid::from_u128(2000);
    let nested = Uuid::from_u128(2001);
    let elsewhere = Uuid::from_u128(2002);
    let mut files = HashMap::new();
    files.insert(
        file_id,
        FileRec {
            folder_id: people.owner.folder,
            name: "notes.txt".to_string(),
            mime: "text/plain".to_string(),
            bytes: MARKER.to_vec(),
            owner_token: people.owner.token.to_string(),
        },
    );
    files.insert(
        child_id,
        FileRec {
            folder_id: nested,
            name: "child.txt".to_string(),
            mime: "text/plain".to_string(),
            bytes: CHILD.to_vec(),
            owner_token: people.owner.token.to_string(),
        },
    );
    files.insert(
        outside_id,
        FileRec {
            folder_id: elsewhere,
            name: "outside.txt".to_string(),
            mime: "text/plain".to_string(),
            bytes: OUTSIDE.to_vec(),
            owner_token: people.owner.token.to_string(),
        },
    );
    let mut ancestors = HashMap::new();
    ancestors.insert(nested, vec![shared_folder, nested]);
    ancestors.insert(elsewhere, vec![elsewhere]);
    ancestors.insert(shared_folder, vec![shared_folder]);
    let mock = Mock {
        inner: Arc::new(MockInner {
            admin_can_read,
            files: Mutex::new(files),
            ancestors,
            byte_hits: AtomicUsize::new(0),
            grants: Mutex::new(Vec::new()),
            file_id,
            child_id,
            outside_id,
            shared_folder,
        }),
    };
    let mock_listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
    let mock_addr = mock_listener.local_addr().unwrap();
    let mock_router = mock_router(mock.clone());
    tokio::spawn(async move {
        axum::serve(mock_listener, mock_router).await.unwrap();
    });
    let state = AppState::connect(Config {
        database_password: database_password(),
        oxicloud_base: format!("http://{mock_addr}"),
        admin_username: "foundation-admin".to_string(),
        admin_password: "test-admin".to_string(),
        reader_username: "baidudisk-share-reader".to_string(),
        reader_password: "test-reader".to_string(),
        listen: "127.0.0.1:0".to_string(),
    })
    .await
    .unwrap();
    let listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
    let addr = listener.local_addr().unwrap();
    tokio::spawn(async move {
        axum::serve(listener, router(state)).await.unwrap();
    });
    let api = format!("http://{addr}");
    let oxi = format!("http://{mock_addr}");
    for _ in 0..50 {
        if reqwest::Client::new()
            .get(format!("{api}/api/baidudisk/share-dashboard"))
            .send()
            .await
            .is_ok()
        {
            break;
        }
        tokio::time::sleep(std::time::Duration::from_millis(20)).await;
    }
    (api, oxi, mock)
}

fn mock_router(mock: Mock) -> Router {
    Router::new()
        .route("/api/auth/login", post(mock_login))
        .route("/api/auth/me", get(mock_me))
        .route("/api/admin/users", get(mock_users).post(mock_create_user))
        .route("/api/grants", post(mock_create_grant))
        .route("/api/grants/:id", axum::routing::delete(mock_delete_grant))
        .route("/api/files/:id", get(mock_file))
        .route("/api/files", get(mock_list))
        .route("/api/files/upload", post(mock_upload))
        .route("/api/folders", get(mock_folders))
        .route("/api/folders/:id", get(mock_folder))
        .route("/api/folders/:id/ancestors", get(mock_ancestors))
        .route("/ready", get(mock_ready))
        .route("/api/search", get(mock_search))
        .route(
            "/api/shares",
            get(mock_share_list)
                .post(mock_anonymous_bytes)
                .patch(mock_anonymous_bytes),
        )
        .route(
            "/api/shares/:id",
            put(mock_anonymous_bytes).patch(mock_anonymous_bytes),
        )
        .route(
            "/api/s/:token",
            get(mock_anonymous_bytes).post(mock_anonymous_bytes),
        )
        .route(
            "/s/:token",
            get(mock_anonymous_bytes).post(mock_anonymous_bytes),
        )
        .with_state(mock)
}

async fn mock_ready() -> Responseish {
    (
        StatusCode::OK,
        [(header::CONTENT_TYPE, "text/plain")],
        "ready",
    )
        .into_response()
}

async fn mock_search() -> Responseish {
    (
        StatusCode::OK,
        [(header::CONTENT_TYPE, "text/plain")],
        "search-ok",
    )
        .into_response()
}

async fn mock_share_list() -> Responseish {
    (
        StatusCode::OK,
        [(header::CONTENT_TYPE, "text/plain")],
        "share-list",
    )
        .into_response()
}

async fn mock_anonymous_bytes() -> Responseish {
    (
        StatusCode::OK,
        [(header::CONTENT_TYPE, "text/plain")],
        "anonymous-share-bytes",
    )
        .into_response()
}

async fn mock_login(body: axum::body::Bytes) -> Responseish {
    let parsed: Value = serde_json::from_slice(&body).unwrap_or(json!({}));
    if parsed["username"] == "baidudisk-share-reader" && parsed["password"] == "test-reader" {
        return json_status(
            StatusCode::OK,
            json!({
                "access_token": "token-share-reader",
                "user": {"full": {"user": {"id": Uuid::from_u128(8).to_string(), "username": "baidudisk-share-reader", "role": "user"}}}
            }),
        );
    }
    if parsed["username"] != "foundation-admin" || parsed["password"] != "test-admin" {
        return json_status(StatusCode::FORBIDDEN, json!({"error_type": "AccessDenied"}));
    }
    json_status(
        StatusCode::OK,
        json!({
            "access_token": "token-service-admin",
            "user": {"full": {"user": {"id": Uuid::from_u128(9).to_string(), "username": "foundation-admin", "role": "owner"}}}
        }),
    )
}

async fn mock_me(headers: HeaderMap) -> Responseish {
    let Some(person) = person_by_token(&bearer(&headers)) else {
        return json_status(
            StatusCode::UNAUTHORIZED,
            json!({"error_type": "Unauthorized"}),
        );
    };
    json_status(
        StatusCode::OK,
        json!({"full": {"user": {"id": person.id.to_string(), "username": person.username, "role": person.role}}}),
    )
}

async fn mock_users(headers: HeaderMap) -> Responseish {
    if bearer(&headers) != "token-service-admin" {
        return json_status(StatusCode::FORBIDDEN, json!({"error_type": "Forbidden"}));
    }
    let people = people();
    let rows = [
        &people.owner,
        &people.recipient,
        &people.other,
        &people.enterprise_admin,
        &people.enterprise_owner,
    ]
    .into_iter()
    .map(|person| {
        json!({"user": {"id": person.id.to_string(), "username": person.username, "role": person.role}})
    })
    .chain(std::iter::once(json!({
        "user": {
            "id": Uuid::from_u128(8).to_string(),
            "username": "baidudisk-share-reader",
            "role": "user"
        }
    })))
    .collect::<Vec<_>>();
    json_status(
        StatusCode::OK,
        json!({"users": rows, "total": rows.len(), "limit": 100, "offset": 0}),
    )
}

async fn mock_file(
    State(mock): State<Mock>,
    headers: HeaderMap,
    AxumPath(id): AxumPath<Uuid>,
    Query(query): Query<HashMap<String, String>>,
) -> Responseish {
    let token = bearer(&headers);
    let files = mock.inner.files.lock().await;
    let Some(file) = files.get(&id) else {
        return miss();
    };
    let folder_id = file.folder_id;
    let allowed = token == file.owner_token
        || (mock.inner.admin_can_read && token == "token-service-admin")
        || (token == "token-share-reader" && reader_covers(&mock, id, Some(folder_id)).await);
    if !allowed {
        return miss();
    }
    let metadata = query.get("metadata").map(String::as_str) == Some("true");
    if metadata {
        return json_status(
            StatusCode::OK,
            json!({
                "id": id.to_string(),
                "name": file.name,
                "size": file.bytes.len(),
                "mime_type": file.mime,
                "folder_id": file.folder_id,
            }),
        );
    }
    if token == "token-share-reader" {
        mock.inner.byte_hits.fetch_add(1, Ordering::SeqCst);
    }
    (
        StatusCode::OK,
        [(header::CONTENT_TYPE, "text/plain")],
        file.bytes.clone(),
    )
        .into_response()
}

async fn mock_list(
    State(mock): State<Mock>,
    headers: HeaderMap,
    Query(query): Query<HashMap<String, String>>,
) -> Responseish {
    let Ok(folder_id) = query
        .get("folder_id")
        .map(String::as_str)
        .unwrap_or("")
        .parse::<Uuid>()
    else {
        return json_status(
            StatusCode::BAD_REQUEST,
            json!({"error_type": "InvalidInput"}),
        );
    };
    let token = bearer(&headers);
    let reader_list = token == "token-share-reader" && reader_covers(&mock, folder_id, None).await;
    if token != "token-service-admin"
        && !reader_list
        && person_by_token(&token).map(|person| person.folder) != Some(folder_id)
    {
        return miss();
    }
    let files = mock.inner.files.lock().await;
    let listed = files
        .iter()
        .filter(|(_, file)| file.folder_id == folder_id)
        .map(|(id, file)| {
            json!({
                "id": id.to_string(),
                "name": file.name,
                "size": file.bytes.len(),
                "mime_type": file.mime,
                "folder_id": file.folder_id,
            })
        })
        .collect::<Vec<_>>();
    json_status(StatusCode::OK, json!(listed))
}

async fn mock_upload(
    State(mock): State<Mock>,
    headers: HeaderMap,
    mut multipart: Multipart,
) -> Responseish {
    let token = bearer(&headers);
    let Some(person) = person_by_token(&token) else {
        return json_status(
            StatusCode::UNAUTHORIZED,
            json!({"error_type": "Unauthorized"}),
        );
    };
    let mut folder_id = None;
    let mut name = "upload.bin".to_string();
    let mut bytes = Vec::new();
    while let Ok(Some(field)) = multipart.next_field().await {
        match field.name() {
            Some("folder_id") => {
                folder_id = field
                    .text()
                    .await
                    .ok()
                    .and_then(|text| Uuid::parse_str(&text).ok());
            }
            Some("file") => {
                if let Some(filename) = field.file_name() {
                    name = filename.to_string();
                }
                bytes = field.bytes().await.unwrap_or_default().to_vec();
            }
            _ => {}
        }
    }
    let Some(folder_id) = folder_id else {
        return json_status(
            StatusCode::BAD_REQUEST,
            json!({"error_type": "InvalidInput"}),
        );
    };
    if folder_id != person.folder {
        return miss();
    }
    let id = Uuid::new_v4();
    mock.inner.files.lock().await.insert(
        id,
        FileRec {
            folder_id,
            name,
            mime: "text/plain".to_string(),
            bytes,
            owner_token: token,
        },
    );
    json_status(StatusCode::CREATED, json!({"id": id}))
}

async fn mock_folders(headers: HeaderMap) -> Responseish {
    let Some(person) = person_by_token(&bearer(&headers)) else {
        return json_status(
            StatusCode::UNAUTHORIZED,
            json!({"error_type": "Unauthorized"}),
        );
    };
    json_status(
        StatusCode::OK,
        json!([{"id": person.folder, "name": "Personal"}]),
    )
}

async fn mock_create_user(headers: HeaderMap, body: axum::body::Bytes) -> Responseish {
    if bearer(&headers) != "token-service-admin" {
        return json_status(StatusCode::FORBIDDEN, json!({"error_type": "Forbidden"}));
    }
    let parsed: Value = serde_json::from_slice(&body).unwrap_or(json!({}));
    json_status(
        StatusCode::CREATED,
        json!({"user": {"id": Uuid::from_u128(8).to_string(), "username": parsed["username"], "role": "user"}}),
    )
}

async fn mock_create_grant(
    State(mock): State<Mock>,
    headers: HeaderMap,
    body: axum::body::Bytes,
) -> Responseish {
    if bearer(&headers) != people().owner.token {
        return miss();
    }
    let parsed: Value = serde_json::from_slice(&body).unwrap_or(json!({}));
    let Ok(resource_id) = parsed["resource"]["id"]
        .as_str()
        .unwrap_or("")
        .parse::<Uuid>()
    else {
        return json_status(
            StatusCode::BAD_REQUEST,
            json!({"error_type": "InvalidInput"}),
        );
    };
    let grant_id = Uuid::new_v4();
    mock.inner.grants.lock().await.push((grant_id, resource_id));
    json_status(StatusCode::CREATED, json!({"grants": [{"id": grant_id}]}))
}

async fn mock_delete_grant(
    State(mock): State<Mock>,
    headers: HeaderMap,
    AxumPath(id): AxumPath<Uuid>,
) -> Responseish {
    if bearer(&headers) != people().owner.token {
        return miss();
    }
    mock.inner
        .grants
        .lock()
        .await
        .retain(|(grant_id, _)| *grant_id != id);
    StatusCode::NO_CONTENT.into_response()
}

async fn reader_covers(mock: &Mock, resource: Uuid, folder: Option<Uuid>) -> bool {
    let granted = mock
        .inner
        .grants
        .lock()
        .await
        .iter()
        .map(|(_, id)| *id)
        .collect::<Vec<_>>();
    if granted.contains(&resource) {
        return true;
    }
    if let Some(folder) = folder {
        if granted.contains(&folder) {
            return true;
        }
        if mock
            .inner
            .ancestors
            .get(&folder)
            .is_some_and(|chain| chain.iter().any(|id| granted.contains(id)))
        {
            return true;
        }
    }
    mock.inner
        .ancestors
        .get(&resource)
        .is_some_and(|chain| chain.iter().any(|id| granted.contains(id)))
}

async fn mock_folder(
    State(mock): State<Mock>,
    headers: HeaderMap,
    AxumPath(id): AxumPath<Uuid>,
) -> Responseish {
    let token = bearer(&headers);
    let known = people_all().any(|person| person.folder == id)
        || id == mock.inner.shared_folder
        || mock.inner.ancestors.contains_key(&id);
    let allowed = token == "token-service-admin"
        || people_all().any(|person| person.token == token && person.folder == id)
        || (token == "token-share-reader" && reader_covers(&mock, id, None).await);
    if !known || !allowed && token != people().owner.token {
        return miss();
    }
    json_status(StatusCode::OK, json!({"id": id, "name": "folder"}))
}

async fn mock_ancestors(
    State(mock): State<Mock>,
    headers: HeaderMap,
    AxumPath(id): AxumPath<Uuid>,
) -> Responseish {
    let token = bearer(&headers);
    if token != "token-service-admin"
        && token != people().owner.token
        && !(token == "token-share-reader" && reader_covers(&mock, id, None).await)
    {
        return miss();
    }
    let Some(ids) = mock.inner.ancestors.get(&id) else {
        return miss();
    };
    let ancestors = ids.iter().map(|id| json!({"id": id})).collect::<Vec<_>>();
    json_status(
        StatusCode::OK,
        json!({"ancestors": ancestors, "access_source": "grant"}),
    )
}

fn person_by_token(token: &str) -> Option<Person> {
    people_all().find(|person| person.token == token)
}

fn people_all() -> impl Iterator<Item = Person> {
    let people = people();
    [
        people.owner,
        people.recipient,
        people.other,
        people.enterprise_admin,
        people.enterprise_owner,
    ]
    .into_iter()
}

fn bearer(headers: &HeaderMap) -> String {
    headers
        .get(header::AUTHORIZATION)
        .and_then(|value| value.to_str().ok())
        .and_then(|value| value.strip_prefix("Bearer "))
        .unwrap_or("")
        .to_string()
}

fn miss() -> Responseish {
    json_status(
        StatusCode::NOT_FOUND,
        json!({"status": "404", "message": "missing", "error": "missing", "error_type": "NotFound"}),
    )
}

fn json_status(status: StatusCode, body: Value) -> Responseish {
    (status, Json(body)).into_response()
}

type Responseish = axum::response::Response;

fn content_paths(share_id: Uuid, code: &str) -> [String; 2] {
    let code = urlencoding_min(code);
    [
        format!("/api/baidudisk/shares/{share_id}/content?code={code}"),
        format!("/baidudisk/share/{share_id}/content?code={code}"),
    ]
}

fn preview_paths(share_id: Uuid, code: &str) -> [String; 2] {
    let code = urlencoding_min(code);
    [
        format!("/api/baidudisk/shares/{share_id}?code={code}"),
        format!("/baidudisk/share/{share_id}?code={code}"),
    ]
}

fn save_paths(share_id: Uuid) -> [String; 2] {
    [
        format!("/api/baidudisk/shares/{share_id}/save"),
        format!("/baidudisk/share/{share_id}/save"),
    ]
}

fn urlencoding_min(value: &str) -> String {
    let mut out = String::new();
    for byte in value.bytes() {
        match byte {
            b'A'..=b'Z' | b'a'..=b'z' | b'0'..=b'9' | b'-' | b'_' | b'.' => out.push(byte as char),
            _ => out.push_str(&format!("%{byte:02X}")),
        }
    }
    out
}

async fn send(
    base: &str,
    method: &str,
    path: &str,
    token: Option<&str>,
    body: Option<Value>,
) -> reqwest::Response {
    let client = reqwest::Client::new();
    let mut request = client.request(method.parse().unwrap(), format!("{base}{path}"));
    if let Some(token) = token {
        request = request.bearer_auth(token);
    }
    if let Some(body) = body {
        request = request.json(&body);
    }
    request.send().await.unwrap()
}

async fn create_share(
    base: &str,
    token: &str,
    kind: &str,
    item_id: Uuid,
    recipient: &str,
    code: &str,
    expires_at: Option<String>,
) -> Uuid {
    let response = send(
        base,
        "POST",
        "/api/baidudisk/shares",
        Some(token),
        Some(json!({
            "item_kind": kind,
            "item_id": item_id,
            "recipient_username": recipient,
            "code": code,
            "expires_at": expires_at,
        })),
    )
    .await;
    assert_eq!(response.status(), 201, "create share");
    response.json::<Value>().await.unwrap()["id"]
        .as_str()
        .unwrap()
        .parse()
        .unwrap()
}

async fn assert_deny(base: &str, path: &str, token: Option<&str>, status: u16, error_type: &str) {
    let response = send(base, "GET", path, token, None).await;
    let content_type = response
        .headers()
        .get(header::CONTENT_TYPE)
        .and_then(|value| value.to_str().ok())
        .unwrap_or("")
        .to_string();
    let actual = response.status().as_u16();
    let body = response.bytes().await.unwrap();
    assert_eq!(actual, status, "{path}");
    assert!(
        content_type.starts_with("application/json"),
        "{path} {content_type}"
    );
    assert_ne!(body.as_ref(), MARKER, "{path}");
    assert_ne!(body.as_ref(), CHILD, "{path}");
    assert!(
        !body.windows(MARKER.len()).any(|window| window == MARKER),
        "{path}"
    );
    let parsed: Value = serde_json::from_slice(&body).unwrap();
    assert_eq!(parsed["error_type"], error_type, "{path}");
}

fn counts_for(body: &Value, share_id: Uuid) -> Option<(i64, i64, i64)> {
    let rows = body["shares"].as_array()?;
    let row = rows.iter().find(|row| row["id"] == share_id.to_string())?;
    Some((
        row["preview_count"].as_i64().unwrap(),
        row["download_count"].as_i64().unwrap(),
        row["save_count"].as_i64().unwrap(),
    ))
}

#[tokio::test]
async fn both_paths_use_admit() {
    let (base, _oxi, mock) = boot(true).await;
    let people = people();
    let open = create_share(
        &base,
        people.owner.token,
        "file",
        mock.inner.file_id,
        people.recipient.username,
        "right-code",
        Some((Utc::now() + Duration::hours(1)).to_rfc3339()),
    )
    .await;
    for path in content_paths(open, "right-code") {
        assert_deny(&base, &path, None, 401, "Unauthenticated").await;
    }
    assert_eq!(mock.inner.byte_hits.load(Ordering::SeqCst), 0);

    for path in content_paths(open, "wrong-code") {
        assert_deny(&base, &path, Some(people.recipient.token), 403, "BadCode").await;
    }
    for path in content_paths(open, "right-code") {
        assert_deny(&base, &path, Some(people.other.token), 403, "Forbidden").await;
    }
    assert_eq!(mock.inner.byte_hits.load(Ordering::SeqCst), 0);

    let expired = create_share(
        &base,
        people.owner.token,
        "file",
        mock.inner.file_id,
        people.recipient.username,
        "right-code",
        Some((Utc::now() - Duration::hours(1)).to_rfc3339()),
    )
    .await;
    for path in content_paths(expired, "right-code") {
        assert_deny(&base, &path, Some(people.recipient.token), 403, "Expired").await;
    }

    let revoked = create_share(
        &base,
        people.owner.token,
        "file",
        mock.inner.file_id,
        people.recipient.username,
        "right-code",
        None,
    )
    .await;
    let first = send(
        &base,
        "POST",
        &format!("/api/baidudisk/shares/{revoked}/revoke"),
        Some(people.owner.token),
        None,
    )
    .await;
    assert_eq!(first.status(), 200);
    let second = send(
        &base,
        "POST",
        &format!("/api/baidudisk/shares/{revoked}/revoke"),
        Some(people.owner.token),
        None,
    )
    .await;
    assert_eq!(second.status(), 200);
    for path in content_paths(revoked, "right-code") {
        assert_deny(&base, &path, Some(people.recipient.token), 403, "Revoked").await;
    }
    for path in content_paths(revoked, "right-code") {
        assert_deny(&base, &path, Some(people.owner.token), 403, "Revoked").await;
    }

    for path in content_paths(open, "right-code") {
        let response = send(&base, "GET", &path, Some(people.recipient.token), None).await;
        assert_eq!(response.status(), 200, "{path}");
        let bytes = response.bytes().await.unwrap();
        assert_eq!(bytes.as_ref(), MARKER, "{path}");
    }
    for path in content_paths(open, "wrong-code") {
        assert_deny(&base, &path, Some(people.owner.token), 403, "BadCode").await;
    }

    let folder_share = create_share(
        &base,
        people.owner.token,
        "folder",
        mock.inner.shared_folder,
        people.recipient.username,
        "right-code",
        None,
    )
    .await;
    for path in content_paths(folder_share, "right-code") {
        let outside = format!("{path}&child_id={}", mock.inner.outside_id);
        assert_deny(
            &base,
            &outside,
            Some(people.recipient.token),
            403,
            "Forbidden",
        )
        .await;
        let inside = format!("{path}&child_id={}", mock.inner.child_id);
        let response = send(&base, "GET", &inside, Some(people.recipient.token), None).await;
        assert_eq!(response.status(), 200, "{inside}");
        assert_eq!(response.bytes().await.unwrap().as_ref(), CHILD);
    }

    let missing = content_paths(Uuid::from_u128(9), "right-code");
    for path in missing {
        assert_deny(&base, &path, Some(people.recipient.token), 404, "NotFound").await;
    }
}

#[tokio::test]
async fn counts_follow_the_locked_definitions() {
    let (base, oxi, mock) = boot(true).await;
    let people = people();
    let share_id = create_share(
        &base,
        people.owner.token,
        "file",
        mock.inner.file_id,
        people.recipient.username,
        "right-code",
        None,
    )
    .await;

    for path in preview_paths(share_id, "wrong-code") {
        assert_deny(&base, &path, Some(people.recipient.token), 403, "BadCode").await;
    }
    for path in preview_paths(share_id, "right-code") {
        let response = send(&base, "GET", &path, Some(people.recipient.token), None).await;
        assert_eq!(response.status(), 200, "{path}");
        let body: Value = response.json().await.unwrap();
        assert_eq!(body["item_kind"], "file");
        assert!(body["name"].is_string());
    }
    let after_preview = dashboard(&base, people.owner.token).await;
    assert_eq!(counts_for(&after_preview, share_id), Some((1, 0, 0)));

    for path in content_paths(share_id, "wrong-code") {
        assert_deny(&base, &path, Some(people.recipient.token), 403, "BadCode").await;
    }
    for path in content_paths(share_id, "right-code") {
        let response = send(&base, "GET", &path, Some(people.recipient.token), None).await;
        assert_eq!(response.status(), 200, "{path}");
        assert_eq!(response.bytes().await.unwrap().as_ref(), MARKER);
    }
    let after_download = dashboard(&base, people.owner.token).await;
    assert_eq!(counts_for(&after_download, share_id), Some((1, 2, 0)));

    for path in save_paths(share_id) {
        let response = send(
            &base,
            "POST",
            &path,
            Some(people.recipient.token),
            Some(json!({"code": "wrong-code"})),
        )
        .await;
        assert_eq!(response.status(), 403, "{path}");
        let body = response.bytes().await.unwrap();
        assert_ne!(body.as_ref(), MARKER);
        assert_eq!(
            serde_json::from_slice::<Value>(&body).unwrap()["error_type"],
            "BadCode"
        );
    }
    let saved = send(
        &base,
        "POST",
        &save_paths(share_id)[0],
        Some(people.recipient.token),
        Some(json!({"code": "right-code"})),
    )
    .await;
    assert_eq!(saved.status(), 201);
    let saved_body: Value = saved.json().await.unwrap();
    let new_id = saved_body["id"].as_str().unwrap().to_string();
    let listed = reqwest::Client::new()
        .get(format!(
            "{oxi}/api/files?folder_id={}",
            people.recipient.folder
        ))
        .bearer_auth(people.recipient.token)
        .send()
        .await
        .unwrap();
    assert_eq!(listed.status(), 200);
    let folder_list: Vec<Value> = listed.json().await.unwrap();
    assert!(
        folder_list.iter().any(|file| file["id"] == new_id),
        "saved file is in the recipient folder"
    );
    let after_save = dashboard(&base, people.owner.token).await;
    assert_eq!(counts_for(&after_save, share_id), Some((1, 2, 1)));

    let owner_rows = dashboard(&base, people.owner.token).await;
    assert!(counts_for(&owner_rows, share_id).is_some());
    let recipient_rows = dashboard(&base, people.recipient.token).await;
    assert!(counts_for(&recipient_rows, share_id).is_none());
    let other_rows = dashboard(&base, people.other.token).await;
    assert!(counts_for(&other_rows, share_id).is_none());
    let admin_rows = dashboard(&base, people.enterprise_admin.token).await;
    assert!(counts_for(&admin_rows, share_id).is_some());
    let enterprise_owner_rows = dashboard(&base, people.enterprise_owner.token).await;
    assert!(counts_for(&enterprise_owner_rows, share_id).is_some());
}

#[tokio::test]
async fn reader_grant_serves_bytes_when_admin_cannot() {
    let (base, oxi, mock) = boot(false).await;
    let people = people();
    let share_id = create_share(
        &base,
        people.owner.token,
        "file",
        mock.inner.file_id,
        people.recipient.username,
        "right-code",
        None,
    )
    .await;
    let direct = reqwest::Client::new()
        .get(format!("{oxi}/api/files/{}", mock.inner.file_id))
        .bearer_auth(people.recipient.token)
        .send()
        .await
        .unwrap();
    assert_eq!(direct.status(), 404);
    assert_ne!(direct.bytes().await.unwrap().as_ref(), MARKER);
    let admin = reqwest::Client::new()
        .get(format!("{oxi}/api/files/{}", mock.inner.file_id))
        .bearer_auth("token-service-admin")
        .send()
        .await
        .unwrap();
    assert_eq!(admin.status(), 404);
    for path in content_paths(share_id, "right-code") {
        let response = send(&base, "GET", &path, Some(people.recipient.token), None).await;
        assert_eq!(response.status(), 200, "{path}");
        assert_eq!(response.bytes().await.unwrap().as_ref(), MARKER);
    }
    assert_eq!(mock.inner.byte_hits.load(Ordering::SeqCst), 2);
    let rows = dashboard(&base, people.owner.token).await;
    assert_eq!(counts_for(&rows, share_id), Some((0, 2, 0)));
}

async fn dashboard(base: &str, token: &str) -> Value {
    let page = send(base, "GET", "/baidudisk/share-dashboard", Some(token), None).await;
    assert_eq!(page.status(), 200);
    let page: Value = page.json().await.unwrap();
    let api = send(
        base,
        "GET",
        "/api/baidudisk/share-dashboard",
        Some(token),
        None,
    )
    .await;
    assert_eq!(api.status(), 200);
    let api: Value = api.json().await.unwrap();
    assert_eq!(page, api);
    page
}

#[tokio::test]
async fn public_port_blocks_anonymous_shares_and_proxies_the_rest() {
    let (api, _oxi, _) = boot(true).await;
    let client = reqwest::Client::new();
    let marker = b"anonymous-share-bytes";
    let blocked = [
        ("POST", "/api/shares"),
        ("PUT", "/api/shares/item"),
        ("PATCH", "/api/shares/item"),
        ("GET", "/api/s/token"),
        ("POST", "/api/s/token"),
        ("GET", "/s/token"),
        ("POST", "/s/token"),
    ];
    for (method, path) in blocked {
        let response = client
            .request(method.parse().unwrap(), format!("{api}{path}"))
            .body(marker.to_vec())
            .send()
            .await
            .unwrap();
        let status = response.status();
        let content_type = response
            .headers()
            .get(header::CONTENT_TYPE)
            .and_then(|value| value.to_str().ok())
            .unwrap_or("")
            .to_string();
        let body = response.bytes().await.unwrap();
        assert_eq!(status, 403, "{method} {path}");
        assert!(
            content_type.starts_with("application/json"),
            "{content_type}"
        );
        assert_ne!(body.as_ref(), marker);
        let value: Value = serde_json::from_slice(&body).unwrap();
        assert_eq!(value["error_type"], "AnonymousShareDisabled");
    }
    let ready = client.get(format!("{api}/ready")).send().await.unwrap();
    assert_eq!(ready.status(), 200);
    assert_eq!(ready.text().await.unwrap(), "ready");
    let search = client
        .get(format!("{api}/api/search"))
        .send()
        .await
        .unwrap();
    assert_eq!(search.status(), 200);
    assert_eq!(search.text().await.unwrap(), "search-ok");
    let listed = client
        .get(format!("{api}/api/shares"))
        .send()
        .await
        .unwrap();
    assert_eq!(listed.status(), 200);
    assert_eq!(listed.text().await.unwrap(), "share-list");
    let me = client
        .get(format!("{api}/api/auth/me"))
        .bearer_auth("token-owner")
        .send()
        .await
        .unwrap();
    assert_eq!(me.status(), 200);
}
