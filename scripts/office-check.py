#!/usr/bin/env python3
"""Re-run the local WOPI checks against OxiCloud and Collabora.

Reads .foundation/local.env only to log in. Writes docs/evidence/office.json.
Does not print tokens, passwords, or file bytes. A down server or a down
Collabora leaves every item untested and exits non-zero. Browser co-edit and
the public HTTPS path stay untested even when the local stack answers.
"""

from __future__ import annotations

import hashlib
import io
import json
import os
import pathlib
import re
import secrets
import shutil
import subprocess
import sys
import urllib.error
import urllib.parse
import urllib.request
import zipfile

ROOT = pathlib.Path(__file__).resolve().parents[1]
RUNTIME = ROOT / ".foundation"
BASE = "http://127.0.0.1:8086"
DEFAULT_DISCOVERY = "http://127.0.0.1:9980/hosting/discovery"
DRIVE_NAME = "office-check"
EVIDENCE = ROOT / "docs" / "evidence" / "office.json"

LIVE_ITEMS = (
    "discovery_formats",
    "upload_three_formats",
    "shared_drive_members",
    "editor_host_path",
    "editor_url_unauthorized",
    "editor_url_no_grant",
    "viewer_put_denied",
    "revoke_denies_token",
    "putfile_original_file",
    "code_image",
)

MIMES = {
    "docx": "application/vnd.openxmlformats-officedocument.wordprocessingml.document",
    "xlsx": "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet",
    "pptx": "application/vnd.openxmlformats-officedocument.presentationml.presentation",
}


def redact(text: str) -> str:
    text = re.sub(r"(access_token=)[^&\s\"']+", r"\1REDACTED", text)
    text = re.sub(r"(Bearer\s+)\S+", r"\1REDACTED", text, flags=re.IGNORECASE)
    text = re.sub(r"((?:PASSWORD|SECRET|TOKEN)=)\S+", r"\1REDACTED", text)
    return text


def encode_uri_component(value: str) -> str:
    return urllib.parse.quote(value, safe="-_.!~*'()")


def host_path(file_id: str, access_token: str) -> str:
    return (
        "/wopi/edit/"
        + encode_uri_component(file_id)
        + "?access_token="
        + encode_uri_component(access_token)
    )


def load_env(path: pathlib.Path) -> dict[str, str]:
    vals: dict[str, str] = {}
    if not path.is_file():
        return vals
    for line in path.read_text().splitlines():
        if line and not line.startswith("#") and "=" in line:
            key, value = line.split("=", 1)
            vals[key] = value
    return vals


def discovery_url() -> str:
    vals = load_env(RUNTIME / "office.env")
    return vals.get("OXICLOUD_WOPI_DISCOVERY_URL") or DEFAULT_DISCOVERY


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
            return resp.status, resp.read()
    except urllib.error.HTTPError as exc:
        return exc.code, exc.read()


def get_url(url: str) -> tuple[int, bytes]:
    req = urllib.request.Request(url, method="GET")
    try:
        with urllib.request.urlopen(req, timeout=60) as resp:
            return resp.status, resp.read()
    except urllib.error.HTTPError as exc:
        return exc.code, exc.read()


def json_body(raw: bytes):
    if not raw:
        return None
    try:
        return json.loads(raw.decode())
    except (UnicodeDecodeError, json.JSONDecodeError):
        return None


def error_type(raw: bytes):
    body = json_body(raw)
    if isinstance(body, dict) and isinstance(body.get("error_type"), str):
        return body["error_type"]
    return None


def user_id(body) -> str | None:
    if not isinstance(body, dict):
        return None
    user = body.get("user")
    full = user.get("full") if isinstance(user, dict) else None
    person = full.get("user") if isinstance(full, dict) else None
    uid = person.get("id") if isinstance(person, dict) else None
    return uid if isinstance(uid, str) and uid else None


def login(username: str, password: str):
    status, raw = request("POST", "/api/auth/login", body={"username": username, "password": password})
    body = json_body(raw) if status == 200 else None
    token = body.get("access_token") if isinstance(body, dict) else None
    if not isinstance(token, str) or not token:
        token = None
    return status, body if isinstance(body, dict) else {}, token


def office_bytes(kind: str) -> bytes:
    if kind == "docx":
        parts = {
            "[Content_Types].xml": (
                '<?xml version="1.0" encoding="UTF-8" standalone="yes"?>'
                '<Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types">'
                '<Default Extension="rels" ContentType="application/vnd.openxmlformats-package.relationships+xml"/>'
                '<Default Extension="xml" ContentType="application/xml"/>'
                '<Override PartName="/word/document.xml" ContentType="application/vnd.openxmlformats-officedocument.wordprocessingml.document.main+xml"/>'
                "</Types>"
            ),
            "_rels/.rels": (
                '<?xml version="1.0" encoding="UTF-8" standalone="yes"?>'
                '<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">'
                '<Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/officeDocument" Target="word/document.xml"/>'
                "</Relationships>"
            ),
            "word/document.xml": (
                '<?xml version="1.0" encoding="UTF-8" standalone="yes"?>'
                '<w:document xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main">'
                "<w:body><w:p><w:r><w:t>office-check</w:t></w:r></w:p></w:body></w:document>"
            ),
        }
    elif kind == "xlsx":
        parts = {
            "[Content_Types].xml": (
                '<?xml version="1.0" encoding="UTF-8" standalone="yes"?>'
                '<Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types">'
                '<Default Extension="rels" ContentType="application/vnd.openxmlformats-package.relationships+xml"/>'
                '<Default Extension="xml" ContentType="application/xml"/>'
                '<Override PartName="/xl/workbook.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.sheet.main+xml"/>'
                '<Override PartName="/xl/worksheets/sheet1.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.worksheet+xml"/>'
                "</Types>"
            ),
            "_rels/.rels": (
                '<?xml version="1.0" encoding="UTF-8" standalone="yes"?>'
                '<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">'
                '<Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/officeDocument" Target="xl/workbook.xml"/>'
                "</Relationships>"
            ),
            "xl/workbook.xml": (
                '<?xml version="1.0" encoding="UTF-8" standalone="yes"?>'
                '<workbook xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships">'
                '<sheets><sheet name="Sheet1" sheetId="1" r:id="rId1"/></sheets></workbook>'
            ),
            "xl/_rels/workbook.xml.rels": (
                '<?xml version="1.0" encoding="UTF-8" standalone="yes"?>'
                '<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">'
                '<Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/worksheet" Target="worksheets/sheet1.xml"/>'
                "</Relationships>"
            ),
            "xl/worksheets/sheet1.xml": (
                '<?xml version="1.0" encoding="UTF-8" standalone="yes"?>'
                '<worksheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"><sheetData/></worksheet>'
            ),
        }
    elif kind == "pptx":
        parts = {
            "[Content_Types].xml": (
                '<?xml version="1.0" encoding="UTF-8" standalone="yes"?>'
                '<Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types">'
                '<Default Extension="rels" ContentType="application/vnd.openxmlformats-package.relationships+xml"/>'
                '<Default Extension="xml" ContentType="application/xml"/>'
                '<Override PartName="/ppt/presentation.xml" ContentType="application/vnd.openxmlformats-officedocument.presentationml.presentation.main+xml"/>'
                '<Override PartName="/ppt/slides/slide1.xml" ContentType="application/vnd.openxmlformats-officedocument.presentationml.slide+xml"/>'
                "</Types>"
            ),
            "_rels/.rels": (
                '<?xml version="1.0" encoding="UTF-8" standalone="yes"?>'
                '<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">'
                '<Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/officeDocument" Target="ppt/presentation.xml"/>'
                "</Relationships>"
            ),
            "ppt/presentation.xml": (
                '<?xml version="1.0" encoding="UTF-8" standalone="yes"?>'
                '<p:presentation xmlns:p="http://schemas.openxmlformats.org/presentationml/2006/main" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships">'
                '<p:sldIdLst><p:sldId id="256" r:id="rId1"/></p:sldIdLst></p:presentation>'
            ),
            "ppt/_rels/presentation.xml.rels": (
                '<?xml version="1.0" encoding="UTF-8" standalone="yes"?>'
                '<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">'
                '<Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/slide" Target="slides/slide1.xml"/>'
                "</Relationships>"
            ),
            "ppt/slides/slide1.xml": (
                '<?xml version="1.0" encoding="UTF-8" standalone="yes"?>'
                '<p:sld xmlns:p="http://schemas.openxmlformats.org/presentationml/2006/main"><p:cSld><p:spTree/></p:cSld></p:sld>'
            ),
        }
    else:
        raise ValueError(kind)
    buf = io.BytesIO()
    with zipfile.ZipFile(buf, "w") as archive:
        for name, text in parts.items():
            archive.writestr(name, text)
    return buf.getvalue()


def multipart(folder_id: str, filename: str, content: bytes, mime: str) -> tuple[bytes, str]:
    boundary = "----baidudisk" + secrets.token_hex(8)
    body = b"".join(
        [
            f'--{boundary}\r\nContent-Disposition: form-data; name="folder_id"\r\n\r\n{folder_id}\r\n'.encode(),
            (
                f'--{boundary}\r\nContent-Disposition: form-data; name="file"; filename="{filename}"\r\n'
                f"Content-Type: {mime}\r\n\r\n"
            ).encode()
            + content
            + b"\r\n",
            f"--{boundary}--\r\n".encode(),
        ]
    )
    return body, boundary


def editor_fields(raw: bytes):
    body = json_body(raw)
    if not isinstance(body, dict):
        return None
    editor_url = body.get("editor_url")
    access_token = body.get("access_token")
    ttl = body.get("access_token_ttl")
    if not isinstance(editor_url, str) or not editor_url:
        return None
    if not isinstance(access_token, str) or not access_token:
        return None
    if isinstance(ttl, bool) or not isinstance(ttl, (int, float)):
        return None
    return editor_url, access_token


def code_image() -> str | None:
    image = os.environ.get("CODE_IMAGE", "").strip()
    if image:
        return image
    if shutil.which("docker") is None:
        return None
    proc = subprocess.run(
        ["docker", "inspect", "-f", "{{.Config.Image}}", "baidudisk-code"],
        text=True,
        capture_output=True,
    )
    if proc.returncode != 0:
        return None
    image = proc.stdout.strip()
    return image or None


def blank_items() -> dict[str, dict]:
    items = {name: {"status": "untested"} for name in LIVE_ITEMS}
    items["browser_coedit"] = {
        "status": "untested",
        "note": "This script does not open two browsers on one file.",
    }
    items["expected_client_network"] = {
        "status": "untested",
        "note": "This run does not use a public HTTPS name.",
    }
    return items


def write_report(items: dict[str, dict], blocked: str | None) -> None:
    report = {
        "base_url": BASE,
        "discovery_url": DEFAULT_DISCOVERY if discovery_url() == DEFAULT_DISCOVERY else "custom",
        "blocked": blocked,
        "items": items,
    }
    EVIDENCE.parent.mkdir(parents=True, exist_ok=True)
    tmp = EVIDENCE.with_suffix(".json.tmp")
    tmp.write_text(json.dumps(report, indent=2) + "\n")
    tmp.replace(EVIDENCE)


def stack_blocked() -> str | None:
    try:
        status, _ = request("GET", "/ready")
    except urllib.error.URLError:
        return "oxicloud"
    if status != 200:
        return "oxicloud"
    try:
        code, _ = get_url(discovery_url())
    except urllib.error.URLError:
        return "collabora"
    if code != 200:
        return "collabora"
    return None


def ensure_password(path: pathlib.Path, key: str) -> str:
    vals = load_env(path)
    if not vals.get(key):
        vals[key] = secrets.token_urlsafe(12)
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_text("".join(f"{name}={vals[name]}\n" for name in sorted(vals)))
        path.chmod(0o600)
    return vals[key]


def ensure_user(admin_token: str | None, username: str, password: str, email: str):
    status, body, token = login(username, password)
    if status == 200 and token:
        return status, user_id(body), token, None
    create_status, create_raw = request(
        "POST",
        "/api/admin/users",
        token=admin_token,
        body={"username": username, "email": email, "password": password, "role": "user"},
    )
    if create_status != 201:
        return create_status, None, None, error_type(create_raw)
    status, body, token = login(username, password)
    return status, user_id(body), token, None


def sees_drive(token: str, drive_id: str) -> bool:
    status, raw = request("GET", "/api/drives", token=token)
    body = json_body(raw) if status == 200 else None
    if not isinstance(body, list):
        return False
    return any(isinstance(item, dict) and item.get("id") == drive_id for item in body)


def run(items: dict[str, dict]) -> None:
    def mark(name: str, status: str, **detail):
        if status not in ("pass", "fail", "untested", "insufficient"):
            raise RuntimeError("bad status")
        items[name] = {"status": status, **detail}

    def stop(note: str):
        for name in LIVE_ITEMS:
            if name == "code_image":
                continue
            if items[name]["status"] == "untested":
                mark(name, "insufficient", note=note)

    disc_status, disc_raw = get_url(discovery_url())
    mentions = {
        "docx": b"docx" in disc_raw,
        "xlsx": b"xlsx" in disc_raw,
        "pptx": b"pptx" in disc_raw,
    }
    discovery_ok = disc_status == 200 and b"<" in disc_raw and all(mentions.values())
    mark(
        "discovery_formats",
        "pass" if discovery_ok else "fail",
        http=disc_status,
        xml=b"<" in disc_raw,
        **mentions,
    )

    image = code_image()
    if image:
        mark("code_image", "pass", image=image)
    else:
        mark("code_image", "untested")

    env = load_env(RUNTIME / "local.env")
    if not env.get("ADMIN_PASSWORD") or not env.get("USER_A_PASSWORD") or not env.get("USER_B_PASSWORD"):
        for name in (
            "upload_three_formats",
            "shared_drive_members",
            "editor_host_path",
            "editor_url_unauthorized",
            "editor_url_no_grant",
            "viewer_put_denied",
            "revoke_denies_token",
            "putfile_original_file",
        ):
            mark(name, "insufficient", note="local credentials file is missing")
        return

    config_status, config_raw = request("GET", "/api/config")
    config = json_body(config_raw) if config_status == 200 else {}
    if isinstance(config, dict) and config.get("initialized") is False:
        setup_status, _ = request(
            "POST",
            "/api/setup",
            body={
                "username": "foundation-admin",
                "email": "foundation-admin@example.com",
                "password": env["ADMIN_PASSWORD"],
            },
        )
        if setup_status not in (201, 200):
            mark("shared_drive_members", "fail", http=setup_status, note="admin setup was not accepted")
            stop("admin setup was not accepted")
            return

    admin_status, admin_body, admin_token = login("foundation-admin", env["ADMIN_PASSWORD"])
    admin_id = user_id(admin_body)
    if admin_status != 200 or not admin_token or not admin_id:
        mark("shared_drive_members", "fail", http=admin_status, note="admin login did not return a user id")
        stop("admin login did not return a user id")
        return

    editor_status, editor_id, editor_token, editor_error = ensure_user(
        admin_token, "user-a", env["USER_A_PASSWORD"], "user-a@example.com"
    )
    viewer_status, viewer_id, viewer_token, viewer_error = ensure_user(
        admin_token, "user-b", env["USER_B_PASSWORD"], "user-b@example.com"
    )
    stranger_password = ensure_password(RUNTIME / "office-users.env", "USER_C_PASSWORD")
    stranger_status, stranger_id, stranger_token, stranger_error = ensure_user(
        admin_token, "user-c", stranger_password, "user-c@example.com"
    )
    if not editor_token or not editor_id or not viewer_token or not viewer_id or not stranger_token or not stranger_id:
        mark(
            "shared_drive_members",
            "fail",
            editor_http=editor_status,
            viewer_http=viewer_status,
            stranger_http=stranger_status,
            editor_error=editor_error,
            viewer_error=viewer_error,
            stranger_error=stranger_error,
        )
        stop("a member account was not ready")
        return

    list_status, list_raw = request("GET", "/api/drives", token=admin_token)
    drives = json_body(list_raw) if list_status == 200 else []
    drive = None
    if isinstance(drives, list):
        for item in drives:
            if isinstance(item, dict) and item.get("name") == DRIVE_NAME and item.get("kind") == "shared":
                drive = item
                break
    created_http = None
    if drive is None:
        created_http, created_raw = request(
            "POST",
            "/api/drives",
            token=admin_token,
            body={"kind": "shared", "name": DRIVE_NAME, "owner": {"type": "user", "id": admin_id}},
        )
        created = json_body(created_raw) if created_http == 201 else None
        drive = created if isinstance(created, dict) else None
    drive_id = drive.get("id") if isinstance(drive, dict) else None
    root_id = drive.get("root_folder_id") if isinstance(drive, dict) else None
    if not isinstance(drive_id, str) or not isinstance(root_id, str):
        mark("shared_drive_members", "fail", http=created_http or list_status, note="shared drive was not created")
        stop("shared drive was not created")
        return

    editor_member, _ = request(
        "POST",
        f"/api/drives/{drive_id}/members",
        token=admin_token,
        body={"subject": {"type": "user", "id": editor_id}, "role": "editor"},
    )
    viewer_member, _ = request(
        "POST",
        f"/api/drives/{drive_id}/members",
        token=admin_token,
        body={"subject": {"type": "user", "id": viewer_id}, "role": "viewer"},
    )
    editor_sees = sees_drive(editor_token, drive_id)
    viewer_sees = sees_drive(viewer_token, drive_id)
    stranger_sees = sees_drive(stranger_token, drive_id)
    members_ok = (
        editor_member in (200, 201)
        and viewer_member in (200, 201)
        and editor_sees
        and viewer_sees
        and not stranger_sees
    )
    mark(
        "shared_drive_members",
        "pass" if members_ok else "fail",
        drive_id=drive_id,
        editor_http=editor_member,
        viewer_http=viewer_member,
        editor_lists_drive=editor_sees,
        viewer_lists_drive=viewer_sees,
        stranger_lists_drive=stranger_sees,
    )

    file_ids: dict[str, str] = {}
    upload_http: dict[str, int] = {}
    for kind in ("docx", "xlsx", "pptx"):
        filename = f"office-check-{secrets.token_hex(4)}.{kind}"
        content = office_bytes(kind)
        body, boundary = multipart(root_id, filename, content, MIMES[kind])
        status, raw = request(
            "POST",
            "/api/files/upload",
            token=editor_token,
            data=body,
            headers={"Content-Type": f"multipart/form-data; boundary={boundary}"},
        )
        uploaded = json_body(raw) if status == 201 else None
        upload_http[kind] = status
        if isinstance(uploaded, dict) and isinstance(uploaded.get("id"), str):
            file_ids[kind] = uploaded["id"]
    upload_ok = all(upload_http[kind] == 201 and kind in file_ids for kind in ("docx", "xlsx", "pptx"))
    mark("upload_three_formats", "pass" if upload_ok else "fail", http=upload_http, file_ids=file_ids)

    file_id = file_ids.get("docx")
    if not file_id:
        for name in (
            "editor_host_path",
            "editor_url_unauthorized",
            "editor_url_no_grant",
            "viewer_put_denied",
            "revoke_denies_token",
            "putfile_original_file",
        ):
            mark(name, "insufficient", note="upload did not return a docx file id")
        return

    editor_http, editor_raw = request(
        "GET",
        f"/api/wopi/editor-url?file_id={encode_uri_component(file_id)}&action=edit",
        token=editor_token,
    )
    fields = editor_fields(editor_raw) if editor_http == 200 else None
    host_http = None
    form_seen = False
    if fields:
        page = host_path(file_id, fields[1])
        host_http, host_raw = request("GET", page)
        form_seen = b"wopi_form" in host_raw and b'name="wopi_frame"' in host_raw
        prefix_ok = page.startswith("/wopi/edit/")
    else:
        prefix_ok = False
    mark(
        "editor_host_path",
        "pass" if editor_http == 200 and fields and prefix_ok and host_http == 200 and form_seen else "fail",
        http=editor_http,
        host_http=host_http,
        path_prefix="/wopi/edit/",
        host_form=form_seen,
    )

    anon_http, anon_raw = request(
        "GET",
        f"/api/wopi/editor-url?file_id={encode_uri_component(file_id)}&action=edit",
    )
    mark(
        "editor_url_unauthorized",
        "pass" if anon_http == 401 else "fail",
        http=anon_http,
        error_type=error_type(anon_raw),
    )

    stranger_http, stranger_raw = request(
        "GET",
        f"/api/wopi/editor-url?file_id={encode_uri_component(file_id)}&action=edit",
        token=stranger_token,
    )
    mark(
        "editor_url_no_grant",
        "pass" if stranger_http == 404 else "fail",
        http=stranger_http,
        error_type=error_type(stranger_raw),
    )

    view_http, view_raw = request(
        "GET",
        f"/api/wopi/editor-url?file_id={encode_uri_component(file_id)}&action=edit",
        token=viewer_token,
    )
    view_fields = editor_fields(view_raw) if view_http == 200 else None
    info_http = None
    can_write = None
    put_http = None
    if view_fields:
        info_http, info_raw = request(
            "GET",
            f"/wopi/files/{encode_uri_component(file_id)}?access_token={encode_uri_component(view_fields[1])}",
        )
        info = json_body(info_raw) if info_http == 200 else None
        if isinstance(info, dict):
            can_write = info.get("UserCanWrite")
        put_http, _ = request(
            "POST",
            f"/wopi/files/{encode_uri_component(file_id)}/contents?access_token={encode_uri_component(view_fields[1])}",
            data=b"viewer-denied",
            headers={"Content-Type": "application/octet-stream"},
        )
    viewer_ok = (
        view_fields is not None
        and can_write is False
        and put_http in (401, 404)
    )
    mark(
        "viewer_put_denied",
        "pass" if viewer_ok else "fail",
        editor_http=view_http,
        check_file_info_http=info_http,
        user_can_write=can_write,
        put_http=put_http,
    )

    wopi_token = fields[1] if fields else None
    if not wopi_token:
        mark("putfile_original_file", "insufficient", note="editor URL did not return a token")
        mark("revoke_denies_token", "insufficient", note="editor URL did not return a token")
        return

    payload = b"baidudisk-office-putfile\n" + secrets.token_hex(8).encode()
    put_status, _ = request(
        "POST",
        f"/wopi/files/{encode_uri_component(file_id)}/contents?access_token={encode_uri_component(wopi_token)}",
        data=payload,
        headers={"Content-Type": "application/octet-stream"},
    )
    get_status, get_raw = request("GET", f"/api/files/{encode_uri_component(file_id)}", token=editor_token)
    list_status, list_files_raw = request(
        "GET",
        f"/api/files?folder_id={encode_uri_component(root_id)}",
        token=editor_token,
    )
    listed = json_body(list_files_raw) if list_status == 200 else []
    still_listed = isinstance(listed, list) and any(
        isinstance(item, dict) and item.get("id") == file_id for item in listed
    )
    bytes_match = get_status == 200 and get_raw == payload
    mark(
        "putfile_original_file",
        "pass" if put_status == 200 and bytes_match and still_listed else "fail",
        file_id=file_id,
        file_id_unchanged=bytes_match and still_listed,
        put_http=put_status,
        get_http=get_status,
        byte_length=len(payload),
        put_sha256=hashlib.sha256(payload).hexdigest(),
        get_sha256=hashlib.sha256(get_raw).hexdigest() if get_status == 200 else None,
        bytes_match=bytes_match,
        still_listed=still_listed,
    )

    remove_status, _ = request(
        "DELETE",
        f"/api/drives/{drive_id}/members/user/{editor_id}",
        token=admin_token,
    )
    denied_http, _ = request(
        "GET",
        f"/wopi/files/{encode_uri_component(file_id)}?access_token={encode_uri_component(wopi_token)}",
    )
    mark(
        "revoke_denies_token",
        "pass" if remove_status == 204 and denied_http != 200 else "fail",
        remove_http=remove_status,
        check_file_info_http=denied_http,
    )
    request(
        "POST",
        f"/api/drives/{drive_id}/members",
        token=admin_token,
        body={"subject": {"type": "user", "id": editor_id}, "role": "editor"},
    )


def main() -> int:
    items = blank_items()
    blocked = None
    try:
        blocked = stack_blocked()
        if blocked is None:
            run(items)
    except Exception as exc:
        sys.stderr.write(redact(f"{type(exc).__name__}: {exc}") + "\n")
    finally:
        write_report(items, blocked)
    summary = {name: item["status"] for name, item in items.items()}
    print(json.dumps({"blocked": blocked, "items": summary}, indent=2))
    if blocked is not None:
        return 1
    if any(items[name]["status"] != "pass" for name in LIVE_ITEMS):
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main())
