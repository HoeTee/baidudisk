#!/usr/bin/env python3
"""Finish the ownership check after OxiCloud has been restarted."""

from __future__ import annotations

import json
import pathlib
import sys
import urllib.error
import urllib.request

ROOT = pathlib.Path(__file__).resolve().parents[1]
RUNTIME = ROOT / ".foundation"
BASE = "http://127.0.0.1:8086"


def load_env() -> dict[str, str]:
    vals: dict[str, str] = {}
    for line in (RUNTIME / "local.env").read_text().splitlines():
        if line and not line.startswith("#") and "=" in line:
            key, value = line.split("=", 1)
            vals[key] = value
    return vals


def request(method: str, path: str, token: str | None = None, body=None):
    hdr = {"Accept": "application/json", "Content-Type": "application/json"}
    if token:
        hdr["Authorization"] = f"Bearer {token}"
    payload = json.dumps(body).encode() if body is not None else None
    req = urllib.request.Request(BASE + path, data=payload, headers=hdr, method=method)
    try:
        with urllib.request.urlopen(req, timeout=60) as resp:
            return resp.status, resp.read()
    except urllib.error.HTTPError as exc:
        return exc.code, exc.read()


def main() -> int:
    env = load_env()
    partial = json.loads((RUNTIME / "check-report-partial.json").read_text())
    file_id = (RUNTIME / "restart-file-id").read_text().strip()
    content = (RUNTIME / "restart-content").read_bytes()
    status, raw = request("POST", "/api/auth/login", body={"username": "user-b", "password": env["USER_B_PASSWORD"]})
    parsed = json.loads(raw.decode()) if status == 200 else {}
    token = parsed.get("access_token")
    dl_status, dl_raw = request("GET", f"/api/files/{file_id}", token=token)
    list_status, list_raw = request("GET", "/api/folders", token=token)
    folders = json.loads(list_raw.decode()) if list_status == 200 else []
    folder_id = next(item["id"] for item in folders if item.get("name") == "Personal")
    files_status, files_raw = request("GET", f"/api/files?folder_id={folder_id}", token=token)
    names = [item.get("name") for item in json.loads(files_raw.decode())] if files_status == 200 else []
    ok = status == 200 and dl_status == 200 and dl_raw == content and partial["filename"] in names
    partial["checks"]["after_restart_b_can_download"] = {
        "result": "pass" if ok else "fail",
        "login_http": status,
        "download_http": dl_status,
        "bytes_match": dl_raw == content,
        "visible_in_list": partial["filename"] in names,
    }
    if not ok:
        partial.setdefault("failed", []).append("after_restart_b_can_download")
    failed = partial.get("failed") or []
    partial["chapter4"] = {
        "1_base": "pass" if partial["checks"]["config_version"]["result"] == "pass" and partial["checks"]["binary_log_identity"]["result"] == "pass" and partial["checks"]["astryx_shell"]["result"] == "pass" else "fail",
        "2_login": "pass" if all(partial["checks"][name]["result"] == "pass" for name in ("login_a", "login_b", "reject_bad_password", "anonymous_download_rejected")) else "fail",
        "3_object_storage": "insufficient_evidence" if partial["checks"]["object_in_minio"]["result"] == "pass" and partial["checks"]["download_as_b"]["result"] == "pass" else "fail",
        "4_ownership": "pass" if partial["checks"]["db_owner_is_b"]["result"] == "pass" and ok else "fail",
        "5_isolation": "pass" if all(partial["checks"][name]["result"] == "pass" for name in ("a_does_not_see_b_file", "a_cannot_list_b_folder", "a_download_rejected")) else "fail",
        "6_api": "fail",
    }
    api_names = (
        "config_version",
        "login_a",
        "login_b",
        "reject_bad_password",
        "reject_unknown_user",
        "me_without_token",
        "me_as_b",
        "admin_create_as_user_b",
        "admin_create_anonymous",
        "files_list_requires_folder",
        "upload_as_b",
        "download_as_b",
        "anonymous_list_private_folder",
        "anonymous_download_rejected",
        "a_download_rejected",
    )
    partial["chapter4"]["6_api"] = "pass" if all(partial["checks"][name]["result"] == "pass" for name in api_names) else "fail"
    partial["executed_local_checks_failed"] = failed
    text = json.dumps(partial, indent=2) + "\n"
    (RUNTIME / "check-report.json").write_text(text)
    evidence = ROOT / "docs" / "evidence"
    evidence.mkdir(parents=True, exist_ok=True)
    (evidence / "chapter4.json").write_text(text)
    print(json.dumps({"chapter4": partial["chapter4"], "failed": failed}, indent=2))
    return 1 if failed else 0


if __name__ == "__main__":
    sys.exit(main())
