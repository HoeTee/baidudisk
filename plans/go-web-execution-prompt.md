# 可直接粘贴的执行 Prompt

从下方引用块开始整段复制到原 OxiCloud 项目的 Orca 会话。由该会话担任协调者。

> ## 任务与授权
>
> 现在在本机执行 OxiCloud 的 Go Web 重写和文件功能补充。只提供 Web 用户入口，继续使用 SvelteKit 和 PostgreSQL。先交付可靠的浏览器上下传，再完成既有 Web 功能、文件历史、团队管理和隔离迁移演练。按仓库已有的 MIT、数据安全和资源授权约定执行。产品范围没有桌面同步客户端、会员级别、付费权益或加速券。
>
> 读取 `AGENTS.md`、`plans/001-go-rewrite.md`、`plans/002-enterprise-drive-features.md`、`plans/web-transfer-research.md` 和 `plans/go-web-execution-proposal.md`。已知参考提交是 `6b696fd0364cd749fc60d27057d0ad72d7c184d8`。先核对当前 Git 状态和范围差异，记录这次实际采用的基线。用户主工作树的未提交状态必须保全。在我发送这段 prompt 后，可以启动本机 Orca worker、创建独立子工作树、写代码、提交自己的本地分支、在指定本地分支整合并运行隔离测试。推送、远程 PR、改动主分支、部署、生产切换、访问真实百度企业账号或删除用户数据都需要单独授权。
>
> ## 启动 Orca 和 pstack
>
> 实际调用 `$orchestration`、`$poteto-mode` 和 `$reverse-engineer-anything`。由你在原项目会话协调。各代码任务、集成任务和独立验证任务必须使用 Orca `worker-start --worktree new-child` 创建自己的工作树。按版本匹配指南调度，使用 Orca Run 和 Task 记录依赖、回报与唤醒关系。不要使用普通聊天子代理、当前共享工作树或手建 Git 工作树代替 Orca worker。Orca 无法分派时，记录准确错误和剩余任务，执行允许的只读检查与计划交接，等待 Orca 恢复后再分派。
>
> 按 `orchestration` 和 `orca-cli` 技能一次性解析本会话的实际 Orca 可执行文件。优先采用 `ORCA_CLI_COMMAND`，Windows 的常规命令是 `orca`。用已选可执行文件读取 `skills get orchestration`、`skills get orca-cli`、`skills get orchestration --reference references/coordinator-loop.md` 和 `references/parallel-start.md`。用 `status --json`、`agent installed --json` 及所需命令的 `--help` 核对就绪和参数。本机可用时选 Codex，模型沿用 pstack 当前配置。按所见的版本指南处理恢复。
>
> 先记录 throughput checkpoint。写清先串行通过的门槛、可并行的分支、共享可变状态和最小安全拆分。读 poteto-mode 要求的相关叶子技能。体现为数据模型先行、工作树与测试资源隔离、逐段验收和独立复核。每个 worker 的 spec 写明必要技能、实际输入提交、计划快照、可写文件、测试命令、预期证据、回报格式和资源清理责任。多行 spec 用文件工具写文件后传 `--spec-file`。
>
> ## 建立 Run 并锁定计划版本
>
> 1. 在原项目根确认 `git status --short --branch`、`git rev-parse HEAD`、`git worktree list --porcelain`。把计划、proposal、prompt 与现有索引列入明确白名单，并记录每份 SHA-256。向 P0 提供绝对路径及哈希。证据只带脱敏结果和必要摘要，过期临时路径要显式标注。
> 2. 创建一个本地 Orca Run。按版本指南使用 `orca orchestration run-create --environment local --objective "Go Web 网盘重写和文件传输" --json`。记录实际 Run ID。之后创建任务、查询和调度都明确带 `--environment local` 与 `--run <实际 ID>`。这里的 `orca` 用前面选定的实际命令代换。
> 3. 先注册并启动 P0。用 `task-create --spec-file <文件> --task-title <标题>` 写首项；用 `worker-start --task <实际 Task ID> --worktree new-child --name <唯一名> --base-branch <锚点> --setup skip --agent codex --json` 创建独立子树。按已确认命令加上 Run 和环境参数。
> 4. P0 只能在自己的子树从白名单复制计划，逐个核对 SHA-256 后提交本地计划快照。后续任务从这个提交或已经核验的后续集成提交开始。用户树里的 `plans/` 可能未跟踪。每个 worker 启动后核对实际工作树路径、`git rev-parse HEAD` 与 spec 所写父版本，不符合就回报并停下该任务。
> 5. 收到 P0 回报并核验之后才扩展调度。在 `task-create --deps` 使用实际 Task ID 的 JSON 数组，按需要随阶段登记后继任务。不要将 `--task` 与 `--spec-file` 一起传给 `worker-start`。用 `task-list --ready --brief` 在 Orca 唤醒时查看可启动项。把证据尚未审核的依赖挡在派发前。独立任务按指南最多四个一组并行启动，分别保存退出状态和 stdout、stderr 收据。
>
> ## 任务顺序和工作树职责
>
> - **P0 → B0、E0。** B0 建立隔离 Web 基线和兼容测试入口，明确实际正在运行哪个 Rust 或 Go 服务。当前 `tests/compat/run.sh` 属计划新增项。用不存在的 Go 候选验证启动器失败。E0 复核与版本绑定的公开百度 REA 记录和旧发行版传输证据，建立候选捕获步骤。
> - **B0、E0 → C0 → L0。** C0 在独立树冻结 Go 的数据模型、接口、挂载点、依赖文件与迁移所有者。确定 U1、D1、W1 各自的文件边界和契约。L0 在隔离样本上证明旧文件、分块、加密对象、授权和外链状态可读。记录共同父提交。
> - **L0 → U1、D1、W1 并行。** U1 实现上传会话、绑定的整文件摘要、已确认分片、原子提交回执与配额。D1 实现按固定对象版本下载、正确的 `If-Range` 及有界 ZIP 准备和下载。W1 实现 SvelteKit 队列、同名选择、刷新重选与提交结果、原件和 ZIP 保存体验。W1 可以先用契约夹具，交付验收必须连真实 Go。每一位所有者只写受派文件。
> - **U1、D1、W1 → I1 → V1。** I1 独占整合分支及共享路由、SQL 入口、依赖与生成产物，把通过审核的提交纳入同一候选，记录输入和结果 SHA。V1 用新工作树在该准确 SHA 启动真实系统。运行 R2 指定的 T 子集，保存文件字节和浏览器证据。失败交回拥有对应路径的 worker，修复后在新的集成 SHA 上重验。
> - **V1 → R3、剩余功能 → V2 → R4。** 继续按 001 和 002 分派既有 Web 功能、文件历史、团队管理和操作记录。每批先锁定输入和所有者，再独立集成及验证。R3 补完 T08 的预览、T10 的视频跳播、T11 的成品撤权和 T12。R4 用独立的数据库、对象和测试密钥演练恢复、升级与回退。真实生产切换另行授权。V1 是试用里程碑，完成它后继续完成本地交付范围。
>
> 每棵树用不同的端口、Compose 项目或容器、数据库、对象和暂存目录、浏览器配置及证据目录。使用合成样本，现有开发和生产实例只读。每份 worker 回报至少包含 Task ID、Dispatch ID、工作树、分支、父 SHA、候选 SHA、变更范围、测试命令与实际结果、证据路径、剩余问题。工作完成时用 dispatch 提示里的 `worker_done` 回报。协调者接收回执后亲自读 diff 和证据，检查通过后才放行依赖。
>
> ## REA 和真实验收
>
> 从已安装的 REA 工具和版本指南出发。已有百度公开记录 `ev_a85822f33c6962a9a780758b48a81c6715338ec3547b9a3a730056f84209b755` 仅观察到跳转登录。用它说明对照范围，已验证相同的公共入口无需重复采集。用 REA 对隔离 Go 候选保留至少一条可重放的实际 Web 上传或下载证据。能用 Browser Scenario 就用已支持的动作；需要文件选择和故障注入时，使用 Playwright 驱动自有环境，再用 REA 解析脱敏 HAR 或其他受支持的捕获。分别记录 REA Evidence ID、捕获与构建身份、覆盖范围，以及 Playwright 的实测字节。完整源码的调用链用源码检查，百度企业账号内的行为保持未验证。工具被阻塞时按 REA 指南报告缺口，先完成独立可验证的任务。缺失的 REA 证据不得包装为已完成。
>
> 启动测试时记录目标 SHA、镜像或进程标识与 `/ready`。最少验证上传刷新和重选、双标签不同输入、服务端提交后丢弃响应、重复提交仅一次用量、并发替换条件失败、原件下载字节、旧 `If-Range` 返回当前全文、ZIP 的条目和哈希、撤权后访问失败，以及数据库与对象恢复。检查 T01 至 T12 每项确实执行，缺失或跳过须返回失败。性能按同条件输入记录代理设置、文件分布、重复传输字节、客户端和服务端峰值以及实际耗时。独立验证者用新工作树测试准确候选 SHA，候选发生变化后复验受影响范围。
>
> ## 等待、恢复和结案
>
> 每批启动后读完所有收据，遵守 `next`、`failedStage` 和版本匹配的恢复说明，交由 Orca 唤醒后续轮次。使用 Orca 消息收发与回报，禁止终端代发控制指令或常驻轮询。静默、超时和未知状态不能判为已停。仅按收据指定的请求 ID 精确回放，或在已有尝试确实终结且原因解决后按指南重试同一 Task。不要 re-create Run 或 Task 绕开失败限制。
>
> 在本地验收完成或出现具体阻塞时交付报告。报告包括本地候选分支和准确 SHA、各工作树和 Orca 任务结论、构建及本机运行命令、T01 至 T12 的实测结论、REA 引用和覆盖边界、旧数据演练以及仍需授权的动作。保留可审阅的提交和证据。只按对应资源的所有权释放本轮创建的临时测试资源。此 prompt 授权的是本机执行与本地交付。
