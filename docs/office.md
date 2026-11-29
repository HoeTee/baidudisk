# 启动本地在线办公测试

这份说明只覆盖本机用 Collabora Online Development Edition（CODE）读写 OxiCloud 里的原文件。WOPI 主机已经在 OxiCloud `v0.10.1` 里。本仓库只接页面、本机开关和复跑检查。

固定镜像是 `collabora/code:26.04.6.2.1`。启动脚本拒绝标签 `latest`。要用别的版本时，把 `CODE_IMAGE` 设成带固定标签的镜像名。

CODE 不能用于生产。检查通过不能当作上线批准，也不能当作采购付费版的批准。

## 你需要先准备的东西

先按 [启动地基测试环境](foundation.md) 把 PostgreSQL、MinIO 和 OxiCloud 跑在 `127.0.0.1:8086`。本机还要有 Docker。`scripts/office-up.sh` 发现没有 Docker 就退出，不会自己安装。

## 启动

在仓库根目录执行：

```bash
bash scripts/office-up.sh
```

脚本会做这些事：

1. 把 WOPI 开关写到 `.foundation/office.env`。该目录已在 `.gitignore` 中。
2. 调用 `scripts/foundation-up.sh restart-oxicloud`，让已经在跑的 OxiCloud 读到这个文件。没有 `office.env` 时，第 4 章生成的环境变量保持原样。
3. 启动容器 `baidudisk-code`，把 `9980` 发布在 `127.0.0.1`。Collabora 回连网盘时用的地址是 `http://host.docker.internal:8086`。

再执行一次会删掉并重建同名容器。这个容器没有数据卷。

`deploy/env.example` 里的 WOPI 行都是占位。`OXICLOUD_WOPI_SECRET` 缺省回退到 JWT 密钥。不要把该密钥写进仓库。

登录后打开文件页。`docx`、`xlsx` 和 `pptx` 那一行有「编辑」。点「关闭」回到列表。共享盘的名字写在它的文件上面。个人文件夹的列表和以前一样。

## 复跑检查

```bash
python3 scripts/office-check.py
```

结果写到 `docs/evidence/office.json`。每一项只用 `pass`、`fail`、`untested`、`insufficient`。脚本不打印口令、令牌或文件字节。账号口令仍在 `.foundation/local.env`。没有授权的那个用户的口令写在 `.foundation/office-users.env`。

OxiCloud 或 Collabora 没有应答时，各项都写成 `untested`，进程以非零退出。

服务都在时，脚本会做这些事：

1. 向发现地址要 XML，并确认里面提到 `docx`、`xlsx` 和 `pptx`。
2. 管理员建一个名为 `office-check` 的共享盘。`user-a` 是 editor，`user-b` 是 viewer。再准备一个没有授权的用户。
3. 用标准库打三个最小的办公文件，上传到这个共享盘。
4. editor 请求 `action=edit`，确认返回的宿主页在 `/wopi/edit/` 下。
5. 不带登录令牌请求编辑地址，确认得到 401。
6. 没有授权的用户请求同一地址，确认得到 404。
7. viewer 即使请求 `edit`，`UserCanWrite` 仍是 false，并且 PutFile 返回 401 或 404。
8. 去掉 editor 成员后，用去掉之前签发的令牌再读文件，确认不再是 200。
9. editor 用 PutFile 写入新内容，再用 `GET /api/files/{id}` 取回同样的字节，并确认文件 id 没变。
10. 记录 `CODE_IMAGE`，或在容器还在时用 `docker inspect` 记录镜像名。两者都没有时写成 `untested`，不编造版本。

进程退出码只看脚本打到服务器的那些项。某一项不是 `pass` 时，进程以非零退出。

## 这份检查不证明的事

浏览器里两个人同时编辑同一个文件，要另做证明。`browser_coedit` 保持 `untested`。退出码是 0 也不表示这项通过。

从预期的客户端网络打开公网 HTTPS 域名，这次没有测。`expected_client_network` 保持 `untested`。
