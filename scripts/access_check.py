#!/usr/bin/env python3
"""Run the member-level, quota, and group-folder checks against the local API.

1 G = 1 GiB = 1_073_741_824 bytes (1024**3), the same unit as storage_quota_bytes.
Writes docs/evidence/access.json. Does not print passwords, tokens, or file bytes.
"""

from __future__ import annotations

import http.client
import json
import os
import pathlib
import secrets
import subprocess
import sys
import urllib.error
import urllib.request

ROOT = pathlib.Path(__file__).resolve().parents[1]
RUNTIME = ROOT / ".foundation"
BASE = "http://127.0.0.1:8086"
GIBIBYTE = 1024**3
HOST = "127.0.0.1"
PORT = 8086

LEVELS = (
    "bd_manage",
    "bd_share_download",
    "bd_view_only",
    "bd_upload_only",
    "bd_edit",
)
ALLOW = {
    "bd_manage": {
        "list": {200},
        "metadata": {200},
        "download": {200},
        "upload": {201},
        "rename": {200},
        "delete": {200, 204},
        "share": {201},
        "grant": {201},
    },
    "bd_share_download": {
        "list": {200},
        "metadata": {200},
        "download": {200},
        "upload": {403, 404},
        "rename": {403, 404},
        "delete": {403, 404},
        "share": {201},
        "grant": {403},
    },
    "bd_view_only": {
        "list": {200},
        "metadata": {200},
        "download": {403},
        "upload": {403, 404},
        "rename": {403, 404},
        "delete": {403, 404},
        "share": {403, 404},
        "grant": {403},
    },
    "bd_upload_only": {
        "list": {403, 404},
        "metadata": {403, 404},
        "download": {403},
        "upload": {201},
        "rename": {403, 404},
        "delete": {403, 404},
        "share": {403, 404},
        "grant": {403},
    },
    "bd_edit": {
        "list": {200},
        "metadata": {200},
        "download": {200},
        "upload": {201},
        "rename": {200},
        "delete": {200, 204},
        "share": {201},
        "grant": {403},
    },
}


def load_env() -> dict[str, str]:
    vals: dict[str, str] = {}
    for line in (RUNTIME / "local.env").read_text().splitlines():
        if line and not line.startswith("#") and "=" in line:
            key, value = line.split("=", 1)
            vals[key] = value
    return vals


def request(method: str, path: str, token: str | None = None, body=None, data: bytes | None = None, headers=None, timeout=60):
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
        with urllib.request.urlopen(req, timeout=timeout) as resp:
            return resp.status, dict(resp.headers), resp.read()
    except urllib.error.HTTPError as exc:
        return exc.code, dict(exc.headers), exc.read()


def json_body(raw: bytes):
    if not raw:
        return None
    try:
        return json.loads(raw.decode())
    except json.JSONDecodeError:
        return None


def error_type(raw: bytes):
    parsed = json_body(raw)
    if isinstance(parsed, dict):
        return parsed.get("error_type")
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


def login(username: str, password: str):
    status, _, raw = request("POST", "/api/auth/login", body={"username": username, "password": password})
    parsed = json_body(raw) or {}
    token = parsed.get("access_token") if status == 200 else None
    user = ((parsed.get("user") or {}).get("full") or {}).get("user") or {}
    return status, token, user.get("id"), parsed


def multipart(folder_id: str, filename: str, content: bytes) -> tuple[bytes, str]:
    boundary = "----baidudisk" + secrets.token_hex(8)
    body = b"".join(
        [
            f'--{boundary}\r\nContent-Disposition: form-data; name="folder_id"\r\n\r\n{folder_id}\r\n'.encode(),
            (
                f'--{boundary}\r\nContent-Disposition: form-data; name="file"; filename="{filename}"\r\n'
                f"Content-Type: application/octet-stream\r\n\r\n"
            ).encode()
            + content
            + b"\r\n",
            f"--{boundary}--\r\n".encode(),
        ]
    )
    return body, boundary


def upload_bytes(token: str, folder_id: str, filename: str, content: bytes):
    body, boundary = multipart(folder_id, filename, content)
    return request(
        "POST",
        "/api/files/upload",
        token=token,
        data=body,
        headers={"Content-Type": f"multipart/form-data; boundary={boundary}"},
        timeout=120,
    )


def upload_file(token: str, folder_id: str, filename: str, path: pathlib.Path):
    boundary = "----baidudisk" + secrets.token_hex(8)
    head = (
        f'--{boundary}\r\nContent-Disposition: form-data; name="folder_id"\r\n\r\n{folder_id}\r\n'
        f'--{boundary}\r\nContent-Disposition: form-data; name="file"; filename="{filename}"\r\n'
        f"Content-Type: application/octet-stream\r\n\r\n"
    ).encode()
    tail = f"\r\n--{boundary}--\r\n".encode()
    length = len(head) + path.stat().st_size + len(tail)
    conn = http.client.HTTPConnection(HOST, PORT, timeout=900)
    conn.putrequest("POST", "/api/files/upload")
    conn.putheader("Authorization", f"Bearer {token}")
    conn.putheader("Accept", "application/json")
    conn.putheader("Content-Type", f"multipart/form-data; boundary={boundary}")
    conn.putheader("Content-Length", str(length))
    conn.endheaders()
    conn.send(head)
    with path.open("rb") as handle:
        while True:
            chunk = handle.read(1024 * 1024)
            if not chunk:
                break
            conn.send(chunk)
    conn.send(tail)
    resp = conn.getresponse()
    raw = resp.read()
    status = resp.status
    conn.close()
    return status, raw


def file_ids(raw: bytes) -> list[str]:
    parsed = json_body(raw)
    rows = parsed if isinstance(parsed, list) else []
    if isinstance(parsed, dict):
        rows = parsed.get("files") or parsed.get("items") or []
    return [row.get("id") for row in rows if isinstance(row, dict) and row.get("id")]


def main() -> int:
    if GIBIBYTE != 1_073_741_824:
        raise SystemExit("1 GiB must be 1073741824 bytes")
    env = load_env()
    report: dict = {
        "spec_version": "2026-11-29",
        "unit": {
            "name": "1 G = 1 GiB = 1024**3 bytes",
            "bytes": GIBIBYTE,
            "same_unit_as": "storage_quota_bytes",
        },
        "base_url": BASE,
        "checks": {},
        "untested": [
            "WebDAV byte download for 仅查看",
            "WOPI byte download for 仅查看",
            "share-link redemption",
            "recycle bin",
            "operation logs",
        ],
    }

    def record(name: str, ok: bool, **detail):
        report["checks"][name] = {"result": "pass" if ok else "fail", **detail}
        print(f"{name}: {'pass' if ok else 'fail'}", flush=True)
        if not ok:
            report.setdefault("failed", []).append(name)

    passwords = {name: secrets.token_urlsafe(18) for name in (
        "access-manage",
        "access-share",
        "access-view",
        "access-upload",
        "access-edit",
        "access-outsider",
        "access-inherit",
        "access-probe",
        "access-quota",
        "access-after-cap",
    )}

    status, _, raw = request("GET", "/api/config")
    config = json_body(raw) or {}
    version = str(config.get("version") or "")
    record(
        "config",
        status == 200 and version.startswith("0.10.1"),
        http=status,
        version=version,
        note="patched debug build reports 0.10.1-dirty; the submodule commit stays v0.10.1",
    )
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
        record("setup_admin", setup_status == 201, http=setup_status, error_type=error_type(setup_raw))
    else:
        record("setup_admin", True, note="already initialized")

    admin_status, admin_token, admin_id, _ = login("foundation-admin", env["ADMIN_PASSWORD"])
    record("admin_login", admin_status == 200 and bool(admin_token) and bool(admin_id), http=admin_status)
    if not admin_token:
        write_report(report)
        return 1

    users: dict[str, dict] = {}
    for username, password in passwords.items():
        if username == "access-after-cap":
            continue
        create_status, _, create_raw = request(
            "POST",
            "/api/admin/users",
            token=admin_token,
            body={
                "username": username,
                "email": f"{username}@example.com",
                "password": password,
                "role": "user",
            },
        )
        login_status, token, user_id, _ = login(username, password)
        me_status, _, me_raw = request("GET", "/api/auth/me", token=token) if token else (0, {}, b"")
        me_body = json_body(me_raw) or {}
        quota = (me_body.get("full") or {}).get("storage_quota_bytes")
        users[username] = {"id": user_id, "token": token, "quota": quota}
        if me_status not in (0, 200):
            quota = None
        record(
            f"create_{username}",
            create_status == 201 and login_status == 200 and bool(user_id),
            http=create_status,
            login=login_status,
            default_quota_bytes=quota,
            error_type=error_type(create_raw) if create_status >= 400 else None,
        )

    quota_user = users["access-quota"]
    record(
        "new_member_starts_at_1_gib",
        quota_user["quota"] == GIBIBYTE,
        storage_quota_bytes=quota_user["quota"],
        expected=GIBIBYTE,
    )

    low_status, _, low_raw = request(
        "PUT",
        f"/api/admin/users/{quota_user['id']}/quota",
        token=admin_token,
        body={"quota_bytes": GIBIBYTE - 1},
    )
    record(
        "reject_quota_below_1_gib",
        low_status == 400 and error_type(low_raw) == "InvalidInput",
        http=low_status,
        error_type=error_type(low_raw),
        assigned_bytes=GIBIBYTE - 1,
    )
    floor_status, _, floor_raw = request(
        "PUT",
        f"/api/admin/users/{quota_user['id']}/quota",
        token=admin_token,
        body={"quota_bytes": GIBIBYTE},
    )
    record(
        "accept_quota_of_1_gib",
        floor_status == 200,
        http=floor_status,
        error_type=error_type(floor_raw),
        assigned_bytes=GIBIBYTE,
    )

    drive_status, _, drive_raw = request(
        "POST",
        "/api/drives",
        token=admin_token,
        body={"kind": "shared", "name": "access-matrix", "owner": {"type": "user", "id": admin_id}},
    )
    drive = json_body(drive_raw) or {}
    drive_id = drive.get("id")
    root_id = drive.get("root_folder_id")
    record("create_group_folder", drive_status == 201 and bool(drive_id) and bool(root_id), http=drive_status, error_type=error_type(drive_raw))
    if not drive_id or not root_id:
        write_report(report)
        return 1

    child_status, _, child_raw = request(
        "POST",
        "/api/folders",
        token=admin_token,
        body={"name": "child", "parent_id": root_id},
    )
    child = json_body(child_raw) or {}
    child_id = child.get("id")
    record("create_subfolder", child_status == 201 and bool(child_id), http=child_status)
    fixture = b"access-fixture\n"
    up_status, _, up_raw = upload_bytes(admin_token, child_id, "fixture.txt", fixture)
    uploaded = json_body(up_raw) or {}
    fixture_id = uploaded.get("id")
    record(
        "upload_fixture_in_subfolder",
        up_status == 201 and bool(fixture_id) and uploaded.get("size") == len(fixture),
        http=up_status,
        size=uploaded.get("size"),
    )
    if not child_id or not fixture_id:
        write_report(report)
        return 1

    role_user = {
        "bd_manage": "access-manage",
        "bd_share_download": "access-share",
        "bd_view_only": "access-view",
        "bd_upload_only": "access-upload",
        "bd_edit": "access-edit",
    }
    for role, username in role_user.items():
        grant_status, _, grant_raw = request(
            "POST",
            f"/api/drives/{drive_id}/members",
            token=admin_token,
            body={"subject": {"type": "user", "id": users[username]["id"]}, "role": role},
        )
        record(f"grant_{role}", grant_status == 201, http=grant_status, error_type=error_type(grant_raw))

    for role, username in role_user.items():
        token = users[username]["token"]
        expect = ALLOW[role]
        list_status, _, list_raw = request("GET", f"/api/files?folder_id={child_id}", token=token)
        listed = file_ids(list_raw)
        list_ok = list_status in expect["list"] and (fixture_id in listed if 200 in expect["list"] else fixture_id not in listed)
        record(f"{role}_list_subfolder", list_ok, http=list_status, fixture_visible=fixture_id in listed)

        meta_status, _, meta_raw = request("GET", f"/api/files/{fixture_id}/metadata", token=token)
        record(f"{role}_metadata", meta_status in expect["metadata"], http=meta_status, error_type=error_type(meta_raw))

        down_status, down_headers, down_raw = request("GET", f"/api/files/{fixture_id}", token=token)
        content_type = ""
        for key, value in down_headers.items():
            if key.lower() == "content-type":
                content_type = value
        if 200 in expect["download"]:
            down_ok = down_status == 200 and "json" not in content_type.lower() and down_raw == fixture
        else:
            down_ok = down_status == 403 and error_type(down_raw) == "AccessDenied" and down_raw != fixture
        record(
            f"{role}_download",
            down_ok,
            http=down_status,
            error_type=error_type(down_raw),
            content_type=content_type.split(";")[0],
            body_len=len(down_raw),
        )

        own_status, _, own_raw = upload_bytes(token, child_id, f"{role}.txt", b"role-file\n")
        own = json_body(own_raw) or {}
        record(f"{role}_upload", own_status in expect["upload"], http=own_status, error_type=error_type(own_raw))

        rename_status, _, rename_raw = request(
            "PUT",
            f"/api/files/{fixture_id}/rename",
            token=token,
            body={"name": f"fixture-{role}.txt"},
        )
        record(f"{role}_rename", rename_status in expect["rename"], http=rename_status, error_type=error_type(rename_raw))
        if rename_status == 200:
            back_status, _, _ = request(
                "PUT",
                f"/api/files/{fixture_id}/rename",
                token=token,
                body={"name": "fixture.txt"},
            )
            record(f"{role}_rename_restored", back_status == 200, http=back_status)

        delete_target = own.get("id") if own_status == 201 else fixture_id
        delete_status, _, delete_raw = request("DELETE", f"/api/files/{delete_target}", token=token)
        record(f"{role}_delete", delete_status in expect["delete"], http=delete_status, error_type=error_type(delete_raw), target="own" if own_status == 201 else "fixture")

        share_status, _, share_raw = request(
            "POST",
            "/api/shares",
            token=token,
            body={"item_id": fixture_id, "item_type": "file"},
        )
        record(f"{role}_share_create", share_status in expect["share"], http=share_status, error_type=error_type(share_raw))

        member_status, _, member_raw = request(
            "POST",
            f"/api/drives/{drive_id}/members",
            token=token,
            body={"subject": {"type": "user", "id": users["access-probe"]["id"]}, "role": "bd_view_only"},
        )
        record(f"{role}_change_grants", member_status in expect["grant"], http=member_status, error_type=error_type(member_raw))
        if member_status == 201:
            remove_status, _, _ = request(
                "DELETE",
                f"/api/drives/{drive_id}/members/user/{users['access-probe']['id']}",
                token=admin_token,
            )
            record(f"{role}_probe_member_removed", remove_status == 204, http=remove_status)

    still_status, _, still_raw = request("GET", f"/api/files?folder_id={child_id}", token=admin_token)
    record("fixture_survived_denied_deletes", still_status == 200 and fixture_id in file_ids(still_raw), http=still_status)

    outsider = users["access-outsider"]
    out_list, _, out_raw = request("GET", f"/api/files?folder_id={child_id}", token=outsider["token"])
    out_down, _, out_down_raw = request("GET", f"/api/files/{fixture_id}", token=outsider["token"])
    record(
        "outsider_cannot_list_group_folder",
        out_list in {403, 404} and fixture_id not in file_ids(out_raw),
        http=out_list,
        error_type=error_type(out_raw),
    )
    record(
        "outsider_cannot_download",
        out_down in {403, 404} and out_down_raw != fixture,
        http=out_down,
        error_type=error_type(out_down_raw),
    )
    personal_status, _, personal_raw = request("GET", "/api/folders", token=users["access-view"]["token"])
    personal = json_body(personal_raw) if personal_status == 200 else []
    personal_id = next((folder.get("id") for folder in personal if folder.get("name") == "Personal"), None)
    cross_status, _, cross_raw = request("GET", f"/api/files?folder_id={personal_id}", token=outsider["token"]) if personal_id else (0, {}, b"")
    record(
        "member_personal_folder_isolated",
        bool(personal_id) and cross_status in {403, 404},
        http=cross_status,
        error_type=error_type(cross_raw),
    )

    parent_status, _, parent_raw = request(
        "POST",
        "/api/folders",
        token=admin_token,
        body={"name": "inherit", "parent_id": root_id},
    )
    parent = json_body(parent_raw) or {}
    nested_status, _, nested_raw = request(
        "POST",
        "/api/folders",
        token=admin_token,
        body={"name": "nested", "parent_id": parent.get("id")},
    )
    nested = json_body(nested_raw) or {}
    nested_up, _, nested_file_raw = upload_bytes(admin_token, nested.get("id"), "nested.txt", b"nested\n")
    nested_file = json_body(nested_file_raw) or {}
    inherit_grant, _, inherit_raw = request(
        "POST",
        "/api/grants",
        token=admin_token,
        body={
            "subject": {"type": "user", "id": users["access-inherit"]["id"]},
            "resource": {"type": "folder", "id": parent.get("id")},
            "role": "bd_view_only",
        },
    )
    inherit_body = json_body(inherit_raw) or {}
    inherit_grants = inherit_body.get("grants") if isinstance(inherit_body, dict) else None
    inherit_id = inherit_body.get("id") if isinstance(inherit_body, dict) else None
    if not inherit_id and isinstance(inherit_grants, list) and inherit_grants:
        inherit_id = inherit_grants[0].get("id")
    record(
        "folder_grant_created",
        parent_status == 201 and nested_status == 201 and nested_up == 201 and inherit_grant in {200, 201},
        parent=parent_status,
        nested=nested_status,
        upload=nested_up,
        grant=inherit_grant,
        error_type=error_type(inherit_raw),
    )
    inherit_token = users["access-inherit"]["token"]
    inh_list, _, inh_list_raw = request("GET", f"/api/files?folder_id={nested.get('id')}", token=inherit_token)
    inh_down, _, inh_down_raw = request("GET", f"/api/files/{nested_file.get('id')}", token=inherit_token)
    record(
        "subfolder_inherits_view_only",
        inh_list == 200 and nested_file.get("id") in file_ids(inh_list_raw),
        http=inh_list,
    )
    record(
        "subfolder_view_only_cannot_download",
        inh_down == 403 and error_type(inh_down_raw) == "AccessDenied",
        http=inh_down,
        error_type=error_type(inh_down_raw),
    )
    revoke_status, _, revoke_raw = request("DELETE", f"/api/grants/{inherit_id}", token=admin_token)
    after_status, _, after_raw = request("GET", f"/api/files?folder_id={nested.get('id')}", token=inherit_token)
    record(
        "revoke_folder_grant",
        revoke_status in {200, 204} and after_status in {403, 404} and nested_file.get("id") not in file_ids(after_raw),
        revoke=revoke_status,
        list_after=after_status,
        error_type=error_type(revoke_raw),
    )

    view = users["access-view"]
    before_revoke, _, _ = request("GET", f"/api/files?folder_id={child_id}", token=view["token"])
    drop_status, _, _ = request(
        "DELETE",
        f"/api/drives/{drive_id}/members/user/{view['id']}",
        token=admin_token,
    )
    after_drop, _, after_drop_raw = request("GET", f"/api/files?folder_id={child_id}", token=view["token"])
    record(
        "revoke_drive_membership",
        before_revoke == 200 and drop_status == 204 and after_drop in {403, 404},
        before=before_revoke,
        revoke=drop_status,
        after=after_drop,
        error_type=error_type(after_drop_raw),
    )

    quota_token = quota_user["token"]
    _, _, quota_me_raw = request("GET", "/api/auth/me", token=quota_token)
    quota_me = json_body(quota_me_raw) or {}
    personal_folders = request("GET", "/api/folders", token=quota_token)
    folders = json_body(personal_folders[2]) if personal_folders[0] == 200 else []
    quota_folder = next((folder.get("id") for folder in folders if isinstance(folder, dict) and folder.get("name") == "Personal"), None)
    record("quota_user_personal_folder", bool(quota_folder), http=personal_folders[0])
    if not quota_folder:
        record("upload_exact_remaining_gibibyte", False, note="personal folder missing; upload not run")
        record("reject_upload_past_quota", False, note="not run")
    else:
        exact_path = pathlib.Path("/tmp/baidudisk-quota-exact.bin")
        with exact_path.open("wb") as handle:
            handle.truncate(GIBIBYTE)
        exact_status, exact_raw = upload_file(quota_token, quota_folder, "exact.bin", exact_path)
        exact_body = json_body(exact_raw) or {}
        record(
            "upload_exact_remaining_gibibyte",
            exact_status == 201 and exact_body.get("size") == GIBIBYTE,
            http=exact_status,
            size=exact_body.get("size"),
            error_type=error_type(exact_raw),
            quota_before=quota_me.get("full", {}).get("storage_used_bytes"),
        )
        extra_status, _, extra_raw = upload_bytes(quota_token, quota_folder, "one-more.bin", b"x")
        record(
            "reject_upload_past_quota",
            extra_status == 507 and error_type(extra_raw) == "QuotaExceeded",
            http=extra_status,
            error_type=error_type(extra_raw),
            extra_bytes=1,
        )
        exact_path.unlink(missing_ok=True)

    shared_before = int(psql("SELECT COUNT(*) FROM storage.drives WHERE kind = 'shared'", env))
    created = 0
    cap_status = None
    cap_error = None
    while True:
        current = int(psql("SELECT COUNT(*) FROM storage.drives WHERE kind = 'shared'", env))
        if current >= 200:
            break
        cap_status, _, cap_raw = request(
            "POST",
            "/api/drives",
            token=admin_token,
            body={"kind": "shared", "name": f"cap-{current + 1:03d}", "owner": {"type": "user", "id": admin_id}},
            timeout=120,
        )
        if cap_status != 201:
            cap_error = error_type(cap_raw)
            break
        created += 1
        if created % 25 == 0:
            print(f"group folders created this run: {created}; shared count now includes them", flush=True)
    shared_after = int(psql("SELECT COUNT(*) FROM storage.drives WHERE kind = 'shared'", env))
    overflow_status, _, overflow_raw = request(
        "POST",
        "/api/drives",
        token=admin_token,
        body={"kind": "shared", "name": "cap-overflow", "owner": {"type": "user", "id": admin_id}},
    )
    personal_before = int(psql("SELECT COUNT(*) FROM storage.drives WHERE kind = 'personal'", env))
    after_user_status, _, after_user_raw = request(
        "POST",
        "/api/admin/users",
        token=admin_token,
        body={
            "username": "access-after-cap",
            "email": "access-after-cap@example.com",
            "password": passwords["access-after-cap"],
            "role": "user",
        },
    )
    personal_after = int(psql("SELECT COUNT(*) FROM storage.drives WHERE kind = 'personal'", env))
    shared_final = int(psql("SELECT COUNT(*) FROM storage.drives WHERE kind = 'shared'", env))
    record(
        "group_folder_cap_200",
        shared_after == 200 and overflow_status == 400 and shared_final == 200 and created == 200 - shared_before,
        shared_before=shared_before,
        created_this_run=created,
        shared_after=shared_after,
        overflow_http=overflow_status,
        overflow_error=error_type(overflow_raw),
        early_failure=cap_error,
    )
    record(
        "personal_drive_does_not_consume_group_cap",
        after_user_status == 201 and personal_after == personal_before + 1 and shared_final == 200,
        http=after_user_status,
        personal_before=personal_before,
        personal_after=personal_after,
        error_type=error_type(after_user_raw),
    )

    failed = report.get("failed", [])
    report["summary"] = {"passed": len(report["checks"]) - len(failed), "failed": len(failed)}
    write_report(report)
    print(json.dumps(report["summary"]))
    return 1 if failed else 0


def write_report(report: dict) -> None:
    dest = ROOT / "docs" / "evidence" / "access.json"
    dest.parent.mkdir(parents=True, exist_ok=True)
    dest.write_text(json.dumps(report, indent=2, sort_keys=True) + "\n")


if __name__ == "__main__":
    try:
        raise SystemExit(main())
    except Exception as exc:
        fail = {"result": "error", "error": type(exc).__name__, "detail": str(exc)[:500]}
        write_report({"spec_version": "2026-11-29", "checks": {"runner": fail}, "failed": ["runner"]})
        print(fail, file=sys.stderr)
        raise SystemExit(1) from None
