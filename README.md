# baidudisk

产品范围、指标和验收以 [docs/SPEC.md](docs/SPEC.md) 为准。工作约定见 [AGENTS.md](AGENTS.md)。

当前仓库包含已确认规格，以及第 4 章地基。地基使用 OxiCloud v0.10.1 的 Rust 服务、PostgreSQL 和 S3 兼容的测试存储。网页是 Astryx 页面，由 OxiCloud 按静态目录提供。OxiCloud 自带的 SvelteKit 页面不作为验收界面。

启动和复跑步骤见 [docs/foundation.md](docs/foundation.md)。已核对的接口见 [docs/api-foundation.md](docs/api-foundation.md)。

这一版不做分享看板、在线办公、在线解压、2048G 大文件或检索。水印、下载开关和每人下载次数见 [docs/controls.md](docs/controls.md)。
