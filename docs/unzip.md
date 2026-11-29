# 在线解压

这一页说明怎么复跑 ZIP 和 RAR 的在线解压。实测数字在 [docs/evidence/unzip.json](evidence/unzip.json)。

## 范围

用户在网页里打开自己有权读取的 `.zip` 或 `.rar`，查看包内文件，下载其中一个文件，或把其中一个文件取出到当前文件夹。

不做网页音视频播放、分享、在线办公和水印。不改 OxiCloud 子模块，也不改 `scripts/foundation-up.sh`。

服务在 `services/unzip`。它用调用方的 Bearer 令牌向 OxiCloud 读取文件元数据和字节范围。OxiCloud 拒绝该令牌时，这个服务不返回压缩包内容。

## 单位

SPEC §3.3 写的是「16G」。这里的上限是 16 GiB，也就是 `16 * 1024^3 = 17179869184` 字节。十进制的 16 GB 是 `16000000000` 字节。执行的是更大的二进制上限。文件数上限是 5000，只计文件，不计目录。超过任一上限时，接口拒绝整次操作。

## 启动

先按 [docs/foundation.md](foundation.md) 把 OxiCloud 启动在 `127.0.0.1:8086`。再在仓库根目录执行：

```bash
cargo build --manifest-path services/unzip/Cargo.toml --release
UNZIP_UPSTREAM=http://127.0.0.1:8086 UNZIP_LISTEN=127.0.0.1:8090 \
  ./services/unzip/target/release/baidudisk-unzip
```

浏览器打开 `http://127.0.0.1:8090/`。压缩包接口在这个进程上，其余请求转发到 OxiCloud。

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
