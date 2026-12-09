import { createHash, randomUUID } from "node:crypto";
import { execFileSync } from "node:child_process";
import { readFile, writeFile } from "node:fs/promises";
import {
  createServer,
  type IncomingMessage,
  type ServerResponse,
} from "node:http";
import { extname, resolve } from "node:path";
import { deserialize, serialize } from "node:v8";
import assert from "node:assert/strict";

export const digest = (bytes: Buffer) =>
  createHash("sha256").update(bytes).digest("hex");
export const root = "98f144f3-ed07-4121-ba02-d3d0ecc37fff";
export const drive = "1b80b0a9-b498-45cc-b8c1-8f3437b1bb73";
export const users = {
  alice: "c49cf9ff-5a8d-44fa-aef6-9201ce949df9",
  bob: "c599de80-5c9e-490b-a5a3-f956408812cf",
};
const date = "2026-01-01T00:00:00Z";
const expiry = "2099-01-01T00:00:00Z";
export const partSize = 8 * 1024 * 1024;
const uuid = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/;
const hash = /^[0-9a-f]{64}$/;
const mimeTypes = new Map([
  [".css", "text/css"],
  [".html", "text/html"],
  [".js", "text/javascript"],
  [".json", "application/json"],
  [".svg", "image/svg+xml"],
  [".woff2", "font/woff2"],
]);

type FixtureFile = {
  id: string;
  name: string;
  folder_id: string;
  version: string;
  bytes: Buffer;
};
type Receipt = {
  file: { id: string; name: string; size: number; folder_id: string };
  version_id: string;
  size_bytes: number;
  sha256: string;
};
type Upload = {
  id: string;
  folder_id: string;
  name: string;
  size_bytes: number;
  sha256: string;
  conflict: "fail" | "replace" | "keep_both";
  file_id?: string;
  base_version?: string;
  owner: string;
  parts: Map<number, Buffer>;
  state: "uploading" | "expired" | "cancelled" | "committed";
  receipt?: Receipt;
};
type Archive = {
  id: string;
  owner: string;
  bytes: Buffer;
  polls: number;
  failed: boolean;
};
type State = {
  uploads: Map<string, Upload>;
  operations: Map<string, { input: string; id: string }>;
  folders: Map<string, ReturnType<typeof folder>>;
  files: Map<string, FixtureFile>;
  archives: Map<string, Archive>;
};
function folder(id: string, name: string, parent_id: string | null) {
  return {
    id,
    name,
    parent_id,
    drive_id: drive,
    category: "Folder",
    created_at: date,
    modified_at: date,
    is_favorite: false,
    path: name,
    etag: '"folder"',
  };
}
function fileDto(file: FixtureFile) {
  return {
    id: file.id,
    name: file.name,
    folder_id: file.folder_id,
    size: file.bytes.length,
    category: "Document",
    content_hash: "fixture-legacy-blake3-label",
    etag: '"v-' + file.version + '"',
    created_at: date,
    modified_at: date,
    is_favorite: false,
    mime_type: "application/octet-stream",
    path: file.name,
  };
}

export async function transferFixture(
  snapshot: string,
  capability: "resumable-v1" | "disabled" = "resumable-v1",
) {
  const staticRoot = resolve(__dirname, "../../../static-dist");
  const attempts: { task: string; index: number }[] = [];
  const failures: string[] = [];
  const requested: string[] = [];
  const clock = new Map<string, number>();
  let blockFrom: number | undefined;
  let dropCommit = false;
  let losePart: number | undefined;
  let stale = false;
  let failArchive = false;
  let state: State = {
    uploads: new Map(),
    operations: new Map(),
    folders: new Map([[root, folder(root, "Personal", null)]]),
    files: new Map(),
    archives: new Map(),
  };
  let port = 0;

  function keyFor(req: IncomingMessage, owner: string, input: unknown) {
    const key = req.headers["idempotency-key"];
    assert(typeof key === "string" && uuid.test(key), "operation key");
    const scoped = owner + ":" + req.url + ":" + key;
    const existing = state.operations.get(scoped);
    if (existing)
      assert.equal(
        existing.input,
        JSON.stringify(input),
        "idempotent replay input",
      );
    return { scoped, existing };
  }

  function status(upload: Upload) {
    const parts = [...upload.parts].map(([index, data]) => ({
      index,
      size_bytes: data.length,
      sha256: digest(data),
    }));
    const missing_ranges: { first: number; last: number }[] = [];
    for (let i = 0; i < Math.ceil(upload.size_bytes / partSize); i++) {
      if (upload.parts.has(i)) continue;
      const previous = missing_ranges.at(-1);
      if (previous?.last === i - 1) previous.last = i;
      else missing_ranges.push({ first: i, last: i });
    }
    return {
      id: upload.id,
      state: upload.state,
      receipt: upload.receipt,
      part_size: partSize,
      size_bytes: upload.size_bytes,
      sha256: upload.sha256,
      expires_at: expiry,
      parts,
      missing_ranges,
      confirmed_bytes: parts.reduce((sum, part) => sum + part.size_bytes, 0),
    };
  }

  let server = createServer();
  function listen() {
    server = createServer((req, res) => {
      void serve(req, res).catch((error) => {
        failures.push(String(error));
        res.writeHead(500).end();
      });
    });
    return new Promise<void>((done) =>
      server.listen(port, "127.0.0.1", () => {
        const addr = server.address();
        assert(addr && typeof addr !== "string");
        port = addr.port;
        done();
      }),
    );
  }

  async function serve(req: IncomingMessage, res: ServerResponse) {
    const url = new URL(req.url ?? "/", "http://127.0.0.1:" + port);
    const path = url.pathname;
    const method = req.method ?? "GET";
    requested.push(method + " " + path);
    const json = (code: number, value: unknown) =>
      res
        .writeHead(code, {
          "Content-Type": "application/json",
          "Cache-Control": "no-store",
        })
        .end(JSON.stringify(value));
    const reject = (code: number, error_type: string) =>
      json(code, { error_type, message: "Fixture operator detail" });
    const body = async () => {
      const chunks: Buffer[] = [];
      for await (const chunk of req) chunks.push(chunk);
      return Buffer.concat(chunks);
    };
    const payload = async () => JSON.parse((await body()).toString("utf8"));

    if (path === "/api/config") {
      return json(200, {
        initialized: true,
        version: "web-transfer-fixture",
        features: {
          web_transfers: capability,
          message_bus: false,
          trash: false,
          search: false,
          sharing: false,
          music: false,
          photos: false,
          contacts: false,
          calendars: false,
          recent_changes: false,
        },
        auth: {
          min_password_length: 8,
          opaque_mode: "off",
          registration: { enabled: false },
          password: { enabled: true },
          magic_link: { enabled: false },
          oidc: { enabled: false, providers: [] },
        },
      });
    }
    if (path === "/themes") return json(200, []);
    if (path === "/api/auth/login") {
      const input = await payload();
      assert.equal(method, "POST");
      assert(
        input.password === "fixture-password",
        "fixture login password length: " + input.password?.length,
      );
      assert(input.username === "alice" || input.username === "bob");
      const id = input.username === "alice" ? users.alice : users.bob;
      const me = user(id);
      res.setHeader("Set-Cookie", [
        "fixture_session=" + id + "; HttpOnly; SameSite=Strict; Path=/",
        "oxicloud_csrf=fixture-token; SameSite=Strict; Path=/",
      ]);
      return json(200, {
        user: me,
        access_token: "",
        refresh_token: "",
        token_type: "Bearer",
        expires_in: 3600,
        force_password_change: false,
      });
    }
    if (path.startsWith("/api/")) {
      const owner = /(?:^|; )fixture_session=([^;]+)/.exec(
        req.headers.cookie ?? "",
      )?.[1];
      if (!owner) return reject(401, "unauthenticated");
      if (method !== "GET" && method !== "HEAD") {
        assert.equal(req.headers["x-csrf-token"], "fixture-token");
        assert.equal(req.headers.origin, url.origin);
      }
      if (path === "/api/auth/me") return json(200, user(owner));
      if (path === "/api/status") return json(200, {});
      if (path === "/api/drives")
        return json(200, [
          {
            id: drive,
            kind: "personal",
            name: "Personal",
            root_folder_id: root,
            default_for_user: owner,
            used_bytes: 0,
            policies: {},
            caller_role: "owner",
            created_at: date,
            updated_at: date,
          },
        ]);
      if (path === "/api/folders" && method === "POST") {
        const input = await payload();
        assert(state.folders.has(input.parent_id));
        const created = folder(randomUUID(), input.name, input.parent_id);
        state.folders.set(created.id, created);
        return json(201, created);
      }
      const folderPath = /^\/api\/folders\/([^/]+)(?:\/(.+))?$/.exec(path);
      if (folderPath && state.folders.has(folderPath[1])) {
        const [, id, action] = folderPath;
        if (!action) return json(200, state.folders.get(id));
        if (action === "ancestors") return json(200, []);
        if (action === "resources") {
          const folders = [...state.folders.values()].filter(
            (entry) => entry.parent_id === id,
          );
          const files = [...state.files.values()].filter(
            (entry) => entry.folder_id === id,
          );
          return json(200, {
            items: [
              ...folders.map((resource) => ({
                resource_type: "folder",
                resource,
              })),
              ...files.map((entry) => ({
                resource_type: "file",
                resource: fileDto(entry),
              })),
            ],
            next_cursor: null,
          });
        }
        if (action === "upload-preflight") {
          const { paths }: { paths: string[] } = await payload();
          const existing_folders = new Map<string, unknown>();
          const existing_files: unknown[] = [];
          for (const relativePath of paths) {
            const parts = relativePath.split("/");
            const name = parts.pop();
            let parent = id;
            let rel = "";
            for (const segment of parts) {
              const match = [...state.folders.values()].find(
                (entry) => entry.parent_id === parent && entry.name === segment,
              );
              parent = match?.id ?? "";
              rel = rel ? rel + "/" + segment : segment;
              if (match)
                existing_folders.set(rel, { relative_path: rel, id: match.id });
            }
            const file = [...state.files.values()].find(
              (entry) => entry.folder_id === parent && entry.name === name,
            );
            if (file)
              existing_files.push({
                ...fileDto(file),
                relative_path: relativePath,
                version_id: file.version,
                sha256: digest(file.bytes),
                can_update: true,
              });
          }
          return json(200, {
            supported: true,
            existing_folders: [...existing_folders.values()],
            existing_files,
            kind_conflicts: [],
          });
        }
      }
      if (path.startsWith("/api/web/") && capability !== "resumable-v1")
        throw new Error("Disabled transfer request");
      if (path === "/api/web/uploads") {
        assert.equal(method, "POST");
        const input = await payload();
        assert(state.folders.has(input.folder_id));
        assert.equal(input.name, input.name.normalize("NFC"));
        assert(!input.name.includes("/"));
        assert(Number.isSafeInteger(input.size_bytes) && input.size_bytes >= 0);
        assert(hash.test(input.sha256));
        assert(["fail", "keep_both", "replace"].includes(input.conflict));
        if (input.conflict === "replace") {
          assert.equal(
            input.base_version,
            state.files.get(input.file_id)?.version,
          );
          assert.equal(input.name, state.files.get(input.file_id)?.name);
        } else {
          assert.equal(input.file_id, undefined);
          assert.equal(input.base_version, undefined);
        }
        const { scoped, existing } = keyFor(req, owner, input);
        if (existing) return json(200, status(state.uploads.get(existing.id)!));
        const id = randomUUID();
        const upload: Upload = {
          ...input,
          id,
          owner,
          parts: new Map(),
          state: "uploading",
        };
        state.uploads.set(id, upload);
        state.operations.set(scoped, { id, input: JSON.stringify(input) });
        return json(201, status(upload));
      }
      const uploadPath =
        /^\/api\/web\/uploads\/([^/]+)(?:\/(complete|parts\/(\d+)))?$/.exec(
          path,
        );
      if (uploadPath) {
        const [, id, action, part] = uploadPath;
        const upload = state.uploads.get(id);
        if (!upload || upload.owner !== owner) return reject(404, "not_found");
        if (upload.state === "expired") return reject(410, "upload_expired");
        if (method === "GET") return json(200, status(upload));
        if (method === "DELETE") {
          if (upload.state !== "committed") upload.state = "cancelled";
          return json(200, status(upload));
        }
        if (part !== undefined) {
          assert.equal(method, "PUT");
          assert.equal(upload.state, "uploading");
          assert.equal(req.headers["content-type"], "application/octet-stream");
          const index = Number(part);
          attempts.push({ task: id, index });
          const bytes = await body();
          assert(index * partSize < upload.size_bytes);
          assert.equal(
            bytes.length,
            Math.min(partSize, upload.size_bytes - index * partSize),
          );
          assert.equal(req.headers["x-part-sha256"], digest(bytes));
          assert(!upload.parts.has(index), "client resent a confirmed part");
          if (blockFrom !== undefined && index >= blockFrom)
            return reject(503, "unavailable");
          upload.parts.set(index, bytes);
          if (losePart === index) {
            losePart = undefined;
            return reject(503, "unavailable");
          }
          return json(200, {
            index,
            size_bytes: bytes.length,
            sha256: digest(bytes),
          });
        }
        assert.equal(action, "complete");
        assert.equal(method, "POST");
        assert.equal(req.headers["idempotency-key"], id);
        assert.equal((await body()).length, 0);
        if (upload.receipt) return json(200, upload.receipt);
        const bytes = Buffer.concat(
          [...upload.parts.entries()]
            .sort(([a], [b]) => a - b)
            .map(([, bytes]) => bytes),
        );
        assert.equal(bytes.length, upload.size_bytes);
        assert.equal(digest(bytes), upload.sha256);
        const existing = [...state.files.values()].find(
          (entry) =>
            entry.name === upload.name && entry.folder_id === upload.folder_id,
        );
        let name = upload.name;
        if (
          upload.conflict === "replace" &&
          (stale || upload.base_version !== existing?.version)
        )
          return reject(412, "stale_version");
        if (existing && upload.conflict === "fail")
          return reject(409, "name_conflict");
        if (upload.conflict === "keep_both" && existing)
          name = name.replace(/(\.[^.]+)?$/, " (2)$1");
        const file = {
          id: upload.conflict === "replace" ? upload.file_id! : randomUUID(),
          name,
          bytes,
          folder_id: upload.folder_id,
          version: randomUUID(),
        };
        state.files.set(file.id, file);
        upload.receipt = {
          file: {
            id: file.id,
            name,
            folder_id: file.folder_id,
            size: bytes.length,
          },
          version_id: file.version,
          size_bytes: bytes.length,
          sha256: digest(bytes),
        };
        upload.state = "committed";
        clock.set(id, (clock.get(id) ?? 0) + 1);
        if (dropCommit) {
          dropCommit = false;
          return res.destroy();
        }
        return json(200, upload.receipt);
      }

      const original = /^\/api\/files\/([^/]+)$/.exec(path);
      if (original && state.files.has(original[1])) {
        assert.equal(url.searchParams.get("original"), "true");
        const file = state.files.get(original[1])!;
        return download(res, file.name, file.bytes, '"v-' + file.version + '"');
      }
      if (path === "/api/web/archives") {
        assert.equal(method, "POST");
        const input = await payload();
        assert(
          Array.isArray(input.file_ids) && Array.isArray(input.folder_ids),
        );
        const { scoped, existing } = keyFor(req, owner, input);
        if (existing)
          return json(200, archiveStatus(state.archives.get(existing.id)!));
        const entries = new Map<string, Buffer>();
        const add = (id: string, base: string) => {
          const dir = state.folders.get(id);
          assert(dir);
          const prefix = base + dir.name + "/";
          for (const file of state.files.values())
            if (file.folder_id === id)
              entries.set(prefix + file.name, file.bytes);
          for (const child of state.folders.values())
            if (child.parent_id === id) add(child.id, prefix);
        };
        for (const id of input.folder_ids) add(id, "");
        for (const id of input.file_ids) {
          const file = state.files.get(id);
          assert(file);
          entries.set(file.name, file.bytes);
        }
        assert(entries.size);
        const id = randomUUID();
        const bytes = execFileSync(
          "python",
          [
            "-c",
            [
              "import io,json,sys,zipfile,base64",
              "b=io.BytesIO()",
              'with zipfile.ZipFile(b,"w") as z:',
              " for name,data in json.load(sys.stdin.buffer): z.writestr(name,base64.b64decode(data))",
              "sys.stdout.buffer.write(b.getvalue())",
            ].join("\n"),
          ],
          {
            input: JSON.stringify(
              [...entries].map(([name, data]) => [
                name,
                data.toString("base64"),
              ]),
            ),
          },
        );
        const archive = { id, owner, bytes, polls: 0, failed: failArchive };
        state.archives.set(id, archive);
        state.operations.set(scoped, { id, input: JSON.stringify(input) });
        return json(202, archiveStatus(archive));
      }
      const archivePath = /^\/api\/web\/archives\/([^/]+)(\/content)?$/.exec(
        path,
      );
      if (archivePath) {
        const archive = state.archives.get(archivePath[1]);
        if (!archive || archive.owner !== owner)
          return reject(404, "not_found");
        if (archivePath[2]) {
          assert(
            archive.polls >= 2 && !archive.failed,
            "content requested before ready",
          );
          return download(
            res,
            "fixture.zip",
            archive.bytes,
            '"zip-' + archive.id + '"',
          );
        }
        archive.polls++;
        return json(200, archiveStatus(archive));
      }
      if (
        path.startsWith("/api/web/") ||
        /^\/api\/(files\/upload|batch\/download)/.test(path)
      ) {
        throw new Error("Unexpected transfer endpoint " + path);
      }
      return reject(404, "not_found");
    }

    const asset = resolve(staticRoot, "." + path);
    if (!asset.startsWith(staticRoot)) return res.writeHead(404).end();
    const file = extname(path) ? asset : resolve(staticRoot, "index.html");
    try {
      const bytes = await readFile(file);
      return res
        .writeHead(200, {
          "Content-Type":
            mimeTypes.get(extname(file)) ?? "application/octet-stream",
        })
        .end(bytes);
    } catch {
      return res.writeHead(404).end();
    }
  }

  function user(id: string) {
    const username = id === users.alice ? "alice" : "bob";
    return {
      full: {
        user: {
          id,
          username,
          email: username + "@fixture.invalid",
          role: "owner",
          is_external: false,
          is_online: true,
        },
        active: true,
        has_password: true,
        storage_used_bytes: 0,
        storage_quota_bytes: 999999999,
      },
      is_dpop_bound: true,
      is_upgradable: false,
      force_password_change: false,
      ui_preferences: {},
      can_edit_image: false,
      notify_on_share: false,
    };
  }

  await listen();
  const close = () =>
    new Promise<void>((done) => {
      server.close(() => done());
      server.closeAllConnections();
    });
  return {
    origin: "http://127.0.0.1:" + port,
    attempts,
    failures,
    clock,
    requested,
    close,
    names: () => [...state.files.values()].map((file) => file.name),
    uploads: () => [...state.uploads.values()],
    blockParts: (from?: number) => {
      blockFrom = from;
    },
    loseCommit: () => {
      dropCommit = true;
    },
    losePart: (index: number) => {
      losePart = index;
    },
    staleReplace: (on: boolean) => {
      stale = on;
    },
    failArchive: () => {
      failArchive = true;
    },
    expire: (id: string) => {
      state.uploads.get(id)!.state = "expired";
    },
    restart: async () => {
      await writeFile(snapshot, serialize(state));
      await close();
      state = deserialize(await readFile(snapshot));
      await listen();
    },
  };
}

function archiveStatus(archive: Archive) {
  const common = { id: archive.id, expires_at: expiry };
  if (archive.polls === 0) return { ...common, state: "queued" };
  if (archive.polls === 1) return { ...common, state: "preparing" };
  if (archive.failed)
    return {
      ...common,
      state: "failed",
      error_type: "archive_source_unavailable",
    };
  return {
    ...common,
    state: "ready",
    size_bytes: archive.bytes.length,
    etag: '"zip-' + archive.id + '"',
    download_url: "/api/web/archives/" + archive.id + "/content",
  };
}

function download(
  res: ServerResponse,
  name: string,
  bytes: Buffer,
  etag: string,
) {
  res.writeHead(200, {
    "Content-Type": name.endsWith(".zip")
      ? "application/zip"
      : "application/octet-stream",
    "Content-Disposition":
      "attachment; filename*=UTF-8''" + encodeURIComponent(name),
    "Content-Length": bytes.length,
    ETag: etag,
    "Accept-Ranges": "bytes",
  });
  return res.end(bytes);
}
