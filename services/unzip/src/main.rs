use std::net::SocketAddr;

use baidudisk_unzip::http::App;

#[tokio::main]
async fn main() {
    let file_upstream = std::env::var("UNZIP_FILE_UPSTREAM")
        .or_else(|_| std::env::var("UNZIP_UPSTREAM"))
        .unwrap_or_else(|_| "http://127.0.0.1:8086".to_string());
    let proxy_upstream = std::env::var("UNZIP_PROXY_UPSTREAM").unwrap_or_else(|_| file_upstream.clone());
    let listen = std::env::var("UNZIP_LISTEN").unwrap_or_else(|_| "127.0.0.1:8090".to_string());
    let addr: SocketAddr = listen.parse().expect("UNZIP_LISTEN must be host:port");
    let app = App::split(file_upstream, proxy_upstream);
    let listener = tokio::net::TcpListener::bind(addr)
        .await
        .expect("bind unzip listener");
    eprintln!("baidudisk-unzip listening on {addr}");
    axum::serve(listener, app.router())
        .await
        .expect("unzip server");
}
