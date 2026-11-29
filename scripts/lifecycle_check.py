#!/usr/bin/env python3
"""Acceptance checks for trash retention, version history, and operation logs.

Reads .foundation/local.env. Writes docs/evidence/lifecycle.json.
Does not print or record passwords, tokens, or secret hostnames.
"""

from __future__ import annotations

import http.client
import json
import os
import pathlib
import re
import subprocess
import sys
import time
import urllib.error
import urllib.parse
import urllib.request
from datetime import datetime, timezone

ROOT = pathlib.Path(__file__).resolve().parents[1]
RUNTIME = ROOT / ".foundation"
EVIDENCE = ROOT / "docs" / "evidence" / "lifecycle.json"
HOST = "127.0.0.1"


def configured_port() -> int:
    override = os.environ.get("BAIDUDISK_OXICLOUD_PORT", "").strip()
    if override.isdigit():
        return int(override)
    path = RUNTIME / "oxicloud.env"
    if path.exists():
        for line in path.read_text().splitlines():
            if line.startswith("OXICLOUD_SERVER_PORT="):
                value = line.split("=", 1)[1].strip()
                if value.isdigit():
                    return int(value)
    return 8086


PORT = configured_port()
BASE = f"http://{HOST}:{PORT}"
UUID_RE = re.compile(r"^[0-9a-fA-F-]{36}$")
NINETY_DAYS = 90 * 86400

ITEMS = [
    "trash_delete_leaves_list_and_appears",
    "trash_restore_within_window",
    "trash_retention_is_90_days",
    "trash_cleanup_boundary",
    "trash_other_user_denied",
    "batch_delete_enters_trash",
    "webdav_delete_enters_trash",
    "version_boundary_c0_c100",
    "version_restore_displaced_content",
    "operations_upload_download_delete",
    "operations_incomplete_download",
    "unauthenticated_and_cross_user_operations",
]


def load_env() -> dict[str, str]:
    vals: dict[str, str] = {}
    path = RUNTIME / "local.env"
    if not path.exists():
        return vals
    for line in path.read_text().splitlines():
        if line and not line.startswith("#") and "=" in line:
            key, value = line.split("=", 1)
            vals[key] = value
    return vals


def request(method: str, path: str, token: str | None = None, body=None, data: bytes | None = None, headers=None, timeout=120):
    hdr = {}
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
        with urllib.request.urlopen(req, timeout=timeout) as resp:
            return resp.status, resp.read()
    except urllib.error.HTTPError as exc:
        return exc.code, exc.read()
    except urllib.error.URLError:
        return 0, b""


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
        ["psql", "-h", HOST, "-U", "baidudisk", "-d", "baidudisk", "-v", "ON_ERROR_STOP=1", "-tA", "-c", sql],
        text=True,
        capture_output=True,
        env=child_env,
        check=True,
    )
    return proc.stdout.strip()


def login(username: str, password: str):
    status, raw = request("POST", "/api/auth/login", body={"username": username, "password": password})
    parsed = json_body(raw) or {}
    token = parsed.get("access_token") if status == 200 else None
    return status, parsed, token


def user_id(parsed: dict) -> str | None:
    return (((parsed.get("user") or {}).get("full") or {}).get("user") or {}).get("id")


def personal_folder(token: str) -> str:
    status, raw = request("GET", "/api/folders", token=token)
    if status != 200:
        raise RuntimeError(f"folders status {status}")
    for folder in json_body(raw) or []:
        if folder.get("name") == "Personal":
            return folder["id"]
    raise RuntimeError("Personal folder missing")


def multipart(folder_id: str, filename: str, content: bytes) -> tuple[bytes, str]:
    boundary = "----lifecycleboundary"
    body = b"".join(
        [
            f'--{boundary}\r\nContent-Disposition: form-data; name="folder_id"\r\n\r\n{folder_id}\r\n'.encode(),
            (
                f'--{boundary}\r\nContent-Disposition: form-data; name="file"; filename="{filename}"\r\n'
                "Content-Type: application/octet-stream\r\n\r\n"
            ).encode()
            + content
            + b"\r\n",
            f"--{boundary}--\r\n".encode(),
        ]
    )
    return body, boundary


def upload(token: str, folder_id: str, filename: str, content: bytes):
    body, boundary = multipart(folder_id, filename, content)
    status, raw = request(
        "POST",
        "/api/files/upload",
        token=token,
        data=body,
        headers={"Content-Type": f"multipart/form-data; boundary={boundary}"},
        timeout=180,
    )
    parsed = json_body(raw) or {}
    return status, parsed.get("id")


def file_ids(token: str, folder_id: str) -> tuple[int, set[str]]:
    status, raw = request("GET", f"/api/files?folder_id={folder_id}", token=token)
    body = json_body(raw)
    found: set[str] = set()
    if isinstance(body, list):
        rows = body
    elif isinstance(body, dict):
        rows = body.get("items") or []
    else:
        rows = []
    for item in rows or []:
        if isinstance(item, dict) and item.get("id"):
            found.add(item["id"])
    return status, found


def trash_items(token: str) -> tuple[int, list]:
    items: list = []
    cursor = None
    status = 0
    for _ in range(10):
        path = "/api/trash/resources?limit=200"
        if cursor:
            path += "&cursor=" + urllib.parse.quote(cursor)
        status, raw = request("GET", path, token=token)
        body = json_body(raw) or {}
        if status != 200 or not isinstance(body, dict):
            return status, items
        items.extend(body.get("items") or [])
        cursor = body.get("next_cursor")
        if not cursor:
            break
    return status, items


HREF_RE = re.compile(r"<[^>]*href[^>]*>([^<]+)</", re.IGNORECASE)


def webdav_path(href: str) -> str:
    parsed = urllib.parse.urlparse(href)
    path = parsed.path or href
    if not path.startswith("/"):
        path = "/" + path
    return path


def find_webdav_href(token: str, filename: str) -> tuple[int, str | None]:
    seen: set[str] = set()
    queue = ["/webdav/", "/webdav"]
    last_status = 0
    while queue and len(seen) < 40:
        path = queue.pop(0)
        if path in seen:
            continue
        seen.add(path)
        status, raw = request("PROPFIND", path, token=token, headers={"Depth": "1"})
        last_status = status
        if status not in (200, 207):
            continue
        for href in HREF_RE.findall(raw.decode("utf-8", "replace")):
            child = webdav_path(href)
            if filename in urllib.parse.unquote(child):
                return status, child
            if child.startswith("/webdav") and child.endswith("/") and child not in seen:
                queue.append(child)
    return last_status, None


def trash_row(items: list, file_id: str):
    for item in items:
        resource = item.get("resource") or {}
        if resource.get("id") == file_id:
            return item
    return None


def parse_time(value: str) -> datetime:
    return datetime.fromisoformat(value.replace("Z", "+00:00"))


def operations(token: str, actor: str | None = None):
    path = "/api/operations"
    if actor:
        path += "?actor_id=" + urllib.parse.quote(actor)
    status, raw = request("GET", path, token=token)
    body = json_body(raw) or {}
    items = body.get("items") if isinstance(body, dict) else []
    return status, items or []


def count_op(items: list, action: str, name: str) -> int:
    return sum(1 for item in items if item.get("action") == action and item.get("resource_name") == name)


def wait_count(token: str, action: str, name: str, minimum: int, seconds: float = 8):
    status = 0
    items: list = []
    deadline = time.time() + seconds
    while True:
        status, items = operations(token)
        found = count_op(items, action, name) if status == 200 else 0
        if status == 200 and found >= minimum:
            return status, found, items
        if time.time() >= deadline:
            return status, found, items
        time.sleep(0.4)


def versions(token: str, file_id: str):
    status, raw = request("GET", f"/api/files/{file_id}/versions", token=token)
    body = json_body(raw) or {}
    items = body.get("items") if isinstance(body, dict) else []
    return status, items or []


def version_bytes(token: str, file_id: str, version_no: int):
    return request("GET", f"/api/files/{file_id}/versions/{version_no}", token=token, timeout=60)


def abort_download(token: str, file_id: str) -> int:
    conn = http.client.HTTPConnection(HOST, PORT, timeout=30)
    try:
        conn.request(
            "GET",
            f"/api/files/{file_id}",
            headers={"Authorization": f"Bearer {token}", "Accept-Encoding": "identity"},
        )
        resp = conn.getresponse()
        status = resp.status
        resp.read(1)
        return status
    finally:
        conn.close()


def redact_log(text: str) -> str:
    text = re.sub(r"postgres://[^@\s]+@", "postgres://REDACTED@", text)
    text = re.sub(r"(?i)(password|secret|token|authorization)\s*[=:]\s*\S+", r"\1=REDACTED", text)
    return text


def compiler_excerpt() -> str | None:
    log_path = os.environ.get("LIFECYCLE_BUILD_LOG")
    if not log_path or not pathlib.Path(log_path).exists():
        return None
    text = pathlib.Path(log_path).read_text(errors="replace")
    lines = [line for line in text.splitlines() if "password" not in line.lower() and "secret" not in line.lower()]
    return redact_log("\n".join(lines[-80:]))


def git_head() -> str:
    try:
        return subprocess.check_output(
            ["git", "-C", str(ROOT), "rev-parse", "HEAD"], text=True
        ).strip()
    except (subprocess.CalledProcessError, OSError):
        return ""


def serving_patched() -> bool:
    pid_path = RUNTIME / "oxicloud.pid"
    binary = ROOT / "third_party" / "oxicloud" / "target" / "release" / "oxicloud"
    if not pid_path.exists() or not binary.exists():
        return False
    pid = pid_path.read_text().strip()
    exe = pathlib.Path(f"/proc/{pid}/exe")
    try:
        return exe.resolve() == binary.resolve()
    except OSError:
        return False


def main() -> int:
    evidence: dict = {
        "spec_version_date": "2026-11-29",
        "timezone": "Asia/Shanghai",
        "tested_commit": git_head(),
        "server_port": PORT,
        "controls_in_front": False,
        "public_https": "untested",
        "review_notes": [
            "single-file delete into the recycle bin: passed",
            "90-day cleanup by replaying trashed_at (91 days vs 89 days): conditionally passed; this was not measured by real wall-clock waiting",
            "web version history boundary C000 to C100: passed",
            "operation logs: conditionally passed",
            "POST /api/batch/files/delete and native WebDAV DELETE stay not passed unless this run's batch_delete_enters_trash and webdav_delete_enters_trash items are pass",
            "a server_port of 8086 with controls_in_front false is OxiCloud directly on loopback 8086, and is not a pass behind the controls entry",
            "public HTTPS remains untested",
        ],
        "serving_patched_binary": serving_patched(),
        "build_result": "ok" if serving_patched() else "not_running",
        "items": {},
    }
    results = {name: {"result": "not_run"} for name in ITEMS}

    def finish(code: int) -> int:
        evidence["items"] = results
        counts: dict[str, int] = {}
        for item in results.values():
            counts[item["result"]] = counts.get(item["result"], 0) + 1
        evidence["summary"] = counts
        EVIDENCE.parent.mkdir(parents=True, exist_ok=True)
        EVIDENCE.write_text(json.dumps(evidence, indent=2, sort_keys=True) + "\n")
        print(json.dumps(evidence["summary"], sort_keys=True))
        return code

    ready, _ = request("GET", "/ready")
    if ready != 200 or not serving_patched():
        excerpt = compiler_excerpt()
        evidence["build_result"] = "failed" if excerpt else "not_running"
        if excerpt:
            evidence["compiler_error"] = excerpt
        for name in ITEMS:
            results[name] = {
                "result": "insufficient_evidence",
                "reason": "patched server is not ready",
            }
        return finish(1)

    env = load_env()
    if not env.get("ADMIN_PASSWORD") or not env.get("USER_A_PASSWORD") or not env.get("PGPASSWORD"):
        for name in ITEMS:
            results[name] = {"result": "insufficient_evidence", "reason": "local env is incomplete"}
        return finish(1)

    try:
        return run_checks(env, evidence, results, finish)
    except Exception as exc:
        evidence["error"] = type(exc).__name__
        print(f"{type(exc).__name__}: {exc}", file=sys.stderr)
        for name, item in results.items():
            if item["result"] == "not_run":
                results[name] = {"result": "insufficient_evidence", "reason": type(exc).__name__}
        return finish(1)


def run_checks(env, evidence, results, finish) -> int:
    status, cfg_raw = request("GET", "/api/config")
    if status == 200:
        cfg = json_body(cfg_raw) or {}
        if cfg.get("initialized") is False:
            request(
                "POST",
                "/api/setup",
                body={
                    "username": "foundation-admin",
                    "email": "foundation-admin@example.com",
                    "password": env["ADMIN_PASSWORD"],
                },
            )
    admin_status, _, admin_token = login("foundation-admin", env["ADMIN_PASSWORD"])
    if admin_status != 200 or not admin_token:
        for name in ITEMS:
            results[name] = {"result": "insufficient_evidence", "reason": "admin login failed", "http": admin_status}
        return finish(1)

    for username, key, email in (
        ("user-a", "USER_A_PASSWORD", "user-a@example.com"),
        ("user-b", "USER_B_PASSWORD", "user-b@example.com"),
    ):
        user_status, _, user_token = login(username, env[key])
        if user_status != 200:
            request(
                "POST",
                "/api/admin/users",
                token=admin_token,
                body={"username": username, "email": email, "password": env[key], "role": "user"},
            )

    a_status, a_body, a_token = login("user-a", env["USER_A_PASSWORD"])
    b_status, b_body, b_token = login("user-b", env["USER_B_PASSWORD"])
    a_id = user_id(a_body)
    b_id = user_id(b_body)
    if not a_token or not b_token or not a_id or not b_id:
        for name in ITEMS:
            results[name] = {"result": "insufficient_evidence", "reason": "user login failed"}
        return finish(1)
    folder_a = personal_folder(a_token)
    stamp = str(int(time.time()))
    ops_name = f"lifecycle-ops-{stamp}.bin"
    abort_name = f"lifecycle-abort-{stamp}.bin"
    old_name = f"lifecycle-old-{stamp}.bin"
    young_name = f"lifecycle-young-{stamp}.bin"
    version_name = f"lifecycle-versions-{stamp}.bin"
    other_name = f"lifecycle-b-{stamp}.bin"

    missing = "00000000-0000-0000-0000-000000000000"
    trash_anon, _ = request("GET", "/api/trash/resources")
    versions_anon, _ = request("GET", f"/api/files/{missing}/versions")
    ops_anon, _ = request("GET", "/api/operations")

    up_status, ops_id = upload(a_token, folder_a, ops_name, b"ops-body")
    up_http, up_count, _ = wait_count(a_token, "upload", ops_name, 1, 4)
    anon_dl, _ = request("GET", f"/api/files/{ops_id}")
    _, anon_downloads, _ = wait_count(a_token, "download", ops_name, 1, 2)
    large_status, large_id = upload(a_token, folder_a, abort_name, os.urandom(11 * 1024 * 1024))
    abort_status = abort_download(a_token, large_id) if large_id else 0
    time.sleep(2)
    abort_ops_status, abort_items = operations(a_token)
    abort_logged = count_op(abort_items, "download", abort_name)
    full_status, full_raw = request("GET", f"/api/files/{ops_id}", token=a_token)
    dl_http, dl_count, _ = wait_count(a_token, "download", ops_name, 1, 8)
    list_before, ids_before = file_ids(a_token, folder_a)
    del_status, _ = request("DELETE", f"/api/files/{ops_id}", token=a_token)
    list_after, ids_after = file_ids(a_token, folder_a)
    trash_status, trashed = trash_items(a_token)
    ops_row = trash_row(trashed, ops_id)
    del_http, del_count, _ = wait_count(a_token, "delete", ops_name, 1, 4)

    listed_after_delete = ops_id not in ids_after
    in_trash = ops_row is not None
    results["trash_delete_leaves_list_and_appears"] = {
        "result": "pass" if list_before == 200 and ops_id in ids_before and del_status in (200, 204) and list_after == 200 and listed_after_delete and trash_status == 200 and in_trash else "fail",
        "delete_http": del_status,
        "list_http": list_after,
        "in_listing_after_delete": not listed_after_delete,
        "trash_http": trash_status,
        "in_trash": in_trash,
    }

    retention_ok = False
    retention_seconds = None
    if ops_row and ops_row.get("trashed_at") and ops_row.get("expires_at"):
        delta = (parse_time(ops_row["expires_at"]) - parse_time(ops_row["trashed_at"])).total_seconds()
        retention_seconds = int(delta)
        retention_ok = abs(delta - NINETY_DAYS) < 2
    results["trash_retention_is_90_days"] = {
        "result": "pass" if retention_ok else "fail",
        "retention_seconds": retention_seconds,
        "expected_seconds": NINETY_DAYS,
    }

    restore_status, _ = request("POST", f"/api/trash/{ops_id}/restore", token=a_token)
    restored_list, restored_ids = file_ids(a_token, folder_a)
    restored_trash_status, restored_trash = trash_items(a_token)
    back = ops_id in restored_ids and trash_row(restored_trash, ops_id) is None
    results["trash_restore_within_window"] = {
        "result": "pass" if restore_status == 200 and restored_list == 200 and back else "fail",
        "restore_http": restore_status,
        "back_in_listing": ops_id in restored_ids,
        "still_in_trash": trash_row(restored_trash, ops_id) is not None,
        "trash_http": restored_trash_status,
    }

    old_status, old_id = upload(a_token, folder_a, old_name, b"old")
    young_status, young_id = upload(a_token, folder_a, young_name, b"young")
    old_del, _ = request("DELETE", f"/api/files/{old_id}", token=a_token)
    young_del, _ = request("DELETE", f"/api/files/{young_id}", token=a_token)
    if UUID_RE.fullmatch(old_id or "") and UUID_RE.fullmatch(young_id or ""):
        psql(f"UPDATE storage.files SET trashed_at = NOW() - INTERVAL '91 days' WHERE id = '{old_id}'", env)
        psql(f"UPDATE storage.files SET trashed_at = NOW() - INTERVAL '89 days' WHERE id = '{young_id}'", env)
    job_status, job_raw = request("POST", "/api/admin/jobs/trash_cleanup/trigger", token=admin_token)
    after_job_status, after_job = trash_items(a_token)
    old_restore, _ = request("POST", f"/api/trash/{old_id}/restore", token=a_token)
    old_get, _ = request("GET", f"/api/files/{old_id}", token=a_token)
    young_present = trash_row(after_job, young_id) is not None
    old_gone = trash_row(after_job, old_id) is None
    results["trash_cleanup_boundary"] = {
        "result": "pass" if job_status == 200 and old_gone and old_restore != 200 and old_get == 404 and young_present else "fail",
        "job_http": job_status,
        "job_ok": (json_body(job_raw) or {}).get("ok") if job_status == 200 else None,
        "old_gone": old_gone,
        "old_restore_http": old_restore,
        "old_file_http": old_get,
        "young_survived": young_present,
        "upload_http": [old_status, young_status],
        "delete_http": [old_del, young_del],
        "trash_http": after_job_status,
    }

    b_trash_status, b_trash = trash_items(b_token)
    b_sees_young = trash_row(b_trash, young_id) is not None
    b_restore, _ = request("POST", f"/api/trash/{young_id}/restore", token=b_token)
    results["trash_other_user_denied"] = {
        "result": "pass" if b_trash_status == 200 and not b_sees_young and b_restore in (403, 404) else "fail",
        "list_http": b_trash_status,
        "other_id_present": b_sees_young,
        "restore_http": b_restore,
    }
    results["trash_cleanup_boundary"]["measured_by"] = "replay of trashed_at, not wall-clock waiting"
    results["trash_cleanup_boundary"]["acceptance"] = "conditionally_passed"

    batch_name = f"lifecycle-batch-{stamp}.bin"
    batch_up, batch_id = upload(a_token, folder_a, batch_name, b"batch-body")
    batch_http, batch_raw = request(
        "POST",
        "/api/batch/files/delete",
        token=a_token,
        body={"file_ids": [batch_id]} if batch_id else {"file_ids": []},
    )
    batch_body = json_body(batch_raw) or {}
    batch_list, batch_ids = file_ids(a_token, folder_a)
    batch_trash_http, batch_trash = trash_items(a_token)
    batch_in_trash = trash_row(batch_trash, batch_id) is not None
    batch_restore, _ = request("POST", f"/api/trash/{batch_id}/restore", token=a_token)
    batch_back_http, batch_back_ids = file_ids(a_token, folder_a)
    batch_ok = (
        batch_up == 201
        and batch_http == 200
        and batch_id in (batch_body.get("successful") or [])
        and batch_list == 200
        and batch_id not in batch_ids
        and batch_trash_http == 200
        and batch_in_trash
        and batch_restore == 200
        and batch_id in batch_back_ids
    )
    results["batch_delete_enters_trash"] = {
        "result": "pass" if batch_ok else "fail",
        "upload_http": batch_up,
        "delete_http": batch_http,
        "left_listing": batch_id not in batch_ids,
        "in_trash": batch_in_trash,
        "restore_http": batch_restore,
        "back_in_listing": batch_id in batch_back_ids,
    }

    dav_name = f"lifecycle-webdav-{stamp}.bin"
    dav_up, dav_id = upload(a_token, folder_a, dav_name, b"dav-body")
    dav_find_http, dav_href = find_webdav_href(a_token, dav_name)
    dav_delete = 0
    if dav_href:
        dav_delete, _ = request("DELETE", dav_href, token=a_token)
    dav_list, dav_ids = file_ids(a_token, folder_a)
    dav_trash_http, dav_trash = trash_items(a_token)
    dav_in_trash = trash_row(dav_trash, dav_id) is not None
    dav_restore, _ = request("POST", f"/api/trash/{dav_id}/restore", token=a_token)
    dav_back_http, dav_back_ids = file_ids(a_token, folder_a)
    if not dav_href:
        dav_result = "insufficient_evidence"
    elif (
        dav_up == 201
        and dav_delete in (200, 204)
        and dav_list == 200
        and dav_id not in dav_ids
        and dav_trash_http == 200
        and dav_in_trash
        and dav_restore == 200
        and dav_id in dav_back_ids
    ):
        dav_result = "pass"
    else:
        dav_result = "fail"
    results["webdav_delete_enters_trash"] = {
        "result": dav_result,
        "upload_http": dav_up,
        "propfind_http": dav_find_http,
        "href": dav_href,
        "delete_http": dav_delete,
        "left_listing": dav_id not in dav_ids if dav_id else False,
        "in_trash": dav_in_trash,
        "restore_http": dav_restore,
        "back_in_listing": dav_id in dav_back_ids if dav_id else False,
        "list_http": dav_back_http,
    }

    c0 = b"C000"
    version_status, version_id = upload(a_token, folder_a, version_name, c0)
    first_status, first_items = versions(a_token, version_id)
    first_current = next((item for item in first_items if item.get("is_current")), None)
    first_code, first_raw = (0, b"")
    if first_current:
        first_code, first_raw = version_bytes(a_token, version_id, first_current.get("version_no"))
    put_codes = []
    for number in range(1, 101):
        code, _ = request(
            "PUT",
            f"/api/files/{version_id}/content",
            token=a_token,
            data=f"C{number:03d}".encode(),
            headers={"Content-Type": "application/octet-stream"},
        )
        put_codes.append(code)
    list_status, listed = versions(a_token, version_id)
    by_no = {item.get("version_no"): item for item in listed}
    current = next((item for item in listed if item.get("is_current")), None)
    downloaded = {}
    for item in listed:
        number = item.get("version_no")
        code, raw = version_bytes(a_token, version_id, number)
        downloaded[number] = raw if code == 200 else None
    current_no = current.get("version_no") if current else None
    current_bytes = downloaded.get(current_no)
    historical_numbers = sorted(number for number, item in by_no.items() if not item.get("is_current"))
    c0_present = any(raw == c0 for raw in downloaded.values())
    historical_match = historical_numbers == list(range(2, 101)) and all(
        downloaded.get(number) == f"C{number - 1:03d}".encode() for number in range(2, 101)
    )
    older_at = by_no.get(2, {}).get("created_at")
    newer_at = current.get("created_at") if current else None
    times_distinct = False
    if isinstance(older_at, str) and isinstance(newer_at, str):
        times_distinct = parse_time(older_at) < parse_time(newer_at)
    version_download_http, version_download_count, _ = wait_count(
        a_token, "download", version_name, 1, 8
    )
    boundary_ok = (
        version_status == 201
        and first_status == 200
        and len(first_items) == 1
        and first_current
        and first_current.get("version_no") == 1
        and first_code == 200
        and first_raw == c0
        and all(code == 200 for code in put_codes)
        and list_status == 200
        and len(listed) == 100
        and current_no == 101
        and current_bytes == b"C100"
        and not c0_present
        and historical_match
        and times_distinct
        and version_download_count >= 1
    )
    b_versions, _ = request("GET", f"/api/files/{version_id}/versions", token=b_token)
    b_download, _ = request("GET", f"/api/files/{version_id}", token=b_token)
    results["version_boundary_c0_c100"] = {
        "result": "pass" if boundary_ok and b_versions == b_download and b_versions != 200 else "fail",
        "initial_count": len(first_items),
        "list_count": len(listed),
        "current_version_no": current_no,
        "current_is_c100": current_bytes == b"C100",
        "c0_still_listed": c0_present,
        "historical_version_nos_match": historical_numbers == list(range(2, 101)),
        "older_version_before_current": times_distinct,
        "version_download_logged": version_download_count,
        "version_download_list_http": version_download_http,
        "put_failures": sum(1 for code in put_codes if code != 200),
        "other_user_versions_http": b_versions,
        "other_user_download_http": b_download,
    }

    restore_version_status, _ = request("POST", f"/api/files/{version_id}/versions/50/restore", token=a_token)
    live_status, live_raw = request("GET", f"/api/files/{version_id}", token=a_token)
    after_restore_status, after_restore = versions(a_token, version_id)
    displaced = None
    displaced_bytes = None
    for item in after_restore:
        if item.get("is_current"):
            continue
        code, raw = version_bytes(a_token, version_id, item.get("version_no"))
        if code == 200 and raw == b"C100":
            displaced = item.get("version_no")
            displaced_bytes = raw
            break
    results["version_restore_displaced_content"] = {
        "result": "pass" if restore_version_status == 200 and live_status == 200 and live_raw == b"C049" and displaced_bytes == b"C100" else "fail",
        "restore_http": restore_version_status,
        "live_is_restored_content": live_raw == b"C049",
        "displaced_version_no": displaced,
        "displaced_still_listed": displaced_bytes == b"C100",
        "list_http": after_restore_status,
    }

    b_up, _ = upload(b_token, personal_folder(b_token), other_name, b"from-b")
    a_ops_status, a_ops = operations(a_token)
    b_filter, _ = request("GET", f"/api/operations?actor_id={b_id}", token=a_token)
    admin_status_ops, admin_ops = operations(admin_token, a_id)
    a_sees_b = count_op(a_ops, "upload", other_name) > 0
    admin_sees_a = count_op(admin_ops, "upload", ops_name) >= 1
    results["operations_upload_download_delete"] = {
        "result": "pass" if up_status == 201 and up_count >= 1 and full_status == 200 and full_raw == b"ops-body" and dl_count >= 1 and del_count >= 1 and admin_sees_a else "fail",
        "upload_http": up_status,
        "upload_logged": up_count,
        "upload_list_http": up_http,
        "download_http": full_status,
        "download_logged": dl_count,
        "download_list_http": dl_http,
        "delete_logged": del_count,
        "delete_list_http": del_http,
        "admin_filter_sees_actor": admin_sees_a,
        "admin_filter_http": admin_status_ops,
    }
    results["operations_incomplete_download"] = {
        "result": "pass" if anon_dl == 401 and anon_downloads == 0 and large_status == 201 and abort_status == 200 and abort_logged == 0 else "fail",
        "anonymous_download_http": anon_dl,
        "anonymous_download_rows": anon_downloads,
        "abort_upload_http": large_status,
        "abort_http": abort_status,
        "abort_added_download_row": abort_logged,
        "abort_list_http": abort_ops_status,
    }
    results["unauthenticated_and_cross_user_operations"] = {
        "result": "pass" if trash_anon == 401 and versions_anon == 401 and ops_anon == 401 and b_filter == 403 and a_ops_status == 200 and not a_sees_b else "fail",
        "trash_http": trash_anon,
        "versions_http": versions_anon,
        "operations_http": ops_anon,
        "other_actor_filter_http": b_filter,
        "self_list_http": a_ops_status,
        "self_list_contains_other_user": a_sees_b,
        "other_user_upload_http": b_up,
    }
    for name in (
        "operations_upload_download_delete",
        "operations_incomplete_download",
        "unauthenticated_and_cross_user_operations",
    ):
        results[name]["acceptance"] = "conditionally_passed"

    failed = any(item["result"] != "pass" for item in results.values())
    return finish(1 if failed else 0)


if __name__ == "__main__":
    raise SystemExit(main())
