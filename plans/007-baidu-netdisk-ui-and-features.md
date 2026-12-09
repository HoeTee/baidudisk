# Plan 007：移除遗留 Rust 代码、基于 Astryx + Apple Design 重构百度网盘风格前端与核心体验补齐

> **状态**：已完成并验收合入本地 `main`（`@ 9eb5ec6b`，5 个 PR 全部独立复核并通过 V2 三浏览器回归，工作树已全部清理）  
> **基线**：`main` @ `cb9f087f` → 交付 `9eb5ec6b`（本机 `http://127.0.0.1:8086` 已重新构建上线 Go 1.26 + Collabora WOPI + 全开关服务）  
> **验收报告**：[007-baidu-netdisk-ui-and-features.html](reports/007-baidu-netdisk-ui-and-features.html)  
> **日期**：2026-12-08

## 1. 背景与目标

OxiCloud 后端已完整迁移至 Go 1.26 单进程并完成 R0–R4 全部验收。Plan 007 按最新产品决策一次性完成仓库瘦身与前端换代升级：

1. **彻底移除遗留 Rust 源码**：删除原 Rust `src/`、`Cargo.toml`、`Cargo.lock`、`migrations/`、`Dockerfile.rust` 等历史包袱，仓库成为纯粹的 **Go 1.26 + 现代前端** 架构（仅保留 Go 嵌入的 `resources/themes/` 与离线迁移测试夹具）。
2. **使用 Astryx 组件库（`@astryxdesign/core` + `@astryxdesign/cli`，React 19 + Vite）重建前端**：替代旧版 SvelteKit 界面，利用 Astryx 174 个无障碍/设计 Token 组件与 `file-explorer` / `login` 页面模板构建干净、可维护、无历史包袱的 SPA（构建产出至 `static-dist/`，直接由 Go `internal/server/spa.go` 托管）。
3. **「百度网盘零学习成本信息架构」×「Apple Design 流体视觉与交互工艺」**：
   - **布局与交互遵循百度网盘 / 百度企业盘 Web 新版双栏白蓝风**：左窄图标栏 + 次级分类树（全部文件 / 图片 / 文档 / 视频 / 音频 / 共享空间 / 我的分享 / 他人分享 / 收藏 / 最近 / 回收站 + 底部空间容量条）+ 顶部胶囊主按钮（上传 / 新建文件夹 / 选中即出批量操作条）+ 紧凑列表悬停行内快捷操作（分享 / 下载 / 更多）。
   - **视觉质感与动效遵循 `apple-design` 规范**：半透明毛玻璃浮层工具栏与抽屉（`backdrop-filter: blur(20px) saturate(180%)`）、按压即反馈（pointer-down `scale(0.97)`）、基于 `motion` 的可中断弹簧过渡（默认临界阻尼 `damping: 1.0, response: 0.3–0.4`，手势抽屉 `damping: 0.8`）、对称进出路径与触发源锚定、光学字号/字距排版、完整 `prefers-reduced-motion` / `prefers-reduced-transparency` / `prefers-contrast` 无障碍降级。
4. **语言系统精简为「简体中文（默认）+ 英文」**：仅保留 `zh.json` 与 `en.json`，删除其余 14 种语言包，中文文案全部本地化为国内用户熟悉的百度网盘术语。
5. **补齐三项高频百度网盘体验 + 本机 Docker 全功能开关**：全局独立「传输列表」抽屉、分享页「一键保存到我的网盘（零字节拷贝原子转存）」、压缩包（ZIP）在线浏览与单文件提取下载，以及本机 `8086` Docker 一键同开 Collabora WOPI + 外链分享/收集箱 + 媒体预览。

## 2. 技术约束与质量红线

- **Astryx 组件纪律**：初始化后严格遵循 `astryx` 工作流（`astryx init` → `astryx build` → `astryx template` → `astryx component <Name>` 查阅 props），优先使用 `@astryxdesign/core` 组件与设计 Token，避免散落裸 `<div>` 与硬编码色值。
- **后端与数据库零破坏**：不修改已冻结的 Go 数据库 v1–v13 迁移账本（Plan 007 无需新增 Schema 迁移版本）；不向远端 `origin` 推送。
- **E2E 与兼容性保底**：新前端保留 `tests/compat/` 所需的全部 `data-testid` 契约（`login-*`、`files-upload-file-input`、`files-upload-folder-input`、`resource-list-select-all-checkbox`、`files-batch-download-btn`、`upload-conflict-dialog`、`files-ctx-download-zip-item` 等），确保 V2 三浏览器回归（Chromium / Firefox / WebKit）持续全绿。
- **明确不在 Plan 007 范围**（留待后续立项）：跨用户全站极速秒传、图片 OCR、智能相册（`places`/`faces`）、视频转码/缩略图、离线下载（BT/磁力）、外置 S3/Azure 存储、桌面客户端同步盘。

---

## 3. 分 5 个 PR 实施路线（逐个隔离开发、验收并合入本地 `main`）

```
PR-1 (移除遗留 Rust 源码与构建配置)
  └──▶ PR-2 (Astryx React 19 + Apple Design 百度网盘双栏前端底座 + 中英双语)
         ├──▶ PR-3 (全局独立「传输列表」流体抽屉)
         ├──▶ PR-4 (分享页「一键保存到我的网盘」零字节转存)
         └──▶ PR-5 (ZIP 在线浏览与单文件提取 + Docker 本机全开关 + V2 全量回归)
```

### PR-1：彻底移除遗留 Rust 源码与构建配置
- **分支 / 工作树**：`feat/007-pr1-remove-rust`（`go007-pr1-rust-rm`）
- **删除范围**：
  - Rust 源码与工程文件：`src/`、`Cargo.toml`、`Cargo.lock`、`build.rs`、`benches/`、`clippy.toml`、`.cargo/`、`wasm/`、`templates/`、`Dockerfile.rust`
  - 旧 Rust 数据库迁移与遗留测试：`migrations/`、`tests/api/`（旧 Rust Hurl 套件）、`tests/common/init-test-schema.sh`、`TODO-STORAGE-BACKENDS.prompt.md`
  - 清理 `justfile`、`flake.nix`、`devenv.nix`、`.github/workflows/` 中仅服务于 Rust/Cargo 的任务，保留 Go 与前端构建/测试流水线
- **保留范围（已核实 Go 依赖）**：`cmd/`、`internal/`、`go.mod`、`go.sum`、`resources/themes/`（Go 通过 `resources/themes/themes.go` 嵌入）、`Dockerfile`、`docker-compose*.yml`、`example.env`、`tests/compat/`、`frontend/`、`plans/`。
- **验证门禁**：
  - `go vet ./...`、`go test -count=1 ./cmd/... ./internal/...`（含 PG 18.2 迁移与 legacy importer 自包含夹具测试）→ 全部 exit 0
  - `docker build` Go 1.26 镜像构建成功。

---

### PR-2：基于 Astryx + Apple Design 重建百度网盘双栏前端与中英双语系统
- **分支 / 工作树**：`feat/007-pr2-astryx-baidu-ui`（`go007-pr2-ui`），依赖 PR-1
- **技术栈**：React 19 + TypeScript + Vite 6 + `@astryxdesign/core` + `@astryxdesign/cli` + `motion`（弹簧物理动效）+ React Router；构建输出至 `static-dist/`（与 `Dockerfile` 和 `OXICLOUD_STATIC_PATH` 无缝衔接）。
- **核心交付**：
  1. **中英双语系统（仅 2 语种）**：`public/locales/zh.json`（默认简体中文，地道百度网盘术语）与 `public/locales/en.json`（英文）；`zh*` 浏览器统一落入 `zh`，右上角/用户菜单提供一键「中 / EN」切换；Go `internal/server/spa.go` 自动识别 `["en", "zh"]`。
  2. **Astryx + Apple Design 主题与双栏布局**：
     - 以 `astryx template file-explorer` / `login` 为骨架，采用百度网盘清新白蓝主色（`#06A7FF`）与 Apple Design 半透明毛玻璃顶栏/侧栏（`backdrop-filter: blur(20px) saturate(180%)`）、系统字体光学排版与明暗模式自适应。
     - **左极窄主图标栏（68px）**：品牌标、`网盘`、`共享`、`管理`（仅管理员）+ 底部「传输列表」按钮与头像/语言切换。
     - **次级分类树（200px）**：`全部文件`、分类筛选（`图片`、`文档`、`视频`、`音频`、`其他`）、`企业共享空间`（直接列出可访问共享盘）、`我的分享`、`收到的共享`、`收藏`、`最近使用`、`回收站` + 底部蓝色空间容量进度条。
     - **顶部胶囊操作栏**：常规态展示蓝底胶囊「上传（文件/文件夹）」与描边胶囊「新建文件夹」；勾选 ≥1 项后用 `motion` 临界阻尼弹簧平滑切为横向批量操作条（`下载 / 分享 / 移动 / 复制 / 重命名 / 删除`）。
     - **高密度文件列表 & 网格视图**：紧凑 48px 行高、彩色文件类型图标、鼠标悬停行内直接浮现「分享 / 下载 / 更多」快捷图标（带 pointer-down 即时缩放反馈）。
  3. **完整业务页面迁移（全量对接现有 Go 1.26 API）**：
     - 登录 / 首次初始化页（`/login`）
     - 文件主工作区（`/files`）：目录面包屑、分片断点上传（`resumable-v1` + 主动暂停/继续 + 同名冲突弹窗）、拖放上传、移动/复制/重命名/删除/恢复/永久删除、搜索、收藏、最近、版本历史查看/下载/恢复
     - 在线预览与协作：图片灯箱、PDF/音视频预览、Markdown 实时协作编辑器、Collabora WOPI Office 在线编辑（且保持 PR-1 关闭 WOPI 零 404 门禁）
     - 团队与管理：共享盘与群组管理、授权列表（`/shared` & `/shared-with-me`）、管理员后台（用户管理、**离职员工资产移交**、共享盘策略控制面、操作日志筛选与 CSV 导出）
     - 公开分享页（`/s/:token`）：密码解锁、文件/目录浏览下载、**仅上传收集箱**拖放上传
     - WebSocket 实时事件订阅（`/api/rt/ticket` + `/api/rt/ws`）与全部 `data-testid` 契约。
- **验证门禁**：
  - `npm run typecheck` + `npm run test`（Vitest + React Testing Library）+ `npm run build` → 全部 exit 0
  - `tests/compat/run.py --server go --profile go --suite web-transfer` → 全绿
  - 实机浏览器在 `1440×900` 与 `1024×768`（浅色 + 暗色）截屏，逐屏核验 Apple 视觉细节、动效流畅度与中文无漏译。

---

### PR-3：全局独立「传输列表」流体抽屉面板
- **分支 / 工作树**：`feat/007-pr3-transfer-drawer`（`go007-pr3-transfer`），依赖 PR-2
- **核心交付**：
  - 全局响应式传输中心（React Context / Store），切换目录或侧栏视图不中断正在进行的分片上传。
  - 使用 Astryx 抽屉/面板组件 + `motion` 弹簧过渡（`damping: 0.8, response: 0.3`，支持中途打断与对称收起），由左栏底部「传输列表」（带实时进行中角标）唤起，包含 3 个标签页：
    1. **正在上传**：实时速度、已确认字节进度条、`暂停` / `继续` / `取消` 按钮（复用 `resumable-v1` 断点续传）
    2. **下载记录**：原生原件下载发起记录与多选/目录 ZIP 打包准备进度和下载入口
    3. **传输完成**：保留本次会话已完成上传/下载清单，支持「定位所在目录」与「清空记录」
- **验证门禁**：Vitest 单测全绿 + 实机浏览器 20 MiB 上传中途切页/暂停/续传零重复分片验证并附截图。

---

### PR-4：分享页「一键保存到我的网盘（转存）」
- **分支 / 工作树**：`feat/007-pr4-share-save-to-drive`（`go007-pr4-save`），依赖 PR-2
- **Go 后端**（`internal/sharing/`、`internal/postgres/core/sharing_save.go`、`internal/server/`）：
  - 新增 `POST /api/s/{token}/save`（支持 `Idempotency-Key`）：要求调用方同时持有已登录会话 Cookie + CSRF 且已通过分享链接密码校验，拒绝 `upload_only` 收集箱与过期/撤销链接。
  - 事务内按 C0 锁序校验目标目录写权限与配额，直接创建新节点并复用既有 `local-v1` 对象（**零字节拷贝、秒级完成**），支持目录子树递归转存（上限 2,000 节点 / 深度 32），同名默认自动重命名（`keep_both`）。
- **Astryx 前端**（`/s/:token` + `SaveToDriveModal`）：
  - 公开分享页顶部蓝底胶囊主按钮「保存到我的网盘」；未登录自动引导登录并跳回；已登录弹出 Astryx 目录树选择弹窗（个人盘 + 可写共享盘）→ 一键转存 → 提示「前往查看」直达目标目录。
- **验证门禁**：Go PG 18.2 集成测试（单文件、目录树、配额 507、同名重命名、收集箱/撤权拒绝、幂等重放）+ 实机浏览器端到端核对 SHA-256。

---

### PR-5：压缩包（ZIP）在线浏览与单文件提取 + 本机 Docker 全开关 + 全量回归
- **分支 / 工作树**：`feat/007-pr5-zip-preview-and-compose`（`go007-pr5-zip`），依赖 PR-2
- **Go 后端只读 ZIP 解析**（`internal/download/zipview.go`、`internal/download/http.go`、`internal/server/`）：
  - `GET /api/files/{id}/archive-entries?prefix=...`：基于 `io.ReaderAt` 只读解析 ZIP 中央目录不解压全包，支持多层子目录与 UTF-8/GBK 中文文件名，限制 ≤ 10,000 条目。
  - `GET /api/files/{id}/archive-entries/content?path=...`：校验读权限与可下载策略，按需流式解压单文件下载，强制单条目上限 256 MiB 防 Zip Bomb，严格拦截 `../` 路径穿越与符号链接。
- **Astryx 前端在线压缩包弹窗**（`ArchivePreviewModal`）：
  - 点击 `.zip` 直接弹出目录浏览器（面包屑逐层进入、显示原大小/压缩大小、单文件一键提取下载 + 下载整包）。
- **本机 Docker 一键全功能**：
  - 在 `docker-compose.yml` 透传 `OXICLOUD_ENABLE_FILE_SHARING`、`OXICLOUD_ENABLE_PHOTOS`、`OXICLOUD_ENABLE_MUSIC`、`OXICLOUD_ENABLE_CONTENT_SEARCH`，并在 `cmd/oxicloud/main.go` 增加显式受限的环回开发开关（生产仍强制 HTTPS），让 `http://127.0.0.1:8086` 同时拥有 **Collabora WOPI + 外链分享/收集箱 + 转存 + ZIP 预览 + 媒体预览**。
- **终审验证门禁**：
  - Go 单测与安全负例（路径穿越 / Zip Bomb / 撤权 404）全绿
  - 实机中文 ZIP 浏览提取 SHA-256 核对
  - 全量 `tests/compat/run.py --server go --profile go --suite v2 --browser all`（Chromium / Firefox / WebKit 三浏览器回归全绿）
  - 重新构建并启动 `8086` 本机 Go 1.26 + Collabora + 全开关服务交付体验。
