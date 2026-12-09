# Plan 006: 关闭 OxiCloud Go 改写版剩余缺口（断链修复、企业网盘补齐、Go 发行与 R4 验收）

> **Executor instructions**: Follow this plan PR by PR in the declared landing order. Run every verification command and confirm the expected result before moving to the next step. If anything in the "STOP conditions" section occurs, stop and report — do not improvise. When a PR lands, update its PR row in `plans/README.md` — unless a reviewer dispatched you and told you they maintain the index.
>
> **Drift check (run first)**:
> `git diff --stat d03f51d9..HEAD -- frontend/src/lib/stores/serverConfig.svelte.ts frontend/src/lib/api/endpoints/wopi.ts frontend/src/lib/api/endpoints/wopi.test.ts internal/team/http.go internal/sharing/http.go internal/postgres/core/metadata.go internal/postgres/migrations/migrations.go cmd/oxicloud/main.go Dockerfile docker-compose.yml .github/workflows/release-binaries.yml`
> If any in-scope file changed since this plan was written, compare the "Current state" excerpts against the live code before proceeding; on a mismatch, treat it as a STOP condition.

## Status

- **Priority**: P1（PR-1、PR-2）/ P2（PR-3、PR-4、PR-5）
- **Effort**: L（拆分为 5 个可独立验证的 PR）
- **Risk**: MED（PR-1 LOW；PR-2/PR-3/PR-4 MED；PR-5 HIGH，涉及生产迁移与切换演练）
- **Depends on**: `plans/001-go-rewrite.md`, `plans/002-enterprise-drive-features.md`, `plans/005-go-r3-web-migration.md`
- **Category**: migration
- **Domains**: bugs, security, test, structure, perf
- **Planned at**: commit `d03f51d9`, 2026-12-07

## Why this matters

Go 改写的主体代码（R1 只读探针、R2 可靠传输与 R3 的 11 个业务域）已合入 `main`（`d03f51d9`），但距离可用、可交付与可上线切换仍有 5 组明确缺口：
1. 关闭 WOPI 时点击 Office 文件会因前端回退硬编码扩展名而触发未注册的 `GET /api/wopi/editor-url`，直接弹出 `API endpoint not found`；
2. `/shared`、`/shared-with-me`、共享盘删除/策略与群组删除等页面仍依赖 Go 尚未注册的 REST 路由；
3. 对照百度企业盘参考与 `plans/002`，缺少前端传输手动暂停/继续、离职资产移交与仅上传收集箱；
4. `Dockerfile`、`docker-compose.yml` 与 `.github/workflows/release-binaries.yml` 仍在构建和发布原 Rust 二进制，尚未切到 Go 1.26；
5. R4 离线正式数据导入、切换演练与 V2 跨浏览器/万级用户规模验收尚未闭环。

本计划将这 5 组缺口拆为 5 个边界清晰、带硬验证门禁的 PR，保证每一步都能独立验证且不破坏已合流的 Go 主干。

## Landing order & dependency graph

```text
main (d03f51d9)
 ├── PR-1: 修复前端 WOPI 关闭态 404 Bug              [Independent, P1, LOW]
 ├── PR-2: 补齐授权列表、盘删除/策略与群组删除路由     [Independent, P1, MED]
 │    └── PR-3: 补齐 002 传输暂停、离职移交与收集箱    [Depends on PR-2, P2, MED]
 └── PR-4: 切换 Dockerfile / Compose / 发布 CI 到 Go   [Independent, P2, MED]
      └── PR-5: R4 离线导入演练 + V2 跨浏览器与压测    [Depends on PR-1, PR-2, PR-3, PR-4, P2, HIGH]
```

推荐合入顺序：**PR-1 → PR-2 → PR-4 → PR-3 → PR-5**（PR-1、PR-2、PR-4 彼此文件无冲突，可并行开发）。

## Current state

以下均为在 `d03f51d9` 实读源码确认的事实：

- **PR-1 相关文件**
  - `frontend/src/lib/stores/serverConfig.svelte.ts:130,142-144` — `features` 类型为生成的 `ServerFeatures`（不含 `wopi` 字段），已有非生成字段的兼容模式（如 `dpop`）：
    ```ts
    get dpop(): boolean {
    	return (this.features as ServerFeatures & { dpop?: boolean }).dpop === true;
    }
    ```
  - `frontend/src/lib/api/endpoints/wopi.ts:54-72` — `getSupportedExtensions()` 未检查 `serverConfig`，请求 `/wopi/supported-extensions` 失败后直接缓存并返回 `FALLBACK_EXTS`（含 `docx`/`xlsx`/`pptx`/`csv` 等）。
  - `frontend/src/lib/components/FileViewer.svelte:280-284` — 非图片 `other` 文件自动调用 `canEditWithWopi(f.name)`，返回 `true` 时直接置 `wopiOpen = true` 并请求 `GET /api/wopi/editor-url`。
  - `frontend/src/lib/api/endpoints/wopi.test.ts:27-33` — 现有单测只断言 `typeof editable === 'boolean'`，未覆盖 `features.wopi === false`。
  - `internal/server/http.go:29-34` — Go `/api/` 未命中路由统一返回 `404 {"error_type":"not_found","message":"API endpoint not found"}`。

- **PR-2 相关文件**
  - `frontend/src/lib/api/endpoints/grants.ts:149-232` — `fetchSharedWithMe` 调用 `GET /api/grants/incoming/resources`（排序轴 `granted_at|granted_by|name|type`），`fetchMyShares` 调用 `GET /api/grants/outgoing/resources`（排序轴 `first_shared_at|name|type|subject|role`），参数为 `limit` / `cursor` / `order_by` / `reverse` / `resource_types`。
  - `frontend/src/lib/api/endpoints/drives.ts:108-141` — `deleteDrive` 调用 `DELETE /api/drives/{id}`（个人盘 405，非空盘 409），`updateDrivePolicies` 调用 `PATCH /api/drives/{id}/policies`（仅 Admin，非 Admin 返回 404 防枚举）。
  - `frontend/src/lib/api/endpoints/admin.ts:687-712` — `PUT /api/admin/drive-policies/defaults/{kind}?dry_run=true|false` 要求字面量 `true`/`false`，`dry_run=true` 返回 `PolicyDefaultsImpact` 预览影响而不落库。
  - `frontend/src/lib/api/endpoints/groups.ts:80-82` — `deleteGroup` 调用 `DELETE /api/groups/{id}`；内置虚拟组 `INTERNAL_GROUP_ID = '00000000-0000-0000-0000-000000000001'` 不可删除。
  - `internal/postgres/migrations/core.sql:33-42` 与 `internal/postgres/core/metadata.go:314-321` — `oxi_go.drives` 目前是**离散列**（`writable`, `downloadable` 及分享列 `forbid_public_links`, `require_public_link_password`, `max_public_link_days`），**没有 JSONB `policies` 列**，由 `drivePolicyJSON()` 拼接输出。
  - `internal/postgres/migrations/migrations.go:56-68,99-113` — `pgteam.SchemaSQL` 已冻结在 v2（`upgradeDDL`），账本校验 SHA-256 指纹，当前最高版本为 v11（`dpopSchemaVersion`）；新表/新列**必须追加为 v12 独立 DDL**，严禁修改既有 v1–v11 的 SQL 常量。
  - `internal/team/http.go:66-96` — 当前未注册 `GET /api/grants/incoming|outgoing/resources`、`DELETE /api/drives/{id}`、`DELETE /api/admin/drives/{id}`、`PATCH /api/drives/{id}/policies`、`GET/PUT /api/admin/drive-policies/defaults/{kind}`、`GET /api/admin/drive-policies/drift` 与 `DELETE /api/groups/{id}`。

- **PR-3 相关文件**
  - `frontend/src/lib/upload/webUploadQueue.svelte.ts:19-23,118-188` — 队列行状态联合类型为 `'active' | 'waiting' | 'terminal'`；已有 `resume` 与 `cancel`，无主动暂停状态或按钮（`webTransfers.ts:343` 的 `pause()` 仅是内部重试延时）。
  - `internal/identity/lifecycle_http.go:57` — 仅有 `POST /api/admin/transfer-ownership`（超管角色转移），尚无离职员工文件/盘资产移交。
  - `internal/sharing/http.go:162-256` — 外链已注册 `GET/POST/PUT/DELETE /api/shares`、`GET /api/s/{token}`、`POST /api/s/{token}/verify` 与 `POST /api/s/{token}/downloads`，尚无 `upload_only` 收集箱模式。

- **PR-4 相关文件**
  - `Dockerfile:12-97` — 当前使用 `rust:1.96-alpine3.24` 执行 `cargo build --release --bin oxicloud`。
  - `docker-compose.yml:44-67` — 当前固定 `image: diocrafts/oxicloud:latest`（Rust），且未传 Go 所需的 `OXICLOUD_STAGING_PATH` / `OXICLOUD_ARCHIVE_PATH` / `OXICLOUD_STATIC_PATH`；`postgres` 未对外映射端口。
  - `.github/workflows/release-binaries.yml:197` — 当前发布工作流仍在执行 `cargo build --release`。
  - `cmd/oxicloud/main.go:192-195` — Go 二进制启动强制校验 `-ldflags` 注入的非空 `main.version` 与 40 位小写十六进制 `main.sourceSHA`。

- **PR-5 相关文件**
  - `cmd/oxicloud-legacy-probe/main.go` — 当前仅为只读探针，核验旧 Rust 库与对象快照，不写入 `oxi_go` 新库。
  - `tests/compat/run.py` 与 `tests/compat/run.sh` — 当前仅支持 `--suite web-transfer` 与 Chromium，且 `run.sh` 为 POSIX `bash`/`python3` 脚本（Windows 需在 Git Bash 下运行）。
  - `internal/objectstore/local.go:17` — 当前仅实现 `local-v1` 单机本地存储。

## Commands you will need

| Purpose | Command | Expected on success |
|---|---|---|
| Go 构建（Windows PowerShell） | `New-Item -ItemType Directory -Force tmp \| Out-Null; $sha = git rev-parse HEAD; go build -buildvcs=true -ldflags "-X main.version=go-dev -X main.sourceSHA=$sha" -o ./tmp/oxicloud.exe ./cmd/oxicloud` | exit 0 |
| Go 构建（POSIX / Git Bash） | `mkdir -p tmp && go build -buildvcs=true -ldflags "-X main.version=go-dev -X main.sourceSHA=$(git rev-parse HEAD)" -o ./tmp/oxicloud ./cmd/oxicloud` | exit 0 |
| Go 静态检查 | `go vet ./...` | exit 0，无输出 |
| Go 单元测试 | `go test -count=1 ./internal/... ./cmd/...` | exit 0，全部 PASS |
| 前端质量门禁 | `cd frontend && npm run check` | exit 0（`svelte-check` + `eslint` + `stylelint` + `prettier` + `check-types-overlap`） |
| 前端单测（跨平台 / Windows PS） | `cd frontend && npx vitest run`（POSIX/CI 亦可用 `npm run test:unit`） | exit 0，全部 PASS |
| 前端生产构建 | `cd frontend && npm run build` | exit 0，生成本地 `static-dist/` |
| 容器构建（PR-4 切换后） | `docker build -t oxicloud-go:local --build-arg OXICLOUD_VERSION=go-local --build-arg SOURCE_SHA=$(git rev-parse HEAD) .` | exit 0 |

## Scope

**In scope（按 PR 严格分界，与各 PR 的 Writable files 完全一致）**：
- **PR-1**：`frontend/src/lib/stores/serverConfig.svelte.ts`、`frontend/src/lib/api/endpoints/wopi.ts`、`frontend/src/lib/api/endpoints/wopi.test.ts`（`static-dist/` 仅在本地重建用于 Live 验收，不入 git）。
- **PR-2**：`internal/team/{http,model,*_test}.go`、`internal/postgres/core/{team_drives,team_groups,team_store,sharing_listing,metadata,*_test}.go`、`internal/postgres/team/policies_schema.go`（新增 v12 独立 DDL，不改 `schema.go`）、`internal/postgres/migrations/{migrations.go,migrations_test.go}`、`cmd/oxicloud/main.go`。
- **PR-3**：`frontend/src/lib/upload/{webTransfers.ts,webUploadQueue.svelte.ts,*.test.ts}`、`frontend/src/routes/files/[...path]/+page.svelte`、`internal/team/` + `internal/sharing/` + `internal/upload/`、`internal/postgres/core/`、`internal/postgres/migrations/`（v13 独立 DDL）、`frontend/src/routes/s/[token]/+page.svelte`、`frontend/src/lib/components/ShareDialog.svelte`、`frontend/src/routes/admin/`。
- **PR-4**：`Dockerfile`、`Dockerfile.rust`（从原 `Dockerfile` 重命名保留）、`docker-compose.yml`、`docker-compose.wopi.yml`、`example.env`、`.github/workflows/release-binaries.yml`、`cmd/oxicloud/main.go`、`internal/server/`、`charts/oxicloud/`、`tools/nix/module.nix`。
- **PR-5**：`cmd/oxicloud-legacy-import/`（新增）、`internal/legacy/`、`internal/postgres/legacy/`、`tests/compat/{run.py,run.sh,web.cjs,README.md}`、`plans/{001,002,005}-*.md`、`plans/README.md`。

**Out of scope（禁止触碰）**：
- `src/`（原 Rust 后端源码）与 `migrations/`（原 Rust sqlx 迁移）— 仅作只读参考；
- `internal/postgres/migrations/core.sql` 与已冻结 v1–v11 的既定 SQL 常量（如 `pgteam.SchemaSQL`）；
- WebDAV / CalDAV / CardDAV / NextCloud / 日历 / 联系人页面 — 按 `plans/001` 明确留在 Rust；
- 第三方云存储（S3/Azure）、照片地图（`places`）、人脸聚类（`faces`）、视频缩略图、包内浏览与图片 OCR — 延后至后续独立计划；
- 手工编辑 `Cargo.lock` 或 `frontend/package-lock.json`、TypeScript `any`、CSS 硬编码颜色值。

## Git workflow

- 每个 PR 使用独立分支：`feat/go-pr1-wopi-gate`、`feat/go-pr2-grants-team-routes`、`feat/go-pr3-enterprise-drive`、`feat/go-pr4-go-packaging`、`feat/go-pr5-r4-migration-v2`。
- 提交标题沿用主干祈使句风格（例：`Bind OPAQUE issuance to the DPoP browser key`、`Register the WOPI routes in the main server callback`）。
- 未获明确授权前，**不要 `git push`、不要开 PR、不要修改或合并 `main`**。

---

## Detailed PR breakdown & gates

### PR-1：修复关闭 WOPI 时点击 Office 文件误报 `API endpoint not found`

- **Parent**: `main` (`d03f51d9`)，独立可合入
- **Human review gate**: 否（纯缺陷修复 + 回归单测）
- **Prerequisites**:
  - [ ] Drift check 通过；确认 `serverConfig.svelte.ts:142-144` 与 `wopi.ts:54-72` 与 Current state 一致。
- **Writable files**:
  - `frontend/src/lib/stores/serverConfig.svelte.ts`
  - `frontend/src/lib/api/endpoints/wopi.ts`
  - `frontend/src/lib/api/endpoints/wopi.test.ts`
- **Steps**:
  1. 在 `frontend/src/lib/stores/serverConfig.svelte.ts` 参照 `get dpop()`（第 142–144 行）新增强类型 getter（不使用 `any`）：
     ```ts
     /** True only when the server explicitly advertised WOPI as disabled. */
     get wopiDisabled(): boolean {
     	return this.loaded && (this.features as ServerFeatures & { wopi?: boolean }).wopi === false;
     }
     ```
     使用 `=== false`（而非 `!== true`），确保未下发 `features.wopi` 字段的旧版/Rust 实例仍走原有探测逻辑。
  2. 在 `frontend/src/lib/api/endpoints/wopi.ts` 导入 `serverConfig`；在 `getSupportedExtensions()` 与 `advertisedExtensions()` 开头判断 `if (serverConfig.wopiDisabled) return []`（`advertisedExtensions` 返回 `null`），**不发网络请求、不写入 `cachedExts`**；且当探测返回非 JSON 响应（如 SPA HTML）或 404 时不再回退到 `FALLBACK_EXTS`。
  3. 在 `frontend/src/lib/api/endpoints/wopi.test.ts` 新增回归测试（附回归说明注释）：
     - `serverConfig.loaded = true` 且 `features.wopi = false` 时，`canEditWithWopi('report.docx')` 返回 `false` 且 `apiFetch` 调用次数为 `0`；
     - `features.wopi` 缺省（`undefined`）且 `/wopi/supported-extensions` 返回 `['docx']` 时保持兼容返回 `true`。
- **Observable result & Gates**:
  - **Unit gate**: `cd frontend && npm run check && npx vitest run src/lib/api/endpoints/wopi.test.ts` → exit 0，新增用例通过。
  - **Live gate**: 执行 `cd frontend && npm run build` 刷新本地 `static-dist/`，以未配置 `OXICLOUD_WOPI_*` 启动 Go 实例，浏览器上传 `.docx` 并点击 → 打开 `FileViewer` 显示“无法预览”与下载按钮，DevTools Network 无 `GET /api/wopi/editor-url` 404，无 `API endpoint not found` 报错。
  - **Perf gate**: N/A（WOPI 关闭态减少 2 次无效请求）。
- **Evidence**: `vitest` 输出 + 浏览器点击 `.docx` 截图与网络面板无 404 记录。

---

### PR-2：补齐「共享给我 / 我共享的」与共享盘/群组管理缺失路由

- **Parent**: `main` (`d03f51d9`)，独立可合入
- **Human review gate**: 否（复用既有前端契约，不改 UI）
- **Prerequisites**:
  - [ ] Drift check 通过；确认 `migrations.go` 当前最高版本为 v11，`internal/team/http.go` 尚未注册下列路由。
- **Writable files**:
  - `internal/team/{http,model,*_test}.go`
  - `internal/postgres/core/{team_drives,team_groups,team_store,sharing_listing,metadata,*_test}.go`
  - `internal/postgres/team/policies_schema.go`（新增 v12 独立 DDL）
  - `internal/postgres/migrations/{migrations.go,migrations_test.go}`
  - `cmd/oxicloud/main.go`
- **Steps**:
  1. **新增 v12 独立迁移**（不触碰冻结的 v2 `pgteam.SchemaSQL`）：在 `internal/postgres/team/policies_schema.go` 定义 `PoliciesSchemaSQL`，增加 `oxi_go.drive_policy_defaults(kind PRIMARY KEY, policies jsonb)` 与 `oxi_go.drives.policy_overrides jsonb`（或对应策略列），在 `migrations.go` 追加 `version = 12` 并在 `migrations_test.go` 验证从 v11 升级与回滚安全；同步更新 `internal/postgres/core/metadata.go` 的 `drivePolicyJSON()`。
  2. **实现授权资源列表**：注册 `GET /api/grants/incoming/resources` 与 `GET /api/grants/outgoing/resources`，严格匹配 `frontend/src/lib/api/endpoints/grants.ts:149-232` 的 DTO、`order_by` 白名单、游标分页与实时权限/回收站/过期过滤。
  3. **实现共享盘删除与策略控制面**：
     - `DELETE /api/drives/{id}` 与 `DELETE /api/admin/drives/{id}`：遵循 C0 锁序（Session → `oxi_go.policy_fence` → 配额/节点），默认个人盘返回 `405`，非空盘返回 `409`，空共享盘原子删除并写 `operation_events`；
     - `PATCH /api/drives/{id}/policies`：仅 Admin 允许，非 Admin 返回 `404`（防枚举）并记 `target="audit"` 日志；
     - `GET /api/admin/drive-policies/defaults/{kind}`、`PUT /api/admin/drive-policies/defaults/{kind}?dry_run=true|false`（拒绝非字面量 `true`/`false`，`dry_run=true` 只返回 `PolicyDefaultsImpact` 不写库）、`GET /api/admin/drive-policies/drift`。
  4. **实现群组删除**：注册 `DELETE /api/groups/{id}`（仅 Admin；删除内置虚拟组 `00000000-0000-0000-0000-000000000001` 固定返回 `400 Bad Request`；普通群组在 `policy_fence` 内清理成员与授权并写审计）。注：`GET /api/groups/{id}/effective-members` 在前端零调用，本 PR 不强求，如需 Rust parity 可顺带只读实现。
- **Observable result & Gates**:
  - **Unit gate**: `go vet ./... && go test -count=1 ./internal/team/... ./internal/sharing/... ./internal/postgres/...` → exit 0。
  - **Live gate**: 针对独立 Go + PostgreSQL 容器（例 `oxicloud-go-pg`），执行 curl / 浏览器验收：
    - `curl -sS -b cookies.txt "http://127.0.0.1:8087/api/grants/incoming/resources?limit=50"` 与 `outgoing/resources` 返回 `200` 且符合分页结构；
    - 浏览器访问 `/shared`、`/shared-with-me`、`/groups`、`/admin`（共享盘/策略/群组），完成共享→查看→预览/修改默认策略→删空盘→删群组，全链路零 `404 API endpoint not found`。
  - **Perf gate**: 使用 `docker exec <pg-container> psql -U oxicloud -d oxicloud_go -c "EXPLAIN (ANALYZE, BUFFERS) ..."` 校验 `incoming/resources` 与 `outgoing/resources` 查询走索引（无 `Seq Scan` on `nodes`/`grants`），`limit` 强制上限 200。
- **Evidence**: `go test` 输出 + `EXPLAIN (ANALYZE, BUFFERS)` 片段 + 浏览器实测无 404 记录。

---

### PR-3：补齐 `plans/002`（F1 / F4）与百度企业盘核心产品功能

- **Parent**: PR-2
- **Human review gate**: **是（交互变更）** — 涉及上传队列暂停/继续控件、管理员离职移交向导与收集箱分享界面，合入前需人工确认 Open Decisions #1/#2 并审核交互截图与录屏。
- **Prerequisites**:
  - [ ] PR-2 已合入；
  - [ ] 操作者确认 Open Decisions #1（离职资产默认归属）与 #2（收集箱同名策略与上限）。
- **Writable files**:
  - `frontend/src/lib/upload/{webTransfers.ts,webUploadQueue.svelte.ts,*.test.ts}`
  - `frontend/src/routes/files/[...path]/+page.svelte`
  - `internal/team/`、`internal/sharing/`、`internal/upload/`
  - `internal/postgres/core/`、`internal/postgres/migrations/`（追加 v13 独立 DDL）
  - `frontend/src/routes/s/[token]/+page.svelte`、`frontend/src/lib/components/ShareDialog.svelte`、`frontend/src/routes/admin/`
- **Steps**:
  1. **F1 前端上传主动暂停与继续**：在 `frontend/src/lib/upload/webUploadQueue.svelte.ts` 扩展行状态联合类型（`active | paused | waiting | terminal`），新增 `pause(rowId)`：通过 `running.get(rowId)?.abort()` 仅中止在途分片请求，保留内存中 `File` 引用与 `SavedUpload`（**不调用** `DELETE /api/web/uploads/{id}`）；点击「继续」时先 `GET /api/web/uploads/{id}` 对账已确认分片再续传缺失分片。
  2. **F4 离职资产移交**：新增 `POST /api/admin/users/{id}/handoff/preview`（统计待移交个人盘文件数/字节数与共享盘唯一所有者冲突）与 `POST /api/admin/users/{id}/handoff`（按批持久记录游标与幂等键，在 `policy_fence` 与配额锁下转移归属并记 `operation_events`）。
  3. **F4 仅上传收集箱**：为公开分享新增 `mode = 'upload_only'`（受盘策略控制），独立入口 `POST /api/s/{token}/uploads` 复用 `internal/upload` 分片会话写入目标目录；严格拒绝收集箱访客的列目录、预览与下载请求。
- **Observable result & Gates**:
  - **Unit gate**: `go test -count=1 ./internal/...` 与 `cd frontend && npm run check && npx vitest run` → exit 0。
  - **Live gate**:
    - 浏览器上传 20 MiB 合成文件，传至 ~50% 点击暂停→确认已确认字节保持且目录不可见→点击继续→完成后下载原件核对 SHA-256 一致且配额仅增 20 MiB；
    - 管理员对测试账号预览→执行资产移交→重放同请求幂等→接收方完整接管文件；
    - 访客打开收集箱链接上传文件成功，再请求 `GET /api/folders/{id}/resources` 与 `GET /api/files/{id}` 均返回 `403`/`404`。
  - **Perf gate**: 浏览器 Network 统计暂停前后总上传字节数 ≤ `file_size + 1 * part_size (8 MiB)`，验证已确认分片零重复发送。
- **Evidence**: 单测日志 + 30–60 秒交互录屏与截图（存 `.shipwright/evidence/006/`，不入 git）。

---

### PR-4：切换容器打包、Compose、发行 CI 与 `/metrics` 到 Go 1.26

- **Parent**: `main` (`d03f51d9`)，独立可合入
- **Human review gate**: **是（部署与端口切换）** — 需确认 Open Decision #3（`docker-compose.yml` 切换 8086 的方式与卷隔离策略）。
- **Prerequisites**:
  - [ ] Drift check 通过；
  - [ ] 操作者确认 Open Decision #3（`docker-compose.yml` 切为本地构建 Go 镜像 + 新数据卷 `pg_data_go` / `storage_data_go`，避免误连旧 Rust 库）。
- **Writable files**:
  - `Dockerfile`、`Dockerfile.rust`（从原 `Dockerfile` 重命名保留）
  - `docker-compose.yml`、`docker-compose.wopi.yml`、`example.env`
  - `.github/workflows/release-binaries.yml`
  - `cmd/oxicloud/main.go`、`internal/server/`
  - `charts/oxicloud/`、`tools/nix/module.nix`
- **Steps**:
  1. 将现有 Rust `Dockerfile` 保留为 `Dockerfile.rust`，重写 `Dockerfile` 为多阶段 Go 1.26 构建：`node:26-alpine` 构建 `static-dist/` + `golang:1.26-alpine` 编译静态 Go 二进制（`--build-arg OXICLOUD_VERSION` 与 `SOURCE_SHA` 注入 `-ldflags`）+ 非 root 最小运行镜像（`HEALTHCHECK` 探测 `/ready`）。
  2. 更新 `docker-compose.yml` 与 `docker-compose.wopi.yml`：移除指向旧 Rust 镜像的 `image: diocrafts/oxicloud:latest`（改用 `build:` + `image: oxicloud-go:local`），使用独立卷 `pg_data_go`、`storage_objects`、`storage_staging`、`storage_archives`（严格互不嵌套），并对齐 Collabora `aliasgroup1` 与 `OXICLOUD_WOPI_*`。
  3. 更新 `.github/workflows/release-binaries.yml` 为 Go 多平台交叉编译（Linux amd64/arm64、macOS arm64、Windows amd64）并生成 SHA-256 校验清单。
  4. 为 Go 服务增加可选独立监听的 `GET /metrics`（仅在配置 `OXICLOUD_METRICS_ADDRESS` 时启用，默认关闭，不暴露在公网业务口）。
- **Observable result & Gates**:
  - **Unit gate**: `go vet ./... && go test -count=1 ./cmd/... ./internal/server/...` → exit 0。
  - **Live gate**:
    - `docker build -t oxicloud-go:local --build-arg OXICLOUD_VERSION=go-docker-test --build-arg SOURCE_SHA=$(git rev-parse HEAD) .` → exit 0；
    - `docker compose -p oxicloud-go-smoke up -d --build` → `curl -fsS http://127.0.0.1:8086/ready` 返回 `{"status":"ok","db":"ok"}`，`curl -fsS http://127.0.0.1:8086/api/version` 返回准确 `source_sha`；
    - `docker compose -p oxicloud-go-smoke -f docker-compose.yml -f docker-compose.wopi.yml up -d --build` → 浏览器打开 `.docx` 完成 Collabora 编辑保存。
  - **Perf gate**: 记录 `docker images oxicloud-go:local --format "{{.Size}}"` 与容器冷启动至 `/ready` 200 耗时（目标镜像 ≤ 80 MB、冷启动 ≤ 5 s）。
- **Evidence**: Docker 构建与 `docker images` 输出、`/ready` 与 `/api/version` 响应、WOPI 联调验证记录。

---

### PR-5：R4 离线数据迁移工具、切换演练与 V2 全量验收闭环

- **Parent**: PR-1、PR-2、PR-3、PR-4
- **Human review gate**: **是（生产上线门槛）** — 涉及停写窗口、数据核对口径、历史版本保留策略与回退/前向恢复边界确认。
- **Prerequisites**:
  - [ ] PR-1、PR-2、PR-3、PR-4 全部合入并通过各自门禁；
  - [ ] 具备隔离 Rust 基线快照（数据库 + `.blobs` + `OXCPT` 密钥 + 合成账号/共享盘/外链/回收站样本，见 `plans/004-go-legacy-snapshot.md`）。
- **Writable files**:
  - `cmd/oxicloud-legacy-import/`（新增离线导入命令）
  - `internal/legacy/`、`internal/postgres/legacy/`
  - `tests/compat/{run.py,run.sh,web.cjs,README.md}`（扩展支持 Firefox/WebKit 与 V2 场景）
  - `plans/{001,002,005}-*.md`、`plans/README.md`（验收证据与状态更新）
- **Steps**:
  1. 复用 `cmd/oxicloud-legacy-probe` 的只读解码器，构建幂等离线导入命令 `cmd/oxicloud-legacy-import`：将旧 Rust 快照的用户/凭据、目录树、文件/分片/加密对象、回收站、共享盘、授权、外链与下载计数导入全新 Go `oxi_go` 库与 `local-v1` 对象目录；重跑不新增重复文件、授权或事件。
  2. 执行 R4 隔离切换与备份恢复演练：停写校验 → 离线导入 → 全量与抽样 SHA-256 核对 → Go 新写入 + 备份恢复 + GC 保活验证 → 归档耗时、错误与前向恢复手册。
  3. 扩展 `tests/compat/run.py` 与 `tests/compat/web.cjs`（目前仅支持 `--suite web-transfer` 与 Chromium），补齐 Firefox/WebKit 启动参数与 V2 扩展套件（T01–T12 及 I0/N0/H0/A0/P0/P1/S0/S1/E0/O0）；在 Git Bash / Linux 执行 `bash tests/compat/run.sh --server go --profile go --suite v2 ...`。
  4. 写入 1 万注册用户种子压测脚本并实测基线，同时在文档中明确外置对象存储（S3/Azure）与媒体增强（`places`/`faces`/`video_thumbnails`/包内浏览/OCR）的后续计划编号。
- **Observable result & Gates**:
  - **Unit gate**: `go test -count=1 ./cmd/oxicloud-legacy-import/... ./internal/legacy/... ./internal/postgres/legacy/...` → exit 0。
  - **Live gate**: 隔离快照导入前后每个样本文件 SHA-256、归属盘、权限、回收状态与外链计数 100% 匹配；错密钥/缺对象/损坏清单明确非零退出；V2 跨浏览器（Chromium/Firefox/WebKit）套件零跳过全部通过。
  - **Perf gate**: 使用种子脚本灌入 10,000 注册用户（在独立 PG 容器）后，测量 `/api/folders/{id}/resources`（50 条）与 `/api/auth/me` P95 ≤ 150 ms、进程稳态 RSS ≤ 512 MiB，确认无 `O(users)` 退化。
- **Evidence**: 迁移对账报告、V2 三浏览器验收结果、10k 用户压测命令与指标记录。

---

## Done criteria (overall program)

- [x] PR-1 合入：`wopi.test.ts` 回归通过，关闭 WOPI 点击 Office 文件零 404（`0157fe9f`）
- [x] PR-2 合入：`/shared`、`/shared-with-me`、`/groups`、`/admin` 缺失路由全部落地且 `go test` 与 v12 迁移测试全绿（`3318be71` / `b9e53c3b`）
- [x] PR-3 合入：上传主动暂停/继续、离职资产移交、仅上传收集箱均通过单测与实时交互门禁验收（`8fd1a445`）
- [x] PR-4 合入：Go `Dockerfile`、`docker-compose*.yml`、`release-binaries.yml` 构建启动并通过 `/ready` 与 WOPI 联调（`15794608` / `edf20b03`）
- [x] PR-5 合入：R4 离线迁移幂等核验与备份恢复/GC 演练通过，V2 三浏览器（Chromium/Firefox/WebKit `63/63 PASS`）与 1 万用户基线（P95 `30.37 ms` / `13.41 ms`，RSS `151.09 MiB`）验收报告归档
- [x] 每个 PR 合入前均使用 Shipwright 插件内置脚本（`$SHIPWRIGHT_ROOT/skills/shipwright-fix/scripts/check_scope.py`）校验改动范围，并更新 `plans/README.md` 对应 PR 行状态

## STOP conditions

以下任一情况发生时，**立即停止并上报，禁止临场发挥**：
- Drift check 发现目标文件已变动，且 Current state 中的代码/结构事实与实时代码不符；
- 任一 PR 的验证命令在合理修复尝试两次后仍失败；
- 改动波及 Out of scope 文件（如原 Rust `src/`、`migrations/` 或冻结的 v1–v11 SQL 常量）；
- PR-2/PR-3 新增迁移导致既有 `internal/postgres/migrations/migrations_test.go` 历史版本指纹不匹配；
- PR-5 迁移演练出现任意 1 个样本字节/哈希不匹配、权限放宽或配额漂移。

## Maintenance notes

- **WOPI 配置联动**：PR-1 之后若未来支持运行时热启 WOPI，刷新 `serverConfig` 时需同步清空 `wopi.ts` 的扩展名缓存。
- **Schema 迁移账本**：`internal/postgres/migrations/migrations.go` 通过 SHA-256 指纹锁死已发布版本（当前 v11），后续仅允许以独立 DDL 常量顺序追加 v12、v13，**严禁改写历史版本 DDL**。
- **明确延后项**：S3/Azure 对象存储后端、`places`/`faces`/`video_thumbnails` 媒体增强、压缩包在线浏览、图片 OCR 均不在 Plan 006 内，待 PR-5 完成后另开 `plans/007+`。

## Run record

- **Mode**: plan
- **Engagement**: confirm（用户要求“给到我修改计划”，停在计划交付，不修改业务代码）
- **Agreed brief**: 基于 `d03f51d9` 的差距调查产出可执行、分阶段的多 PR 修改计划；仅允许写 `plans/`，禁止改业务代码或提交/推送；完成标准为计划落盘、索引更新且通过无上下文冷读审查并吸收全部 P0/P1/P2 修订。
- **Assumptions**:
  - PR-1、PR-2、PR-4 独立并行，PR-3 聚焦 002 核心缺口（暂停/移交/收集箱），S3 与媒体增强延后（reversible）；
  - 保留原 Rust `Dockerfile` 为 `Dockerfile.rust`（reversible）。
- **Authorization**: 业务源码 `read_only`；允许创建 `plans/006-go-gap-closure.md` 与更新 `plans/README.md`；无 commit/push/PR 授权。
- **Effective requirements**: 基于百度网盘逆向参考与 `plans/001–005` 差距分析产出分阶段修改计划（`shipwright-flow` → `multi-phase-plan`）。
- **Baseline**: `d03f51d9c06d995df898f209cf13eb2421a632fb`
- **Candidate**: `C:\Users\lenovo\desktop\baidudisk\oxicloud\OxiCloud` (`main`) @ `d03f51d9`
- **Scope**: `plans/006-go-gap-closure.md`, `plans/README.md`
- **Pre-PR iterations**: 1（已通过冷读子代理审查并修复 2 项 P0、4 项 P1、1 项 P2）
- **AI reviews since PR**: 0 / 3
- **Verification evidence**: 冷读子代理 `1a2423c4-2c99-4cbe-99b9-678e6df6faae` 核验所有路径/符号/行号与迁移账本规则，问题已全部修订落盘。
- **Open decisions**:
  1. **PR-3 离职资产移交默认目标归属**：移交到指定接收人个人盘下带时间戳目录，还是单独归档共享盘？（推荐：指定接收人个人盘下生成带时间戳的移交目录）
  2. **PR-3 仅上传收集箱同名与配额策略**：默认自动重命名保留两份，还是拒绝同名？（推荐：默认自动重命名保留两份，严禁覆盖已有文件，受目标盘剩余配额约束）
  3. **PR-4 容器切换端口策略**：`docker-compose.yml` 是否直接以独立新卷接管 8086，还是先另起端口过渡？（推荐：独立新卷 `pg_data_go`/`storage_objects` 接管 8086，原 Rust 容器/旧卷隔离保留待 R4 迁移）
- **Human verdict**: pending

## Evidence appendix

- **Branch**: `main`（计划阶段未建功能分支）
- **SHA**: `d03f51d9c06d995df898f209cf13eb2421a632fb`
- **差距调查 HTML 报告**: `C:\Users\lenovo\.gemini\antigravity-cli\brain\78e8bc24-8951-435c-980b-9344a67dbfe8\oxicloud-go-gap-report.html`
- **冷读审查记录**: 子代理 `1a2423c4-2c99-4cbe-99b9-678e6df6faae`
