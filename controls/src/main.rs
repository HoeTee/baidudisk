use std::fs::File;
use std::io::BufReader;
use std::net::SocketAddr;
use std::sync::Arc;

use axum::Router;
use controls::http::App;
use controls::store::Store;
use hyper_util::rt::TokioIo;
use rustls::ServerConfig;
use tokio::net::TcpListener;
use tokio_rustls::TlsAcceptor;
use tower::ServiceExt;

#[tokio::main]
async fn main() {
    if let Err(error) = run().await {
        eprintln!("controls: {error}");
        std::process::exit(1);
    }
}

async fn run() -> Result<(), String> {
    let http_addr = env_addr("CONTROLS_HTTP_ADDR", "127.0.0.1:8086")?;
    let https_addr = env_addr("CONTROLS_HTTPS_ADDR", "127.0.0.1:8443")?;
    let upstream =
        std::env::var("CONTROLS_UPSTREAM").unwrap_or_else(|_| "http://127.0.0.1:18086".to_string());
    let archive = std::env::var("CONTROLS_ARCHIVE_UPSTREAM")
        .unwrap_or_else(|_| "http://127.0.0.1:8090".to_string());
    let share = std::env::var("CONTROLS_SHARE_UPSTREAM")
        .unwrap_or_else(|_| "http://127.0.0.1:8091".to_string());
    let database = std::env::var("CONTROLS_DATABASE_URL")
        .map_err(|_| "CONTROLS_DATABASE_URL is required".to_string())?;
    let cert = std::env::var("CONTROLS_TLS_CERT")
        .map_err(|_| "CONTROLS_TLS_CERT is required".to_string())?;
    let key = std::env::var("CONTROLS_TLS_KEY")
        .map_err(|_| "CONTROLS_TLS_KEY is required".to_string())?;
    let store = Store::connect(&database)
        .await
        .map_err(|error| error.to_string())?;
    store.migrate().await.map_err(|error| error.to_string())?;
    let app = App::with_archive(store, upstream.clone(), archive.clone()).with_share(share.clone());
    let router = app.router();
    let acceptor = load_tls(&cert, &key)?;
    eprintln!("controls http {http_addr}");
    eprintln!("controls https {https_addr}");
    eprintln!("controls upstream {upstream}");
    eprintln!("controls archive {archive}");
    eprintln!("controls share {share}");
    let https = serve_https(https_addr, acceptor, router.clone());
    let http = serve_http(http_addr, router);
    tokio::try_join!(http, https)?;
    Ok(())
}

fn env_addr(key: &str, default: &str) -> Result<SocketAddr, String> {
    let value = std::env::var(key).unwrap_or_else(|_| default.to_string());
    value
        .parse()
        .map_err(|_| format!("{key} is not a socket address"))
}

fn load_tls(cert_path: &str, key_path: &str) -> Result<TlsAcceptor, String> {
    let _ = rustls::crypto::ring::default_provider().install_default();
    let mut cert_reader =
        BufReader::new(File::open(cert_path).map_err(|_| "tls cert unreadable".to_string())?);
    let certs = rustls_pemfile::certs(&mut cert_reader)
        .collect::<Result<Vec<_>, _>>()
        .map_err(|_| "tls cert unreadable".to_string())?;
    let mut key_reader =
        BufReader::new(File::open(key_path).map_err(|_| "tls key unreadable".to_string())?);
    let key = rustls_pemfile::private_key(&mut key_reader)
        .map_err(|_| "tls key unreadable".to_string())?
        .ok_or_else(|| "tls key unreadable".to_string())?;
    let config = ServerConfig::builder()
        .with_no_client_auth()
        .with_single_cert(certs, key)
        .map_err(|_| "tls config rejected".to_string())?;
    Ok(TlsAcceptor::from(Arc::new(config)))
}

async fn serve_http(addr: SocketAddr, router: Router) -> Result<(), String> {
    let listener = TcpListener::bind(addr)
        .await
        .map_err(|error| error.to_string())?;
    axum::serve(listener, router)
        .await
        .map_err(|error| error.to_string())
}

async fn serve_https(
    addr: SocketAddr,
    acceptor: TlsAcceptor,
    router: Router,
) -> Result<(), String> {
    let listener = TcpListener::bind(addr)
        .await
        .map_err(|error| error.to_string())?;
    loop {
        let (tcp, _) = listener.accept().await.map_err(|error| error.to_string())?;
        let acceptor = acceptor.clone();
        let router = router.clone();
        tokio::spawn(async move {
            let Ok(tls) = acceptor.accept(tcp).await else {
                return;
            };
            let service = hyper::service::service_fn(move |request| {
                let router = router.clone();
                async move { router.oneshot(request).await }
            });
            let _ = hyper::server::conn::http1::Builder::new()
                .serve_connection(TokioIo::new(tls), service)
                .await;
        });
    }
}
