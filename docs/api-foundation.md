# 地基使用的 OxiCloud v0.10.1 接口

这份清单只包含地基复跑用到的接口。完整机器可读描述在上游标签 `v0.10.1` 的 `resources/gen/openapi.json`，标题字符串是 `OxiCloud API 0.10.0`，路径共 197 条。地基没有逐条复跑那 197 条。没有写进下面表格、也没有出现在 `docs/evidence/chapter4.json` 里的路径，都不算已核对。

上游文档：

- `docs/api/index.md` 和 `docs/api/rest.md` 说明 REST 面由 OpenAPI 3.1 描述。
- `docs/config/authentication.md` 说明 `POST /api/auth/login` 接受用户名或邮箱加口令，成功时返回访问令牌和刷新令牌。同一页的 Security Model 写明错误用户名和错误口令使用同一种 403 响应。
- 该标签的 OpenAPI 把无效凭证写成 401。v0.10.1 二进制的实测是 403，`error_type` 为 `AccessDenied`。复跑以实测和 `authentication.md` 的 Security Model 为准。OpenAPI 这一处与二进制不一致。

## 鉴权

调用方把登录返回的 `access_token` 放在请求头 `Authorization: Bearer <access_token>`。

`src/interfaces/middleware/csrf.rs` 规定，用 Cookie 发起的 `POST`、`PUT`、`PATCH` 和 `DELETE` 必须带与 `oxicloud_csrf` 匹配的 `X-CSRF-Token`。带 `Authorization: Bearer` 的请求不做这项检查。地基页面使用 Bearer，不使用 Cookie。

未带令牌时，私有文件接口返回 401，`error_type` 为 `Unauthorized`，响应体不是文件内容。

普通用户调用 `POST /api/admin/users` 返回 403。未登录调用该接口返回 401。

## 地基复跑接口

| 方法 | 路径 | 谁可以调用 | 地基里用来确认的结果 |
|---|---|---|---|
| `GET` | `/api/config` | 不必登录 | 200，`version` 为 `0.10.1`，`initialized` 表示是否已完成首次安装 |
| `POST` | `/api/setup` | 不必登录，且仅在未初始化时 | 201，创建第一个管理员。请求体是 `username`、`email`、`password` |
| `POST` | `/api/auth/login` | 不必登录 | 正确口令返回 200，JSON 含 `access_token`。错误口令或不存在的用户返回 403，`error_type` 为 `AccessDenied`，没有 `access_token` |
| `GET` | `/api/auth/me` | 已登录 | 200 时响应体是 `SelfUserDto`，用户名在 `full.user.username`。登录响应把同一份 `SelfUserDto` 放在 `user` 下面，所以登录成功后的用户名在 `user.full.user.username`。无令牌时 401 |
| `POST` | `/api/admin/users` | 管理员 | 201 创建 `role` 为 `user` 的账号。请求体至少含 `username` 和 `password` |
| `GET` | `/api/folders` | 已登录 | 200，数组里有该用户自己的 `Personal` 文件夹 |
| `GET` | `/api/files?folder_id=<id>` | 已登录，且对该文件夹有权 | 200，返回该文件夹里的文件。不带 `folder_id` 时 400，`error_type` 为 `InvalidInput`。读取别人的文件夹时 404，`error_type` 为 `NotFound` |
| `POST` | `/api/files/upload` | 已登录，且对目标文件夹有权 | `multipart/form-data`。先发送字段 `folder_id`，再发送字段 `file`。201 的 JSON 含 `id`、`name`、`size`、`content_hash` 和 `created_by` |
| `GET` | `/api/files/{id}` | 已登录，且对该文件有权 | 200，响应体是文件字节。无权限时 404，`Content-Type` 为 `application/json`，响应体不是文件内容。无令牌时 401 |

上传成功后，测试桶里会出现键名包含 `content_hash` 的对象。对象以 `OXCPT` 头开始，后面带有原始字节。下载接口返回的是原始字节，不是这个带头的对象。

字段名和状态码以 v0.10.1 源码与本次二进制实测为准。源码位置：

- 登录请求体 `LoginDto`，OpenAPI 组件
- 上传字段 `folder_id` 与 `file`，`src/interfaces/api/handlers/file_handler.rs`
- 文件归属列 `storage.files.created_by`，个人盘归属列 `storage.drives.default_for_user`
