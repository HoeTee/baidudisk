"""Build and verify a disposable L0 fixture against the pinned Rust image."""

import argparse
import base64
import hashlib
import http.client
import http.cookiejar
import io
import ipaddress
import json
import os
from pathlib import Path
import secrets
import subprocess
import tarfile
import time
import urllib.error
import urllib.request


RUST = "6b696fd0364cd749fc60d27057d0ad72d7c184d8"
IMAGE = "sha256:5e28281587a25dcc43dc4404f43e5c61866c900598efafb1b519cbb9e921d56c"
PG = "postgres:18.2-alpine3.23"
PASSWORD = "L0-Synthetic-Password-2026!"
KEY = bytes(range(32))
WRONG = bytes(range(32, 64))
ABSENT = "ffffffff-ffff-4fff-8fff-ffffffffffff"
OBJECT_ROOT = "/app/storage/objects"
LEDGER = "316cf02f4c631d0986ebd77cadab9e8bafd09a77bd4cff2fdca9c759892b2df6"
FILES = {
    "historical": ("旧原件.txt", b"L0 former plaintext\x00\n" * 13),
    "encrypted": ("encrypted-original.bin", hashlib.shake_256(b"L0 encrypted").digest(65553)),
    "manifest": ("many-pieces.bin", hashlib.shake_256(b"L0 manifest").digest(9 * 1024**2)),
    "empty": ("empty.bin", b""),
    "trash": ("trash.bin", b"L0 recoverable trash"),
    "shared": ("shared.bin", b"L0 shared drive original"),
}


def digest(data):
    return hashlib.sha256(data).hexdigest()


class Fixture:
    def __init__(self, evidence):
        self.evidence = evidence.resolve()
        self.evidence.mkdir(parents=True, exist_ok=False)
        self.name = "oxicloud-l0-" + secrets.token_hex(4)
        self.containers = []
        self.network = None
        self.password = secrets.token_hex(24)
        self.reader_password = secrets.token_hex(24)

    def record(self, name, value):
        (self.evidence / name).write_text(json.dumps(value, indent=2, ensure_ascii=False) + "\n",
                                         encoding="utf-8")

    def run(self, *args, data=None, check=True):
        with (self.evidence / "commands.jsonl").open("a", encoding="utf-8") as log:
            cmd = [str(arg).replace(self.password, "<pg password>")
                   .replace(self.reader_password, "<probe password>") for arg in args]
            print(json.dumps({"argv": cmd}), file=log)
            result = subprocess.run(args, input=data, stdout=subprocess.PIPE,
                                    stderr=subprocess.PIPE, timeout=180)
            print(json.dumps({"exit": result.returncode,
                              "stderr": result.stderr.decode("utf-8", "replace")}), file=log)
        if check and result.returncode != 0:
            raise RuntimeError(f"{cmd}: {result.stderr.decode('utf-8', 'replace')}")
        return result

    def docker(self, *args, **kw):
        return self.run("docker", *args, **kw)

    def sql(self, query, user="postgres", check=True):
        return self.docker("exec", "-i", self.pg, "psql", "-XqAt", "-v", "ON_ERROR_STOP=1",
                           "-d", "l0", "-U", user, data=query.encode(), check=check)

    def subnet(self):
        ids = self.docker("network", "ls", "-q").stdout.decode().split()
        networks = json.loads(self.docker("network", "inspect", *ids).stdout)
        used = [ipaddress.ip_network(c["Subnet"], strict=False) for n in networks
                for c in n["IPAM"]["Config"] or [] if c.get("Subnet")]
        if os.name == "nt":
            routes = self.run("powershell", "-NoProfile", "-Command",
                              "(Get-NetRoute -AddressFamily IPv4).DestinationPrefix").stdout
            used += [ipaddress.ip_network(s, strict=False) for s in routes.decode().split()
                     if s != "0.0.0.0/0"]
        for i in range(199, 255):
            candidate = ipaddress.ip_network(f"10.243.{i}.0/28")
            if not any(net.version == 4 and candidate.overlaps(net) for net in used):
                return str(candidate)
        raise RuntimeError("no unused fixture subnet")

    def start(self):
        attrs = json.loads(self.docker("image", "inspect", IMAGE).stdout)[0]
        assert attrs["Id"] == IMAGE
        self.record("rust-image.json", attrs)
        self.network = self.docker("network", "create", "--subnet", self.subnet(),
                                   self.name).stdout.decode().strip()
        self.pg = self.docker(
            "run", "-d", "--name", self.name + "-pg", "--network", self.network,
            "--network-alias", "fixture-pg", "-e", "POSTGRES_DB=l0",
            "-e", f"POSTGRES_PASSWORD={self.password}", PG).stdout.decode().strip()
        self.containers.append(self.pg)
        for _ in range(60):
            if self.docker("exec", self.pg, "pg_isready", "-h", "127.0.0.1",
                           "-d", "l0", "-U", "postgres", check=False).returncode == 0:
                break
            time.sleep(1)
        else:
            raise RuntimeError("fixture PostgreSQL unavailable")
        self.rust = self.docker(
            "run", "-d", "--name", self.name + "-rust", "--network", self.network,
            "-p", "127.0.0.1::8086", "--mount", "type=volume,dst=/app/storage",
            "--tmpfs", "/fixture-stage:mode=1777", "--tmpfs", "/fixture-tmp:mode=1777",
            "-e", "TMPDIR=/fixture-tmp", "-e", "OXICLOUD_STORAGE_PATH=/app/storage/objects",
            "-e", "OXICLOUD_STAGING_PATH=/fixture-stage", "-e", "OXICLOUD_TEMP_DIR=/fixture-stage",
            "-e", "OXICLOUD_STORAGE_BACKEND=local", "-e", "OXICLOUD_SERVER_HOST=0.0.0.0",
            "-e", "OXICLOUD_AUTH_OPAQUE_MODE=off", "-e", "OXICLOUD_ENABLE_TRASH=true",
            "-e", "OXICLOUD_ENABLE_FILE_SHARING=true", "-e", "OXICLOUD_ENABLE_WOPI=false",
            "-e", "OXICLOUD_JOBS_STARTUP=", "-e", "OXICLOUD_JOBS_SCHEDULED=",
            "-e", "OXICLOUD_STORAGE_ENCRYPTION_ENABLED=true",
            "-e", "OXICLOUD_STORAGE_ENCRYPTION_KEY=" + base64.b64encode(KEY).decode(),
            "-e", "OXICLOUD_JWT_SECRET=" + secrets.token_hex(32),
            "-e", f"DATABASE_URL=postgres://postgres:{self.password}@fixture-pg/l0",
            IMAGE).stdout.decode().strip()
        self.containers.append(self.rust)
        ready, version = self.ready()
        self.record("rust-http-identity.json", {"ready": ready, "version": version,
                                               "image": IMAGE, "rust_source": RUST})

    def ready(self):
        self.origin = "http://" + self.docker("port", self.rust, "8086/tcp").stdout.decode().strip()
        for attempt in range(60):
            status, _, body = self.http("/ready", expected=None)
            if status == 200:
                break
            if attempt % 3 == 2:
                state = self.docker("inspect", "--format", "{{.State.Running}}", self.rust).stdout
                if state.strip() != b"true":
                    raise RuntimeError("fixture Rust exited before readiness")
            time.sleep(1)
        else:
            raise RuntimeError("fixture Rust readiness failed")
        _, _, version = self.http("/api/version")
        assert json.loads(version)["version"] == "rust-6b696fd0", version
        identity = json.loads(self.docker("inspect", self.rust).stdout)[0]
        assert identity["Image"] == IMAGE
        return json.loads(body), json.loads(version)

    def client(self):
        cookies = http.cookiejar.CookieJar()
        opener = urllib.request.build_opener(urllib.request.HTTPCookieProcessor(cookies))
        return opener, cookies

    def http(self, path, client=None, method="GET", body=None, expected=200, headers=None):
        request_headers = {"Origin": self.origin, **(headers or {})}
        if isinstance(body, dict):
            body = json.dumps(body).encode()
            request_headers["Content-Type"] = "application/json"
        opener = urllib.request
        if client:
            opener, cookies = client
            for cookie in cookies:
                if cookie.name == "oxicloud_csrf":
                    request_headers["X-CSRF-Token"] = cookie.value
        request = urllib.request.Request(self.origin + path, data=body, method=method,
                                         headers=request_headers)
        try:
            response = opener.open(request, timeout=30) if client else opener.urlopen(request, timeout=30)
        except urllib.error.HTTPError as err:
            response = err
        except (urllib.error.URLError, http.client.RemoteDisconnected, ConnectionResetError):
            if expected is None:
                return 0, {}, b""
            raise
        with response:
            status, result_headers, result = response.status, response.headers, response.read()
        with (self.evidence / "rust-http.jsonl").open("a", encoding="utf-8") as log:
            safe_path = path.split("/")[0:3] if path.startswith("/api/s/") else path
            print(json.dumps({"method": method, "path": safe_path, "status": status,
                              "bytes": len(result), "sha256": digest(result)}), file=log)
        if expected is not None and status != expected:
            raise AssertionError((method, path, expected, status, result[:1000]))
        return status, result_headers, result

    def json_http(self, path, client=None, method="GET", body=None, expected=200):
        return json.loads(self.http(path, client, method, body, expected)[2])

    def upload(self, client, folder, name, data):
        boundary = "l0-" + secrets.token_hex(12)
        body = (f'--{boundary}\r\nContent-Disposition: form-data; name="folder_id"\r\n\r\n'
                f'{folder}\r\n--{boundary}\r\nContent-Disposition: form-data; name="file"; '
                f'filename="{name}"\r\nContent-Type: application/octet-stream\r\n\r\n').encode()
        body += data + f"\r\n--{boundary}--\r\n".encode()
        reply = json.loads(self.http("/api/files/upload", client, "POST", body, 201,
                                    {"Content-Type": "multipart/form-data; boundary=" + boundary})[2])
        return reply.get("file_id") or reply["id"]

    def seed(self):
        owner, viewer = self.client(), self.client()
        setup = {"username": "l0owner", "email": "l0owner@example.test", "password": PASSWORD}
        user = self.json_http("/api/setup", owner, "POST", setup, 201)
        self.json_http("/api/auth/login", owner, "POST", {"username": setup["email"], "password": PASSWORD})
        viewer_setup = {"username": "l0viewer", "email": "l0viewer@example.test", "password": PASSWORD}
        member = self.json_http("/api/admin/users", owner, "POST", viewer_setup, 201)["user"]
        self.json_http("/api/auth/login", viewer, "POST",
                       {"username": viewer_setup["email"], "password": PASSWORD})
        self.http("/api/auth/login", self.client(), "POST",
                  {"username": setup["email"], "password": "incorrect"}, 403)
        drive = next(d for d in self.json_http("/api/drives", owner) if d["kind"] == "personal")
        folder = self.json_http("/api/folders", owner, "POST",
                                {"name": "L0 source", "parent_id": drive["root_folder_id"]}, 201)
        shared = self.json_http("/api/drives", owner, "POST",
                                {"kind": "shared", "name": "L0 team",
                                 "owner": {"type": "user", "id": user["id"]}}, 201)
        fs = {}
        for case, (name, data) in FILES.items():
            destination = shared["root_folder_id"] if case == "shared" else folder["id"]
            fs[case] = {"id": self.upload(owner, destination, name, data), "name": name,
                        "folder": destination, "drive": (shared if case == "shared" else drive)["id"],
                        "sha256": digest(data), "size": len(data)}
        member_url = "/api/drives/" + shared["id"] + "/members"
        grant = {"subject": {"type": "user", "id": member["id"]}, "role": "viewer"}
        self.http(member_url, owner, "POST", grant, 201)
        self.original(fs, "shared", viewer, 200)
        self.http(member_url + "/user/" + member["id"], owner, "DELETE", expected=204)
        self.original(fs, "shared", viewer, 404)
        self.http(member_url, owner, "POST", grant, 201)

        resource = {"type": "file", "id": fs["encrypted"]["id"]}
        self.http("/api/grants", owner, "POST", {**grant, "resource": resource}, 201)
        self.original(fs, "encrypted", viewer, 200)
        self.original(fs, "historical", viewer, 404)
        self.http("/api/files/" + ABSENT + "?original=true", viewer, expected=404)
        self.original(fs, "trash", owner, 200)
        self.http("/api/trash/files/" + fs["trash"]["id"], owner, "DELETE", expected=200)
        self.original(fs, "trash", owner, 404)
        link = self.json_http("/api/shares", owner, "POST",
                              {"item_id": fs["encrypted"]["id"], "item_type": "file"}, 201)
        visitor = self.client()
        self.http("/api/s/" + link["token"], visitor)
        self.original(fs, "encrypted", visitor, 200)
        self.original(fs, "historical", visitor, 404)
        revoked = self.json_http("/api/shares", owner, "POST",
                                 {"item_id": fs["historical"]["id"], "item_type": "file"}, 201)
        old_visitor = self.client()
        self.http("/api/s/" + revoked["token"], old_visitor)
        self.original(fs, "historical", old_visitor, 200)
        self.http("/api/shares/" + revoked["id"], owner, "DELETE", expected=204)
        self.original(fs, "historical", old_visitor, 404)
        for case in ("historical", "encrypted", "manifest", "empty", "shared"):
            self.original(fs, case, owner, 200)
        self.record("seed.json", {"files": fs, "owner": user["id"], "viewer": member["id"],
                                  "public": link, "revoked": revoked})
        return fs, owner, user["id"], member["id"], link, revoked

    def original(self, files, case, client, expected, span=None):
        headers = {"Range": f"bytes={span[0]}-{span[1]-1}"} if span else None
        status, result_headers, body = self.http(
            "/api/files/" + files[case]["id"] + "?original=true", client,
            expected=expected, headers=headers)
        if status in (200, 206):
            want = FILES[case][1]
            if span:
                assert result_headers["Content-Range"] == f"bytes {span[0]}-{span[1]-1}/{len(want)}"
                want = want[slice(*span)]
            assert body == want, case
        return {"status": status, "bytes": len(body), "sha256": digest(body)}

    def object_command(self, script, *args, write=False, data=None):
        return self.docker("run", "--rm", "-i", "--network", "none",
                           "--volumes-from", self.rust + (":rw" if write else ":ro"),
                           "--entrypoint", "sh", PG, "-ec", script, "fixture", *args, data=data).stdout

    def catalog(self, file_id):
        result = self.sql(f"""
            SELECT json_build_object(
                'hash', f.blob_hash, 'name', f.name, 'created_by', f.created_by,
                'updated_by', f.updated_by, 'folder', f.folder_id, 'parent', p.parent_id,
                'original_folder', f.original_folder_id,
                'drive', f.drive_id, 'root', d.root_folder_id, 'drive_kind', d.kind, 'size', f.size,
                'trashed', f.is_trashed, 'mime', f.mime_type, 'folder_path', p.path,
                'chunks', m.chunk_hashes, 'sizes', m.chunk_sizes, 'manifest_size', m.total_size,
                'chunk_count', m.chunk_count, 'whole_size', b.size
            )
            FROM storage.files f JOIN storage.folders p ON p.id = f.folder_id
            JOIN storage.drives d ON d.id = f.drive_id
            LEFT JOIN storage.chunk_manifests m ON m.file_hash = f.blob_hash
            LEFT JOIN storage.blobs b ON b.hash = f.blob_hash
            WHERE f.id = '{file_id}'::uuid;
        """)
        return json.loads(result.stdout)

    def prepare_legacy(self, files, owner):
        self.docker("stop", self.rust)
        rows = {case: self.catalog(file["id"]) for case, file in files.items()}
        self.record("catalog-uploaded.json", rows)
        for case in ("historical", "encrypted"):
            row = rows[case]
            if row["chunks"] is not None:
                assert row["chunks"] == [row["hash"]] and row["sizes"] == [row["size"]], row
                assert row["whole_size"] == row["size"], row
                self.sql(f"DELETE FROM storage.chunk_manifests WHERE file_hash = '{row['hash']}';")
        row = rows["historical"]
        path = f"{OBJECT_ROOT}/.blobs/{row['hash'][:2]}/{row['hash']}.blob"
        original = self.object_command('cat "$1"', path)
        plain = FILES["historical"][1]
        assert original[:15] == b"OXCPT\0\1" + hashlib.sha256(KEY).digest()[:8]
        assert len(original) == len(plain) + 43
        self.object_command('cat > "$1"', path, write=True, data=plain)
        self.record("historical-transform.json", {"path": path, "blake3": row["hash"],
                                                   "previous_sha256": digest(original),
                                                   "plaintext_sha256": digest(plain),
                                                   "method": "Replace Rust-written AES-GCM v1 blob with the exact upload bytes while Rust is stopped. Preserve the content hash, file and blob IDs."})
        self.docker("start", self.rust)
        ready, version = self.ready()
        self.record("rust-restarted-identity.json", {"ready": ready, "version": version,
                                                     "image": IMAGE, "rust_source": RUST})
        boundary = rows["manifest"]["sizes"][0]
        assert len(rows["manifest"]["sizes"]) > 1, rows["manifest"]
        spans = {"historical": (3, 39), "encrypted": (65533, 65548),
                 "manifest": (boundary - 13, boundary + 29), "shared": (0, 5)}
        baseline = {}
        for case in ("historical", "encrypted", "manifest", "empty", "shared"):
            baseline["whole-" + case] = self.original(files, case, owner, 200)
            if case in spans:
                baseline["span-" + case] = self.original(files, case, owner, 206, spans[case])
        self.record("rust-bytes.json", baseline)
        self.docker("stop", self.rust)
        logs = self.docker("logs", self.rust).stdout
        assert b"encryption.legacy_plaintext_rescued" in logs
        assert b"storage.blob_rechunked" not in logs
        return spans, baseline

    def freeze(self):
        self.sql(f"""
            COMMENT ON DATABASE l0 IS '{self.name}';
            CREATE ROLE l0_probe LOGIN PASSWORD '{self.reader_password}';
            ALTER ROLE l0_probe SET default_transaction_read_only = on;
            REVOKE TEMP ON DATABASE l0 FROM PUBLIC;
            REVOKE CREATE ON SCHEMA public FROM PUBLIC;
            GRANT CONNECT ON DATABASE l0 TO l0_probe;
            GRANT USAGE ON SCHEMA public, auth, storage TO l0_probe;
            GRANT SELECT ON public._sqlx_migrations, auth.users, auth.subject_group_members,
              storage.drives, storage.files, storage.folders, storage.role_grants,
              storage.shares, storage.chunk_manifests, storage.blobs TO l0_probe;
        """)
        history = self.sql("""SELECT version || ' ' || encode(checksum, 'hex')
                              FROM public._sqlx_migrations WHERE success ORDER BY version;""").stdout
        (self.evidence / "sqlx-ledger.txt").write_bytes(history)
        migration_tar = self.run("git", "archive", RUST, "migrations").stdout
        with tarfile.open(fileobj=io.BytesIO(migration_tar)) as migrations:
            migration_rows = sorted(
                (int(Path(item.name).name.split("_")[0]), hashlib.sha384(migrations.extractfile(item).read()).hexdigest())
                for item in migrations if item.name.endswith(".sql") and not item.name.endswith(".down.sql"))
        assert history == "".join(f"{v} {h}\n" for v, h in migration_rows).encode()
        assert digest(history) == LEDGER, digest(history)
        default = self.sql("SHOW transaction_read_only;", user="l0_probe").stdout.strip()
        assert default == b"on", default
        denied = self.sql("\\set VERBOSITY verbose\nBEGIN READ WRITE; UPDATE storage.files SET name = name WHERE false; ROLLBACK;",
                          user="l0_probe", check=False)
        assert denied.returncode and b"42501" in denied.stderr, denied.stderr
        (self.evidence / "role-write-denial.log").write_bytes(default + b"\n" + denied.stderr)

    def database_dump(self):
        return self.docker("exec", self.pg, "pg_dump", "-U", "postgres", "-d", "l0",
                           "--restrict-key=oxicloudL0FixtureV1").stdout

    def objects(self):
        return self.object_command('tar -C "$1" -cf - .blobs', OBJECT_ROOT)

    def probe(self, binary, request, key=KEY, database="l0", missing=None, expected=0, attempt="probe"):
        mounts = ["--volumes-from", self.rust + ":ro"] if missing is None else [
            "--mount", f"type=bind,src={missing},dst={OBJECT_ROOT},readonly"]
        run = self.docker("run", "--rm", "-i", "--network", self.network, "--read-only",
                          "--tmpfs", "/spool:mode=0700,size=1100m", *mounts,
                          "--mount", f"type=bind,src={binary},dst=/legacy-probe,readonly",
                          "-e", f"OXICLOUD_LEGACY_DSN=postgres://l0_probe:{self.reader_password}@fixture-pg/{database}",
                          "-e", "OXICLOUD_LEGACY_PASSWORD=" + PASSWORD,
                          "-e", "OXICLOUD_LEGACY_KEYS=" + base64.b64encode(key).decode(),
                          "--entrypoint", "/bin/sh", PG, "-ec",
                          'awk \'$5 == "/app/storage" || $5 == "/app/storage/objects" { if ($6 ~ /^ro[, ]/) ok=1 } END { exit !ok }\' /proc/self/mountinfo; '
                          'echo "legacy object mount is read-only" >&2; '
                          'if /legacy-probe -objects /app/storage/objects -spool /spool; then code=0; else code=$?; fi; '
                          'test -z "$(ls -A /spool)" || exit 99; echo "private spool is empty" >&2; exit "$code"',
                          data=json.dumps(request).encode(), check=False)
        (self.evidence / (attempt + ".json")).write_bytes(run.stdout)
        (self.evidence / (attempt + ".stderr")).write_bytes(run.stderr)
        assert run.returncode == expected, (run.returncode, run.stderr, run.stdout[:3000])
        return json.loads(run.stdout)

    def verify(self, binary, sha, files, owner, viewer, link, revoked, spans, baseline):
        checks, expected = [], {}

        def add(case, file, mode, as_id="", status="ok", span=None):
            check = {"case": case, "id": files[file]["id"] if file is not None else ABSENT,
                     "mode": mode, "as": as_id}
            if span:
                check["span"] = {"offset": span[0], "length": span[1] - span[0]}
            checks.append(check)
            expected[case] = (status, file)

        for case in files:
            add("whole-" + case, case, "catalog" if case == "trash" else "user", owner)
            if case in spans:
                add("span-" + case, case, "user", owner, span=spans[case])
        add("other-user", "historical", "user", viewer, "hidden")
        add("direct-grant", "encrypted", "user", viewer)
        add("shared-drive-viewer", "shared", "user", viewer)
        add("public-link", "encrypted", "share", link["token"])
        add("public-outside-target", "historical", "share", link["token"], "hidden")
        add("revoked-link", "historical", "share", revoked["token"], "hidden")
        add("trashed-owner", "trash", "user", owner, "hidden")
        add("absent", None, "user", viewer, "missing")
        request = {"snapshot": self.name, "files": checks,
                   "logins": [{"login": "l0owner"}, {"login": "l0viewer@example.test"},
                              {"login": "l0owner", "wrong": True}]}
        self.record("probe-input.json", request)
        rows = {case: self.catalog(file["id"]) for case, file in files.items()}
        for case, row in rows.items():
            for field in ("name", "folder", "drive", "size"):
                assert row[field] == files[case][field], (case, field, row)
            assert row["created_by"] == owner and row["trashed"] == (case == "trash"), (case, row)
        self.record("fixture-manifest.json", {"files": files, "catalog": rows, "spans": spans,
                                              "rust": baseline, "owner": owner, "viewer": viewer,
                                              "reference_image": IMAGE, "reference_source": RUST,
                                              "synthetic_key_fingerprint": hashlib.sha256(KEY).hexdigest()[:16]})
        malformed_check = next(check for check in checks if check["case"] == "whole-manifest")
        self.sql("CREATE DATABASE l0_bad_manifest TEMPLATE l0;")
        corrupt = f"""COMMENT ON DATABASE l0_bad_manifest IS '{self.name}';
                     REVOKE TEMP ON DATABASE l0_bad_manifest FROM PUBLIC;
                     UPDATE storage.chunk_manifests SET chunk_count = chunk_count + 1
                       WHERE file_hash = '{rows["manifest"]["hash"]}';"""
        self.docker("exec", "-i", self.pg, "psql", "-XqAt", "-v", "ON_ERROR_STOP=1",
                    "-d", "l0_bad_manifest", "-U", "postgres", data=corrupt.encode())
        before_sql, before_objects = self.database_dump(), self.objects()
        (self.evidence / "snapshot.sql").write_bytes(before_sql)
        archive = self.evidence / "objects.tar"
        archive.write_bytes(before_objects)
        with tarfile.open(archive) as tar:
            captured = {member.name: digest(tar.extractfile(member).read()) for member in tar if member.isfile()}
        self.record("captured-object-hashes.json", captured)
        assert rows["historical"]["chunks"] is None and rows["encrypted"]["chunks"] is None
        assert rows["historical"]["whole_size"] == files["historical"]["size"]
        assert rows["encrypted"]["whole_size"] == files["encrypted"]["size"]
        assert captured[f".blobs/{rows['historical']['hash'][:2]}/{rows['historical']['hash']}.blob"] == files["historical"]["sha256"]

        first = self.probe(binary, request, attempt="probe-1")
        second = self.probe(binary, request, attempt="probe-2")
        assert first == second and first["source_sha"] == sha
        assert first["database"]["read_only"] and first["database"]["isolation"] == "repeatable read"
        assert first["database"]["role"] == "l0_probe" and first["database"]["ledger_sha256"] == LEDGER
        assert len(first["files"]) == len(checks)
        for result in first["files"]:
            name = result["case"]
            status, case = expected[name]
            assert result["status"] == status, result
            if status != "ok":
                assert result["bytes"] == 0 and "file" not in result and "sha256" not in result, result
                continue
            want = baseline.get(name, {"sha256": files[case]["sha256"], "bytes": files[case]["size"]})
            assert result["sha256"] == want["sha256"] and result["bytes"] == want["bytes"], result
            f = result["file"]
            assert f["id"] == files[case]["id"]
            for field in ("name", "created_by", "updated_by", "folder", "parent", "original_folder",
                          "drive", "root", "drive_kind", "trashed", "folder_path", "mime"):
                assert f[field] == rows[case][field], (field, f, rows[case])
            assert f["layout"]["hash"] == rows[case]["hash"]
            if rows[case]["chunks"]:
                assert f["layout"]["pieces"] == [{"hash": h, "size": n}
                                                  for h, n in zip(rows[case]["chunks"], rows[case]["sizes"])]
        assert [(r["allowed"], r["account"]["id"]) for r in first["logins"]] == [
            (True, owner), (True, viewer), (False, owner)]

        encrypted_check = next(check for check in checks if check["case"] == "whole-encrypted")
        negative = {"snapshot": self.name, "files": [encrypted_check]}
        wrong = self.probe(binary, negative, WRONG, expected=1, attempt="wrong-key")
        missing_dir = self.evidence / "intentionally-empty-object-root"
        missing_dir.mkdir()
        missing = self.probe(binary, negative, missing=missing_dir, expected=1, attempt="missing-object")
        for result, want in ((wrong, "integrity"), (missing, "missing")):
            assert result["files"][0]["status"] == want, result
            assert "sha256" not in result["files"][0], result
        malformed = self.probe(binary, {"snapshot": self.name, "files": [malformed_check]},
                               database="l0_bad_manifest", expected=1, attempt="malformed-manifest")
        assert malformed["files"][0]["status"] == "integrity" and "sha256" not in malformed["files"][0], malformed
        assert self.database_dump() == before_sql
        assert self.objects() == before_objects
        self.record("unchanged.json", {"database_dump_sha256": digest(before_sql),
                                       "objects_tar_sha256": digest(before_objects),
                                       "repeated_outputs_identical": True, "unchanged": True})

    def cleanup(self):
        try:
            if hasattr(self, "rust"):
                (self.evidence / "rust.log").write_bytes(
                    self.docker("logs", self.rust, check=False).stdout)
        finally:
            for cid in reversed(self.containers):
                self.docker("rm", "-f", "-v", cid)
                assert self.docker("inspect", cid, check=False).returncode != 0
            if self.network:
                self.docker("network", "rm", self.network)
                assert self.docker("network", "inspect", self.network, check=False).returncode != 0


if __name__ == "__main__":
    parser = argparse.ArgumentParser()
    parser.add_argument("evidence", type=Path)
    parser.add_argument("--binary", type=Path)
    parser.add_argument("--source-sha")
    args = parser.parse_args()
    if (args.binary is None) != (args.source_sha is None):
        parser.error("--binary and --source-sha must be supplied together")
    fixture = Fixture(args.evidence)
    try:
        fixture.start()
        files, owner_client, owner, viewer, link, revoked = fixture.seed()
        spans, baseline = fixture.prepare_legacy(files, owner_client)
        fixture.freeze()
        if args.binary is not None:
            binary = args.binary.resolve(strict=True)
            identity = fixture.run("go", "version", "-m", str(binary)).stdout.decode()
            assert f"vcs.revision={args.source_sha}" in identity, identity
            assert "vcs.modified=false" in identity, identity
            fixture.record("go-build.json", {"info": identity, "sha256": digest(binary.read_bytes())})
            fixture.verify(binary, args.source_sha, files, owner, viewer, link, revoked, spans, baseline)
    finally:
        fixture.cleanup()
