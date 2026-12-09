# Plan 006 执行编排计划（v2 · 低耗高效编排）

> **角色分工**：**Gemini 4 Neon**（`lead` Tab）负责总规划、跨文件契约预摘录、Orca DAG 编排、独立审查、常规 Live 验收、本地合入与合并后自动清理；**OpenCode (`custom/glm-5.4`)** 在每个 PR 专属 Orca 工作树中执行代码修改与单元测试；遵循 **`shipwright-flow`**（主路由 `autopilot-stack`，交付 `local-landing` + `worktree-cleanup` + `shipwright-recap`）。

## 1. 基线与执行配置

- **目标仓库**：`C:/Users/lenovo/Desktop/baidudisk/oxicloud/OxiCloud`（Orca `repoId`: `f4fe084e-a97c-4393-b2fe-8b1f1051cfb7`）
- **Orca Run**：`run_bafd4627c0e6`
- **落地方式**：本地多工作树分支 → Neon 审查与 `shipwright-flow` 门禁 → `local-landing` 合入本地 `main`（不向公开上游 `origin` 推送）
- **Worker 模型与低耗配置**（`.shipwright/specs/opencode-glm54.jsonc`）：
  - `custom/glm-5.4` 显式声明 `"limit": { "context": 1000000, "output": 16384 }`；
  - 技能仅挂载 `shipwright-flow` 入口目录（不注入其余 52 个无关 skill 描述），按需读取对应 playbook；
  - Neon 在工单中预摘录跨文件契约与行号，worker 严禁整读 `006-go-gap-closure.md`、`example.env` 或 `src/` 整份 Rust 源码；长命令输出一律重定向到 `.shipwright/evidence/006/<pr>/*.log` 并仅 `tail -n 25`；
  - **同工作树短会话接力**：严格保持 **1 PR = 1 工作树 = 1 分支**，大 PR（PR-3 / PR-5）在同一工作树内拆成 2–3 段全新 0 历史的短会话接力（每段 30–50 轮，完成即 commit）；
  - **编码与验收解耦**：Coder worker 只做编码 + 单测 + 静态检查 + commit；常规 Live 验收由 Neon 执行（PR-5 大规模 V2/压测在同工作树起独立 `tester` OpenCode worker）。

## 2. 合入顺序与分段接力路线

```text
main (c3f6d977, 已含 PR-1 0157fe9f)
  ├── [已完成] PR-1  feat/go-pr1-wopi-gate           (0157fe9f 已合入, 工作树已自动移除)
  ├── [Step 1] PR-4  feat/go-pr4-go-packaging        (0781aa88+15794608 零 OpenCode 消耗审查合入 → 自动删树)
  ├── [Step 2] PR-2  feat/go-pr2-grants-team-routes  (1 段短会话收尾剩余断言 → Neon 验 Live/EXPLAIN → 合入删树)
  ├── [Step 3] PR-3  feat/go-pr3-enterprise-drive    (同工作树 3 段短会话: F1暂停 → v13+移交 → 收集箱 → Neon 验 Live)
  └── [Step 4] PR-5  feat/go-pr5-r4-migration-v2     (同工作树 3 段: 导入器 → V2/10k脚本 → 独立 tester 演练压测)
```

## 3. 监控与合并后自动清理

- **顶栏 2 个 Tab**：`lead`（Neon 协调者）+ `workers`（2×2 只读 UTF-8 实时网格，绝不调用 `orchestration check`）；每个活跃 worker 使用 `--keep-open` 保留原始 OpenCode 会话。
- **合并后 5 步自动移除**：
  1. `check_local_landing.py --require-ancestor <worker-SHA>` exit 0；
  2. 确认主仓 `.shipwright/evidence/006/<pr>/` 证据非空；
  3. 更新 `workers` 2×2 对应格状态/切换到下阶段；
  4. `orca-ide orchestration worker-release --dispatch <id>` 释放 worker 终端；
  5. `orca-ide worktree rm --worktree <exact-selector> --delete-branch` 移除工作树与已合并分支，并以 `git worktree list` 复核清零。
