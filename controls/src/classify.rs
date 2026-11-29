use uuid::Uuid;

#[derive(Debug, Clone, PartialEq, Eq)]
pub enum Class {
    Forward,
    Policy(PolicyOp),
    Egress(EgressOp),
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub enum PolicyOp {
    GetPolicy,
    PutPolicy,
    PutUser(Uuid),
    DeleteUser(Uuid),
    GetFile(Uuid),
    PutFile(Uuid),
    DeleteFile(Uuid),
    Reject,
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub enum EgressOp {
    OrgUser,
    SingleFile(Uuid),
    Batch,
    Folder(Uuid),
}

pub fn classify(method: &str, path: &str, query: Option<&str>) -> Class {
    classify_read(method, path, query, None)
}

pub fn classify_read(
    method: &str,
    path: &str,
    query: Option<&str>,
    range: Option<&str>,
) -> Class {
    let method = method.to_ascii_uppercase();
    let segments: Vec<&str> = path.split('/').filter(|part| !part.is_empty()).collect();
    if segments.first() == Some(&"api") && segments.get(1) == Some(&"controls") {
        return Class::Policy(policy_op(&method, &segments));
    }
    if let Some(op) = egress_op(&method, &segments, query, range) {
        return Class::Egress(op);
    }
    Class::Forward
}

fn policy_op(method: &str, segments: &[&str]) -> PolicyOp {
    match segments.get(2).copied() {
        Some("policy") if segments.len() == 3 && method == "GET" => PolicyOp::GetPolicy,
        Some("policy") if segments.len() == 3 && method == "PUT" => PolicyOp::PutPolicy,
        Some("users") if segments.len() == 4 => match (method, parse_uuid(segments[3])) {
            ("PUT", Some(id)) => PolicyOp::PutUser(id),
            ("DELETE", Some(id)) => PolicyOp::DeleteUser(id),
            _ => PolicyOp::Reject,
        },
        Some("files") if segments.len() == 4 => match (method, parse_uuid(segments[3])) {
            ("GET", Some(id)) => PolicyOp::GetFile(id),
            ("PUT", Some(id)) => PolicyOp::PutFile(id),
            ("DELETE", Some(id)) => PolicyOp::DeleteFile(id),
            _ => PolicyOp::Reject,
        },
        _ => PolicyOp::Reject,
    }
}

fn egress_op(
    method: &str,
    segments: &[&str],
    query: Option<&str>,
    range: Option<&str>,
) -> Option<EgressOp> {
    if segments.first() == Some(&"webdav") && (method == "GET" || method == "HEAD") {
        return Some(EgressOp::OrgUser);
    }
    if segments == ["api", "files", "delta", "download"] && method == "POST" {
        return Some(EgressOp::OrgUser);
    }
    if segments == ["api", "batch", "download"] && (method == "GET" || method == "POST") {
        return Some(EgressOp::Batch);
    }
    if segments.len() == 4
        && segments[0] == "api"
        && segments[1] == "folders"
        && segments[3] == "download"
        && method == "GET"
    {
        return parse_uuid(segments[2]).map(EgressOp::Folder);
    }
    if segments.len() == 3
        && segments[0] == "api"
        && segments[1] == "files"
        && (method == "GET" || method == "HEAD")
        && !metadata_only(query)
        && !inline_preview(query)
        && !range_read(range)
    {
        return parse_uuid(segments[2]).map(EgressOp::SingleFile);
    }
    None
}

fn parse_uuid(value: &str) -> Option<Uuid> {
    Uuid::parse_str(value).ok()
}

fn metadata_only(query: Option<&str>) -> bool {
    query_is(query, "metadata", |value| value == "true" || value == "1")
}

fn inline_preview(query: Option<&str>) -> bool {
    query_is(query, "inline", |value| value == "true")
}

fn range_read(range: Option<&str>) -> bool {
    range.is_some_and(|value| !value.trim().is_empty())
}

fn query_is(query: Option<&str>, name: &str, accept: impl Fn(&str) -> bool) -> bool {
    let Some(query) = query else {
        return false;
    };
    for pair in query.split('&') {
        let (key, value) = pair.split_once('=').unwrap_or((pair, ""));
        if decode_query(key) == name && accept(&decode_query(value)) {
            return true;
        }
    }
    false
}

fn decode_query(input: &str) -> String {
    let bytes = input.as_bytes();
    let mut out = Vec::with_capacity(bytes.len());
    let mut index = 0;
    while index < bytes.len() {
        match bytes[index] {
            b'+' => {
                out.push(b' ');
                index += 1;
            }
            b'%' if index + 2 < bytes.len() => {
                let hex = &input[index + 1..index + 3];
                if let Ok(byte) = u8::from_str_radix(hex, 16) {
                    out.push(byte);
                    index += 3;
                } else {
                    out.push(b'%');
                    index += 1;
                }
            }
            byte => {
                out.push(byte);
                index += 1;
            }
        }
    }
    String::from_utf8_lossy(&out).into_owned()
}

pub fn query_file_ids(query: &str) -> Vec<Uuid> {
    let mut ids = Vec::new();
    for pair in query.split('&') {
        let (key, value) = pair.split_once('=').unwrap_or((pair, ""));
        if decode_query(key) != "file_ids" {
            continue;
        }
        push_ids(&mut ids, &decode_query(value));
    }
    ids
}

pub fn push_ids(ids: &mut Vec<Uuid>, text: &str) {
    for part in text.split(|ch: char| ch == ',' || ch.is_whitespace()) {
        let part = part.trim().trim_matches('"');
        if part.is_empty() {
            continue;
        }
        if let Ok(id) = Uuid::parse_str(part) {
            if !ids.contains(&id) {
                ids.push(id);
            }
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    const FILE: &str = "11111111-1111-1111-1111-111111111111";
    const FOLDER: &str = "22222222-2222-2222-2222-222222222222";

    #[test]
    fn single_file_download_is_egress_unless_metadata() {
        let id = Uuid::parse_str(FILE).unwrap();
        assert_eq!(
            classify("GET", &format!("/api/files/{FILE}"), None),
            Class::Egress(EgressOp::SingleFile(id))
        );
        assert_eq!(
            classify("HEAD", &format!("/api/files/{FILE}"), Some("inline=1")),
            Class::Egress(EgressOp::SingleFile(id))
        );
        assert_eq!(
            classify("GET", &format!("/api/files/{FILE}"), Some("metadata=false")),
            Class::Egress(EgressOp::SingleFile(id))
        );
        assert_eq!(
            classify("GET", &format!("/api/files/{FILE}"), Some("metadata=true")),
            Class::Forward
        );
        assert_eq!(
            classify(
                "GET",
                &format!("/api/files/{FILE}"),
                Some("foo=1&metadata=1")
            ),
            Class::Forward
        );
        assert_eq!(
            classify("POST", &format!("/api/files/{FILE}"), None),
            Class::Forward
        );
    }

    #[test]
    fn inline_preview_and_range_reads_are_not_downloads() {
        let id = Uuid::parse_str(FILE).unwrap();
        let path = format!("/api/files/{FILE}");
        assert_eq!(classify("GET", &path, Some("inline=true")), Class::Forward);
        assert_eq!(
            classify("GET", &path, Some("inline=true&original=true")),
            Class::Forward
        );
        assert_eq!(
            classify("HEAD", &path, Some("original=true&inline=true")),
            Class::Forward
        );
        assert_eq!(
            classify("GET", &path, Some("inline=1")),
            Class::Egress(EgressOp::SingleFile(id))
        );
        assert_eq!(
            classify_read("GET", &path, None, Some("bytes=0-1023")),
            Class::Forward
        );
        assert_eq!(
            classify_read("HEAD", &path, None, Some("bytes=0-0")),
            Class::Forward
        );
        assert_eq!(
            classify_read("GET", &path, None, Some("   ")),
            Class::Egress(EgressOp::SingleFile(id))
        );
        assert_eq!(
            classify_read("POST", "/api/batch/download", None, Some("bytes=0-1")),
            Class::Egress(EgressOp::Batch)
        );
    }

    #[test]
    fn file_collection_routes_are_not_downloads() {
        for path in [
            "/api/files/upload",
            "/api/files/by-hash",
            "/api/files/recent-changes",
            &format!("/api/files/{FILE}/metadata"),
            &format!("/api/files/{FILE}/thumbnail/large"),
            "/api/files/delta/negotiate",
        ] {
            assert_eq!(classify("GET", path, None), Class::Forward, "{path}");
            assert_eq!(classify("POST", path, None), Class::Forward, "{path}");
        }
    }

    #[test]
    fn batch_folder_delta_and_webdav_match_the_real_methods() {
        let folder = Uuid::parse_str(FOLDER).unwrap();
        assert_eq!(
            classify(
                "GET",
                "/api/batch/download",
                Some(&format!("file_ids={FILE}"))
            ),
            Class::Egress(EgressOp::Batch)
        );
        assert_eq!(
            classify("POST", "/api/batch/download", None),
            Class::Egress(EgressOp::Batch)
        );
        assert_eq!(
            classify("GET", &format!("/api/folders/{FOLDER}/download"), None),
            Class::Egress(EgressOp::Folder(folder))
        );
        assert_eq!(
            classify("POST", "/api/files/delta/download", None),
            Class::Egress(EgressOp::OrgUser)
        );
        assert_eq!(
            classify("GET", "/api/files/delta/download", None),
            Class::Forward
        );
        assert_eq!(
            classify("GET", "/webdav/docs/a.txt", None),
            Class::Egress(EgressOp::OrgUser)
        );
        assert_eq!(
            classify("HEAD", "/webdav", None),
            Class::Egress(EgressOp::OrgUser)
        );
        assert_eq!(
            classify("PROPFIND", "/webdav/docs/a.txt", None),
            Class::Forward
        );
        assert_eq!(classify("GET", "/webdav2/docs", None), Class::Forward);
        assert_eq!(
            classify("GET", "/wopi/files/1/contents", None),
            Class::Forward
        );
    }

    #[test]
    fn policy_routes_stay_on_controls() {
        let id = Uuid::parse_str(FILE).unwrap();
        assert_eq!(
            classify("GET", "/api/controls/policy", None),
            Class::Policy(PolicyOp::GetPolicy)
        );
        assert_eq!(
            classify("PUT", "/api/controls/policy", None),
            Class::Policy(PolicyOp::PutPolicy)
        );
        assert_eq!(
            classify("PUT", &format!("/api/controls/users/{FILE}"), None),
            Class::Policy(PolicyOp::PutUser(id))
        );
        assert_eq!(
            classify("DELETE", &format!("/api/controls/users/{FILE}"), None),
            Class::Policy(PolicyOp::DeleteUser(id))
        );
        assert_eq!(
            classify("GET", &format!("/api/controls/files/{FILE}"), None),
            Class::Policy(PolicyOp::GetFile(id))
        );
        assert_eq!(
            classify("PUT", &format!("/api/controls/files/{FILE}"), None),
            Class::Policy(PolicyOp::PutFile(id))
        );
        assert_eq!(
            classify("DELETE", &format!("/api/controls/files/{FILE}"), None),
            Class::Policy(PolicyOp::DeleteFile(id))
        );
        assert_eq!(
            classify("POST", "/api/controls/policy", None),
            Class::Policy(PolicyOp::Reject)
        );
        assert_eq!(
            classify("GET", "/api/controls/users/not-a-uuid", None),
            Class::Policy(PolicyOp::Reject)
        );
    }

    #[test]
    fn batch_query_ids_are_deduped() {
        let id = Uuid::parse_str(FILE).unwrap();
        let ids = query_file_ids(&format!("file_ids={FILE},{FILE}&folder_ids={FOLDER}"));
        assert_eq!(ids, vec![id]);
    }
}
