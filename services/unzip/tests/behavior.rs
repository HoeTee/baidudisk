use std::io::{Cursor, Write};
use std::process::Command;

use axum::body::Body;
use axum::http::{header, Request, StatusCode};
use baidudisk_unzip::http::App;
use baidudisk_unzip::{
    extract_to_file, list_archive, ArchiveError, ArchiveFormat, Limits, MAX_ARCHIVE_BYTES,
    MAX_FILES,
};
use http_body_util::BodyExt;
use tower::ServiceExt;

fn python_zip(kind: &str, extra: &[&str]) -> Vec<u8> {
    let dir = tempfile::tempdir().unwrap();
    let path = dir.path().join("sample.zip");
    let mut command = Command::new("python3");
    command.arg("-").arg(&path).arg(kind);
    for arg in extra {
        command.arg(arg);
    }
    let mut child = command
        .stdin(std::process::Stdio::piped())
        .spawn()
        .unwrap();
    child
        .stdin
        .take()
        .unwrap()
        .write_all(PYTHON_ZIP.as_bytes())
        .unwrap();
    let status = child.wait().unwrap();
    assert!(status.success(), "python zip fixture failed");
    std::fs::read(path).unwrap()
}

const PYTHON_ZIP: &str = r#"
import sys, zipfile
path, kind = sys.argv[1], sys.argv[2]
with zipfile.ZipFile(path, "w") as archive:
    if kind == "ok":
        archive.writestr("notes/a.txt", "hello")
        archive.writestr("b.txt", "world")
    elif kind == "slip":
        archive.writestr("ok.txt", "safe")
        archive.writestr("../evil.txt", "nope")
    elif kind == "absolute":
        archive.writestr("/etc/passwd", "nope")
    elif kind == "count":
        for i in range(int(sys.argv[3])):
            archive.writestr(f"f{i}.txt", "x")
    elif kind == "dir":
        archive.writestr("dir/", "")
        archive.writestr("dir/a.txt", "hi")
    elif kind == "link":
        info = zipfile.ZipInfo("link")
        info.create_system = 3
        info.external_attr = (0o120777 << 16)
        archive.writestr(info, "target")
    elif kind == "encrypted":
        info = zipfile.ZipInfo("secret.txt")
        info.flag_bits |= 0x1
        archive.writestr(info, "nope")
    else:
        raise SystemExit("unknown fixture")
if kind == "encrypted":
    data = bytearray(open(path, "rb").read())
    original = bytes(data)
    for sig, flag_off in ((b"PK\x03\x04", 6), (b"PK\x01\x02", 8)):
        start = 0
        while True:
            found = original.find(sig, start)
            if found < 0:
                break
            data[found + flag_off] |= 0x01
            start = found + 4
    open(path, "wb").write(data)
"#;

fn limits() -> Limits {
    Limits::PRODUCTION
}

#[test]
fn zip_lists_and_extracts_an_entry() {
    let bytes = python_zip("ok", &[]);
    let listing = list_archive(
        ArchiveFormat::Zip,
        Cursor::new(bytes.clone()),
        bytes.len() as u64,
        &limits(),
    )
    .unwrap();
    assert_eq!(listing.file_count, 2);
    assert_eq!(listing.entries[0].name, "notes/a.txt");
    let dir = tempfile::tempdir().unwrap();
    let dest = dir.path().join("out.txt");
    let extracted = extract_to_file(
        ArchiveFormat::Zip,
        Cursor::new(bytes),
        listing.archive_bytes,
        0,
        &dest,
        &limits(),
    )
    .unwrap();
    assert_eq!(extracted.name, "notes/a.txt");
    assert_eq!(std::fs::read(dest).unwrap(), b"hello");
}

#[test]
fn zip_refuses_parent_and_absolute_paths() {
    for kind in ["slip", "absolute"] {
        let bytes = python_zip(kind, &[]);
        let error = list_archive(
            ArchiveFormat::Zip,
            Cursor::new(bytes.clone()),
            bytes.len() as u64,
            &limits(),
        )
        .unwrap_err();
        assert!(
            matches!(error, ArchiveError::PathTraversal),
            "{kind} produced {error:?}"
        );
    }
}

#[test]
fn zip_file_count_boundary() {
    let ok = python_zip("count", &["5000"]);
    let listing = list_archive(
        ArchiveFormat::Zip,
        Cursor::new(ok.clone()),
        ok.len() as u64,
        &limits(),
    )
    .unwrap();
    assert_eq!(listing.file_count, MAX_FILES);

    let over = python_zip("count", &["5001"]);
    let error = list_archive(
        ArchiveFormat::Zip,
        Cursor::new(over.clone()),
        over.len() as u64,
        &limits(),
    )
    .unwrap_err();
    match error {
        ArchiveError::TooManyFiles { count, limit } => {
            assert_eq!(count, 5001);
            assert_eq!(limit, MAX_FILES);
        }
        other => panic!("expected too many files, got {other:?}"),
    }
}

#[test]
fn directories_do_not_count_toward_the_file_limit() {
    let bytes = python_zip("dir", &[]);
    let listing = list_archive(
        ArchiveFormat::Zip,
        Cursor::new(bytes.clone()),
        bytes.len() as u64,
        &limits(),
    )
    .unwrap();
    assert_eq!(listing.file_count, 1);
    assert!(listing.entries.iter().any(|entry| entry.is_directory));
}

#[test]
fn zip_refuses_symlink_and_encryption_flags() {
    let link = python_zip("link", &[]);
    let error = list_archive(
        ArchiveFormat::Zip,
        Cursor::new(link.clone()),
        link.len() as u64,
        &limits(),
    )
    .unwrap_err();
    assert!(matches!(error, ArchiveError::Symlink), "{error:?}");

    let encrypted = python_zip("encrypted", &[]);
    let error = list_archive(
        ArchiveFormat::Zip,
        Cursor::new(encrypted.clone()),
        encrypted.len() as u64,
        &limits(),
    )
    .unwrap_err();
    assert!(matches!(error, ArchiveError::Encrypted), "{error:?}");
}

#[test]
fn declared_length_above_16gib_is_refused_before_reading() {
    let error = list_archive(
        ArchiveFormat::Zip,
        PanicOnRead,
        MAX_ARCHIVE_BYTES + 1,
        &limits(),
    )
    .unwrap_err();
    match error {
        ArchiveError::ArchiveTooLarge { size, limit } => {
            assert_eq!(size, MAX_ARCHIVE_BYTES + 1);
            assert_eq!(limit, MAX_ARCHIVE_BYTES);
        }
        other => panic!("{other:?}"),
    }
}

struct PanicOnRead;

impl std::io::Read for PanicOnRead {
    fn read(&mut self, _buf: &mut [u8]) -> std::io::Result<usize> {
        panic!("size check read the archive");
    }
}

impl std::io::Seek for PanicOnRead {
    fn seek(&mut self, _pos: std::io::SeekFrom) -> std::io::Result<u64> {
        panic!("size check seeked the archive");
    }
}

fn rar_bytes(names: &[(&str, &[u8])]) -> Vec<u8> {
    let mut builder = rars::Builder::new(rars::ArchiveVersion::Rar50).store(true);
    for (name, data) in names {
        builder
            .add_bytes(name.as_bytes().to_vec(), data.to_vec(), None, None)
            .unwrap();
    }
    builder.to_bytes().unwrap()
}

#[test]
fn rar_lists_and_extracts_an_entry() {
    let bytes = rar_bytes(&[("notes/a.txt", b"hello"), ("b.txt", b"world")]);
    let listing = list_archive(
        ArchiveFormat::Rar,
        Cursor::new(bytes.clone()),
        bytes.len() as u64,
        &limits(),
    )
    .unwrap();
    assert_eq!(listing.format, ArchiveFormat::Rar);
    assert_eq!(listing.file_count, 2);
    let dir = tempfile::tempdir().unwrap();
    let dest = dir.path().join("out.txt");
    let extracted = extract_to_file(
        ArchiveFormat::Rar,
        Cursor::new(bytes),
        listing.archive_bytes,
        listing.entries[0].index,
        &dest,
        &limits(),
    )
    .unwrap();
    assert_eq!(std::fs::read(dest).unwrap(), b"hello");
    assert_eq!(extracted.bytes, 5);
}

#[test]
fn rar_file_count_boundary() {
    let mut names = Vec::new();
    let payload = b"x".as_slice();
    for i in 0..5000 {
        names.push((format!("f{i}.txt"), payload));
    }
    let owned: Vec<(&str, &[u8])> = names
        .iter()
        .map(|(name, data)| (name.as_str(), *data))
        .collect();
    let ok = {
        let mut builder = rars::Builder::new(rars::ArchiveVersion::Rar50).store(true);
        for (name, data) in &owned {
            builder
                .add_bytes(name.as_bytes().to_vec(), data.to_vec(), None, None)
                .unwrap();
        }
        builder.to_bytes().unwrap()
    };
    let listing = list_archive(
        ArchiveFormat::Rar,
        Cursor::new(ok.clone()),
        ok.len() as u64,
        &limits(),
    )
    .unwrap();
    assert_eq!(listing.file_count, 5000);

    let mut builder = rars::Builder::new(rars::ArchiveVersion::Rar50).store(true);
    for i in 0..5001 {
        builder
            .add_bytes(format!("f{i}.txt").into_bytes(), b"x".to_vec(), None, None)
            .unwrap();
    }
    let over = builder.to_bytes().unwrap();
    let error = list_archive(
        ArchiveFormat::Rar,
        Cursor::new(over.clone()),
        over.len() as u64,
        &limits(),
    )
    .unwrap_err();
    assert!(matches!(error, ArchiveError::TooManyFiles { count: 5001, .. }), "{error:?}");
}

#[test]
fn rar_patched_parent_name_is_not_listed() {
    let safe = rar_bytes(&[("ok/a.txt", b"nope")]);
    let mut patched = safe.clone();
    let from = b"ok/a.txt";
    let to = b"../a.txt";
    assert_eq!(from.len(), to.len());
    let start = patched
        .windows(from.len())
        .position(|window| window == from)
        .expect("fixture name");
    patched[start..start + to.len()].copy_from_slice(to);
    let error = list_archive(
        ArchiveFormat::Rar,
        Cursor::new(patched),
        safe.len() as u64,
        &limits(),
    )
    .expect_err("a parent path must not list");
    assert!(
        matches!(error, ArchiveError::Read),
        "patched RAR header was listed: {error:?}"
    );
}

#[tokio::test]
async fn http_lists_and_extracts_only_for_the_token_that_can_read() {
    let zip_bytes = python_zip("ok", &[]);
    let zip = std::sync::Arc::new(zip_bytes);
    let listener = tokio::net::TcpListener::bind("127.0.0.1:0").await.unwrap();
    let address = listener.local_addr().unwrap();
    let app_zip = zip.clone();
    tokio::spawn(async move {
        let router = axum::Router::new()
            .route("/api/files/{id}", axum::routing::get(move |path, headers, query| {
                let zip = app_zip.clone();
                async move { mock_file(path, headers, query, zip).await }
            }))
            .route("/api/files/upload", axum::routing::post(mock_upload));
        axum::serve(listener, router).await.unwrap();
    });

    let app = App::new(format!("http://{address}")).router();
    let denied = app
        .clone()
        .oneshot(
            Request::builder()
                .uri("/api/archives/file-a")
                .body(Body::empty())
                .unwrap(),
        )
        .await
        .unwrap();
    assert_eq!(denied.status(), StatusCode::UNAUTHORIZED);

    let missing = app
        .clone()
        .oneshot(
            Request::builder()
                .uri("/api/archives/file-b")
                .header(header::AUTHORIZATION, "Bearer secret")
                .body(Body::empty())
                .unwrap(),
        )
        .await
        .unwrap();
    assert_eq!(missing.status(), StatusCode::NOT_FOUND);

    let listed = app
        .clone()
        .oneshot(
            Request::builder()
                .uri("/api/archives/file-a")
                .header(header::AUTHORIZATION, "Bearer secret")
                .body(Body::empty())
                .unwrap(),
        )
        .await
        .unwrap();
    assert_eq!(listed.status(), StatusCode::OK);
    let body = listed.into_body().collect().await.unwrap().to_bytes();
    let json: serde_json::Value = serde_json::from_slice(&body).unwrap();
    assert_eq!(json["file_count"], 2);
    assert_eq!(json["entries"][0]["name"], "notes/a.txt");

    let slipped = python_zip("slip", &[]);
    let _ = slipped;
    let entry = app
        .clone()
        .oneshot(
            Request::builder()
                .uri("/api/archives/file-a/entries/0")
                .header(header::AUTHORIZATION, "Bearer secret")
                .body(Body::empty())
                .unwrap(),
        )
        .await
        .unwrap();
    assert_eq!(entry.status(), StatusCode::OK);
    let bytes = entry.into_body().collect().await.unwrap().to_bytes();
    assert_eq!(bytes.as_ref(), b"hello");

    let saved = app
        .oneshot(
            Request::builder()
                .method("POST")
                .uri("/api/archives/file-a/extract")
                .header(header::AUTHORIZATION, "Bearer secret")
                .header(header::CONTENT_TYPE, "application/json")
                .body(Body::from(r#"{"index":1,"folder_id":"folder-a"}"#))
                .unwrap(),
        )
        .await
        .unwrap();
    assert_eq!(saved.status(), StatusCode::CREATED);
    let body = saved.into_body().collect().await.unwrap().to_bytes();
    let json: serde_json::Value = serde_json::from_slice(&body).unwrap();
    assert_eq!(json["name"], "b.txt");
    assert_eq!(json["id"], "uploaded-1");
}

async fn mock_file(
    path: axum::extract::Path<String>,
    headers: axum::http::HeaderMap,
    query: axum::extract::RawQuery,
    zip: std::sync::Arc<Vec<u8>>,
) -> axum::response::Response {
    let id = path.0;
    let auth = headers
        .get(header::AUTHORIZATION)
        .and_then(|value| value.to_str().ok())
        == Some("Bearer secret");
    if !auth {
        return (StatusCode::UNAUTHORIZED, "no").into_response();
    }
    if id != "file-a" {
        return (StatusCode::NOT_FOUND, "missing").into_response();
    }
    if query.0.as_deref() == Some("metadata=true") {
        return axum::Json(serde_json::json!({
            "id": "file-a",
            "name": "notes.zip",
            "size": zip.len()
        }))
        .into_response();
    }
    let range = headers
        .get(header::RANGE)
        .and_then(|value| value.to_str().ok())
        .unwrap_or("");
    let (start, end) = parse_range(range, zip.len());
    let slice = zip[start..=end].to_vec();
    axum::response::Response::builder()
        .status(StatusCode::PARTIAL_CONTENT)
        .header(header::CONTENT_RANGE, format!("bytes {start}-{end}/{}", zip.len()))
        .header(header::CONTENT_LENGTH, slice.len())
        .body(Body::from(slice))
        .unwrap()
}

fn parse_range(header: &str, len: usize) -> (usize, usize) {
    let digits = header.trim_start_matches("bytes=");
    let (start, end) = digits.split_once('-').unwrap_or(("0", ""));
    let start = start.parse::<usize>().unwrap_or(0);
    let end = if end.is_empty() { len - 1 } else { end.parse::<usize>().unwrap_or(len - 1) };
    (start.min(len - 1), end.min(len - 1))
}

async fn mock_upload(headers: axum::http::HeaderMap) -> axum::response::Response {
    if headers.get(header::AUTHORIZATION).and_then(|value| value.to_str().ok()) != Some("Bearer secret")
    {
        return (StatusCode::UNAUTHORIZED, "no").into_response();
    }
    (
        StatusCode::CREATED,
        axum::Json(serde_json::json!({"id": "uploaded-1", "name": "b.txt", "size": 5})),
    )
        .into_response()
}

use axum::response::IntoResponse;

#[tokio::test]
async fn archive_byte_reads_stay_on_the_file_upstream() {
    let zip = std::sync::Arc::new(python_zip("ok", &[]));
    let file_hits = std::sync::Arc::new(std::sync::Mutex::new(Vec::<String>::new()));
    let proxy_hits = std::sync::Arc::new(std::sync::Mutex::new(Vec::<String>::new()));
    let file_listener = tokio::net::TcpListener::bind("127.0.0.1:0").await.unwrap();
    let file_addr = file_listener.local_addr().unwrap();
    let file_zip = zip.clone();
    let file_log = file_hits.clone();
    tokio::spawn(async move {
        let router = axum::Router::new().route(
            "/api/files/{id}",
            axum::routing::get(move |path: axum::extract::Path<String>, headers: axum::http::HeaderMap, query: axum::extract::RawQuery| {
                let zip = file_zip.clone();
                let file_log = file_log.clone();
                async move {
                    let range = headers
                        .get(header::RANGE)
                        .and_then(|value| value.to_str().ok())
                        .unwrap_or("")
                        .to_string();
                    file_log.lock().unwrap().push(range);
                    mock_file(path, headers, query, zip).await
                }
            }),
        );
        axum::serve(file_listener, router).await.unwrap();
    });
    let proxy_listener = tokio::net::TcpListener::bind("127.0.0.1:0").await.unwrap();
    let proxy_addr = proxy_listener.local_addr().unwrap();
    let proxy_log = proxy_hits.clone();
    tokio::spawn(async move {
        let router = axum::Router::new().fallback(move |request: Request<Body>| {
            let proxy_log = proxy_log.clone();
            async move {
                proxy_log.lock().unwrap().push(request.uri().path().to_string());
                axum::response::Response::builder()
                    .status(StatusCode::NO_CONTENT)
                    .body(Body::empty())
                    .unwrap()
            }
        });
        axum::serve(proxy_listener, router).await.unwrap();
    });
    let app = App::split(
        format!("http://{file_addr}"),
        format!("http://{proxy_addr}"),
    )
    .router();
    let listed = app
        .clone()
        .oneshot(
            Request::builder()
                .uri("/api/archives/file-a")
                .header(header::AUTHORIZATION, "Bearer secret")
                .body(Body::empty())
                .unwrap(),
        )
        .await
        .unwrap();
    assert_eq!(listed.status(), StatusCode::OK);
    let ranges = file_hits.lock().unwrap().clone();
    assert!(ranges.iter().any(|range| range.starts_with("bytes=")));
    assert!(proxy_hits.lock().unwrap().is_empty());
    let proxied = app
        .oneshot(
            Request::builder()
                .uri("/api/config")
                .body(Body::empty())
                .unwrap(),
        )
        .await
        .unwrap();
    assert_eq!(proxied.status(), StatusCode::NO_CONTENT);
    assert_eq!(proxy_hits.lock().unwrap().as_slice(), ["/api/config"]);
}
