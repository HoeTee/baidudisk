# OxiCloud Web 网盘计划索引

当前主干基线：`main` @ `9eb5ec6b`（Plan 007 全部 5 个 PR 已验收合入并上线本机 `8086`；Plan 006 基线 `d127425c`），更新于 2026-12-08。产品以浏览器为唯一用户入口，遗留 Rust 源码已彻底移除，现为纯 Go 1.26 单进程主体 + Astryx (React 19) × Apple Design 百度网盘双栏前端。

## 计划总览

| 计划 | 交付目标 | 状态 |
| --- | --- | --- |
| [001 Go 重写](001-go-rewrite.md) | 接管浏览器服务与 Web 功能，验证旧数据导入、传输和恢复。 | R0–R4 已全部合入 `main` 并通过验收（见 006 PR-5 `d127425c`） |
| [002 Web 功能补充](002-enterprise-drive-features.md) | 交付上传恢复、原件与 ZIP 下载、版本历史与团队/审计能力。 | F1–F4 已全部落地并通过验收（含 006 PR-3 `8fd1a445` 与 PR-5 V2） |
| [003 Go Web 契约](003-go-web-contract.md) | 定义 C0 事务锁序、对象代际登记与 R2 传输 HTTP 契约。 | 已实施并合入 `main` |
| [004 旧数据快照与探针](004-go-legacy-snapshot.md) | 固定 Rust 旧库与加密对象只读校验输入与探针口径。 | L0 探针与 R4 离线导入均已合入 `main` |
| [005 R3 Web 迁移](005-go-r3-web-migration.md) | 按批次合流 11 个 Web 业务域并记录路由清单与 R4 门槛。 | 11 域 + 缺口路由 + V2 三浏览器与 R4 门槛已全部关闭 |
| [Web 文件传输调研](web-transfer-research.md) | 百度企业盘参考、OxiCloud 实测基线与 T01–T12 验收矩阵。 | T01–T12 V2 三浏览器全量零跳过已关闭（`63/63 PASS`） |
| [多工作树执行 proposal](go-web-execution-proposal.md) · [可复制 prompt](go-web-execution-prompt.md) | Orca orchestration、REA 与执行编排参考。 | 历史执行记录 |
| [006 Go 缺口关闭计划](006-go-gap-closure.md) · [编排执行计划](006-orchestration-execution-plan.md) | 分 5 个 PR 关闭断链、漏项路由、002 差距、Go 发行与 R4/V2 验收（Orca + OpenCode `glm-5.4` + `shipwright-flow`）。 | 已全部合入并收官（PR-1..PR-5 均已验收，工作树已清理）；S3/Azure 与媒体增强延后至 `plans/007+` |
| [007 Astryx + Apple Design 百度网盘前端重构与 Rust 清理](007-baidu-netdisk-ui-and-features.md) · [验收报告](reports/007-baidu-netdisk-ui-and-features.html) | 移除遗留 Rust 源码；基于 Astryx（React 19）+ Apple Design 重建百度网盘双栏白蓝风前端、仅保留中英双语（默认简体中文）、全局传输列表、分享转存、ZIP 在线浏览与本机 Docker 全开关。 | 已全部合入并收官（PR-1..PR-5 均已验收，V2 三浏览器全绿，本机 `8086` 已重建上线，工作树已全部清理） |

## Plan 006 分 PR 进度跟踪

| PR | 主题 | 依赖 | 人工评审门禁 | 状态 |
| --- | --- | --- | --- | --- |
| 006 / PR-1 | 修复关闭 WOPI 点击 Office 文件误报 `API endpoint not found` | `main` (`d03f51d9`) | 否 | 已合入（`0157fe9f`，工作树已自动移除） |
| 006 / PR-2 | 补齐授权列表、共享盘删除/策略与群组删除路由（v12 迁移） | `main` (`d03f51d9`) | 否 | 已合入（`3318be71` / `b9e53c3b`，工作树已自动移除） |
| 006 / PR-3 | 补齐 002 上传主动暂停/继续、离职资产移交与仅上传收集箱（v13 迁移） | PR-2 | 是（交互变更） | 已合入（`8fd1a445`，工作树已自动移除） |
| 006 / PR-4 | 切换 `Dockerfile` / Compose / 发布 CI 到 Go 1.26 并接入 `/metrics` | `main` (`d03f51d9`) | 是（部署与端口切换） | 已合入（`15794608` / `edf20b03`，工作树已自动移除） |
| 006 / PR-5 | R4 离线正式数据导入工具、切换演练与 V2 三浏览器/万级压测验收 | PR-1, PR-2, PR-3, PR-4 | 是（生产上线门槛） | 已合入（`d127425c`，工作树已自动移除） |

## Plan 007 分 PR 进度跟踪

| PR | 主题 | 依赖 | 独立复验结果 | 状态 |
| --- | --- | --- | --- | --- |
| 007 / PR-1 | 彻底移除遗留 Rust 源码与 Cargo/Hurl 配置（938 文件 / `-392,523` 行） | `main` (`14384472`) | `go vet` + 30 Go 包 PG 18.2 全绿 + `docker build` exit 0 | 已合入（`ddfa5959`，工作树已自动移除） |
| 007 / PR-2 | 基于 Astryx (React 19) + Apple Design 重建百度网盘双栏前端 + 中英双语 | PR-1 | `74/74` Vitest + V2 三浏览器 `63/63 PASS` + 9 屏实机审校修 5 项视觉/收集箱缺陷 | 已合入（`12efb7c6`，工作树已自动移除） |
| 007 / PR-3 | 全局独立「传输列表」流体抽屉（上传/下载记录/传输完成 + 定位目录） | PR-2 | `100/100` Vitest + 实机抽屉/角标/历史持久化截屏验收 | 已合入（`59a6fe6e`，工作树已自动移除） |
| 007 / PR-4 | 分享页「一键保存到我的网盘」（Go 零字节原子转存 + 目录选择弹窗） | PR-2 | PG 18.2 集成测试 + `122/122` Vitest + 实机 SHA-256 逐字节一致 | 已合入（`f15b334c` / `9eb5ec6b`，工作树已自动移除） |
| 007 / PR-5 | ZIP 只读在线浏览与单文件提取（防穿越/Zip Bomb）+ 本机 Docker 全开关 | PR-2 | `internal/download` + `cmd` 全绿 + 中文 ZIP 提取 SHA-256 一致 + V2 三浏览器全绿 + `8086` 上线 | 已合入（`e747a896`，工作树已自动移除） |
