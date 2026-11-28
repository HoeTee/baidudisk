# baidudisk 工作约定

本仓库的实现和验收以 [docs/SPEC.md](docs/SPEC.md) 为准。修改产品范围或指标前，须先确认并更新同一份 SPEC。

## 必须遵守

- 改本仓库必须使用 pstack。从任务分支提交 pull request，不直接推送到主干。合入主干须经仓库负责人批准。
- 凡改网页界面，必须使用官方 [Astryx skill](https://skills.sh/meta/astryx/astryx)。按官方方式选择组件、核对用法和设计 token。不要用原始标签或硬编码颜色代替组件和 token。审查界面美感时，再配 [frontend-design](https://skills.sh/anthropics/skills/frontend-design)。
- 机器人之间传递信息，以及交给用户的报告，都要用 answer-me-with-html 做成 HTML 页面，不要只用纯文本或纯 Markdown 当作最终交付。grilling 提问仍可在对话里进行。
- 本项目新增或改造的后端应用逻辑必须用 Rust 编写。不得用 Go、Node.js 或 Python 等另写服务来承担这些后端逻辑。权限和业务规则在 Rust 后端执行，不以浏览器端校验替代。此约束不要求把 Astryx 网页前端、PostgreSQL、对象存储或 Collabora Online 等第三方组件改写为 Rust。
- 不能把 Collabora、OnlyOffice 或 Cloudreve 的源码改写搬进本仓库。不要用 REA 或 Rust Anything 来改写这些项目以绕过原来的许可证。
- 公开仓库不提交内部配置、密钥或真实数据。
- 失败或证据不足都不算通过。PR 和日志中不得带有凭证、密钥或真实业务数据。机器人不能自行降级、移除要求或把目标写成已实现。

更完整的分工、验收和许可证边界见 [docs/SPEC.md](docs/SPEC.md) 第 2、4、5、6 章。
