use axum::body::Body;
use axum::extract::Request;
use axum::http::{header, HeaderMap, HeaderName, Method, StatusCode};
use axum::response::{IntoResponse, Response};
use axum::Json;
use futures_util::TryStreamExt;

pub fn client() -> Result<reqwest::Client, ()> {
    reqwest::Client::builder()
        .redirect(reqwest::redirect::Policy::none())
        .timeout(std::time::Duration::from_secs(120))
        .build()
        .map_err(|_| ())
}

pub fn anonymous_share_blocked(method: &Method, path: &str) -> bool {
    let shares = path == "/api/shares" || path.starts_with("/api/shares/");
    let public_token =
        path == "/api/s" || path.starts_with("/api/s/") || path == "/s" || path.starts_with("/s/");
    let share_write = *method == Method::POST || *method == Method::PUT || *method == Method::PATCH;
    let token_read = *method == Method::GET || *method == Method::POST;
    (share_write && shares) || (token_read && public_token)
}

pub async fn forward(http: &reqwest::Client, upstream: &str, request: Request) -> Response {
    let method = request.method().clone();
    let path = request.uri().path().to_string();
    if anonymous_share_blocked(&method, &path) {
        return disabled();
    }
    let query = request
        .uri()
        .query()
        .map(|query| format!("?{query}"))
        .unwrap_or_default();
    let url = format!("{}{path}{query}", upstream.trim_end_matches('/'));
    let mut headers = HeaderMap::new();
    copy_headers(request.headers(), &mut headers);
    let send_body = method != Method::GET && method != Method::HEAD;
    let mut builder = http.request(method, url).headers(headers);
    if send_body {
        let stream = request
            .into_body()
            .into_data_stream()
            .map_err(|err| std::io::Error::other(err));
        builder = builder.body(reqwest::Body::wrap_stream(stream));
    }
    let upstream = match builder.send().await {
        Ok(upstream) => upstream,
        Err(_) => return upstream_down(),
    };
    let status = upstream.status();
    let mut response_headers = HeaderMap::new();
    copy_headers(upstream.headers(), &mut response_headers);
    let stream = upstream
        .bytes_stream()
        .map_err(|err| std::io::Error::other(err));
    let mut response = Response::new(Body::from_stream(stream));
    *response.status_mut() = status;
    *response.headers_mut() = response_headers;
    response
}

fn disabled() -> Response {
    (
        StatusCode::FORBIDDEN,
        Json(serde_json::json!({"error_type": "AnonymousShareDisabled"})),
    )
        .into_response()
}

fn upstream_down() -> Response {
    (
        StatusCode::BAD_GATEWAY,
        Json(serde_json::json!({"error_type": "Upstream"})),
    )
        .into_response()
}

fn copy_headers(source: &HeaderMap, dest: &mut HeaderMap) {
    let extra = connection_names(source);
    for (name, value) in source.iter() {
        if hop(name) || extra.iter().any(|extra| extra == name) {
            continue;
        }
        dest.append(name, value.clone());
    }
}

fn connection_names(headers: &HeaderMap) -> Vec<HeaderName> {
    headers
        .get_all(header::CONNECTION)
        .iter()
        .flat_map(|value| value.to_str().unwrap_or("").split(','))
        .filter_map(|name| HeaderName::try_from(name.trim()).ok())
        .collect()
}

fn hop(name: &HeaderName) -> bool {
    matches!(
        name.as_str(),
        "connection"
            | "keep-alive"
            | "proxy-authenticate"
            | "proxy-authorization"
            | "proxy-connection"
            | "te"
            | "trailers"
            | "transfer-encoding"
            | "upgrade"
            | "host"
    )
}

#[cfg(test)]
mod tests {
    use super::anonymous_share_blocked;
    use axum::http::Method;

    #[test]
    fn anonymous_share_routes_are_blocked_and_neighbors_are_not() {
        assert!(anonymous_share_blocked(&Method::POST, "/api/shares"));
        assert!(anonymous_share_blocked(&Method::PUT, "/api/shares/item"));
        assert!(anonymous_share_blocked(&Method::PATCH, "/api/shares/item"));
        assert!(anonymous_share_blocked(&Method::GET, "/api/s"));
        assert!(anonymous_share_blocked(&Method::GET, "/api/s/token"));
        assert!(anonymous_share_blocked(&Method::POST, "/api/s/token"));
        assert!(anonymous_share_blocked(&Method::GET, "/s/token"));
        assert!(anonymous_share_blocked(&Method::POST, "/s/"));
        assert!(!anonymous_share_blocked(&Method::GET, "/api/shares"));
        assert!(!anonymous_share_blocked(&Method::DELETE, "/api/shares"));
        assert!(!anonymous_share_blocked(&Method::GET, "/api/search"));
        assert!(!anonymous_share_blocked(&Method::POST, "/api/setup"));
        assert!(!anonymous_share_blocked(&Method::GET, "/api/status"));
        assert!(!anonymous_share_blocked(&Method::POST, "/api/auth/login"));
        assert!(!anonymous_share_blocked(&Method::GET, "/api/files/abc"));
        assert!(!anonymous_share_blocked(&Method::GET, "/share"));
    }
}
