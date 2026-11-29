# 启动地基测试环境

这份说明只覆盖 SPEC 第 4 章要复跑的地基。它不启动 Collabora，也不包含分享、在线办公、在线解压或水印。

已核对的上游版本是 OxiCloud `v0.10.1`，提交 `bf1b8081289c57c2b9f88eed7c309118efd6c2f5`。源码在 `third_party/oxicloud`。运行的程序是该标签附带的官方 Linux musl 二进制，启动脚本会按发布页的 SHA256 校验后再执行。

## 你需要准备的程序

- Git
- PostgreSQL 13 或更新版本，并且能创建 `pg_trgm` 和 `ltree`。OxiCloud 的 `docs/install/binary.md` 写的是这个下限。上游 `docker-compose.yml` 使用 `postgres:18.2-alpine3.23`。本环境没有 Docker，已复跑的是 Ubuntu 的 PostgreSQL 16.15。
- Node.js 22，用来构建 `web/` 里的 Astryx 页面。
- `curl` 和 `python3`

在 Ubuntu 24.04 上安装数据库：

```bash
sudo apt-get install -y postgresql postgresql-contrib
sudo pg_ctlcluster 16 main start
```

## 启动

在仓库根目录执行：

```bash
git submodule update --init third_party/oxicloud
bash scripts/foundation-up.sh start
```

如果子模块目录里没有 `Cargo.toml`，启动脚本会自行克隆标签 `v0.10.1`，并拒绝其他提交。

脚本会做这些事：

1. 把本机临时口令写到 `.foundation/local.env`。该目录已在 `.gitignore` 中。
2. 下载并校验 OxiCloud `v0.10.1` 二进制、MinIO `RELEASE.2025-09-07T16-13-09Z` 和 MinIO Client `RELEASE.2025-08-13T08-35-41Z`。`dl.min.io` 对社区二进制返回 HTTP 410，所以脚本改用 GitHub 上仍带二进制的最后一次官方发布。
3. 创建数据库角色 `baidudisk` 和数据库 `baidudisk`。
4. 在 `127.0.0.1:9000` 启动 MinIO，并创建桶 `baidudisk-test`。
5. 构建 `web/`，把 OxiCloud 自带的 `frontend/static/locales` 复制到 `web/dist/locales`。服务端启动时要求这个目录存在。复制的是语言包，不是 SvelteKit 页面。
6. 在 `127.0.0.1:8086` 启动 OxiCloud。静态目录是 `web/dist`。日志里应出现 `serving from filesystem (OXICLOUD_STATIC_PATH)`。

占位配置见 `deploy/env.example`。不要把填入口令后的文件提交进仓库。

打开 `http://127.0.0.1:8086/`。页面应带 `data-baidudisk-ui="astryx"`，并且 HTML 里没有 `/_app/immutable`。

这一节的 `8086` 是单独跑地基时的 OxiCloud。若再执行 `scripts/controls-up.sh`，OxiCloud 改到 `18086`，浏览器改走 `8086` 上的 `controls`。端口和顺序见 [docs/controls.md](controls.md)。

测试账号由检查脚本创建。用户名是 `foundation-admin`、`user-a` 和 `user-b`。口令只在 `.foundation/local.env`。

## 复跑第 4 章

清空测试库再跑一遍：

```bash
bash scripts/foundation-check.sh --reset
```

不重建数据库，只对当前库再测：

```bash
bash scripts/foundation-check.sh
```

结果写到 `docs/evidence/chapter4.json`。该文件不包含口令或令牌。

## 从另一台设备用部署域名复跑小文件

把 `disk.example.com` 和 `s3.example.com` 换成这次测试用的 HTTPS 地址。不要把真实地址、口令或密钥写进仓库。

2026-11-29 在云端虚拟机上补测过一次。没有申购域名。cloudflared 临时隧道把公网 HTTPS 反代到本机 OxiCloud。账号 B 和账号 A 的浏览器打开的是该 HTTPS 地址。口令和隧道主机名只在 `.foundation/`。数字在 `docs/evidence/chapter4.json` 的 `remote_domain_rerun`。这次小文件不代替 SPEC 第 3.3 节的大文件验收。再跑 `scripts/foundation-check.sh` 会把该字段写回 `not_run`。

1. 在部署机上用 `deploy/env.example` 生成运行配置。
2. 把 `OXICLOUD_BASE_URL` 设为 `https://disk.example.com`。
3. 把 `OXICLOUD_COOKIE_SECURE` 设为 `true`。
4. 把 `OXICLOUD_SERVER_HOST` 设为反向代理能访问的地址。浏览器只通过 HTTPS 访问该域名。
5. 把 `OXICLOUD_STORAGE_s3_test_S3_ENDPOINT_URL` 设为那套测试对象存储的地址，并换上该环境自己的临时访问密钥。
6. 从预期的客户端网络打开 `https://disk.example.com`。
7. 用账号 B 登录 Astryx 页面，上传一个小文件。
8. 在该对象存储里核对出现了包含该文件 `content_hash` 的对象。
9. 再用账号 B 下载，比较内容与上传时一致。
10. 用账号 A 确认列表里没有该文件，并且下载请求被拒绝。

这一步不代替 SPEC 第 3.3 节的大文件验收。

## 停止

```bash
bash scripts/foundation-up.sh stop
```
