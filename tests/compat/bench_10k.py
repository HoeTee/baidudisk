"""Seed a 10,000-user catalog in an isolated PostgreSQL and benchmark the Go server's hot paths.

The script starts a throwaway ``postgres:18.2-alpine3.23`` container, launches the Go
``oxicloud`` binary against it, bulk-seeds the users with ``generate_series`` SQL in one
transaction, then measures the P50/P95/P99 latency of folder listing and session
resolution, the steady RSS of the server, and captures ``EXPLAIN (ANALYZE, BUFFERS)`` for
both hot queries. It exits 0 only when every threshold passes.
"""

import argparse
import hashlib
import http.client
from http.cookies import SimpleCookie
import json
import os
import platform
import re
import secrets
import socket
import subprocess
import threading
import time
from concurrent.futures import ThreadPoolExecutor
from pathlib import Path
import uuid


LISTING_SQL = """EXPLAIN (ANALYZE, BUFFERS) SELECT n.id,coalesce(n.parent_id::text,''),n.drive_id,n.owner_id,n.name,n.kind,
 n.created_at,n.modified_at,coalesce(v.mime,''),coalesce(o.size,0),
 coalesce(v.id::text,''),coalesce(encode(o.sha256,'hex'),''),
 EXISTS(SELECT FROM oxi_go.grants g WHERE g.node_id=n.id AND g.user_id IS DISTINCT FROM n.owner_id)
 FROM oxi_go.nodes n LEFT JOIN oxi_go.versions v ON v.id=n.current_version
 LEFT JOIN oxi_go.objects o ON (o.backend,o.key)=(v.backend,v.object_key)
 WHERE n.parent_id='{root}' AND NOT n.trashed
 ORDER BY (n.name) COLLATE "C" ASC,n.id ASC LIMIT 51"""

SESSION_SQL = """EXPLAIN (ANALYZE, BUFFERS) SELECT s.user_id,s.id,s.scopes,s.csrf
  FROM oxi_go.sessions s JOIN oxi_go.users u ON u.id=s.user_id
  WHERE ((false AND s.refresh=decode(repeat('0',64),'hex')) OR (NOT false AND s.token=decode(repeat('0',64),'hex') AND s.access_expires_at>clock_timestamp()))
    AND NOT s.revoked AND s.expires_at>clock_timestamp() AND u.active AND NOT u.external"""

ME_SQL = """EXPLAIN (ANALYZE, BUFFERS) SELECT id,username,email,role,active,external,created_at
  FROM oxi_go.users WHERE id='{owner}'"""


def arguments():
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument("--executable", required=True, type=Path, help="Compiled Go oxicloud binary")
    parser.add_argument("--evidence", required=True, type=Path, help="Output directory for the report and EXPLAIN output")
    parser.add_argument("--users", type=int, default=10000, help="Registered users to seed (default 10000)")
    parser.add_argument("--folder-files", type=int, default=50, help="Files seeded inside the benchmark owner's root folder")
    parser.add_argument("--requests", type=int, default=200, help="Measured requests per endpoint after warmup")
    parser.add_argument("--concurrency", type=int, default=8, help="Concurrent persistent HTTP connections")
    parser.add_argument("--postgres-image", default="postgres:18.2-alpine3.23")
    parser.add_argument("--max-p95-ms", type=float, default=150.0, help="P95 latency gate in milliseconds")
    parser.add_argument("--max-rss-mib", type=float, default=512.0, help="Steady-state RSS gate in MiB")
    parser.add_argument("--warmup", type=int, default=20, help="Warmup requests per endpoint")
    parser.add_argument("--ready-timeout", type=int, default=120, help="Seconds to wait for PostgreSQL and /ready")
    args = parser.parse_args()
    if args.users < 2:
        parser.error("--users must be at least 2 (one owner created through the API plus seeded users)")
    if args.requests < 1 or args.concurrency < 1 or args.folder_files < 1:
        parser.error("--requests, --concurrency and --folder-files must be positive")
    args.executable = args.executable.resolve()
    if not args.executable.is_file():
        parser.error(f"executable is missing: {args.executable}")
    args.evidence = args.evidence.resolve()
    return args


def rss_mib(pid):
    if platform.system() == "Windows":
        command = ["powershell", "-NoProfile", "-Command", f"(Get-Process -Id {pid}).WorkingSet64"]
        output = subprocess.run(command, capture_output=True, text=True, timeout=30, check=True).stdout.strip()
        return int(output) / 1048576
    with open(f"/proc/{pid}/status", encoding="utf-8") as stream:
        for line in stream:
            if line.startswith("VmRSS:"):
                return int(line.split()[1]) / 1024
    raise RuntimeError("VmRSS is missing from /proc status")


class Sampler(threading.Thread):
    """Collect RSS samples while the load test runs and for a short window afterwards."""

    def __init__(self, pid, stop):
        super().__init__(daemon=True)
        self.pid, self.stop_event = pid, stop
        self.samples = []

    def run(self):
        while not self.stop_event.is_set():
            try:
                self.samples.append(rss_mib(self.pid))
            except Exception as error:  # noqa: BLE001 - a vanished process ends sampling
                self.samples.append({"error": str(error)})
            time.sleep(0.5)


def docker(*argv, check=True, input=None):
    result = subprocess.run(["docker", *argv], capture_output=True, text=True, encoding="utf-8",
                            errors="replace", input=input)
    if check and result.returncode != 0:
        raise RuntimeError(f"docker {' '.join(argv)} failed: {result.stderr.strip()}")
    return result.stdout.strip()


def psql(container, password, database, sql):
    return docker("exec", "-i", "-e", f"PGPASSWORD={password}", container, "psql", "-X", "-At", "-v",
                  "ON_ERROR_STOP=1", "-U", "postgres", "-d", database, input=sql + "\n")


def free_port():
    with socket.socket() as listener:
        listener.bind(("127.0.0.1", 0))
        return listener.getsockname()[1]


def request(port, method, path, body=None, headers=None):
    connection = http.client.HTTPConnection("127.0.0.1", port, timeout=15)
    payload = None if body is None else json.dumps(body).encode()
    base = {"Origin": f"http://127.0.0.1:{port}"}
    if payload is not None:
        base["Content-Type"] = "application/json"
    connection.request(method, path, body=payload, headers={**base, **(headers or {})})
    response = connection.getresponse()
    data = response.read()
    head = response.getheaders()
    connection.close()
    return response.status, head, data


def seed_sql(owner_id, root_id, drive_id, seeded, files):
    """One transaction that seeds users, drives, root folders, grants, quotas and the owner's files."""
    rows = ",".join(f"('{uuid.uuid4()}'::uuid,{index}::int,{len(content)}::bigint,"
                    f"'{hashlib.sha256(content).hexdigest()}','{name}')"
                    for index, (name, content) in enumerate(files))
    return f"""BEGIN;
INSERT INTO oxi_go.users(id,username,email,password,role)
  SELECT gen_random_uuid(),'bench'||i,'bench'||i||'@example.test',
    decode(md5(i::text)||md5((i+1)::text)||md5((i+2)::text),'hex'),'user'
  FROM generate_series(1,{seeded}) i;
INSERT INTO oxi_go.drives(id,root_id,name,kind,default_for)
  SELECT gen_random_uuid(),gen_random_uuid(),'Personal','personal',u.id FROM oxi_go.users u WHERE u.id<>'{owner_id}';
INSERT INTO oxi_go.nodes(id,drive_id,kind,name,owner_id)
  SELECT d.root_id,d.id,'folder','Personal',d.default_for FROM oxi_go.drives d WHERE d.kind='personal' AND d.default_for<>'{owner_id}';
INSERT INTO oxi_go.grants(id,node_id,user_id,level)
  SELECT gen_random_uuid(),d.root_id,d.default_for,3 FROM oxi_go.drives d WHERE d.kind='personal' AND d.default_for<>'{owner_id}';
INSERT INTO oxi_go.user_quota(id) SELECT id FROM oxi_go.users WHERE id<>'{owner_id}';
INSERT INTO oxi_go.drive_quota(id) SELECT id FROM oxi_go.drives WHERE default_for<>'{owner_id}';
INSERT INTO oxi_go.objects(backend,key,size,sha256)
  SELECT 'local-v1',k,size,decode(digest,'hex') FROM (VALUES {rows}) AS seed(k,idx,size,digest,name) ORDER BY idx;
INSERT INTO oxi_go.nodes(id,drive_id,parent_id,kind,name,owner_id,current_version)
  SELECT k,'{drive_id}','{root_id}','file',name,'{owner_id}',k FROM (VALUES {rows}) AS seed(k,idx,size,digest,name) ORDER BY idx;
INSERT INTO oxi_go.versions(id,file_id,backend,object_key,mime)
  SELECT k,k,'local-v1',k,'text/plain' FROM (VALUES {rows}) AS seed(k,idx,size,digest,name) ORDER BY idx;
UPDATE oxi_go.drive_quota SET used=(SELECT coalesce(sum(size),0) FROM oxi_go.objects) WHERE id='{drive_id}';
UPDATE oxi_go.user_quota SET used=(SELECT coalesce(sum(size),0) FROM oxi_go.objects) WHERE id='{owner_id}';
COMMIT;
SELECT count(*) FROM oxi_go.users;
"""


def measure(port, path, expected, cookie, requests, concurrency):
    """Run `requests` GETs over `concurrency` persistent connections and return (latencies, reconnects)."""
    latencies = []
    reconnects = 0
    lock = threading.Lock()
    remaining = [requests]
    headers = {"Cookie": f"oxicloud_session={cookie}", "Accept": "application/json"}

    def worker():
        nonlocal reconnects
        connection = http.client.HTTPConnection("127.0.0.1", port, timeout=15)
        try:
            while True:
                with lock:
                    if remaining[0] <= 0:
                        return
                    remaining[0] -= 1
                for attempt in range(3):
                    try:
                        start = time.perf_counter()
                        connection.request("GET", path, headers=headers)
                        response = connection.getresponse()
                        body = response.read()
                        elapsed = (time.perf_counter() - start) * 1000
                        break
                    except (http.client.HTTPException, OSError):
                        connection.close()
                        connection = http.client.HTTPConnection("127.0.0.1", port, timeout=15)
                        reconnects += 1
                        if attempt == 2:
                            raise
                assert response.status == 200, f"{path} returned {response.status}: {body[:200]!r}"
                assert expected(json.loads(body)), f"{path} returned an unexpected body: {body[:200]!r}"
                with lock:
                    latencies.append(elapsed)
        finally:
            connection.close()

    with ThreadPoolExecutor(max_workers=concurrency) as pool:
        list(pool.map(lambda _: worker(), range(concurrency)))
    latencies.sort()
    return latencies, reconnects


def percentile(sorted_values, fraction):
    if not sorted_values:
        return None
    index = min(len(sorted_values) - 1, max(0, round(fraction * (len(sorted_values) - 1))))
    return round(sorted_values[index], 3)


def main(args):
    args.evidence.mkdir(parents=True, exist_ok=True)
    name = f"compat-bench10k-{secrets.token_hex(4)}"
    container = f"{name}-pg"
    database = "bench_10k"
    db_pass = secrets.token_hex(16)
    process = None
    report = {"users": args.users, "folder_files": args.folder_files, "requests": args.requests,
              "concurrency": args.concurrency, "postgres_image": args.postgres_image,
              "executable": str(args.executable), "executable_sha256": None, "passed": False,
              "thresholds": {"max_p95_ms": args.max_p95_ms, "max_rss_mib": args.max_rss_mib}}
    exit_code = 1
    sampler = None
    stop_sampling = threading.Event()
    try:
        report["executable_sha256"] = hashlib.sha256(args.executable.read_bytes()).hexdigest()
        docker("run", "-d", "--pull", "never", "--name", container, "--label", f"oxicloud.bench={name}",
               "-p", "127.0.0.1::5432", "-e", f"POSTGRES_DB={database}", "-e", f"POSTGRES_PASSWORD={db_pass}",
               args.postgres_image)
        pg_port = int(docker("port", container, "5432/tcp").rsplit(":", 1)[1])
        for _ in range(args.ready_timeout):
            ready = subprocess.run(["docker", "exec", container, "pg_isready", "-U", "postgres", "-d", database],
                                   capture_output=True, text=True)
            if ready.returncode == 0:
                break
            time.sleep(1)
        else:
            raise RuntimeError("PostgreSQL readiness timed out")

        port = free_port()
        work = args.evidence / "work"
        for part in ("objects", "staging", "archives", "tmp"):
            (work / part).mkdir(parents=True, exist_ok=True)
        child_env = {k: v for k, v in os.environ.items()
                     if not k.upper().startswith("OXICLOUD_") and not k.upper().startswith("DATABASE_URL")}
        child_env.update(DATABASE_URL=f"postgres://postgres:{db_pass}@127.0.0.1:{pg_port}/{database}?sslmode=disable",
                         OXICLOUD_STORAGE_BACKEND="local", OXICLOUD_JWT_SECRET=secrets.token_hex(32),
                         OXICLOUD_AUTH_OPAQUE_MODE="off", OXICLOUD_ENABLE_WOPI="false",
                         OXICLOUD_SERVER_HOST="127.0.0.1", OXICLOUD_SERVER_PORT=str(port),
                         OXICLOUD_STORAGE_PATH=str(work / "objects"), OXICLOUD_STAGING_PATH=str(work / "staging"),
                         OXICLOUD_ARCHIVE_PATH=str(work / "archives"), OXICLOUD_TEMP_DIR=str(work / "staging"),
                         TMPDIR=str(work / "tmp"), TMP=str(work / "tmp"), TEMP=str(work / "tmp"))
        with (args.evidence / "server.log").open("wb") as stream:
            process = subprocess.Popen([str(args.executable)], cwd=work, env=child_env, stdout=stream,
                                       stderr=subprocess.STDOUT)
        for _ in range(args.ready_timeout):
            if process.poll() is not None:
                raise RuntimeError(f"Go server exited with {process.returncode}")
            try:
                status, _, body = request(port, "GET", "/ready")
                if status == 200 and json.loads(body) == {"status": "ok", "db": "ok"}:
                    break
            except OSError:
                pass
            time.sleep(1)
        else:
            raise RuntimeError("Go server readiness timed out")

        credentials = {"username": "bench0", "email": "bench0@example.test", "password": "Bench0-Fixture-2026!"}
        status, _, body = request(port, "POST", "/api/setup", credentials)
        assert status == 201, f"setup returned {status}: {body[:200]!r}"
        owner_id = json.loads(body)["id"]
        status, head, body = request(port, "POST", "/api/auth/login", {"username": "bench0", "password": credentials["password"]})
        assert status == 200, f"login returned {status}: {body[:200]!r}"
        cookies = SimpleCookie()
        for key, value in head:
            if key.lower() == "set-cookie":
                cookies.load(value)
        session = cookies["oxicloud_session"].value
        csrf = cookies["oxicloud_csrf"].value
        status, _, body = request(port, "GET", "/api/drives", headers={"Cookie": f"oxicloud_session={session}"})
        assert status == 200, f"drives returned {status}"
        drive = json.loads(body)[0]
        root_id, drive_id = drive["root_folder_id"], drive["id"]

        files = [(f"bench-file-{index:03d}.txt", (f"OxiCloud 10k bench fixture {index:03d}\n".encode() * 32)[:1024])
                 for index in range(args.folder_files)]
        for key, (_, content) in zip([uuid.uuid4() for _ in files], files):
            (work / "objects" / f"{key}.object").write_bytes(content)
        seeded = args.users - 1
        count = psql(container, db_pass, database, seed_sql(owner_id, root_id, drive_id, seeded, files)).splitlines()[-1]
        assert count == str(args.users), f"expected {args.users} users, found {count}"
        psql(container, db_pass, database, "ANALYZE;")
        tables = psql(container, db_pass, database,
                      "SELECT count(*) FROM information_schema.tables WHERE table_schema='oxi_go'").splitlines()[-1]
        report.update(seeded_users=int(count), owner_id=owner_id, root_folder_id=root_id, oxi_go_tables=int(tables),
                      database_port=pg_port, server_port=port, server_pid=process.pid)

        listing = f"/api/folders/{root_id}/resources"
        for _ in range(args.warmup):
            measure(port, listing, lambda body: len(body["items"]) == args.folder_files, session, 1, 1)
            measure(port, "/api/auth/me", lambda body: body["full"]["user"]["id"] == owner_id, session, 1, 1)
        sampler = Sampler(process.pid, stop_sampling)
        sampler.start()
        resources, resources_reconnects = measure(port, listing, lambda body: len(body["items"]) == args.folder_files,
                                                  session, args.requests, args.concurrency)
        me, me_reconnects = measure(port, "/api/auth/me", lambda body: body["full"]["user"]["id"] == owner_id,
                                    session, args.requests, args.concurrency)
        time.sleep(2)
        stop_sampling.set()
        sampler.join(timeout=35)
        samples = [sample for sample in sampler.samples if isinstance(sample, (int, float))]
        rss_after = rss_mib(process.pid)
        report.update(
            resources_p50_ms=percentile(resources, 0.50), resources_p95_ms=percentile(resources, 0.95),
            resources_p99_ms=percentile(resources, 0.99), resources_max_ms=round(max(resources), 3),
            me_p50_ms=percentile(me, 0.50), me_p95_ms=percentile(me, 0.95), me_p99_ms=percentile(me, 0.99),
            me_max_ms=round(max(me), 3), reconnects={"resources": resources_reconnects, "me": me_reconnects},
            rss_mib=round(max([rss_after, *samples]), 2), rss_after_load_mib=round(rss_after, 2),
            rss_samples=len(samples))

        explain = (f"-- GET /api/folders/{{root}}/resources ({args.users} users, {args.folder_files} files)\n"
                   + psql(container, db_pass, database, LISTING_SQL.format(root=root_id, owner=owner_id))
                   + "\n\n-- GET /api/auth/me session resolve (oxi_go.sessions JOIN oxi_go.users)\n"
                   + psql(container, db_pass, database, SESSION_SQL)
                   + "\n\n-- GET /api/auth/me owner lookup (oxi_go.users)\n"
                   + psql(container, db_pass, database, ME_SQL.format(owner=owner_id)) + "\n")
        (args.evidence / "explain.txt").write_text(explain, encoding="utf-8")
        lines = explain.splitlines()
        seq_scans = []
        for index, line in enumerate(lines):
            scan = re.search(r"Seq Scan on (?:oxi_go\.)?(\w+)", line)
            if not scan:
                continue
            window = "\n".join(lines[index:index + 4])
            removed = re.search(r"Rows Removed by Filter: (\d+)", window)
            seq_scans.append({"table": scan.group(1), "rows_scanned": int(re.search(r"rows=(\d+)", line).group(1)),
                              "rows_removed_by_filter": int(removed.group(1)) if removed else 0})
        hot = {"users", "sessions", "grants", "nodes"}
        report["explain"] = {"path": "explain.txt", "sequential_scans": sorted({scan["table"] for scan in seq_scans}),
                             "hot_path_sequential_scans": [scan for scan in seq_scans if scan["table"] in hot],
                             "note": "EXPLAIN output is evidence for the O(users) review; the gates are P95 and RSS"}
        checks = {"resources_p95_ms": report["resources_p95_ms"] <= args.max_p95_ms,
                  "me_p95_ms": report["me_p95_ms"] <= args.max_p95_ms,
                  "rss_mib": report["rss_mib"] <= args.max_rss_mib}
        report["checks"] = checks
        report["passed"] = all(checks.values())
        exit_code = 0 if report["passed"] else 1
    except Exception as error:  # noqa: BLE001 - the report must record the failure
        report["error"] = f"{type(error).__name__}: {error}"
    finally:
        stop_sampling.set()
        if process:
            process.terminate()
            try:
                process.wait(timeout=10)
            except subprocess.TimeoutExpired:
                process.kill()
                process.wait()
        cleanup = subprocess.run(["docker", "rm", "-f", "-v", container], capture_output=True, text=True)
        report["cleanup_ok"] = cleanup.returncode == 0
        if not report["cleanup_ok"]:
            exit_code = 1
        (args.evidence / "bench-10k-report.json").write_text(json.dumps(report, indent=2) + "\n", encoding="utf-8")
        print(json.dumps(report, indent=2))
    return exit_code


if __name__ == "__main__":
    raise SystemExit(main(arguments()))
