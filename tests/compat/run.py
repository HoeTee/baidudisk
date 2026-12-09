"""Start one isolated server and keep the evidence of each command and check."""

import argparse
import hashlib
import http.client
import json
import os
from pathlib import Path
import secrets
import socket
import subprocess
import tempfile
import time
import traceback
import urllib.error
import urllib.request
import zipfile


BASELINE = "6b696fd0364cd749fc60d27057d0ad72d7c184d8"
RELEASE = "sha256:e51843bdb8967ca825bc9b14dd3a35519591b52d4f9beadedd86646129077cf6"
BROWSERS = ("chromium", "firefox", "webkit")
V2_MATRIX = ("I0", "T01", "T02", "T03", "T04", "T05", "T06", "T07", "P0", "P1", "N0", "T09", "H0", "T10",
             "A0", "S0", "T11", "S1", "T12", "E0", "O0")


def sha256(path):
    with path.open("rb") as stream:
        return hashlib.file_digest(stream, "sha256").hexdigest()


def arguments():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--server", required=True, choices=["reference", "go"])
    parser.add_argument("--suite", default="web-transfer", choices=["web-transfer", "v2"],
                        help="v2 adds the I0-T12 cross-browser matrix on top of the web-transfer checks")
    parser.add_argument("--browser", default="chromium", choices=[*BROWSERS, "all"],
                        help="Browser engine, or all to run chromium, firefox and webkit sequentially")
    parser.add_argument("--browser-channel", help="Chromium release channel such as msedge or chrome")
    parser.add_argument("--firefox", type=Path, help="Firefox executable. Otherwise use Playwright's")
    parser.add_argument("--webkit", type=Path, help="WebKit executable. Otherwise use Playwright's")
    artifact = parser.add_mutually_exclusive_group(required=True)
    artifact.add_argument("--executable", type=Path)
    artifact.add_argument("--image", help="Immutable local OxiCloud image ID")
    parser.add_argument("--profile", required=True, choices=["snapshot", "release-0.10.1", "go"])
    parser.add_argument("--snapshot-large-path", choices=["delta", "multipart-fallback"],
                        help="Expected 9 MiB upload path in the snapshot profile (default: delta)")
    parser.add_argument("--source-sha")
    parser.add_argument("--build-id")
    parser.add_argument("--static-dir", type=Path, help="Built SPA directory (host executables)")
    parser.add_argument("--evidence", required=True, type=Path)
    parser.add_argument("--postgres-image", default="postgres:18.2-alpine3.23")
    parser.add_argument("--docker-subnet", help="Unused subnet for this run's private Docker bridge")
    parser.add_argument("--playwright", type=Path, help="Installed playwright or playwright-core module")
    parser.add_argument("--chromium", type=Path, help="Chromium executable. Otherwise use Playwright's")
    parser.add_argument("--ready-timeout", type=int, default=120)
    args = parser.parse_args()
    if args.server == "go" and not args.executable:
        parser.error("Go requires --executable")
    if args.server == "go" and not args.static_dir:
        parser.error("Go browser tests require --static-dir")
    if args.suite == "v2" and args.server != "go":
        parser.error("--suite v2 covers the Go V2 matrix and requires --server go")
    if args.browser_channel and args.browser in ("firefox", "webkit"):
        parser.error("--browser-channel applies to chromium")
    for label, engine in (("--firefox", "firefox"), ("--webkit", "webkit")):
        path = getattr(args, engine)
        if path:
            path = path.resolve()
            setattr(args, engine, path)
            if not path.is_file():
                parser.error(f"{label} executable is missing: {path}")
    if args.executable:
        args.executable = args.executable.resolve()
        if not args.executable.is_file() or not os.access(args.executable, os.X_OK):
            parser.error(f"explicit {args.server} executable is missing or non-executable: {args.executable}")
        if os.name == "nt":
            with args.executable.open("rb") as stream:
                if args.executable.suffix.lower() != ".exe" or stream.read(2) != b"MZ":
                    parser.error("Windows requires a native .exe")
    if (args.server == "go") != (args.profile == "go"):
        parser.error("server and profile disagree")
    if args.snapshot_large_path and args.profile != "snapshot":
        parser.error("--snapshot-large-path requires --profile snapshot")
    if args.profile == "release-0.10.1":
        if args.image != RELEASE or args.source_sha or args.build_id not in (None, "0.10.1"):
            parser.error("release-0.10.1 requires the approved image ID and version")
        args.build_id = "0.10.1"
    else:
        if not args.source_sha or len(args.source_sha) != 40 or any(c not in "0123456789abcdef" for c in args.source_sha):
            parser.error("a full source SHA is required")
        if args.profile == "snapshot" and args.source_sha != BASELINE:
            parser.error("snapshot requires the verified Rust source SHA")
        if not args.build_id:
            parser.error("a build ID matching /api/version is required")
    if args.image and (not args.image.startswith("sha256:") or len(args.image) != 71):
        parser.error("--image requires a local sha256 image ID")
    if args.static_dir and (args.image or not (args.static_dir / "index.html").is_file()):
        parser.error("--static-dir requires a host executable and a built index.html")
    return args


def fixtures(root):
    definitions = [
        ("alpha.txt", b"Web compatibility original\n"),
        ("中文.txt", "另一个原件\n".encode()),
        ("duplicate/alpha.txt", b"Same name with different content\n"),
        ("large.bin", hashlib.shake_256(b"OxiCloud compatibility fixture v1").digest(9 * 1024**2)),
    ]
    result = {}
    for name, data in definitions:
        path = root / "fixtures" / name
        path.parent.mkdir(exist_ok=True, parents=True)
        path.write_bytes(data)
        result[name] = {"path": str(path), "bytes": len(data), "sha256": sha256(path)}
    return result


def main(args):
    args.evidence.mkdir(parents=True, exist_ok=True)
    root = Path(tempfile.mkdtemp(prefix="compat-", dir=args.evidence.resolve()))
    print(f"Evidence directory: {root}", flush=True)
    browsers = BROWSERS if args.browser == "all" else (args.browser,)
    results = []
    # Each engine gets a fresh database, storage directory and server, so a failure or
    # leftover state in one browser can never colour the next one's evidence.
    for browser in browsers:
        run_root = root / browser if args.browser == "all" else root
        run_root.mkdir(parents=True, exist_ok=True)
        name = f"{root.name.lower()}-{browser}" if args.browser == "all" else root.name.lower()
        try:
            results.append(run_suite(args, run_root, name, browser))
        except Exception as error:  # noqa: BLE001 - one engine must not hide the others' results
            traceback.print_exc()
            results.append({"browser": browser, "status": "fail", "error": f"{type(error).__name__}: {error}"})
        print(f"{args.suite} {browser}: {results[-1]['status']}", flush=True)
    summary = {"suite": args.suite, "browsers": results,
               "passed": all(item["status"] == "pass" for item in results)}
    (root / "v2-summary.json").write_text(json.dumps(summary, indent=2) + "\n", encoding="utf-8")
    return 0 if summary["passed"] else 1


def run_suite(args, root, name, browser):
    log = root / "commands.jsonl"

    def record(event, **fields):
        with log.open("a", encoding="utf-8") as stream:
            stream.write(json.dumps({"event": event, **fields}) + "\n")

    def command(*argv, check=True, output=None, env=None):
        record("command", argv=argv)
        if output:
            with (root / output).open("wb") as stream:
                result = subprocess.run(argv, stdout=stream, stderr=subprocess.STDOUT, env=env)
        else:
            result = subprocess.run(argv, capture_output=True, text=True, encoding="utf-8", errors="replace", env=env)
        record("exit", argv=argv, code=result.returncode, output=output or result.stdout.strip(),
               stderr=None if output else result.stderr.strip())
        if check:
            result.check_returncode()
        return result

    def save(name, value):
        (root / name).write_text(json.dumps(value, indent=2) + "\n", encoding="utf-8")

    web = root / "web"
    for name in ("objects", "staging", "archives", "tmp"):
        (web / name).mkdir(parents=True)
    files = fixtures(root)
    save("fixtures.json", files)
    save("workload.json", {"fixture_seed": "OxiCloud compatibility fixture v1", "active_users": 1,
                           "concurrent_uploads": 1, "proxy": "direct loopback", "storage": "local",
                            "database_image": args.postgres_image})
    pg = f"{name}-pg"
    app = f"{name}-web"
    db_pass = secrets.token_hex(16)
    jwt = secrets.token_hex(32)
    containers = []
    network_id = None
    process = None
    exit_code = 1
    opener = urllib.request.build_opener(urllib.request.ProxyHandler({}))

    def docker(*argv, **kwargs):
        return command("docker", *argv, **kwargs).stdout

    def start_container(container_name, *argv, env):
        cid = docker("create", "--pull", "never", "--name", container_name,
                     "--label", f"oxicloud.compat={name}", *argv, env=env).strip()
        containers.append((container_name, cid))
        docker("start", cid)
        return cid

    def mapped_port(cid, port):
        mapping = docker("port", cid, f"{port}/tcp").strip()
        host, number = mapping.rsplit(":", 1)
        if host != "127.0.0.1":
            raise RuntimeError(f"expected a loopback-only published port: {mapping}")
        return int(number)

    def get(path):
        try:
            with opener.open(base + path, timeout=3) as response:
                if response.geturl() != base + path:
                    raise RuntimeError(f"unexpected redirect from {path}")
                return {"status": response.status, "body": response.read().decode("utf-8")}
        except urllib.error.HTTPError as error:
            return {"status": error.code, "body": error.read().decode("utf-8")}

    try:
        identity = {"profile": args.profile, "source_sha": args.source_sha, "build_id": args.build_id}
        if args.image:
            image = json.loads(docker("image", "inspect", args.image))[0]
            if image["Id"] != args.image:
                raise RuntimeError("resolved image does not match the selected image ID")
            identity.update(image=image["Id"], repo_digests=image["RepoDigests"])
        else:
            identity.update(executable=str(args.executable), sha256=sha256(args.executable))
        if args.server == "go":
            build_info = command("go", "version", "-m", str(args.executable)).stdout
            metadata = {line.strip().split("\t", 1)[-1] for line in build_info.splitlines()}
            if (f"vcs.revision={args.source_sha}" not in metadata or
                    "vcs.modified=false" not in metadata or
                    "github.com/AtalayaLabs/OxiCloud/cmd/oxicloud" not in metadata):
                raise RuntimeError("Go executable is not from the clean requested candidate")
            static = args.static_dir.resolve()
            asset_hashes = {item.relative_to(static).as_posix(): sha256(item)
                            for item in sorted(static.rglob("*")) if item.is_file()}
            save("asset-sha256.json", asset_hashes)
            identity.update(static_dir=str(static), index_sha256=asset_hashes["index.html"])
        save("identity.json", identity)
        subnet = ("--subnet", args.docker_subnet) if args.docker_subnet else ()
        network_id = docker("network", "create", "--label", f"oxicloud.compat={name}", *subnet, name).strip()
        pg_env = dict(os.environ, POSTGRES_PASSWORD=db_pass)
        pg_publish = () if args.image else ("-p", "127.0.0.1::5432")
        pg_id = start_container(pg, "--network", network_id, *pg_publish,
                                "-e", f"POSTGRES_DB={name}", "-e", "POSTGRES_PASSWORD",
                                args.postgres_image, env=pg_env)
        for _ in range(args.ready_timeout):
            if command("docker", "exec", "-e", "PGPASSWORD", pg_id, "psql", "-h", "127.0.0.1",
                       "-U", "postgres", "-d", name, "-Atc", "SELECT 1", check=False,
                       env=dict(os.environ, PGPASSWORD=db_pass)).returncode == 0:
                break
            time.sleep(1)
        else:
            raise RuntimeError("PostgreSQL readiness timed out")

        # Keep Windows system paths and Docker CLI configuration, but discard
        # ambient OxiCloud config and launch outside the checkout and its .env.
        child_env = {k: v for k, v in os.environ.items()
                     if not k.upper().startswith("OXICLOUD_") and not k.upper().startswith("DATABASE_URL")}
        child_env.update(OXICLOUD_STORAGE_BACKEND="local", OXICLOUD_JWT_SECRET=jwt,
                         OXICLOUD_AUTH_OPAQUE_MODE="off", OXICLOUD_ENABLE_WOPI="false")
        if args.suite == "v2":
            child_env.update(OXICLOUD_ENABLE_OPERATIONS_ADMIN="true", OXICLOUD_MESSAGEBUS_ENABLE="true",
                             OXICLOUD_NOTIFY_INTERNAL_USERS_ON_SHARE="true", OXICLOUD_ENABLE_WOPI="false",
                             OXICLOUD_ENABLE_FILE_SHARING="true", OXICLOUD_ENABLE_SEARCH="true")
        storage_paths = {part: str(web / part) for part in ("objects", "staging", "tmp")}
        if args.image:
            storage_paths = {"objects": "/app/storage/objects", "staging": "/compat-staging", "tmp": "/compat-tmp"}
            child_env.update(DATABASE_URL=f"postgres://postgres:{db_pass}@{pg}:5432/{name}",
                             OXICLOUD_SERVER_HOST="0.0.0.0", OXICLOUD_SERVER_PORT="8086",
                             OXICLOUD_STORAGE_PATH=storage_paths["objects"],
                             OXICLOUD_STAGING_PATH=storage_paths["staging"],
                             OXICLOUD_TEMP_DIR=storage_paths["staging"], TMPDIR=storage_paths["tmp"])
            keys = [k for k in child_env if k.startswith("OXICLOUD_") or k in ("DATABASE_URL", "TMPDIR")]
            app_id = start_container(app, "--network", network_id, "-p", "127.0.0.1::8086",
                                     "--mount", "type=volume,target=/app/storage",
                                     "--tmpfs", "/compat-staging:mode=1777",
                                     "--tmpfs", "/compat-tmp:mode=1777",
                                     *(item for key in keys for item in ("-e", key)),
                                     args.image, env=child_env)
            port = mapped_port(app_id, 8086)
            actual_image = docker("inspect", "--format", "{{.Image}}", app_id).strip()
            if actual_image != args.image:
                raise RuntimeError(f"running container image mismatch: {actual_image}")
            save("image-mounts.json", json.loads(docker("inspect", "--format", "{{json .Mounts}}", app_id)))
        else:
            with socket.socket() as listener:
                listener.bind(("127.0.0.1", 0))
                port = listener.getsockname()[1]
            pg_port = mapped_port(pg_id, 5432)
            child_env.update(DATABASE_URL=f"postgres://postgres:{db_pass}@127.0.0.1:{pg_port}/{name}",
                             OXICLOUD_SERVER_HOST="127.0.0.1", OXICLOUD_SERVER_PORT=str(port),
                             OXICLOUD_STORAGE_PATH=str(web / "objects"), OXICLOUD_STAGING_PATH=str(web / "staging"),
                             OXICLOUD_TEMP_DIR=str(web / "staging"),
                             TMPDIR=str(web / "tmp"), TMP=str(web / "tmp"), TEMP=str(web / "tmp"))
            if args.static_dir:
                child_env["OXICLOUD_STATIC_PATH"] = str(args.static_dir.resolve())
            if args.server == "go":
                child_env["OXICLOUD_ARCHIVE_PATH"] = str(web / "archives")
                storage_paths["archives"] = child_env["OXICLOUD_ARCHIVE_PATH"]
            record("server-environment", names=sorted(k for k in child_env
                   if k.startswith("OXICLOUD_") or k in ("DATABASE_URL", "TMPDIR", "TMP", "TEMP")))
            argv = [str(args.executable)]
            record("command", argv=argv)
            with (root / "server.log").open("wb") as stream:
                process = subprocess.Popen(argv, cwd=web, env=child_env, stdout=stream, stderr=subprocess.STDOUT)
        base = f"http://127.0.0.1:{port}"
        save("resources.json", {"origin": base, "network": name, "network_id": network_id, "database": name,
                                "containers": dict(containers), "pid": process.pid if process else None,
                                "paths": storage_paths, "browser_tmp": str(web / "tmp")})
        for _ in range(args.ready_timeout):
            if process and process.poll() is not None:
                raise RuntimeError(f"explicit executable exited with {process.returncode}")
            try:
                ready = get("/ready")
            except (OSError, http.client.RemoteDisconnected) as error:
                record("ready", error=str(error))
            else:
                record("ready", **ready)
                if ready["status"] == 200:
                    break
            time.sleep(1)
        else:
            raise RuntimeError("server readiness timed out")
        version = get("/api/version")
        save("http-identity.json", {"ready": ready, "version": version})
        if json.loads(ready["body"]) != {"status": "ok", "db": "ok"}:
            raise RuntimeError("unexpected /ready body")
        version_body = json.loads(version["body"])
        if version["status"] != 200 or version_body.get("version") != args.build_id:
            raise RuntimeError("unexpected /api/version identity")
        if args.server == "go" and version_body.get("source_sha") != args.source_sha:
            raise RuntimeError("Go /api/version source_sha mismatch")
        if args.executable and sha256(args.executable) != identity["sha256"]:
            raise RuntimeError("executable changed during startup")

        browser_env = dict(os.environ, COMPAT_ORIGIN=base, COMPAT_EVIDENCE=str(root), COMPAT_PROFILE=args.profile,
                           COMPAT_BUILD=args.build_id, COMPAT_SNAPSHOT_LARGE_PATH=args.snapshot_large_path or "delta",
                           COMPAT_SUITE=args.suite, COMPAT_BROWSER=browser,
                           COMPAT_BROWSER_CHANNEL=args.browser_channel or "", COMPAT_FIREFOX="", COMPAT_WEBKIT="",
                           TMPDIR=str(web / "tmp"), TMP=str(web / "tmp"), TEMP=str(web / "tmp"))
        if args.playwright:
            browser_env["COMPAT_PLAYWRIGHT"] = str(args.playwright.resolve())
        if args.chromium:
            browser_env["COMPAT_CHROMIUM"] = str(args.chromium.resolve())
        if args.firefox:
            browser_env["COMPAT_FIREFOX"] = str(args.firefox)
        if args.webkit:
            browser_env["COMPAT_WEBKIT"] = str(args.webkit)
        browser_run = command("node", str(Path(__file__).with_name("web.cjs")), check=False,
                              output="browser.log", env=browser_env)
        zip_path = root / "selection.zip"
        if zip_path.is_file() or browser_run.returncode == 0:
            with zipfile.ZipFile(zip_path) as archive:
                entries = {entry.filename: hashlib.sha256(archive.read(entry)).hexdigest()
                           for entry in archive.infolist()}
                expected = {key: files[key]["sha256"] for key in ("alpha.txt", "中文.txt", "large.bin")}
                save("zip-entries.json", entries)
                if len(archive.infolist()) != len(expected) or entries != expected:
                    raise RuntimeError(f"unexpected ZIP entries or hashes: {entries!r}")
        browser_run.check_returncode()
        if args.server == "go":
            with zipfile.ZipFile(root / "folder.zip") as archive:
                entries = {entry.filename: hashlib.sha256(archive.read(entry)).hexdigest()
                           for entry in archive.infolist()}
                expected = {"folder-input/empty.txt": hashlib.sha256(b"").hexdigest(),
                            **{f"folder-input/nested/{key}": item["sha256"]
                               for key, item in files.items() if key.endswith(".txt") and not key.isascii()}}
                save("folder-zip-entries.json", entries)
                if len(archive.infolist()) != 2 or entries != expected:
                    raise RuntimeError(f"unexpected folder ZIP entries or hashes: {entries!r}")
            if any(sha256(static / relative) != digest for relative, digest in asset_hashes.items()):
                raise RuntimeError("SPA assets changed during the browser run")
        summary = browser_summary(args, root, browser)
        exit_code = 0
    finally:
        if process:
            stopped_by_launcher = process.poll() is None
            if stopped_by_launcher:
                process.terminate()
                try:
                    process.wait(timeout=10)
                except subprocess.TimeoutExpired:
                    process.kill()
                    process.wait()
            record("server-exit", pid=process.pid, code=process.returncode, terminated=stopped_by_launcher)
        cleanup_ok = True
        for container_name, cid in reversed(containers):
            command("docker", "logs", cid, check=False, output=f"{container_name}.log")
            result = command("docker", "rm", "-f", "-v", cid, check=False)
            cleanup_ok = cleanup_ok and result.returncode == 0
        if network_id:
            result = command("docker", "network", "rm", network_id, check=False)
            cleanup_ok = cleanup_ok and result.returncode == 0
        save("result.json", {"exit_code": exit_code if cleanup_ok else 1, "cleanup_ok": cleanup_ok})
        if not cleanup_ok:
            raise RuntimeError(f"failed to clean up isolated resources; see {log}")
    return summary


def browser_summary(args, root, browser):
    if args.suite == "v2":
        report = json.loads((root / "v2-report.json").read_text(encoding="utf-8"))
        cases = report["cases"]
        covered = {case["id"] for case in cases}
        missing = [item for item in V2_MATRIX if item not in covered]
        failed = [case["id"] for case in cases if case["status"] != "pass"]
        if missing or failed or report["skipped"] != 0:
            raise RuntimeError(f"V2 matrix incomplete: missing={missing} failed={failed} skipped={report['skipped']}")
        return {"browser": browser, "status": "pass", "user_agent": report["user_agent"],
                "cases": {"total": len(cases), "passed": len(cases), "failed": 0, "skipped": 0},
                "matrix": sorted(covered)}
    report = json.loads((root / "browser-report.json").read_text(encoding="utf-8"))
    reports = report["reports"]
    return {"browser": browser, "status": "pass",
            "user_agent": next((item["browser"] for item in reports if item.get("browser")), None),
            "cases": {"total": len(reports), "passed": len(reports) - sum("failure" in item["case"] for item in reports),
                      "failed": sum("failure" in item["case"] for item in reports), "skipped": 0}}


if __name__ == "__main__":
    raise SystemExit(main(arguments()))
