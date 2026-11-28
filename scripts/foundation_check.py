#!/usr/bin/env python3
"""Re-run the SPEC chapter 4 checks against a local OxiCloud v0.10.1 stack.

Reads .foundation/local.env. Writes .foundation/check-report.json and
docs/evidence/chapter4.json. Does not print passwords or tokens.
"""

from __future__ import annotations

import hashlib
import json
import os
import pathlib
import re
import secrets
import subprocess
import sys
import urllib.error
import urllib.request

ROOT = pathlib.Path(__file__).resolve().parents[1]
RUNTIME = ROOT / ".foundation"
BASE = "http://127.0.0.1:8086"
OXICLOUD_COMMIT = "bf1b8081289c57c2b9f88eed7c309118efd6c2f5"


def load_env() -> dict[str, str]:
    vals: dict[str, str] = {}
    for line in (RUNTIME / "local.env").read_text().splitlines():
        if line and not line.startswith("#") and "=" in line:
            key, value = line.split("=", 1)
            vals[key] = value
    return vals


def request(method: str, path: str, token: str | None = None, body=None, data: bytes | None = None, headers=None):
    hdr = {"Accept": "application/json"}
    if token:
        hdr["Authorization"] = f"Bearer {token}"
    if headers:
        hdr.update(headers)
    payload = data
    if body is not None:
        payload = json.dumps(body).encode()
        hdr["Content-Type"] = "application/json"
    req = urllib.request.Request(BASE + path, data=payload, headers=hdr, method=method)
    try:
        with urllib.request.urlopen(req, timeout=60) as resp:
            return resp.status, dict(resp.headers), resp.read()
    except urllib.error.HTTPError as exc:
        return exc.code, dict(exc.headers), exc.read()


def header(headers: dict, name: str) -> str:
    for key, value in headers.items():
        if key.lower() == name.lower():
            return value
    return ""


def json_body(raw: bytes):
    if not raw:
        return None
    try:
        return json.loads(raw.decode())
    except json.JSONDecodeError:
        return None


def psql(sql: str, env: dict[str, str]) -> str:
    child_env = os.environ.copy()
    child_env["PGPASSWORD"] = env["PGPASSWORD"]
    proc = subprocess.run(
        ["psql", "-h", "127.0.0.1", "-U", "baidudisk", "-d", "baidudisk", "-v", "ON_ERROR_STOP=1", "-tA", "-c", sql],
        text=True,
        capture_output=True,
        env=child_env,
        check=True,
    )
    return proc.stdout.strip()


def mc(*args: str) -> subprocess.CompletedProcess[str]:
    return subprocess.run(
        [str(RUNTIME / "bin" / "mc"), "--config-dir", str(RUNTIME / "mc"), *args],
        text=True,
        capture_output=True,
        check=True,
    )


def login(username: str, password: str):
    status, _, raw = request("POST", "/api/auth/login", body={"username": username, "password": password})
    parsed = json_body(raw) or {}
    token = parsed.get("access_token") if status == 200 else None
    return status, parsed, token


def personal_folder(token: str) -> str:
    status, _, raw = request("GET", "/api/folders", token=token)
    if status != 200:
        raise SystemExit(f"GET /api/folders returned {status}")
    folders = json_body(raw) or []
    for folder in folders:
        if folder.get("name") == "Personal":
            return folder["id"]
    raise SystemExit("Personal folder was not in GET /api/folders")


def multipart(folder_id: str, filename: str, content: bytes) -> tuple[bytes, str]:
    boundary = "----baidudisk" + secrets.token_hex(8)
    body = b"".join(
        [
            f'--{boundary}\r\nContent-Disposition: form-data; name="folder_id"\r\n\r\n{folder_id}\r\n'.encode(),
            (
                f'--{boundary}\r\nContent-Disposition: form-data; name="file"; filename="{filename}"\r\n'
                f"Content-Type: text/plain\r\n\r\n"
            ).encode()
            + content
            + b"\r\n",
            f"--{boundary}--\r\n".encode(),
        ]
    )
    return body, boundary


def main() -> int:
    env = load_env()
    report: dict = {
        "base_url": BASE,
        "accounts": {"admin": "foundation-admin", "a": "user-a", "b": "user-b"},
        "checks": {},
    }

    def record(name: str, ok: bool, **detail):
        report["checks"][name] = {"result": "pass" if ok else "fail", **detail}
        if not ok:
            report.setdefault("failed", []).append(name)

    status, _, raw = request("GET", "/api/config")
    config = json_body(raw) or {}
    report["api_config_status"] = status
    report["oxicloud_version"] = config.get("version")
    record("config_version", status == 200 and config.get("version") == "0.10.1", http=status, version=config.get("version"))

    log_text = (RUNTIME / "oxicloud.log").read_text(errors="replace") if (RUNTIME / "oxicloud.log").exists() else ""
    commit_ok = OXICLOUD_COMMIT in log_text and "OxiCloud v0.10.1" in log_text
    report["oxicloud_commit"] = OXICLOUD_COMMIT if commit_ok else None
    record("binary_log_identity", commit_ok)

    page_status, _, page = request("GET", "/")
    page_text = page.decode("utf-8", "replace")
    has_marker = 'data-baidudisk-ui="astryx"' in page_text
    has_svelte = "/_app/immutable" in page_text or "data-sveltekit" in page_text
    report["web"] = {"http": page_status, "astryx_marker": has_marker, "sveltekit_marker": has_svelte}
    record("astryx_shell", page_status == 200 and has_marker and not has_svelte, http=page_status)

    if config.get("initialized") is False:
        setup_status, _, setup_raw = request(
            "POST",
            "/api/setup",
            body={
                "username": "foundation-admin",
                "email": "foundation-admin@example.com",
                "password": env["ADMIN_PASSWORD"],
            },
        )
        record("setup_admin", setup_status == 201, http=setup_status, body=json_body(setup_raw) if setup_status >= 400 else {"created": True})
    else:
        record("setup_admin", True, http=None, note="already initialized")

    admin_status, _, admin_token = login("foundation-admin", env["ADMIN_PASSWORD"])
    record("admin_login", admin_status == 200 and bool(admin_token), http=admin_status)

    for username, password, email in (
        ("user-a", env["USER_A_PASSWORD"], "user-a@example.com"),
        ("user-b", env["USER_B_PASSWORD"], "user-b@example.com"),
    ):
        user_status, _, user_token = login(username, password)
        if user_status != 200:
            create_status, _, create_raw = request(
                "POST",
                "/api/admin/users",
                token=admin_token,
                body={"username": username, "email": email, "password": password, "role": "user"},
            )
            record(f"create_{username}", create_status == 201, http=create_status, error=json_body(create_raw) if create_status >= 400 else None)
        else:
            record(f"create_{username}", True, http=200, note="login already works")

    bad_pw, bad_pw_body, bad_pw_token = login("user-a", "wrong-password-value")
    record(
        "reject_bad_password",
        bad_pw == 403 and bad_pw_body.get("error_type") == "AccessDenied" and not bad_pw_token,
        http=bad_pw,
        error_type=bad_pw_body.get("error_type"),
    )
    bad_user, bad_user_body, bad_user_token = login("no-such-user", "wrong-password-value")
    record(
        "reject_unknown_user",
        bad_user == 403 and bad_user_body.get("error_type") == "AccessDenied" and not bad_user_token,
        http=bad_user,
        error_type=bad_user_body.get("error_type"),
        same_error_type_as_bad_password=bad_user_body.get("error_type") == bad_pw_body.get("error_type"),
    )

    a_status, a_body, a_token = login("user-a", env["USER_A_PASSWORD"])
    b_status, b_body, b_token = login("user-b", env["USER_B_PASSWORD"])
    record("login_a", a_status == 200 and a_body.get("user", {}).get("full", {}).get("user", {}).get("username") == "user-a", http=a_status)
    record("login_b", b_status == 200 and b_body.get("user", {}).get("full", {}).get("user", {}).get("username") == "user-b", http=b_status)
    b_id = b_body.get("user", {}).get("full", {}).get("user", {}).get("id")

    me_status, _, me_raw = request("GET", "/api/auth/me")
    record("me_without_token", me_status == 401, http=me_status, error_type=(json_body(me_raw) or {}).get("error_type"))
    me_b_status, _, me_b_raw = request("GET", "/api/auth/me", token=b_token)
    me_b = json_body(me_b_raw) or {}
    record(
        "me_as_b",
        me_b_status == 200 and me_b.get("full", {}).get("user", {}).get("username") == "user-b",
        http=me_b_status,
    )

    admin_as_b, _, admin_as_b_raw = request(
        "POST",
        "/api/admin/users",
        token=b_token,
        body={"username": "should-not-create", "password": "not-a-real-password", "role": "user"},
    )
    record("admin_create_as_user_b", admin_as_b == 403, http=admin_as_b, error_type=(json_body(admin_as_b_raw) or {}).get("error_type"))
    admin_anon, _, admin_anon_raw = request(
        "POST",
        "/api/admin/users",
        body={"username": "should-not-create", "password": "not-a-real-password", "role": "user"},
    )
    record("admin_create_anonymous", admin_anon == 401, http=admin_anon, error_type=(json_body(admin_anon_raw) or {}).get("error_type"))

    folder_b = personal_folder(b_token)
    folder_a = personal_folder(a_token)
    missing_folder, _, missing_raw = request("GET", "/api/files", token=b_token)
    record("files_list_requires_folder", missing_folder == 400, http=missing_folder, error_type=(json_body(missing_raw) or {}).get("error_type"))

    anon_list, _, anon_list_raw = request("GET", f"/api/files?folder_id={folder_b}")
    record(
        "anonymous_list_private_folder",
        anon_list == 401 and b"baidudisk-foundation" not in anon_list_raw,
        http=anon_list,
        error_type=(json_body(anon_list_raw) or {}).get("error_type"),
        body_len=len(anon_list_raw),
    )

    before = set(mc("ls", "--recursive", "foundation/baidudisk-test").stdout.splitlines())
    content = ("baidudisk-foundation\n" + secrets.token_hex(8) + "\n").encode()
    filename = "foundation-small.txt"
    body, boundary = multipart(folder_b, filename, content)
    up_status, _, up_raw = request(
        "POST",
        "/api/files/upload",
        token=b_token,
        data=body,
        headers={"Content-Type": f"multipart/form-data; boundary={boundary}"},
    )
    uploaded = json_body(up_raw) or {}
    file_id = uploaded.get("id")
    content_hash = uploaded.get("content_hash")
    record(
        "upload_as_b",
        up_status == 201 and uploaded.get("created_by") == b_id and uploaded.get("name") == filename,
        http=up_status,
        size=uploaded.get("size"),
        created_by_matches=uploaded.get("created_by") == b_id,
    )

    after_lines = mc("ls", "--recursive", "foundation/baidudisk-test").stdout.splitlines()
    new_lines = [line for line in after_lines if line not in before]
    hash_in_key = bool(content_hash) and any(content_hash in line for line in new_lines)
    object_has_bytes = False
    object_key = None
    if content_hash:
        for line in new_lines:
            if content_hash in line:
                object_key = line.split()[-1]
                break
        if object_key:
            blob = subprocess.run(
                [str(RUNTIME / "bin" / "mc"), "--config-dir", str(RUNTIME / "mc"), "cat", f"foundation/baidudisk-test/{object_key}"],
                capture_output=True,
                check=True,
            ).stdout
            object_has_bytes = content in blob
    record(
        "object_in_minio",
        hash_in_key and object_has_bytes,
        new_object_count=len(new_lines),
        object_key=object_key,
        content_hash=content_hash,
        plaintext_inside_object=object_has_bytes,
    )
    report["remote_domain_rerun"] = {
        "result": "not_run",
        "reason": "This environment has no deployment domain and no second client network.",
    }

    dl_status, dl_headers, dl_raw = request("GET", f"/api/files/{file_id}", token=b_token)
    record(
        "download_as_b",
        dl_status == 200 and dl_raw == content,
        http=dl_status,
        sha256=hashlib.sha256(dl_raw).hexdigest() if dl_status == 200 else None,
        content_type=header(dl_headers, "content-type"),
    )

    if not file_id or not re.fullmatch(r"[0-9a-fA-F-]{36}", file_id):
        record("db_owner_is_b", False, row=None, note="upload did not return a file id")
        file_id = "00000000-0000-0000-0000-000000000000"
    owner = psql(
        "SELECT u.username || ' ' || (d.default_for_user = f.created_by)::text "
        "FROM storage.files f "
        "JOIN auth.users u ON u.id = f.created_by "
        "JOIN storage.drives d ON d.id = f.drive_id "
        f"WHERE f.id = '{file_id}'",
        env,
    )
    record("db_owner_is_b", owner == "user-b true", row=owner)

    list_a_status, _, list_a_raw = request("GET", f"/api/files?folder_id={folder_a}", token=a_token)
    names_a = [item.get("name") for item in (json_body(list_a_raw) or [])] if list_a_status == 200 else []
    list_b_folder, _, list_b_folder_raw = request("GET", f"/api/files?folder_id={folder_b}", token=a_token)
    record("a_does_not_see_b_file", list_a_status == 200 and filename not in names_a, http=list_a_status, names=names_a)
    record(
        "a_cannot_list_b_folder",
        list_b_folder == 404 and filename.encode() not in list_b_folder_raw,
        http=list_b_folder,
        error_type=(json_body(list_b_folder_raw) or {}).get("error_type"),
    )
    steal_status, steal_headers, steal_raw = request("GET", f"/api/files/{file_id}", token=a_token)
    record(
        "a_download_rejected",
        steal_status == 404 and steal_raw != content and header(steal_headers, "content-type").startswith("application/json"),
        http=steal_status,
        content_type=header(steal_headers, "content-type"),
        error_type=(json_body(steal_raw) or {}).get("error_type"),
        body_equals_file=steal_raw == content,
    )
    anon_dl, _, anon_dl_raw = request("GET", f"/api/files/{file_id}")
    record(
        "anonymous_download_rejected",
        anon_dl == 401 and anon_dl_raw != content,
        http=anon_dl,
        error_type=(json_body(anon_dl_raw) or {}).get("error_type"),
        body_equals_file=anon_dl_raw == content,
    )

    report["file_id"] = file_id
    report["filename"] = filename
    report["content_sha256"] = hashlib.sha256(content).hexdigest()
    (RUNTIME / "restart-file-id").write_text(file_id or "")
    (RUNTIME / "restart-content").write_bytes(content)
    (RUNTIME / "check-report-partial.json").write_text(json.dumps(report, indent=2) + "\n")
    failed = report.get("failed") or []
    print(json.dumps({"phase": "before_restart", "failed": failed, "file_id": file_id}, indent=2))
    return 1 if failed else 0


if __name__ == "__main__":
    sys.exit(main())
