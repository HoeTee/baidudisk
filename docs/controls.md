# 传输管控

SPEC 版本日期是 2026-11-29。产品范围仍以 [docs/SPEC.md](docs/SPEC.md) 为准。这一页只说明一期已经接上的三件事：水印、下载开关、每个用户对每个文件的下载次数。它们是产品功能，没有套餐、价格或许可证字段。

判断在 Rust 进程 `controls` 里执行。OxiCloud 仍是官方 `v0.10.1` musl 二进制，不在这里改。

## 启动

在仓库根目录执行：

```bash
bash scripts/controls-up.sh
```

脚本会：

1. 等待本机 PostgreSQL 接受 `127.0.0.1:5432`。
2. 用 [scripts/foundation-up.sh](../scripts/foundation-up.sh) 把地基拉起来。OxiCloud 先按地基的默认端口 `8086` 启动。
3. 再把 OxiCloud 重启到 `127.0.0.1:18086`。`BAIDUDISK_OXICLOUD_PORT` 的默认值仍是 `8086`，单独跑地基脚本时行为和以前一样。
4. 以 `CARGO_BUILD_JOBS=2` 编译 `controls`。
5. 如果 `.foundation/tls/` 里还没有开发证书，就生成一张只给本机用的证书。私钥和证书不进仓库。
6. 在 `127.0.0.1:8086` 提供 HTTP，在 `127.0.0.1:8443` 提供 HTTPS，并把请求转到 `http://127.0.0.1:18086`。

口令只写在 `.foundation/`。脚本打印日志前会把这些值换成 `REDACTED`。

停掉这套进程：

```bash
bash scripts/controls-up.sh stop
```

先停 `controls`，再按 `18086` 停 OxiCloud。如果 `controls` 还占着 `8086`，地基脚本默认的就绪检查会打到代理而不是 OxiCloud。

## 环境变量

| 变量 | 默认 |
| --- | --- |
| `CONTROLS_HTTP_ADDR` | `127.0.0.1:8086` |
| `CONTROLS_HTTPS_ADDR` | `127.0.0.1:8443` |
| `CONTROLS_TLS_CERT` | 启动脚本写入的证书路径 |
| `CONTROLS_TLS_KEY` | 启动脚本写入的私钥路径 |
| `CONTROLS_UPSTREAM` | `http://127.0.0.1:18086` |
| `CONTROLS_DATABASE_URL` | 必填，和 OxiCloud 用同一个数据库 |
| `BAIDUDISK_OXICLOUD_PORT` | `8086`，只影响地基脚本 |

`controls` 启动时在 schema `controls` 里执行幂等的建表语句，并保证有一行企业开关。默认水印关闭，下载打开。

## 默认怎样放行

按这个顺序，命中第一条就停止：

1. 企业下载开关关闭，原因 `org_downloads_disabled`。
2. 该用户有一条规则且不允许下载，原因 `user_downloads_disabled`。没有用户规则视为允许。
3. 该文件有一条规则且不允许下载，原因 `file_downloads_disabled`。没有文件规则视为允许。
4. 文件规则写了次数上限，而且已用次数大于或等于上限，原因 `download_limit_reached`。没有上限就是不限制。上限 `0` 会立刻拒绝。
5. 其余情况允许。

拒绝的响应是 HTTP 403，`Content-Type: application/json`，正文是：

```json
{"error_type":"DownloadDenied","reason":"org_downloads_disabled"}
```

`reason` 只可能是 `org_downloads_disabled`、`user_downloads_disabled`、`file_downloads_disabled`、`download_limit_reached`。正文不是文件，也不带回令牌。

允许并且企业打开了水印时，单文件下载带 `X-Baidudisk-Watermark`，值是 `{用户名} {YYYY-MM-DD}`，日期用 Asia/Shanghai。用户名里的回车和换行会去掉。水印像素只画在完整的 `200` 响应上，类型是 `image/png`、`image/jpeg` 或 `image/gif`，并且正文不超过 32 MiB。超过 32 MiB 时原样转发，仍然带这个头。画上去的是程序内置的 5×7 点阵，不引入字体，也不改对象存储里的原件。重画图片时忽略 Range，直接以 `200` 返回整张图。非图片保持上游字节，水印打开时仍带这个头。

次数只在允许、而且该文件写了上限时累加。拒绝不计数。`304` 不计数。Range 的 `206` 记这一次请求。上游不是 `200` 或 `206` 时，把刚才占住的一次还回去。改上限不清空已有计数。两个并发下载抢最后一次时，只有一个能把计数加成功。

企业开关和用户开关作用于下面列出的每一种出口。文件规则和次数只作用于单文件 `GET` / `HEAD /api/files/{id}`。

## 哪些请求会被拦住

会拦：

- `GET` 和 `HEAD /api/files/{id}`，但查询参数 `metadata=true` 或 `metadata=1` 只是元数据，会原样转发。
- `GET /api/folders/{id}/download`
- `GET` 和 `POST /api/batch/download`
- `POST /api/files/delta/download`。上游只实现了 POST。`GET` 这个路径不是下载，会原样转发。
- `/webdav` 下面的 `GET` 和 `HEAD`。

不会当成下载：

- `/api/files/upload`、`/api/files/by-hash`、`/api/files/recent-changes`
- `/api/files/{id}/metadata`、`/api/files/{id}/thumbnail/{size}`
- `/wopi/` 整段都不拦

批量下载只看请求里点名的文件 id，不展开里面的文件夹 id。只要有一个点名文件会被拒绝，包括次数已经不够，整个响应都是 403，不写出 zip。全部允许之后才逐个占次数。

文件夹打包只看一层：用调用者的令牌请求 `GET /api/files?folder_id={id}`，对这一层文件做同样的全有或全无判断。列表失败时返回 403，正文是拒绝访问，不写出 zip。打包里更深一层的文件不在这一层名单上，这次不会按文件规则逐个判断。

WebDAV 的 `GET` / `HEAD`，以及 `POST /api/files/delta/download`，只看企业开关和用户开关。不看文件规则，不计次数，也不加水印。

其他请求，包括 Astryx 页面和上传，原样转发。代理会去掉逐跳头，也不会把非水印的正文整段收进内存。

## 策略接口

这些路径由 `controls` 自己回答，不转给 OxiCloud。调用者的身份来自上游 `GET /api/auth/me`。`owner` 和 `admin` 可以改。`user` 可以读企业开关、自己的用户规则，以及自己能读的文件的规则和自己的计数。`user` 的写请求返回 403，存储不变。

- `GET /api/controls/policy`
- `PUT /api/controls/policy`，正文 `{"watermark_enabled":true,"downloads_enabled":true}`
- `PUT /api/controls/users/{id}`，正文 `{"download_allowed":true}`
- `DELETE /api/controls/users/{id}` 删除这条用户覆盖
- `GET /api/controls/files/{id}`
- `PUT /api/controls/files/{id}`，正文 `{"download_allowed":true,"max_downloads_per_user":2}`，上限可以是 `null`
- `DELETE /api/controls/files/{id}` 删除文件规则，保留计数

## 页面

所有者和管理员登录后，文件页上有「传输管控」。可以改企业的水印和下载开关，给选中的文件设置是否允许下载和次数上限，也可以按用户 ID 设置该用户是否允许下载。下载被拒绝时，页面上的错误条显示服务端返回的原因。

## 复跑

```bash
python3 scripts/controls_check.py
```

脚本只读 `.foundation/local.env`，自己不保存口令。结果写到 `docs/evidence/controls.json`。状态只有 `pass`、`fail`、`not_run`、`insufficient`。

`https_local` 用开发证书访问 `127.0.0.1:8443`，并核对 `/api/config` 的版本是 `0.10.1`。这只证明本机 TLS。`https_public` 另记。有 `cloudflared` 时，临时隧道指向 `http://127.0.0.1:8086`，再从公网 HTTPS 读取 `/api/config`。主机名不写入证据。没有 `cloudflared` 时，这一项是 `not_run`。

`aes256` 单独记录。先记下当时的 `mc encrypt info`，再尝试给桶 `baidudisk-test` 打开 SSE-S3。第一次检查时，开启前的结果是没有找到服务端加密配置。MinIO 因为没有 KMS 拒绝了 SSE-S3。检查脚本在 `.foundation/` 写一把本机密钥并重启 MinIO，然后再打开。这把密钥不进仓库。新对象的 `mc stat` 带 `X-Amz-Server-Side-Encryption: AES256`，经 API 取回的正文与上传一致。对象元数据里还有 MinIO 的 SSE-S3 密封密钥字段。开启前已经上传的对象不记成已加密。服务端仍然拒绝时，这一项记 `fail` 或 `insufficient`，并写上原因。桶一旦打开，之后的复跑在开始时就会看到 sse-s3 已经启用。
