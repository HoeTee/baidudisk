#!/usr/bin/env python3
"""Re-run the logged-in share checks against the public port.

Reads .foundation/local.env. Writes docs/evidence/share.json.
Does not print passwords, tokens, or extraction codes.
"""

from __future__ import annotations

import json
import pathlib
import secrets
import ssl
import time
import urllib.error
import urllib.parse
import urllib.request

ROOT = pathlib.Path(__file__).resolve().parents[1]
RUNTIME = ROOT / ".foundation"
BASE = "http://127.0.0.1:8086"
TLS = "https://127.0.0.1:8443"
EVIDENCE = ROOT / "docs" / "evidence" / "share.json"


def load_env() -> dict[str, str]:
    vals: dict[str, str] = {}
    for line in (RUNTIME / "local.env").read_text().splitlines():
        if line and not line.startswith("#") and "=" in line:
            key, value = line.split("=", 1)
            vals[key] = value
    return vals


def request(
    method: str,
    path: str,
    token: str | None = None,
    body=None,
    data: bytes | None = None,
    headers=None,
    base: str | None = None,
    context=None,
):
    hdr = {}
    if token:
        hdr["Authorization"] = f"Bearer {token}"
    if headers:
        hdr.update(headers)
    payload = data
    if body is not None:
        payload = json.dumps(body).encode()
        hdr["Content-Type"] = "application/json"
    last = (0, {}, b"")
    for attempt in range(3):
        req = urllib.request.Request((base or BASE) + path, data=payload, headers=hdr, method=method)
        try:
            with urllib.request.urlopen(req, timeout=60, context=context) as resp:
                return resp.status, dict(resp.headers), resp.read()
        except urllib.error.HTTPError as exc:
            body = exc.read()
            last = (exc.code, dict(exc.headers), body)
            if exc.code != 429 or attempt == 2:
                return last
            retry_after = exc.headers.get("Retry-After", "60")
            try:
                wait = int(retry_after)
            except ValueError:
                wait = 60
            time.sleep(min(wait, 90) + 1)
    return last


def header(headers: dict, name: str) -> str:
    for key, value in headers.items():
        if key.lower() == name.lower():
            return value.split(";", 1)[0].strip()
    return ""


def json_body(raw: bytes):
    try:
        return json.loads(raw.decode())
    except (UnicodeDecodeError, json.JSONDecodeError):
        return None


def login(username: str, password: str):
    status, _, raw = request("POST", "/api/auth/login", body={"username": username, "password": password})
    parsed = json_body(raw) or {}
    token = parsed.get("access_token") if status == 200 else None
    return status, token


def ensure_user(admin_token: str, username: str, password: str, email: str) -> str | None:
    status, token = login(username, password)
    if status == 200 and token:
        return token
    created, _, _ = request(
        "POST",
        "/api/admin/users",
        token=admin_token,
        body={"username": username, "email": email, "password": password, "role": "user"},
    )
    if created not in (200, 201):
        return None
    status, token = login(username, password)
    if status == 200:
        return token
    return None


def personal_folder(token: str) -> str | None:
    status, _, raw = request("GET", "/api/folders", token=token)
    if status != 200:
        return None
    for folder in json_body(raw) or []:
        if folder.get("name") == "Personal":
            return folder.get("id")
    return None


def upload(token: str, folder_id: str, filename: str, content: bytes):
    boundary = "----sharecheck" + secrets.token_hex(8)
    body = b"".join(
        [
            f'--{boundary}\r\nContent-Disposition: form-data; name="folder_id"\r\n\r\n{folder_id}\r\n'.encode(),
            (
                f'--{boundary}\r\nContent-Disposition: form-data; name="file"; filename="{filename}"\r\n'
                "Content-Type: text/plain\r\n\r\n"
            ).encode()
            + content
            + b"\r\n",
            f"--{boundary}--\r\n".encode(),
        ]
    )
    status, _, raw = request(
        "POST",
        "/api/files/upload",
        token=token,
        data=body,
        headers={"Content-Type": f"multipart/form-data; boundary={boundary}"},
    )
    parsed = json_body(raw) or {}
    error_type = parsed.get("error_type") if isinstance(parsed, dict) else None
    if status != 201 or not parsed.get("id"):
        return None, status, error_type
    return parsed["id"], status, None


def create_share(token: str, item_id: str, recipient: str, code: str, expires_at: str | None, item_kind: str = "file"):
    payload = {
        "item_kind": item_kind,
        "item_id": item_id,
        "recipient_username": recipient,
        "code": code,
    }
    if expires_at:
        payload["expires_at"] = expires_at
    status, _, raw = request("POST", "/api/baidudisk/shares", token=token, body=payload)
    parsed = json_body(raw) or {}
    if status != 201 or not parsed.get("id"):
        return None, status, (parsed or {}).get("error_type")
    return parsed["id"], status, None


def content_paths(share_id: str, code: str | None):
    query = ""
    if code is not None:
        query = "?" + urllib.parse.urlencode({"code": code})
    return [
        ("api", f"/api/baidudisk/shares/{share_id}/content{query}"),
        ("page", f"/baidudisk/share/{share_id}/content{query}"),
    ]


def preview_paths(share_id: str, code: str):
    query = "?" + urllib.parse.urlencode({"code": code})
    return [
        ("api", f"/api/baidudisk/shares/{share_id}{query}"),
        ("page", f"/baidudisk/share/{share_id}{query}"),
    ]


def save_path(kind: str, share_id: str):
    if kind == "api":
        return f"/api/baidudisk/shares/{share_id}/save"
    return f"/baidudisk/share/{share_id}/save"


def dash_paths():
    return [
        ("api", "/api/baidudisk/share-dashboard"),
        ("page", "/baidudisk/share-dashboard"),
    ]


def outcome(status: int, headers: dict, raw: bytes, payload: bytes, expect_status: int, expect_error: str | None):
    parsed = json_body(raw) if header(headers, "content-type") == "application/json" or raw[:1] in (b"{", b"[") else None
    error_type = parsed.get("error_type") if isinstance(parsed, dict) else None
    body_is_file = raw == payload
    ok = status == expect_status and not body_is_file
    if expect_error is not None:
        ok = ok and error_type == expect_error
    if expect_status == 200:
        ok = status == 200 and body_is_file
    return {
        "result": "pass" if ok else "fail",
        "http": status,
        "content_type": header(headers, "content-type"),
        "error_type": error_type,
        "body_is_file": body_is_file,
        "body_len": len(raw),
    }


def both(paths, token, payload, expect_status, expect_error):
    found = {}
    for name, path in paths:
        status, headers, raw = request("GET", path, token=token)
        found[name] = outcome(status, headers, raw, payload, expect_status, expect_error)
    return found


def row_for(token: str, share_id: str):
    found = {}
    for name, path in dash_paths():
        status, headers, raw = request("GET", path, token=token)
        parsed = json_body(raw) or {}
        rows = parsed.get("shares") if isinstance(parsed, dict) else None
        match = None
        if isinstance(rows, list):
            match = next((item for item in rows if item.get("id") == share_id), None)
        counts = None
        if isinstance(match, dict):
            counts = {
                "preview": match.get("preview_count"),
                "download": match.get("download_count"),
                "save": match.get("save_count"),
            }
        found[name] = {
            "http": status,
            "content_type": header(headers, "content-type"),
            "seen": match is not None,
            "counts": counts,
        }
    return found


def counts_agree(found) -> bool:
    return found["api"]["counts"] == found["page"]["counts"] and found["api"]["http"] == 200 and found["page"]["http"] == 200


def main() -> int:
    env = load_env()
    report: dict = {
        "base_url": BASE,
        "tls_url": TLS,
        "https_public": "insufficient",
        "cases": {},
    }
    secrets_to_hide: list[str] = [
        env.get("PGPASSWORD", ""),
        env.get("ADMIN_PASSWORD", ""),
        env.get("USER_A_PASSWORD", ""),
        env.get("USER_B_PASSWORD", ""),
        env.get("SHARE_READER_PASSWORD", ""),
        env.get("MINIO_ACCESS_KEY", ""),
        env.get("MINIO_SECRET_KEY", ""),
    ]

    def finish(code: int) -> int:
        text = json.dumps(report, indent=2, ensure_ascii=False) + "\n"
        for secret in secrets_to_hide:
            if secret and secret in text:
                raise SystemExit("refusing to write evidence that contains a secret")
        EVIDENCE.parent.mkdir(parents=True, exist_ok=True)
        EVIDENCE.write_text(text)
        failed = [name for name, case in report["cases"].items() if case_result(case) != "pass"]
        print("share-check wrote", EVIDENCE.relative_to(ROOT))
        for name in report["cases"]:
            print(name, case_result(report["cases"][name]))
        return 1 if failed else code

    ready, _, _ = request("GET", "/ready")
    blocked_status, blocked_headers, blocked_raw = request("POST", "/api/shares", body={"item_type": "file"})
    blocked = outcome(blocked_status, blocked_headers, blocked_raw, b"", 403, "AnonymousShareDisabled")
    report["cases"]["anonymous_share_disabled"] = {"public": blocked}
    tls_status, tls_headers, tls_raw = request(
        "POST",
        "/api/shares",
        body={"item_type": "file"},
        base=TLS,
        context=ssl._create_unverified_context(),
    )
    tls_blocked = outcome(tls_status, tls_headers, tls_raw, b"", 403, "AnonymousShareDisabled")
    report["cases"]["anonymous_share_tls"] = {
        "public": tls_blocked,
        "entry": TLS,
        "scope": "loopback",
        "https_public": "insufficient",
    }
    if ready != 200 or blocked["result"] != "pass" or tls_blocked["result"] != "pass":
        report["stopped"] = {"ready_http": ready, "anonymous_share": blocked["result"]}
        for name in (
            "no_auth_correct_code",
            "recipient_wrong_code",
            "recipient_expired",
            "recipient_revoked",
            "other_user_forbidden",
            "recipient_correct_code",
            "counts",
            "dashboard_visibility",
        ):
            report["cases"][name] = {"result": "not_run"}
        return finish(1)

    admin_status, admin_token = login("foundation-admin", env["ADMIN_PASSWORD"])
    owner = ensure_user(admin_token or "", "user-a", env["USER_A_PASSWORD"], "user-a@example.com")
    recipient = ensure_user(admin_token or "", "user-b", env["USER_B_PASSWORD"], "user-b@example.com")
    other_password = secrets.token_urlsafe(18)
    other_name = "share-other-" + secrets.token_hex(4)
    secrets_to_hide.append(other_password)
    other = None
    if admin_token:
        created, _, _ = request(
            "POST",
            "/api/admin/users",
            token=admin_token,
            body={
                "username": other_name,
                "email": other_name + "@example.com",
                "password": other_password,
                "role": "user",
            },
        )
        if created in (200, 201):
            _, other = login(other_name, other_password)
    if not admin_token or not owner or not recipient or not other or admin_status != 200:
        report["stopped"] = {
            "admin_login_http": admin_status,
            "owner": bool(owner),
            "recipient": bool(recipient),
            "other": bool(other),
        }
        for name in (
            "no_auth_correct_code",
            "recipient_wrong_code",
            "recipient_expired",
            "recipient_revoked",
            "other_user_forbidden",
            "recipient_correct_code",
            "counts",
            "dashboard_visibility",
        ):
            report["cases"][name] = {"result": "not_run"}
        return finish(1)
    secrets_to_hide.extend([admin_token, owner, recipient, other])

    folder = personal_folder(owner)
    payload = b"share-check-" + secrets.token_hex(8).encode()
    file_id = None
    upload_status = None
    upload_error = None
    if folder:
        file_id, upload_status, upload_error = upload(
            owner, folder, "share-check-" + secrets.token_hex(4) + ".txt", payload
        )
    code = secrets.token_urlsafe(12)
    secrets_to_hide.extend([code, payload.decode()])
    if not file_id:
        report["stopped"] = {
            "upload_http": upload_status,
            "upload_error_type": upload_error,
            "folder": bool(folder),
        }
        for name in (
            "no_auth_correct_code",
            "recipient_wrong_code",
            "recipient_expired",
            "recipient_revoked",
            "other_user_forbidden",
            "recipient_correct_code",
            "counts",
            "dashboard_visibility",
        ):
            report["cases"][name] = {"result": "not_run"}
        return finish(1)

    open_id, _, _ = create_share(owner, file_id, "user-b", code, None)
    expired_id, _, _ = create_share(owner, file_id, "user-b", code, "2000-01-01T00:00:00Z")
    revoke_id, _, _ = create_share(owner, file_id, "user-b", code, None)
    save_id, _, _ = create_share(owner, file_id, "user-b", code, None)
    if not open_id or not expired_id or not revoke_id or not save_id:
        report["stopped"] = {
            "open": bool(open_id),
            "expired": bool(expired_id),
            "revoke": bool(revoke_id),
            "save": bool(save_id),
        }
        for name in (
            "no_auth_correct_code",
            "recipient_wrong_code",
            "recipient_expired",
            "recipient_revoked",
            "other_user_forbidden",
            "recipient_correct_code",
            "counts",
            "dashboard_visibility",
        ):
            report["cases"][name] = {"result": "not_run"}
        return finish(1)

    revoke_status, _, revoke_raw = request("POST", f"/api/baidudisk/shares/{revoke_id}/revoke", token=owner)
    revoke_ok = revoke_status == 200 and (json_body(revoke_raw) or {}).get("revoked") is True
    if not revoke_ok:
        report["cases"]["recipient_revoked"] = {"result": "not_run", "revoke_http": revoke_status}
    else:
        report["cases"]["recipient_revoked"] = both(
            content_paths(revoke_id, code), recipient, payload, 403, "Revoked"
        )

    before_wrong = row_for(owner, open_id)
    report["cases"]["no_auth_correct_code"] = both(content_paths(open_id, code), None, payload, 401, "Unauthenticated")
    report["cases"]["recipient_wrong_code"] = both(
        content_paths(open_id, "wrong-code"), recipient, payload, 403, "BadCode"
    )
    after_wrong = row_for(owner, open_id)
    wrong_count_held = counts_agree(before_wrong) and counts_agree(after_wrong) and before_wrong["api"]["counts"]["download"] == after_wrong["api"]["counts"]["download"]
    report["cases"]["recipient_wrong_code"]["download_count_unchanged"] = {
        "result": "pass" if wrong_count_held else "fail",
        "before": before_wrong["api"]["counts"],
        "after": after_wrong["api"]["counts"],
    }
    report["cases"]["recipient_expired"] = both(
        content_paths(expired_id, code), recipient, payload, 403, "Expired"
    )
    report["cases"]["other_user_forbidden"] = both(content_paths(open_id, code), other, payload, 403, "Forbidden")
    report["cases"]["recipient_correct_code"] = both(content_paths(open_id, code), recipient, payload, 200, None)
    direct_status, direct_headers, direct_raw = request("GET", f"/api/files/{file_id}", token=recipient)
    report["cases"]["recipient_direct_file"] = outcome(direct_status, direct_headers, direct_raw, payload, 404, "NotFound")

    folder_payload = b"folder-child-" + secrets.token_hex(4).encode()
    secrets_to_hide.append(folder_payload.decode())
    made_status, _, made_raw = request(
        "POST",
        "/api/folders",
        token=owner,
        body={"name": "share-check-folder-" + secrets.token_hex(2), "parent_id": folder},
    )
    made = json_body(made_raw) or {}
    made_id = made.get("id") if made_status == 201 else None
    child_id = None
    child_status = None
    if made_id:
        child_id, child_status, _ = upload(owner, made_id, "child.txt", folder_payload)
    folder_share = None
    if child_id:
        folder_share, _, _ = create_share(owner, made_id, "user-b", code, None, "folder")
    if not folder_share or not child_id:
        report["cases"]["folder_child"] = {
            "result": "fail",
            "mkdir_http": made_status,
            "upload_http": child_status,
        }
    else:
        query = urllib.parse.urlencode({"code": code, "child_id": child_id})
        folder_paths = [
            ("api", f"/api/baidudisk/shares/{folder_share}/content?{query}"),
            ("page", f"/baidudisk/share/{folder_share}/content?{query}"),
        ]
        report["cases"]["folder_child"] = both(folder_paths, recipient, folder_payload, 200, None)
        child_direct_status, child_direct_headers, child_direct_raw = request(
            "GET", f"/api/files/{child_id}", token=recipient
        )
        report["cases"]["folder_child_direct"] = outcome(
            child_direct_status, child_direct_headers, child_direct_raw, folder_payload, 404, "NotFound"
        )

    denied_preview = {}
    for name, path in preview_paths(open_id, "wrong-code"):
        status, headers, raw = request("GET", path, token=recipient)
        denied_preview[name] = outcome(status, headers, raw, payload, 403, "BadCode")
    after_denied_preview = row_for(owner, open_id)
    preview_baseline = after_wrong["api"]["counts"]["preview"]
    denied_preview_held = (
        counts_agree(after_denied_preview)
        and after_denied_preview["api"]["counts"]["preview"] == preview_baseline
        and denied_preview["api"]["result"] == "pass"
        and denied_preview["page"]["result"] == "pass"
    )

    allowed_preview = {}
    for name, path in preview_paths(open_id, code):
        status, headers, raw = request("GET", path, token=recipient)
        parsed = json_body(raw) or {}
        allowed_preview[name] = {
            "result": "pass" if status == 200 and parsed.get("id") == open_id and raw != payload else "fail",
            "http": status,
            "content_type": header(headers, "content-type"),
            "body_is_file": raw == payload,
        }
    after_preview = row_for(owner, open_id)
    preview_once = (
        counts_agree(after_preview)
        and after_preview["api"]["counts"]["preview"] == preview_baseline + 1
        and allowed_preview["api"]["result"] == "pass"
        and allowed_preview["page"]["result"] == "pass"
    )

    before_download = after_preview["api"]["counts"]["download"]
    two_downloads = both(content_paths(open_id, code), recipient, payload, 200, None)
    after_download = row_for(owner, open_id)
    download_two = (
        counts_agree(after_download)
        and two_downloads["api"]["result"] == "pass"
        and two_downloads["page"]["result"] == "pass"
        and after_download["api"]["counts"]["download"] == before_download + 2
    )
    denied_download = both(content_paths(open_id, "wrong-code"), recipient, payload, 403, "BadCode")
    after_denied_download = row_for(owner, open_id)
    denied_download_held = (
        counts_agree(after_denied_download)
        and denied_download["api"]["result"] == "pass"
        and denied_download["page"]["result"] == "pass"
        and after_denied_download["api"]["counts"]["download"] == after_download["api"]["counts"]["download"]
    )

    def do_save(kind: str, share_id: str):
        status, headers, raw = request(
            "POST",
            save_path(kind, share_id),
            token=recipient,
            body={"code": code, "child_id": None},
        )
        parsed = json_body(raw) or {}
        saved_id = parsed.get("id") if isinstance(parsed, dict) else None
        listed = False
        recipient_folder = personal_folder(recipient)
        if saved_id and recipient_folder:
            list_status, _, list_raw = request(
                "GET",
                "/api/files?folder_id=" + urllib.parse.quote(recipient_folder),
                token=recipient,
            )
            files = json_body(list_raw) if list_status == 200 else []
            listed = isinstance(files, list) and any(item.get("id") == saved_id for item in files if isinstance(item, dict))
        share_counts = row_for(owner, share_id)
        counted = counts_agree(share_counts) and share_counts["api"]["counts"]["save"] == 1
        ok = status == 201 and bool(saved_id) and listed and counted and raw != payload
        return {
            "result": "pass" if ok else "fail",
            "http": status,
            "content_type": header(headers, "content-type"),
            "error_type": parsed.get("error_type") if isinstance(parsed, dict) else None,
            "body_is_file": raw == payload,
            "listed": listed,
            "save_count": share_counts["api"]["counts"]["save"] if share_counts["api"]["counts"] else None,
        }

    report["cases"]["counts"] = {
        "denied_preview": {"result": "pass" if denied_preview_held else "fail", "api": denied_preview["api"], "page": denied_preview["page"]},
        "preview_twice": {"result": "pass" if preview_once else "fail", "api": allowed_preview["api"], "page": allowed_preview["page"], "preview_count": after_preview["api"]["counts"]["preview"]},
        "two_downloads": {"result": "pass" if download_two else "fail", "api": two_downloads["api"], "page": two_downloads["page"], "download_count": after_download["api"]["counts"]["download"]},
        "denied_download": {"result": "pass" if denied_download_held else "fail", "api": denied_download["api"], "page": denied_download["page"]},
        "save": {"page": do_save("page", open_id), "api": do_save("api", save_id)},
    }

    owner_rows = row_for(owner, open_id)
    recipient_rows = row_for(recipient, open_id)
    other_rows = row_for(other, open_id)
    admin_rows = row_for(admin_token, open_id)

    def visible(found, should_see: bool):
        ok = (
            found["api"]["http"] == 200
            and found["page"]["http"] == 200
            and found["api"]["seen"] is should_see
            and found["page"]["seen"] is should_see
        )
        return {"result": "pass" if ok else "fail", "api_seen": found["api"]["seen"], "page_seen": found["page"]["seen"]}

    report["cases"]["dashboard_visibility"] = {
        "owner": visible(owner_rows, True),
        "recipient": visible(recipient_rows, False),
        "other_user": visible(other_rows, False),
        "admin": visible(admin_rows, True),
    }
    return finish(0)


def case_result(case: dict) -> str:
    if case.get("result") in ("pass", "fail", "not_run"):
        return case["result"]
    results = []

    def walk(value):
        if isinstance(value, dict):
            if value.get("result") in ("pass", "fail", "not_run"):
                results.append(value["result"])
            for item in value.values():
                walk(item)

    walk(case)
    if any(item == "fail" for item in results):
        return "fail"
    if any(item == "not_run" for item in results):
        return "not_run"
    if results and all(item == "pass" for item in results):
        return "pass"
    return "not_run"


if __name__ == "__main__":
    raise SystemExit(main())
