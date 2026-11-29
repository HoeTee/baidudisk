use std::path::PathBuf;

use baidudisk_share::{router, AppState, Config};
use tokio::net::TcpListener;

#[tokio::main]
async fn main() {
    let env_path = std::env::var("BAIDUDISK_ENV")
        .map(PathBuf::from)
        .unwrap_or_else(|_| PathBuf::from(".foundation/local.env"));
    let config = match Config::from_foundation(&env_path) {
        Ok(config) => config,
        Err(error) => {
            eprintln!("{error}");
            std::process::exit(1);
        }
    };
    let listen = config.listen.clone();
    let state = match AppState::connect(config).await {
        Ok(state) => state,
        Err(error) => {
            eprintln!("{error}");
            std::process::exit(1);
        }
    };
    let listener = match TcpListener::bind(&listen).await {
        Ok(listener) => listener,
        Err(_) => {
            eprintln!("listen failed on {listen}");
            std::process::exit(1);
        }
    };
    if axum::serve(listener, router(state)).await.is_err() {
        eprintln!("server stopped");
        std::process::exit(1);
    }
}
