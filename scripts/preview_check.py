#!/usr/bin/env python3
from __future__ import annotations

import hashlib
import html
import http.cookiejar
import json
import os
import pathlib
import secrets
import shutil
import subprocess
import time
import urllib.error
import urllib.request

ROOT = pathlib.Path(__file__).resolve().parents[1]
RUNTIME = ROOT / ".foundation"
EVIDENCE = ROOT / "docs" / "evidence"
BASE = "http://127.0.0.1:8086"
FIXTURES = RUNTIME / "preview-fixtures"
DRIVER = RUNTIME / "preview-driver"
CHROME = os.environ.get("CHROME_PATH", "/usr/local/bin/google-chrome")

SPEED_BANDS = {
    0.75: (0.45, 1.05),
    1: (0.7, 1.35),
    1.25: (0.9, 1.6),
    1.5: (1.15, 1.9),
    2: (1.55, 2.6),
}


def load_env() -> dict[str, str]:
    vals: dict[str, str] = {}
    for line in (RUNTIME / "local.env").read_text().splitlines():
        if line and not line.startswith("#") and "=" in line:
            key, value = line.split("=", 1)
            vals[key] = value
    return vals


def request(method: str, path: str, token: str | None = None, body=None, data: bytes | None = None, headers=None):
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


def login(username: str, password: str):
    status, _, raw = request("POST", "/api/auth/login", body={"username": username, "password": password})
    parsed = json_body(raw) or {}
    token = parsed.get("access_token") if status == 200 else None
    return status, token


def personal_folder(token: str) -> str:
    status, _, raw = request("GET", "/api/folders", token=token)
    if status != 200:
        raise SystemExit(f"GET /api/folders returned {status}")
    for folder in json_body(raw) or []:
        if folder.get("name") == "Personal":
            return folder["id"]
    raise SystemExit("Personal folder missing")


def upload(token: str, folder_id: str, filename: str, content: bytes, content_type: str) -> dict:
    boundary = "----baidudisk" + secrets.token_hex(8)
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
    status, _, raw = request(
        "POST",
        "/api/files/upload",
        token=token,
        data=body,
        headers={"Content-Type": f"multipart/form-data; boundary={boundary}"},
    )
    parsed = json_body(raw) or {}
    return {"http": status, "id": parsed.get("id"), "mime_type": parsed.get("mime_type"), "size": parsed.get("size")}


def run(cmd: list[str], cwd: pathlib.Path | None = None) -> subprocess.CompletedProcess[str]:
    return subprocess.run(cmd, cwd=cwd, text=True, capture_output=True, check=False)


def ffmpeg_to(args: list[str], dest: pathlib.Path) -> None:
    proc = run(["ffmpeg", "-y", "-hide_banner", "-loglevel", "error", *args, str(dest)])
    if proc.returncode != 0 or not dest.exists():
        raise SystemExit(proc.stderr[-500:])


def make_fixtures(suffix: str) -> dict[str, pathlib.Path]:
    FIXTURES.mkdir(parents=True, exist_ok=True)
    names = {
        "png": FIXTURES / f"preview-still-{suffix}.png",
        "jpg": FIXTURES / f"preview-photo-{suffix}.jpg",
        "gif": FIXTURES / f"preview-motion-{suffix}.gif",
        "webp": FIXTURES / f"preview-frame-{suffix}.webp",
        "txt": FIXTURES / f"preview-note-{suffix}.txt",
        "pdf": FIXTURES / f"preview-sheet-{suffix}.pdf",
        "mp4": FIXTURES / f"preview-clip-{suffix}.mp4",
        "mp3": FIXTURES / f"preview-tone-{suffix}.mp3",
        "wav": FIXTURES / f"preview-tone-{suffix}.wav",
        "mkv": FIXTURES / f"preview-clip-{suffix}.mkv",
        "html": FIXTURES / f"preview-page-{suffix}.html",
    }
    still = ["-f", "lavfi", "-i", "color=c=red:s=32x32", "-frames:v", "1"]
    ffmpeg_to(still, names["png"])
    ffmpeg_to(["-f", "lavfi", "-i", "color=c=blue:s=32x32", "-frames:v", "1"], names["jpg"])
    ffmpeg_to(["-f", "lavfi", "-i", "color=c=green:s=32x32", "-frames:v", "1"], names["gif"])
    ffmpeg_to(["-f", "lavfi", "-i", "color=c=yellow:s=32x32", "-frames:v", "1"], names["webp"])
    names["txt"].write_text("preview-text-marker\n", encoding="utf-8")
    names["pdf"].write_bytes(
        b"%PDF-1.4\n"
        b"1 0 obj<</Type/Catalog/Pages 2 0 R>>endobj\n"
        b"2 0 obj<</Type/Pages/Count 1/Kids[3 0 R]>>endobj\n"
        b"3 0 obj<</Type/Page/Parent 2 0 R/MediaBox[0 0 200 200]/Contents 4 0 R>>endobj\n"
        b"4 0 obj<</Length 8>>stream\nBT ET\nendstream\nendobj\n"
        b"trailer<</Size 5/Root 1 0 R>>\nstartxref\n0\n%%EOF\n"
    )
    ffmpeg_to(
        [
            "-f", "lavfi", "-i", "testsrc=size=320x240:rate=25:duration=20",
            "-f", "lavfi", "-i", "sine=frequency=440:duration=20",
            "-c:v", "libx264", "-pix_fmt", "yuv420p", "-c:a", "aac", "-shortest",
        ],
        names["mp4"],
    )
    ffmpeg_to(["-f", "lavfi", "-i", "sine=frequency=440:duration=20", "-c:a", "libmp3lame"], names["mp3"])
    ffmpeg_to(["-f", "lavfi", "-i", "sine=frequency=440:duration=20"], names["wav"])
    ffmpeg_to(
        ["-f", "lavfi", "-i", "testsrc=size=64x64:rate=10:duration=1", "-c:v", "libx264", "-pix_fmt", "yuv420p"],
        names["mkv"],
    )
    names["html"].write_text("<!doctype html><title>not-preview</title><p>html-marker</p>\n", encoding="utf-8")
    return names


def denial(token: str | None, file_id: str, prefix: bytes) -> dict:
    status, headers, raw = request(
        "GET",
        f"/api/files/{file_id}?inline=true&original=true",
        token=token,
        headers={"Range": "bytes=0-15"},
    )
    content_type = header(headers, "content-type")
    return {
        "http": status,
        "content_type": content_type,
        "json": "json" in content_type.lower(),
        "body_is_file_prefix": raw[: len(prefix)] == prefix and len(raw) >= len(prefix) and status in (200, 206),
        "byte_length": len(raw),
    }


def authorized_range(token: str, file_id: str, prefix: bytes) -> dict:
    status, headers, raw = request(
        "GET",
        f"/api/files/{file_id}?inline=true&original=true",
        token=token,
        headers={"Range": "bytes=0-15"},
    )
    return {
        "http": status,
        "content_type": header(headers, "content-type"),
        "accept_ranges": header(headers, "accept-ranges"),
        "content_range": header(headers, "content-range"),
        "content_disposition": header(headers, "content-disposition"),
        "prefix_matches": raw == prefix,
        "byte_length": len(raw),
    }


def cookie_roundtrip(username: str, password: str, file_id: str, prefix: bytes) -> dict:
    jar = http.cookiejar.CookieJar()
    opener = urllib.request.build_opener(urllib.request.HTTPCookieProcessor(jar))
    login_req = urllib.request.Request(
        BASE + "/api/auth/login",
        data=json.dumps({"username": username, "password": password}).encode(),
        headers={"Content-Type": "application/json"},
        method="POST",
    )
    with opener.open(login_req, timeout=60) as resp:
        login_status = resp.status
        parsed = json.loads(resp.read().decode())
    access = parsed.get("access_token")
    names = sorted({cookie.name for cookie in jar})
    def open_range():
        read_req = urllib.request.Request(
            BASE + f"/api/files/{file_id}?inline=true&original=true",
            headers={"Range": "bytes=0-15"},
        )
        try:
            with opener.open(read_req, timeout=60) as resp:
                return resp.status, resp.read(), resp.headers.get("content-type", "")
        except urllib.error.HTTPError as exc:
            return exc.code, exc.read(), exc.headers.get("content-type", "")

    read_status, read_body, read_type = open_range()
    logout_req = urllib.request.Request(
        BASE + "/api/auth/logout",
        data=b"{}",
        headers={"Content-Type": "application/json", "Authorization": f"Bearer {access}"},
        method="POST",
    )
    try:
        with opener.open(logout_req, timeout=60) as resp:
            logout_status = resp.status
    except urllib.error.HTTPError as exc:
        logout_status = exc.code
    after_status, after_body, after_type = open_range()
    return {
        "login_http": login_status,
        "cookie_names": names,
        "stream_http": read_status,
        "stream_content_type": read_type,
        "stream_prefix_matches": read_body == prefix,
        "logout_http": logout_status,
        "after_logout_http": after_status,
        "after_logout_json": "json" in after_type.lower(),
        "after_logout_prefix_matches": after_body == prefix,
    }


def transcode_probe() -> dict:
    source = ROOT / "third_party" / "oxicloud"
    frame = source / "src/infrastructure/services/ffmpeg_video_frame_service.rs"
    frame_text = frame.read_text(encoding="utf-8") if frame.exists() else ""
    thumb_line = None
    for line in (RUNTIME / "oxicloud.env").read_text().splitlines():
        if line.startswith("OXICLOUD_ENABLE_VIDEO_THUMBNAILS="):
            thumb_line = line.split("=", 1)[1]
    version = run(["ffmpeg", "-version"]).stdout.splitlines()[:1]
    encodes = []
    for label, size in (("1080p", "1920x1080"), ("2k", "2560x1440"), ("4k", "3840x2160")):
        dest = FIXTURES / f"probe-{label}.mp4"
        started = time.perf_counter()
        proc = run(
            [
                "ffmpeg", "-y", "-hide_banner", "-loglevel", "error",
                "-f", "lavfi", "-i", f"testsrc=size={size}:rate=25:duration=1",
                "-c:v", "libx264", "-pix_fmt", "yuv420p", "-an", str(dest),
            ]
        )
        elapsed = round(time.perf_counter() - started, 3)
        probe = run(
            ["ffprobe", "-v", "error", "-select_streams", "v:0", "-show_entries", "stream=width,height,codec_name", "-of", "json", str(dest)]
        )
        parsed = json.loads(probe.stdout) if probe.returncode == 0 and probe.stdout else {}
        stream = (parsed.get("streams") or [{}])[0]
        encodes.append(
            {
                "label": label,
                "requested": size,
                "ffmpeg_exit": proc.returncode,
                "elapsed_seconds": elapsed,
                "width": stream.get("width"),
                "height": stream.get("height"),
                "codec": stream.get("codec_name"),
                "bytes": dest.stat().st_size if dest.exists() else 0,
            }
        )
        dest.unlink(missing_ok=True)
    rendition_hits = []
    for path in source.rglob("*"):
        if not path.is_file() or path.suffix not in {".rs", ".md"}:
            continue
        if "target" in path.parts:
            continue
        try:
            text = path.read_text(encoding="utf-8", errors="ignore")
        except OSError:
            continue
        if "1080" in text or "3840" in text or "2560" in text:
            relative = str(path.relative_to(ROOT))
            if "bench_video" in relative or "VIDEO-THUMB" in relative or "ffmpeg_video_frame" in relative:
                kind = "thumbnail_input_or_extractor"
            elif "UIUX-ROADMAP" in relative:
                kind = "admin_layout_width"
            else:
                kind = "unclassified"
            rendition_hits.append({"path": relative, "kind": kind})
    unclassified = [item for item in rendition_hits if item["kind"] == "unclassified"]
    return {
        "oxicloud_commit": "bf1b8081289c57c2b9f88eed7c309118efd6c2f5",
        "video_thumbnails_env": thumb_line,
        "ffmpeg_version_line": version[0] if version else None,
        "frame_extractor_scales_to_1024": "min(1024,iw)" in frame_text and "frames:v" in frame_text,
        "frame_extractor_path": "third_party/oxicloud/src/infrastructure/services/ffmpeg_video_frame_service.rs",
        "image_webp_transcode_path": "third_party/oxicloud/src/infrastructure/services/image_transcode_service.rs",
        "source_hits_for_1080_or_3840": rendition_hits,
        "synthetic_one_second_encodes": encodes,
        "what_the_encode_time_is": "process startup plus one second of testsrc through libx264. It is not a playback ladder, not a concurrent user load, and not a claim about real footage.",
        "product": "inconclusive" if unclassified else "not_supported",
        "disposition": "pending_user_decision",
    }


def ensure_driver() -> None:
    if (DRIVER / "node_modules" / "playwright-core").exists():
        return
    DRIVER.mkdir(parents=True, exist_ok=True)
    if not (DRIVER / "package.json").exists():
        proc = run(["npm", "init", "-y"], cwd=DRIVER)
        if proc.returncode != 0:
            raise SystemExit(proc.stderr[-400:])
    proc = run(["npm", "install", "--no-fund", "--no-audit", "playwright-core@1.49.1"], cwd=DRIVER)
    if proc.returncode != 0:
        raise SystemExit(proc.stderr[-400:])


def write_html(report: dict) -> None:
    def row(cells: list[str]) -> str:
        return "<tr>" + "".join(f"<td>{html.escape(str(cell))}</td>" for cell in cells) + "</tr>"

    lines = [
        "<!doctype html>",
        "<html lang=\"zh-CN\"><head><meta charset=\"utf-8\"><title>baidudisk 网页预览证据</title>",
        "<style>body{font-family:sans-serif;max-width:960px;margin:32px auto;line-height:1.5}table{border-collapse:collapse;width:100%}td,th{border:1px solid #ccc;padding:6px 8px;text-align:left;vertical-align:top}code{font-family:monospace}</style>",
        "</head><body>",
        "<h1>网页预览与五档倍速</h1>",
        f"<p>基线 <code>{html.escape(report['baseline'])}</code>。OxiCloud <code>{html.escape(str(report.get('oxicloud_version')))}</code>。这页由 <code>scripts/preview_check.py</code> 写出，口令和令牌没有写入。</p>",
        "<h2>页面上打开了什么</h2>",
        "<table><tr><th>文件</th><th>种类</th><th>结果</th><th>说明</th></tr>",
    ]
    for item in report["browser"].get("desktop", []):
        note = ""
        if item.get("playback"):
            rates = ", ".join(
                f"{row_item['label']}={row_item.get('playbackRate')} ratio={None if row_item.get('ratio') is None else round(row_item['ratio'], 3)}"
                for row_item in item["playback"]["rows"]
            )
            note = rates
        elif item.get("image"):
            note = f"{item['image'].get('naturalWidth')}×{item['image'].get('naturalHeight')}"
        elif item.get("pdf"):
            note = str(item["pdf"])
        elif item.get("error"):
            note = item["error"]
        lines.append(row([item.get("name", ""), item.get("kind", ""), "通过" if item.get("ok") else "失败", note]))
    lines.append("</table>")
    lines.append("<h2>五档速度的判定带</h2>")
    lines.append("<p>采样前写死的判定：<code>playbackRate</code> 必须等于所选档，媒体不能处于暂停，1.5 秒墙钟内的 <code>currentTime</code> 增量除以墙钟必须落在下表。0.75 倍的上界是 1.05，2 倍的下界是 1.55，两档不相交。相邻档可以相交，所以相邻档靠 <code>playbackRate</code> 区分。另要求 2 倍的比值至少比 0.75 倍高 0.4。这段比值量的是已经缓冲的合成短片在浏览器媒体时钟上的推进，不是网络吞吐。</p>")
    lines.append("<table><tr><th>档</th><th>比值下界</th><th>比值上界</th></tr>")
    for rate, (low, high) in SPEED_BANDS.items():
        lines.append(row([rate, low, high]))
    lines.append("</table>")
    lines.append("<h2>权限</h2><table><tr><th>检查</th><th>结果</th><th>记录</th></tr>")
    for name, item in report["permission"].items():
        lines.append(row([name, "通过" if item.get("ok") else "失败", json.dumps(item, ensure_ascii=False)]) )
    lines.append("</table>")
    transcode = report["transcode"]
    lines.append("<h2>1080P、2K、4K 转码</h2>")
    product_word = {"not_supported": "不支持", "inconclusive": "证据不足"}.get(transcode["product"], transcode["product"])
    disposition_word = {"pending_user_decision": "待用户决定"}.get(transcode["disposition"], transcode["disposition"])
    lines.append(f"<p>产品结论：<strong>{html.escape(product_word)}</strong>。处置：<strong>{html.escape(disposition_word)}</strong>。这不是一期已通过的能力，也不能从下面的合成片编码推出已支持。</p>")
    lines.append(f"<p>运行环境把视频缩略图开关设为 <code>{html.escape(str(transcode['video_thumbnails_env']))}</code>。OxiCloud 的 ffmpeg 只抽一帧，并把这一帧缩进 1024 像素以内：<code>{html.escape(str(transcode['frame_extractor_scales_to_1024']))}</code>。仓库里出现 1080、2560 或 3840 的文件有 {len(transcode['source_hits_for_1080_or_3840'])} 个，分类见 JSON。没有播放用的分辨率接口。</p>")
    lines.append("<table><tr><th>合成片</th><th>请求尺寸</th><th>探测到的尺寸</th><th>退出码</th><th>秒</th></tr>")
    for item in transcode["synthetic_one_second_encodes"]:
        lines.append(row([item["label"], item["requested"], f"{item['width']}×{item['height']}", item["ffmpeg_exit"], item["elapsed_seconds"]]))
    lines.append("</table>")
    lines.append("<p>下表是本机 ffmpeg 对 1 秒测试画面的编码。耗时含进程启动。它不是播放阶梯，不是并发负载，也不能外推到真实片源。</p>")
    lines.append("<h2>这次页面选择的范围</h2>")
    lines.append("<p>SPEC 没有列出必须预览的格式。下表是这次页面实现并在本机测到的范围，不是 SPEC 已经裁定的清单。在线办公、在线解压、企业分享看板不在这次改动里。</p>")
    lines.append("<p>直接打开：PNG、JPEG、GIF、WebP、PDF、纯文本、MP4（H.264/AAC）、MP3、WAV。不直接打开：HTML、MKV，以及办公文档和压缩包。</p>")
    lines.append("</body></html>")
    (EVIDENCE / "preview.html").write_text("\n".join(lines) + "\n", encoding="utf-8")


def main() -> int:
    env = load_env()
    suffix = secrets.token_hex(3)
    status, _, raw = request("GET", "/api/config")
    config = json_body(raw) or {}
    if status != 200 or config.get("version") != "0.10.1":
        raise SystemExit(f"config check failed: {status} {config.get('version')}")
    if config.get("initialized") is False:
        setup, _, _ = request(
            "POST",
            "/api/setup",
            body={"username": "foundation-admin", "email": "foundation-admin@example.com", "password": env["ADMIN_PASSWORD"]},
        )
        if setup != 201:
            raise SystemExit(f"setup failed: {setup}")
    admin_status, admin_token = login("foundation-admin", env["ADMIN_PASSWORD"])
    if admin_status != 200 or not admin_token:
        raise SystemExit(f"admin login failed: {admin_status}")
    for username, password, email in (
        ("user-a", env["USER_A_PASSWORD"], "user-a@example.com"),
        ("user-b", env["USER_B_PASSWORD"], "user-b@example.com"),
    ):
        user_status, _ = login(username, password)
        if user_status != 200:
            created, _, _ = request(
                "POST",
                "/api/admin/users",
                token=admin_token,
                body={"username": username, "email": email, "password": password, "role": "user"},
            )
            if created != 201:
                raise SystemExit(f"create {username} failed: {created}")
    owner_status, owner = login("user-a", env["USER_A_PASSWORD"])
    other_status, other = login("user-b", env["USER_B_PASSWORD"])
    if owner_status != 200 or other_status != 200 or not owner or not other:
        raise SystemExit("user login failed")
    folder = personal_folder(owner)
    files = make_fixtures(suffix)
    uploads = {}
    types = {
        "png": "image/png",
        "jpg": "image/jpeg",
        "gif": "image/gif",
        "webp": "image/webp",
        "txt": "text/plain",
        "pdf": "application/pdf",
        "mp4": "video/mp4",
        "mp3": "audio/mpeg",
        "wav": "audio/wav",
        "mkv": "video/x-matroska",
        "html": "text/html",
    }
    for key, path in files.items():
        uploads[key] = upload(owner, folder, path.name, path.read_bytes(), types[key])
        uploads[key]["name"] = path.name
        uploads[key]["sha256"] = hashlib.sha256(path.read_bytes()).hexdigest()
    mp4 = files["mp4"].read_bytes()
    mp4_id = uploads["mp4"]["id"]
    if not mp4_id:
        raise SystemExit(f"mp4 upload failed: {uploads['mp4']}")
    prefix = mp4[:16]
    anonymous = denial(None, mp4_id, prefix)
    stranger = denial(other, mp4_id, prefix)
    owned = authorized_range(owner, mp4_id, prefix)
    html_status, html_headers, _ = request(
        "GET",
        f"/api/files/{uploads['html']['id']}?inline=true&original=true",
        token=owner,
    )
    html_guard = {
        "http": html_status,
        "content_disposition": header(html_headers, "content-disposition"),
        "content_type": header(html_headers, "content-type"),
    }
    cookies = cookie_roundtrip("user-a", env["USER_A_PASSWORD"], mp4_id, prefix)
    permission = {
        "anonymous_range": {**anonymous, "ok": anonymous["http"] == 401 and anonymous["json"] and not anonymous["body_is_file_prefix"]},
        "other_user_range": {**stranger, "ok": stranger["http"] == 404 and stranger["json"] and not stranger["body_is_file_prefix"]},
        "owner_range": {**owned, "ok": owned["http"] == 206 and owned["prefix_matches"] and owned["byte_length"] == 16},
        "html_forced_attachment": {
            **html_guard,
            "ok": html_guard["http"] == 200 and "attachment" in html_guard["content_disposition"].lower(),
        },
        "cookie_then_logout": {
            **cookies,
            "ok": (
                "oxicloud_access" in cookies["cookie_names"]
                and cookies["stream_http"] in (200, 206)
                and cookies["stream_prefix_matches"]
                and cookies["logout_http"] == 200
                and cookies["after_logout_http"] == 401
                and cookies["after_logout_json"]
                and not cookies["after_logout_prefix_matches"]
            ),
        },
    }
    transcode = transcode_probe()
    shots = {
        "list": str(EVIDENCE / "preview-list.png"),
        "narrow": str(EVIDENCE / "preview-narrow.png"),
    }
    cases = [
        {"name": files["png"].name, "kind": "image", "shot": str(EVIDENCE / "preview-image.png")},
        {"name": files["jpg"].name, "kind": "image"},
        {"name": files["gif"].name, "kind": "image"},
        {"name": files["webp"].name, "kind": "image"},
        {"name": files["mp4"].name, "kind": "video", "speeds": True, "expectSize": {"width": 320, "height": 240}, "shot": str(EVIDENCE / "preview-video.png")},
        {"name": files["mp3"].name, "kind": "audio", "speeds": True},
        {"name": files["wav"].name, "kind": "audio", "speeds": True},
        {"name": files["pdf"].name, "kind": "pdf"},
        {"name": files["txt"].name, "kind": "text", "marker": "preview-text-marker"},
        {"name": files["mkv"].name, "kind": "unsupported"},
        {"name": files["html"].name, "kind": "unsupported"},
    ]
    plan = {"base": BASE, "ownedFileId": mp4_id, "shots": shots, "cases": cases}
    plan_path = RUNTIME / "preview-plan.json"
    plan_path.write_text(json.dumps(plan), encoding="utf-8")
    ensure_driver()
    node_path = DRIVER / "node_modules"
    proc = subprocess.run(
        ["node", str(ROOT / "scripts" / "preview_browser.mjs"), str(plan_path)],
        text=True,
        capture_output=True,
        env={
            **os.environ,
            "NODE_PATH": str(node_path),
            "PLAYWRIGHT_REQUIRE": str(DRIVER / "package.json"),
            "PREVIEW_USER": "user-a",
            "PREVIEW_PASSWORD": env["USER_A_PASSWORD"],
            "PREVIEW_OTHER_USER": "user-b",
            "PREVIEW_OTHER_PASSWORD": env["USER_B_PASSWORD"],
            "CHROME_PATH": CHROME,
        },
        check=False,
    )
    browser: dict = {"runner_exit": proc.returncode, "stderr_tail": proc.stderr[-1500:]}
    if proc.stdout:
        try:
            browser.update(json.loads(proc.stdout))
        except json.JSONDecodeError:
            browser["stdout_tail"] = proc.stdout[-1500:]
    report = {
        "baseline": "aee0d5134aba6216a232bc492c73ddd7655332bf",
        "base_url": BASE,
        "oxicloud_version": config.get("version"),
        "accounts": {"owner": "user-a", "other": "user-b"},
        "uploads": uploads,
        "permission": permission,
        "transcode": transcode,
        "browser": browser,
        "speed_bands": {str(rate): band for rate, band in SPEED_BANDS.items()},
        "format_choice": {
            "opened": ["image/png", "image/jpeg", "image/gif", "image/webp", "application/pdf", "text/plain", "video/mp4", "audio/mpeg", "audio/wav"],
            "not_opened_in_this_change": ["text/html", "video/x-matroska", "office documents", "zip", "rar"],
            "spec_does_not_list_formats": True,
        },
    }
    EVIDENCE.mkdir(parents=True, exist_ok=True)
    (EVIDENCE / "preview.json").write_text(json.dumps(report, ensure_ascii=False, indent=2) + "\n", encoding="utf-8")
    write_html(report)
    failed = [name for name, item in permission.items() if not item.get("ok")]
    if browser.get("crashed"):
        failed.append("browser_crashed")
    for item in browser.get("desktop", []):
        if not item.get("ok"):
            failed.append(item.get("name", "desktop"))
    for name in ("narrow", "logout", "otherUser", "anonymous"):
        item = browser.get(name)
        if not item or not item.get("ok"):
            failed.append(name)
    if transcode["product"] == "not_supported":
        pass
    elif transcode["product"] != "inconclusive":
        failed.append("transcode_conclusion")
    print(json.dumps({"failed": failed, "uploads": {key: {"http": value["http"], "mime_type": value["mime_type"]} for key, value in uploads.items()}}, ensure_ascii=False))
    return 1 if failed else 0


if __name__ == "__main__":
    raise SystemExit(main())
