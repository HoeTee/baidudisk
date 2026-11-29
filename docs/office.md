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
3. 启动容器 `baidudisk-code`，把 `9980` 只发布在 `127.0.0.1`。浏览器仍打开 `http://127.0.0.1:8086`。这次测试把 OxiCloud 绑到 `0.0.0.0:8086`，容器经 `host.docker.internal:8086` 回连。没有 `office.env` 时，第 4 章仍只绑 `127.0.0.1`。容器需要 `SYS_ADMIN` 和放开的 seccomp，否则 CODE 建不起文档沙箱。这只用于本机测试容器。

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

`office-check.py` 里的 PutFile 只证明文件 id 不变、字节能原样取回。那次写入的不是办公文档，不能拿去打开。`browser_coedit` 在这份 JSON 里保持 `untested`，因为这个脚本不开浏览器。退出码是 0 也不表示两个人已经同时编辑。

## 两个人同时编辑

先跑完上面的 `office-up.sh` 和 `office-check.py`，让共享盘 `office-check` 存在，并且 `user-a` 是 editor。本机要有 Chrome。`playwright-core` 默认从 `/tmp/coedit/node_modules/playwright-core` 加载，也可以用 `PLAYWRIGHT_CORE` 指到别的路径。

```bash
node scripts/office-coedit.mjs
```

脚本用两个浏览器上下文分别进入 `user-a` 和 `foundation-admin`。它把 `docx`、`xlsx`、`pptx` 上传到同一个共享盘，两人同时打开同一文件，各自写入标记，再保存。通过条件是：解压 `GET /api/files/{id}` 得到的原文件，两个标记都在里面，文件 id 没变；关掉编辑器再打开，再次下载仍是这两个标记。

`docx` 写在同一段。`xlsx` 写在相邻单元格。`pptx` 写在同一张幻灯片的两个文本框：第二个人再点同一个文本框时，按键没有进文档。

结果在 `docs/evidence/office-coedit.json`。截图在同目录。三项都是 `pass` 时进程才退出 0。`expected_client_network` 在这份结果里仍是 `untested`。

这次跑通用的镜像是 `collabora/code:26.04.6.2.1`。容器里的进程报 `coolwsd 26.04.6.2`。`docker image inspect` 给出的 RepoDigest 和镜像 Id 都是 `sha256:a2f5d4e88addd46033d8440f7a13b82f7e6fe444bf8c6b5a3eadc789f0b5342b`。发现文档里的浏览器目录是 `38e5d6ebeb`。

OxiCloud 日志里，这三份文件的 `POST /wopi/files/{id}/contents` 来自 `172.17.0.2`，也就是 CODE 容器。摘录在 `docs/evidence/office-callback.txt`，里面没有令牌。

## 这次没有测到的

没有公网 HTTPS 域名，所以没有从预期的客户端网络打开部署地址。`expected_client_network` 不是通过。CODE 只证明这条测试路径。检查通过不能当作上线批准，也不能当作采购付费版的批准。
