#!/usr/bin/env python3
"""Re-run the phase-1 transfer checks against the local controls proxy.

Reads .foundation/local.env at runtime. Writes docs/evidence/controls.json.
Does not print passwords, keys, tunnel hostnames, or file bytes.
"""

from __future__ import annotations

import base64
import hashlib
import json
import secrets
import shutil
import struct
import subprocess
import sys
import time
import urllib.error
import urllib.parse
import urllib.request
import zlib
from concurrent.futures import ThreadPoolExecutor
from datetime import datetime
from pathlib import Path
from zoneinfo import ZoneInfo

ROOT = Path(__file__).resolve().parents[1]
RUNTIME = ROOT / ".foundation"
EVIDENCE = ROOT / "docs" / "evidence" / "controls.json"
BASE = "http://127.0.0.1:8086"
HTTPS = "https://127.0.0.1:8443/api/config"

CHECKS = (
    "accounts_ready",
    "default_text_download",
    "default_png_download",
    "watermark_text",
    "watermark_png",
    "org_downloads_disabled",
    "user_download_denied",
    "user_a_own_download",
    "download_limit",
    "max_zero",
    "user_policy_write",
    "parallel_limit",
    "https_local",
    "https_public",
    "aes256",
)


def load_env() -> dict[str, str]:
    vals: dict[str, str] = {}
    for line in (RUNTIME / "local.env").read_text().splitlines():
        if line and not line.startswith("#") and "=" in line:
            key, value = line.split("=", 1)
            vals[key] = value
    return vals


def secret_values(env: dict[str, str]) -> list[str]:
    values = [item for item in env.values() if item]
    kms = RUNTIME / "kms-secret"
    if kms.exists():
        text = kms.read_text().strip()
        if text:
            values.append(text)
            if ":" in text:
                values.append(text.split(":", 1)[1])
    return sorted(set(values), key=len, reverse=True)


def redact(text: str, env: dict[str, str]) -> str:
    for value in secret_values(env):
        text = text.replace(value, "REDACTED")
    out = []
    for line in text.splitlines():
        lowered = line.lower()
        if "postgres://" in lowered:
            line = "postgres://REDACTED"
        if "://" in line and "127.0.0.1" not in line and "localhost" not in line:
            line = "https://REDACTED"
        out.append(line)
    return "\n".join(out)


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
    try:
        return json.loads(raw.decode())
    except (UnicodeDecodeError, json.JSONDecodeError):
        return None


def denial(reason: str) -> bytes:
    return f'{{"error_type":"DownloadDenied","reason":"{reason}"}}'.encode()


def is_exact_denial(status: int, raw: bytes, reason: str, banned: list[bytes]) -> bool:
    return status == 403 and raw == denial(reason) and all(raw != item for item in banned)


def multipart(folder_id: str, filename: str, content: bytes, content_type: str) -> tuple[bytes, str]:
    boundary = "----baidudisk" + hashlib.sha256(content).hexdigest()[:12]
    body = b"".join(
        [
            f'--{boundary}\r\nContent-Disposition: form-data; name="folder_id"\r\n\r\n{folder_id}\r\n'.encode(),
            (
                f'--{boundary}\r\nContent-Disposition: form-data; name="file"; filename="{filename}"\r\n'
                f"Content-Type: {content_type}\r\n\r\n"
            ).encode()
            + content
            + b"\r\n",
            f"--{boundary}--\r\n".encode(),
        ]
    )
    return body, boundary


def white_png(width: int, height: int) -> bytes:
    raw = b"".join(b"\x00" + b"\xff\xff\xff" * width for _ in range(height))

    def chunk(tag: bytes, data: bytes) -> bytes:
        return struct.pack(">I", len(data)) + tag + data + struct.pack(">I", zlib.crc32(tag + data) & 0xFFFFFFFF)

    ihdr = struct.pack(">IIBBBBB", width, height, 8, 2, 0, 0, 0)
    return b"\x89PNG\r\n\x1a\n" + chunk(b"IHDR", ihdr) + chunk(b"IDAT", zlib.compress(raw)) + chunk(b"IEND", b"")


def paeth(left: int, up: int, upper_left: int) -> int:
    estimate = left + up - upper_left
    if abs(estimate - left) <= abs(estimate - up) and abs(estimate - left) <= abs(estimate - upper_left):
        return left
    if abs(estimate - up) <= abs(estimate - upper_left):
        return up
    return upper_left


def decode_png_rgb(data: bytes):
    if not data.startswith(b"\x89PNG\r\n\x1a\n"):
        return None
    pos = 8
    width = height = None
    color = None
    idat = b""
    while pos + 8 <= len(data):
        length = struct.unpack(">I", data[pos : pos + 4])[0]
        tag = data[pos + 4 : pos + 8]
        chunk = data[pos + 8 : pos + 8 + length]
        pos += 12 + length
        if tag == b"IHDR":
            width, height, bit, color, _comp, _filter, interlace = struct.unpack(">IIBBBBB", chunk)
            if bit != 8 or color not in (2, 6) or interlace != 0:
                return None
        elif tag == b"IDAT":
            idat += chunk
        elif tag == b"IEND":
            break
    if width is None or height is None or color is None:
        return None
    bpp = 4 if color == 6 else 3
    raw = zlib.decompress(idat)
    stride = width * bpp
    rows = []
    index = 0
    prev = bytearray(stride)
    for _ in range(height):
        filt = raw[index]
        index += 1
        scan = raw[index : index + stride]
        index += stride
        out = bytearray(stride)
        for column in range(stride):
            left = out[column - bpp] if column >= bpp else 0
            up = prev[column]
            upper_left = prev[column - bpp] if column >= bpp else 0
            value = scan[column]
            if filt == 0:
                out[column] = value
            elif filt == 1:
                out[column] = (value + left) & 255
            elif filt == 2:
                out[column] = (value + up) & 255
            elif filt == 3:
                out[column] = (value + ((left + up) // 2)) & 255
            elif filt == 4:
                out[column] = (value + paeth(left, up, upper_left)) & 255
            else:
                return None
        row = [bytes(out[x * bpp : x * bpp + 3]) for x in range(width)]
        rows.append(row)
        prev = out
    return width, height, rows


def darker_white_pixel(original: bytes, painted: bytes) -> bool:
    before = decode_png_rgb(original)
    after = decode_png_rgb(painted)
    if not before or not after or before[0] != after[0] or before[1] != after[1]:
        return False
    _width, height, _rows = before
    for y in range(height):
        for old, new in zip(before[2][y], after[2][y]):
            if old == b"\xff\xff\xff" and min(new) < 250:
                return True
    return False


def login(username: str, password: str):
    status, _headers, raw = request("POST", "/api/auth/login", body={"username": username, "password": password})
    parsed = json_body(raw) or {}
    token = parsed.get("access_token") if status == 200 else None
    user = parsed.get("user", {}).get("full", {}).get("user", {}) if isinstance(parsed, dict) else {}
    return status, token, user.get("id"), user.get("role")


def personal_folder(token: str) -> str:
    status, _headers, raw = request("GET", "/api/folders", token=token)
    if status != 200:
        raise RuntimeError(f"folder list status {status}")
    for folder in json_body(raw) or []:
        if folder.get("name") == "Personal":
            return folder["id"]
    raise RuntimeError("personal folder missing")


def upload(token: str, folder_id: str, filename: str, content: bytes, content_type: str):
    body, boundary = multipart(folder_id, filename, content, content_type)
    status, _headers, raw = request(
        "POST",
        "/api/files/upload",
        token=token,
        data=body,
        headers={"Content-Type": f"multipart/form-data; boundary={boundary}"},
    )
    parsed = json_body(raw) or {}
    return status, parsed.get("id"), parsed.get("content_hash")


def policy_flags(token: str):
    status, _headers, raw = request("GET", "/api/controls/policy", token=token)
    parsed = json_body(raw) or {}
    return status, parsed.get("watermark_enabled"), parsed.get("downloads_enabled")


def put_policy(token: str, watermark: bool, downloads: bool):
    status, _headers, raw = request(
        "PUT",
        "/api/controls/policy",
        token=token,
        body={"watermark_enabled": watermark, "downloads_enabled": downloads},
    )
    return status, raw


def file_tally(token: str, file_id: str):
    status, _headers, raw = request("GET", f"/api/controls/files/{file_id}", token=token)
    parsed = json_body(raw) or {}
    return status, parsed.get("downloads_used"), parsed.get("max_downloads_per_user")


def mc_bytes(*args: str) -> subprocess.CompletedProcess[bytes]:
    return subprocess.run(
        [str(RUNTIME / "bin" / "mc"), "--config-dir", str(RUNTIME / "mc"), *args],
        capture_output=True,
        check=False,
    )


def mc_text(*args: str) -> subprocess.CompletedProcess[str]:
    return subprocess.run(
        [str(RUNTIME / "bin" / "mc"), "--config-dir", str(RUNTIME / "mc"), *args],
        text=True,
        capture_output=True,
        check=False,
    )


def object_blob(content_hash: str | None) -> bytes | None:
    if not content_hash:
        return None
    listed = mc_text("ls", "--recursive", "foundation/baidudisk-test")
    if listed.returncode != 0:
        return None
    key = None
    for line in listed.stdout.splitlines():
        if content_hash in line:
            key = line.split()[-1]
            break
    if not key:
        return None
    blob = mc_bytes("cat", f"foundation/baidudisk-test/{key}")
    if blob.returncode != 0:
        return None
    return blob.stdout


def encryption_lines(text: str, env: dict[str, str]) -> list[str]:
    kept = []
    for line in redact(text, env).splitlines():
        lowered = line.lower()
        if any(word in lowered for word in ("encrypt", "sse", "aes", "kms", "server-side")):
            kept.append(line.strip())
    return kept[:40]


def shanghai_day() -> str:
    return datetime.now(ZoneInfo("Asia/Shanghai")).date().isoformat()


def main() -> int:
    env = load_env()
    report: dict = {name: {"status": "not_run", "reason": "not reached"} for name in CHECKS}

    def mark(name: str, status: str, **detail):
        clean = {}
        for key, value in detail.items():
            if isinstance(value, str):
                clean[key] = redact(value, env)
            else:
                clean[key] = value
        report[name] = {"status": status, **clean}

    def finish() -> int:
        EVIDENCE.parent.mkdir(parents=True, exist_ok=True)
        EVIDENCE.write_text(json.dumps(report, indent=2) + "\n")
        summary = {name: report[name]["status"] for name in CHECKS}
        print(json.dumps(summary, indent=2))
        return 0 if all(item in ("pass", "not_run") for item in summary.values()) else 1

    try:
        run(env, mark)
    except Exception as exc:
        report["harness_error"] = {"status": "fail", "error": type(exc).__name__}
    return finish()


def run(env: dict[str, str], mark) -> None:
    config_status, _headers, config_raw = request("GET", "/api/config")
    config = json_body(config_raw) or {}
    if config_status != 200:
        mark("accounts_ready", "fail", http=config_status)
        mark("https_local", "not_run", reason="public HTTP entry was not ready")
        mark("aes256", "not_run", reason="public HTTP entry was not ready")
        return

    if config.get("initialized") is False:
        request(
            "POST",
            "/api/setup",
            body={
                "username": "foundation-admin",
                "email": "foundation-admin@example.com",
                "password": env["ADMIN_PASSWORD"],
            },
        )

    admin_status, admin_token, _admin_id, admin_role = login("foundation-admin", env["ADMIN_PASSWORD"])
    if admin_status != 200 or not admin_token:
        mark("accounts_ready", "fail", http=admin_status, who="admin")
        return

    for username, password, email in (
        ("user-a", env["USER_A_PASSWORD"], "user-a@example.com"),
        ("user-b", env["USER_B_PASSWORD"], "user-b@example.com"),
    ):
        status, token, _user_id, _role = login(username, password)
        if status != 200 or not token:
            request(
                "POST",
                "/api/admin/users",
                token=admin_token,
                body={"username": username, "email": email, "password": password, "role": "user"},
            )

    a_status, a_token, a_id, _a_role = login("user-a", env["USER_A_PASSWORD"])
    b_status, b_token, b_id, _b_role = login("user-b", env["USER_B_PASSWORD"])
    if not (a_token and b_token and a_id and b_id and admin_role in ("owner", "admin")):
        mark("accounts_ready", "fail", admin_role=admin_role or "missing", a=a_status, b=b_status)
        return
    mark("accounts_ready", "pass", admin_role=admin_role)

    put_policy(admin_token, False, True)
    for user_id in (a_id, b_id):
        request("DELETE", f"/api/controls/users/{user_id}", token=admin_token)

    folder_b = personal_folder(b_token)
    folder_a = personal_folder(a_token)
    nonce = secrets.token_hex(8)
    text = f"controls-text-{nonce}\n".encode()
    own = f"controls-user-a-{nonce}\n".encode()
    png = white_png(32, 16)
    text_status, text_id, _text_hash = upload(b_token, folder_b, f"controls-text-{nonce}.txt", text, "text/plain")
    png_status, png_id, png_hash = upload(b_token, folder_b, f"controls-white-{nonce}.png", png, "image/png")
    own_status, own_id, _own_hash = upload(a_token, folder_a, f"controls-a-{nonce}.txt", own, "text/plain")
    if not (text_status == 201 and text_id and png_status == 201 and png_id and own_status == 201 and own_id):
        mark("default_text_download", "fail", text_http=text_status, png_http=png_status, own_http=own_status)
        return

    text_http, _text_headers, text_body = request("GET", f"/api/files/{text_id}", token=b_token)
    png_http, _png_headers, png_body = request("GET", f"/api/files/{png_id}", token=b_token)
    mark(
        "default_text_download",
        "pass" if text_http == 200 and text_body == text else "fail",
        http=text_http,
        sha256=hashlib.sha256(text_body).hexdigest(),
        matches_upload=text_body == text,
    )
    mark(
        "default_png_download",
        "pass" if png_http == 200 and png_body == png else "fail",
        http=png_http,
        sha256=hashlib.sha256(png_body).hexdigest(),
        matches_upload=png_body == png,
    )

    put_policy(admin_token, True, True)
    day = shanghai_day()
    marked_http, marked_headers, marked_body = request("GET", f"/api/files/{text_id}", token=b_token)
    watermark = header(marked_headers, "x-baidudisk-watermark")
    mark(
        "watermark_text",
        "pass" if marked_http == 200 and marked_body == text and watermark == f"user-b {day}" else "fail",
        http=marked_http,
        body_unchanged=marked_body == text,
        header_present=watermark == f"user-b {day}",
    )
    image_http, image_headers, image_body = request("GET", f"/api/files/{png_id}", token=b_token)
    image_header = header(image_headers, "x-baidudisk-watermark")
    stored = object_blob(png_hash)
    stored_original = stored is not None and png in stored and image_body not in stored
    pixel = image_http == 200 and darker_white_pixel(png, image_body)
    mark(
        "watermark_png",
        "pass" if image_body != png and pixel and stored_original and image_header == f"user-b {day}" else "fail",
        http=image_http,
        content_type=header(image_headers, "content-type"),
        body_differs=image_body != png,
        white_pixel_darker=pixel,
        stored_object_is_original=stored_original,
        header_present=image_header == f"user-b {day}",
    )

    put_policy(admin_token, False, False)
    banned = [text, png, own]
    file_deny = request("GET", f"/api/files/{text_id}", token=b_token)
    folder_deny = request("GET", f"/api/folders/{folder_b}/download", token=b_token)
    batch_deny = request("GET", f"/api/batch/download?file_ids={urllib.parse.quote(text_id)}", token=b_token)
    org_ok = all(
        is_exact_denial(status, raw, "org_downloads_disabled", banned) and not raw.startswith(b"PK")
        for status, _headers, raw in (file_deny, folder_deny, batch_deny)
    )
    mark(
        "org_downloads_disabled",
        "pass" if org_ok else "fail",
        file_http=file_deny[0],
        folder_http=folder_deny[0],
        batch_http=batch_deny[0],
        file_is_payload=file_deny[2] in banned,
        folder_is_zip=folder_deny[2].startswith(b"PK"),
        batch_is_zip=batch_deny[2].startswith(b"PK"),
    )

    put_policy(admin_token, False, True)
    request("PUT", f"/api/controls/users/{b_id}", token=admin_token, body={"download_allowed": False})
    denied_b = request("GET", f"/api/files/{text_id}", token=b_token)
    allowed_a = request("GET", f"/api/files/{own_id}", token=a_token)
    mark(
        "user_download_denied",
        "pass" if is_exact_denial(denied_b[0], denied_b[2], "user_downloads_disabled", banned) else "fail",
        http=denied_b[0],
        body_is_payload=denied_b[2] in banned,
    )
    mark(
        "user_a_own_download",
        "pass" if allowed_a[0] == 200 and allowed_a[2] == own else "fail",
        http=allowed_a[0],
        matches_upload=allowed_a[2] == own,
    )

    request("DELETE", f"/api/controls/users/{b_id}", token=admin_token)
    request(
        "PUT",
        f"/api/controls/files/{text_id}",
        token=admin_token,
        body={"download_allowed": True, "max_downloads_per_user": 2},
    )
    limit_results = [request("GET", f"/api/files/{text_id}", token=b_token) for _ in range(3)]
    tally_status, used, max_value = file_tally(b_token, text_id)
    limit_ok = (
        limit_results[0][0] == 200
        and limit_results[0][2] == text
        and limit_results[1][0] == 200
        and limit_results[1][2] == text
        and is_exact_denial(limit_results[2][0], limit_results[2][2], "download_limit_reached", banned)
        and tally_status == 200
        and used == 2
        and max_value == 2
    )
    mark(
        "download_limit",
        "pass" if limit_ok else "fail",
        statuses=[item[0] for item in limit_results],
        tally=used,
        max=max_value,
    )

    zero_body = f"controls-zero-{nonce}\n".encode()
    zero_status, zero_id, _zero_hash = upload(b_token, folder_b, f"controls-zero-{nonce}.txt", zero_body, "text/plain")
    if zero_status != 201 or not zero_id:
        mark("max_zero", "fail", upload_http=zero_status)
    else:
        request(
            "PUT",
            f"/api/controls/files/{zero_id}",
            token=admin_token,
            body={"download_allowed": True, "max_downloads_per_user": 0},
        )
        zero_download = request("GET", f"/api/files/{zero_id}", token=b_token)
        zero_tally_status, zero_used, _zero_max = file_tally(b_token, zero_id)
        mark(
            "max_zero",
            "pass"
            if is_exact_denial(zero_download[0], zero_download[2], "download_limit_reached", banned + [zero_body])
            and zero_tally_status == 200
            and zero_used == 0
            else "fail",
            http=zero_download[0],
            tally=zero_used,
            body_is_payload=zero_download[2] == zero_body,
        )

    put_policy(admin_token, True, True)
    before_status, before_watermark, before_downloads = policy_flags(admin_token)
    user_write_status, user_write_raw = put_policy(a_token, False, False)
    after_status, after_watermark, after_downloads = policy_flags(admin_token)
    unchanged = (
        before_status == 200
        and after_status == 200
        and before_watermark is True
        and before_downloads is True
        and after_watermark is True
        and after_downloads is True
    )
    mark(
        "user_policy_write",
        "pass" if user_write_status == 403 and user_write_raw == b'{"error_type":"Forbidden"}' and unchanged else "fail",
        http=user_write_status,
        flags_unchanged=unchanged,
    )
    put_policy(admin_token, False, True)

    race_body = f"controls-race-{nonce}\n".encode()
    fresh_status, fresh_id, _fresh_hash = upload(b_token, folder_b, f"controls-race-{nonce}.txt", race_body, "text/plain")
    if fresh_status != 201 or not fresh_id:
        mark("parallel_limit", "fail", upload_http=fresh_status)
    else:
        request(
            "PUT",
            f"/api/controls/files/{fresh_id}",
            token=admin_token,
            body={"download_allowed": True, "max_downloads_per_user": 1},
        )
        with ThreadPoolExecutor(max_workers=2) as pool:
            races = list(pool.map(lambda _n: request("GET", f"/api/files/{fresh_id}", token=b_token), (1, 2)))
        race_tally_status, race_used, _race_max = file_tally(b_token, fresh_id)
        statuses = sorted(item[0] for item in races)
        denied = next((item for item in races if item[0] == 403), None)
        allowed = next((item for item in races if item[0] == 200), None)
        race_ok = (
            statuses == [200, 403]
            and allowed is not None
            and allowed[2] == race_body
            and denied is not None
            and is_exact_denial(denied[0], denied[2], "download_limit_reached", banned + [race_body])
            and race_tally_status == 200
            and race_used == 1
        )
        mark("parallel_limit", "pass" if race_ok else "fail", statuses=statuses, tally=race_used)

    https_local(mark)
    https_public(mark, env)
    aes256(mark, env, b_token, folder_b)


def https_local(mark) -> None:
    proc = subprocess.run(
        ["curl", "--cacert", str(RUNTIME / "tls" / "dev.crt"), "-sS", "--max-time", "20", HTTPS],
        capture_output=True,
        text=True,
        check=False,
    )
    parsed = {}
    try:
        parsed = json.loads(proc.stdout)
    except json.JSONDecodeError:
        parsed = {}
    version = parsed.get("version")
    mark(
        "https_local",
        "pass" if proc.returncode == 0 and version == "0.10.1" else "fail",
        version=version,
        curl_exit=proc.returncode,
        scope="loopback",
    )


def https_public(mark, env: dict[str, str]) -> None:
    if shutil.which("cloudflared") is None:
        mark("https_public", "not_run", reason="cloudflared is not installed")
        return
    proc = subprocess.Popen(
        ["cloudflared", "tunnel", "--url", "http://127.0.0.1:8086", "--no-autoupdate"],
        stdout=subprocess.PIPE,
        stderr=subprocess.STDOUT,
        text=True,
    )
    host = None
    try:
        assert proc.stdout is not None
        for _ in range(80):
            line = proc.stdout.readline()
            if not line:
                break
            if "https://" in line and "trycloudflare.com" in line:
                for token in line.split():
                    if token.startswith("https://") and "trycloudflare.com" in token:
                        host = token.strip().rstrip(".,)")
                        break
            if host:
                break
        if not host:
            mark("https_public", "not_run", reason="cloudflared did not publish an address")
            return
        version = None
        curl_exit = None
        for _ in range(15):
            fetched = subprocess.run(
                ["curl", "-sS", "--max-time", "20", host.rstrip("/") + "/api/config"],
                capture_output=True,
                text=True,
                check=False,
            )
            curl_exit = fetched.returncode
            try:
                version = json.loads(fetched.stdout).get("version")
            except json.JSONDecodeError:
                version = None
            if curl_exit == 0 and version == "0.10.1":
                break
            time.sleep(2)
        reason = (
            "a temporary tunnel only fetched /api/config from the loopback proxy; "
            "that is not a production or public HTTPS deployment"
        )
        mark(
            "https_public",
            "insufficient",
            version=version,
            curl_exit=curl_exit,
            hostname_stored=False,
            reason=reason,
        )
    finally:
        proc.kill()
        proc.wait(timeout=10)
        del host


def tmux_cmd() -> list[str]:
    conf = Path("/exec-daemon/tmux.portal.conf")
    if conf.exists():
        return ["tmux", "-f", str(conf)]
    return ["tmux"]


def restart_minio_with_local_kms(env: dict[str, str]) -> str | None:
    secret_path = RUNTIME / "kms-secret"
    if not secret_path.exists():
        secret_path.write_text("baidudisk:" + base64.b64encode(secrets.token_bytes(32)).decode() + "\n")
        secret_path.chmod(0o600)
    starter = RUNTIME / "start-minio.sh"
    starter.write_text(
        "\n".join(
            [
                "#!/bin/bash",
                "set -euo pipefail",
                f"export MINIO_ROOT_USER={shlex_quote(env['MINIO_ACCESS_KEY'])}",
                f"export MINIO_ROOT_PASSWORD={shlex_quote(env['MINIO_SECRET_KEY'])}",
                f"export MINIO_KMS_SECRET_KEY_FILE={shlex_quote(str(secret_path))}",
                (
                    f"exec {shlex_quote(str(RUNTIME / 'bin' / 'minio'))} server --address 127.0.0.1:9000 "
                    f"{shlex_quote(str(RUNTIME / 'minio-data'))} > {shlex_quote(str(RUNTIME / 'minio-kms.log'))} 2>&1"
                ),
                "",
            ]
        )
    )
    starter.chmod(0o700)
    tmux = tmux_cmd()
    subprocess.run(tmux + ["kill-session", "-t", "foundation-minio"], check=False, capture_output=True)
    for _ in range(40):
        try:
            urllib.request.urlopen("http://127.0.0.1:9000/minio/health/live", timeout=2)
            time.sleep(0.25)
        except (urllib.error.URLError, TimeoutError, ConnectionError):
            break
    subprocess.run(
        tmux + ["new-session", "-d", "-s", "foundation-minio", "-c", str(RUNTIME), "--", "bash", str(starter)],
        check=False,
        capture_output=True,
    )
    for _ in range(40):
        try:
            with urllib.request.urlopen("http://127.0.0.1:9000/minio/health/live", timeout=2) as resp:
                if resp.status == 200:
                    return None
        except (urllib.error.URLError, TimeoutError, ConnectionError):
            time.sleep(0.5)
    return "minio did not become ready after a local KMS key was added"


def shlex_quote(value: str) -> str:
    return "'" + value.replace("'", "'\"'\"'") + "'"


def aes256(mark, env: dict[str, str], token: str, folder_id: str) -> None:
    before = mc_text("encrypt", "info", "foundation/baidudisk-test")
    before_text = redact((before.stdout or "") + (before.stderr or ""), env)
    enabled = mc_text("encrypt", "set", "sse-s3", "foundation/baidudisk-test")
    enabled_text = redact((enabled.stdout or "") + (enabled.stderr or ""), env)
    if enabled.returncode != 0 and "KMS is not configured" in enabled_text:
        restart_error = restart_minio_with_local_kms(env)
        if restart_error:
            mark(
                "aes256",
                "insufficient",
                before=encryption_lines(before_text, env) or before_text.splitlines()[:20],
                reason=restart_error,
                objects_uploaded_before_switch="not_claimed_encrypted",
            )
            return
        enabled = mc_text("encrypt", "set", "sse-s3", "foundation/baidudisk-test")
        enabled_text = redact((enabled.stdout or "") + (enabled.stderr or ""), env)
    if enabled.returncode != 0:
        mark(
            "aes256",
            "insufficient",
            before=encryption_lines(before_text, env) or before_text.splitlines()[:20],
            reason="the server refused SSE-S3",
            server_message=enabled_text.splitlines()[:20],
            objects_uploaded_before_switch="not_claimed_encrypted",
        )
        return
    content = f"controls-after-sse-{secrets.token_hex(8)}\n".encode()
    status, file_id, content_hash = upload(token, folder_id, f"controls-after-sse-{secrets.token_hex(8)}.txt", content, "text/plain")
    if status != 201 or not file_id:
        time.sleep(1)
        status, file_id, content_hash = upload(token, folder_id, f"controls-after-sse-{secrets.token_hex(8)}.txt", content, "text/plain")
    if status != 201 or not file_id:
        mark(
            "aes256",
            "fail",
            before=encryption_lines(before_text, env) or before_text.splitlines()[:20],
            upload_http=status,
            objects_uploaded_before_switch="not_claimed_encrypted",
        )
        return
    listed = mc_text("ls", "--recursive", "foundation/baidudisk-test")
    key = None
    for line in listed.stdout.splitlines():
        if content_hash and content_hash in line:
            key = line.split()[-1]
            break
    stat = mc_text("stat", "--json", f"foundation/baidudisk-test/{key}") if key else None
    stat_text = ""
    if stat is not None:
        stat_text = (stat.stdout or "") + (stat.stderr or "")
    algorithm = encryption_lines(stat_text, env)
    downloaded = request("GET", f"/api/files/{file_id}", token=token)
    plaintext_matches = downloaded[0] == 200 and downloaded[2] == content
    saw_aes = any("aes256" in line.lower() or "sse-s3" in line.lower() for line in algorithm)
    if algorithm and plaintext_matches:
        result = "insufficient"
        reason = "local MinIO KMS and SSE-S3 are not a measurement of the company object store"
    elif plaintext_matches and not algorithm:
        result = "insufficient"
        reason = "the local object had no SSE response; this is not the company object store"
    else:
        result = "fail"
        reason = "the local MinIO check did not return the uploaded bytes"
    mark(
        "aes256",
        result,
        before=encryption_lines(before_text, env) or before_text.splitlines()[:8],
        local_sse=saw_aes,
        plaintext_matches=plaintext_matches,
        reason=reason,
        objects_uploaded_before_switch="not_claimed_encrypted",
    )


if __name__ == "__main__":
    sys.exit(main())
