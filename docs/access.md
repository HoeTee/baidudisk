# 成员权限、配额和群组文件夹

SPEC 版本：2026-11-29。本文件只记录这一层怎么跑、单位是什么、哪些检查还没做。它不改 SPEC 的范围。

## 单位

1 G = 1 GiB = 1,073,741,824 字节，也就是 1024³。这和 `storage_quota_bytes` 是同一个单位。

低于 1 GiB 的配额分配会被拒绝，包括 0。上传后的用量可以等于配额，不能大于配额。界面和 `scripts/access_check.py` 都写的是这同一个数字。

## 权限

产品的五档是可管理、可分享下载、仅查看、仅上传、编辑。它们存在 `storage.role_grants`，取值是 `bd_manage`、`bd_share_download`、`bd_view_only`、`bd_upload_only`、`bd_edit`。这五档不是 OxiCloud 自带的 owner、editor、contributor、commenter、viewer。

列表和下载都落在 Read 上，所以仅查看能否下载由 Rust 中间件决定，不由浏览器决定。分享链接和修改成员权限都落在 Share 上，所以编辑和可分享下载不能改授权，也由同一层中间件拒绝。上传、改名、删除仍由原来的处理器按角色展开结果允许或拒绝。

## 群组文件夹

一个安装是一个企业。群组文件夹是 `kind = 'shared'` 的网盘。上限 200 按 `storage.drives` 里 shared 行的数量计算，个人网盘不占这个名额。第 201 个创建请求在创建事务里被拒绝。

## 怎么跑

源码钉在 OxiCloud v0.10.1（`bf1b8081289c57c2b9f88eed7c309118efd6c2f5`）。父仓库不改子模块指针。补丁在 `patches/member-access-v0.10.1.patch`。

```bash
git -C third_party/oxicloud apply ../../patches/member-access-v0.10.1.patch
cd third_party/oxicloud
CARGO_BUILD_JOBS=1 cargo build --bin oxicloud
cd ../..
bash scripts/access-up.sh
python3 scripts/access_check.py
```

`scripts/access-up.sh` 会先按基础栈把 Postgres、MinIO 和页面拉起来，再停掉官方二进制，改用本地编出来的 `target/debug/oxicloud`。官方二进制不会执行仅查看和下载分开的中间件，也不会拒绝 1 GiB 以下的配额。第 4 章的官方二进制路径还在，只是 `scripts/foundation-up.sh` 多写了一行 `OXICLOUD_DEFAULT_USER_QUOTA_BYTES=1073741824`，让新成员从 1 GiB 起。

验收脚本会真实创建群组文件夹，直到 shared 行数等于 200，再确认第 201 个失败。它不用小样本外推。

## 还没测，也不能当成通过

- WebDAV 和 WOPI 仍只检查 Read。仅查看的成员如果走这两条协议，字节下载不一定被挡住。这次没有启用，也没有测。
- 分享链接的创建只用来区分允许和拒绝。链接打开、口令和下载次数没有做。
- 回收站、操作日志、预览、解压、Office 没有做。

## 和其他任务相接的地方

没有改 `file_handler.rs`、`webdav_handler.rs`、`wopi_handler.rs`、`share_handler.rs`。

`routes.rs` 只在 API 路由上加了一层中间件。`foundation-up.sh` 只多写了上面那一行配额环境变量。授权枚举、配额下限和群组文件夹上限改在 OxiCloud 补丁里。如果另一条任务也要改这几个文件，以补丁冲突处理，不要互相覆盖。
