#!/usr/bin/env python3
"""Check that controls and unzip name distinct ports and keep evidence statuses.

Does not start services and does not read .foundation/.
"""

from __future__ import annotations

import json
import sys
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]


def read(path: str) -> str:
    return (ROOT / path).read_text()


def need(text: str, needle: str, label: str, failures: list[str]) -> None:
    if needle not in text:
        failures.append(f"{label} missing {needle}")


def main() -> int:
    failures: list[str] = []
    controls_main = read("controls/src/main.rs")
    unzip_main = read("services/unzip/src/main.rs")
    controls_up = read("scripts/controls-up.sh")
    foundation = read("scripts/foundation-up.sh")
    controls_doc = read("docs/controls.md")
    evidence = json.loads(read("docs/evidence/controls.json"))

    need(controls_main, '"127.0.0.1:8086"', "controls http", failures)
    need(controls_main, '"127.0.0.1:8443"', "controls https", failures)
    need(controls_main, '"http://127.0.0.1:18086"', "controls upstream", failures)
    need(controls_main, '"http://127.0.0.1:8090"', "controls archive", failures)
    need(controls_main, '"http://127.0.0.1:8091"', "controls share", failures)
    need(unzip_main, '"127.0.0.1:8090"', "unzip listen", failures)
    need(unzip_main, "UNZIP_FILE_UPSTREAM", "unzip file upstream", failures)
    need(unzip_main, "UNZIP_PROXY_UPSTREAM", "unzip proxy upstream", failures)
    need(controls_up, 'UPSTREAM_PORT="18086"', "controls-up oxicloud", failures)
    need(controls_up, 'ARCHIVE_PORT="8090"', "controls-up unzip", failures)
    need(controls_up, 'PUBLIC_PORT="8086"', "controls-up public", failures)
    need(controls_up, 'SHARE_PORT="8091"', "controls-up share", failures)
    need(controls_up, "BAIDUDISK_LISTEN=127.0.0.1:${SHARE_PORT}", "share listen", failures)
    share_http = read("share/src/http.rs")
    share_up = read("scripts/share-up.sh")
    need(share_http, '"127.0.0.1:8091"', "share listen default", failures)
    need(share_http, '"http://127.0.0.1:18086"', "share oxicloud", failures)
    if "BAIDUDISK_LISTEN=127.0.0.1:8086" in share_up or "8087" in share_up:
        failures.append("share-up still binds the old public or oxicloud port")
    need(controls_up, "UNZIP_FILE_UPSTREAM=http://127.0.0.1:${UPSTREAM_PORT}", "file read port", failures)
    need(controls_up, "UNZIP_PROXY_UPSTREAM=http://127.0.0.1:${PUBLIC_PORT}", "proxy port", failures)
    need(foundation, 'BAIDUDISK_OXICLOUD_PORT:-8086', "foundation default", failures)
    for port in ("8086", "8090", "8443", "18086"):
        need(controls_doc, port, "controls.md", failures)
    need(controls_doc, "inline=true", "preview rule", failures)
    need(controls_doc, "不是验收豁免", "limits stay limits", failures)

    public = evidence.get("https_public", {})
    aes = evidence.get("aes256", {})
    local = evidence.get("https_local", {})
    if public.get("status") != "insufficient":
        failures.append("https_public is not insufficient")
    if aes.get("status") != "insufficient":
        failures.append("aes256 is not insufficient")
    if local.get("status") != "pass" or local.get("scope") != "loopback":
        failures.append("https_local is not loopback observation")
    if "pass" in json.dumps(public) or "pass" in json.dumps(aes):
        failures.append("insufficient records contain a pass claim")

    if failures:
        print("\n".join(failures))
        return 1
    print("ports and evidence statuses match")
    return 0


if __name__ == "__main__":
    sys.exit(main())
