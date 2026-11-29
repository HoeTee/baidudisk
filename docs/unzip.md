# 在线解压

这一页说明怎么复跑 ZIP 和 RAR 的在线解压。实测数字在 [docs/evidence/unzip.json](evidence/unzip.json)。

## 范围

用户在网页里打开自己有权读取的 `.zip` 或 `.rar`，查看包内文件，下载其中一个文件，或把其中一个文件取出到当前文件夹。

不做网页音视频播放、分享、在线办公和水印。不改 OxiCloud 子模块，也不改 `scripts/foundation-up.sh`。

服务在 `services/unzip`。它用调用方的 Bearer 令牌向 OxiCloud 读取文件元数据和字节范围。OxiCloud 拒绝该令牌时，这个服务不返回压缩包内容。

## 单位

SPEC §3.3 写的是「16G」。这里的上限是 16 GiB，也就是 `16 * 1024^3 = 17179869184` 字节。十进制的 16 GB 是 `16000000000` 字节。执行的是更大的二进制上限。文件数上限是 5000，只计文件，不计目录。超过任一上限时，接口拒绝整次操作。

## 启动

只跑解压、不起传输管控时，先按 [docs/foundation.md](foundation.md) 把 OxiCloud 启动在 `127.0.0.1:8086`。再在仓库根目录执行：

```bash
cargo build --manifest-path services/unzip/Cargo.toml --release
UNZIP_UPSTREAM=http://127.0.0.1:8086 UNZIP_LISTEN=127.0.0.1:8090 \
  ./services/unzip/target/release/baidudisk-unzip
```

这时浏览器打开 `http://127.0.0.1:8090/`。压缩包接口在这个进程上，其余请求转发到 OxiCloud。`UNZIP_UPSTREAM` 同时作为文件读取和页面转发的上游。

和传输管控一起跑时，不要再把 OxiCloud 留在 `8086`，也不要让浏览器改走 `8090`。用 [docs/controls.md](controls.md) 里的 `scripts/controls-up.sh`。那条命令让 OxiCloud 听 `18086`，`controls` 听 `8086` 和 `8443`，解压听 `8090`。浏览器打开 `http://127.0.0.1:8086/`。压缩包字节从 `18086` 读取，避免和下载计数抢同一条公共入口。页面上的「查看内容」由 `8086` 把 `/api/archives` 转到 `8090`。

OxiCloud v0.10.1 的默认上传上限和默认用户配额都是 10 GiB（`10737418240` 字节）。解压服务自己的单包上限仍是 16 GiB。要把一个 16 GiB 的压缩包放进网盘，需要在本地、未提交的 OxiCloud 环境里把 `OXICLOUD_MAX_UPLOAD_SIZE` 和新建用户的配额提高到不少于 `17179869184`，并用分片上传。直接的 `POST /api/files/upload` 在这个发行版里仍受编译进去的 10 GiB 请求体上限约束。不要把这两项默认值写进 `scripts/foundation-up.sh`。

## 复跑

快速检查：

```bash
bash scripts/unzip-check.sh
```

16 GiB 边界不在快速检查里。需要大约两倍于压缩包大小的磁盘空间，并且一次只跑一个边界用例：

```bash
UNZIP_RUN_SIZE=1 bash scripts/unzip-check.sh
```

并发是 1。不要用小压缩包的结果代替这一步。

## 判定

文件数边界是另一项。小压缩包上 ZIP 和 RAR 的 5000 个文件可以列出，5001 个文件被整次拒绝。这两项维持通过，不能外推成体积通过，也不能外推成「5000 且 16 GiB」通过。

16 GiB，以及同一个包同时达到 5000 个文件和 16 GiB，目前都是证据不足。已经做到的是：逻辑长度正好 `17179869184` 字节，列表没有读完大成员，并取出了一个 1 字节成员。大成员是存储的零字节，没有被读取或取出。这不够当作 SPEC §3.3 的体积通过或组合通过。

OxiCloud v0.10.1 的默认上传上限和默认用户配额仍是 10 GiB（`10737418240` 字节）。上面的 16 GiB 对象是在未提交的本地环境里把这两项调到 32 GiB 之后，用分片上传放进去的。这不能写成默认上限或默认配额已经通过。
