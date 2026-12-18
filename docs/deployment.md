# 22Frp 节点管理员手册

适用本地构建 0.2.1 与配套三补丁 frps 0.61.0-22frp2。普通宝塔终端选 A，已使用 Docker 的服务器选 B。每台主机默认只跑一个节点。下文用 hk01 作示例，替换为平台分配的代号和地址。不要在网站公开目录、宝塔任务记录或聊天中存放密钥。

## 1. 先让平台管理员登记节点

1. 按后端项目 `docs/deployment.md` 部署 API、独立 Scheduler、PostgreSQL 和 Redis，确认已迁移到项目当前 head，本次适配未增加数据库迁移。检查 `/health/ready`，保存好后端 Plan 私钥和会话密钥。保留原始路径 `/v1/node/*` 与 `/.well-known/plan-key`，转发 Authorization、X-Node-ID、X-Plan-Signature，不改写、缓存 Plan。长轮询默认 20 秒，反代读取超时建议 90 秒。节点到 API 需可信 HTTPS、DNS 和准确系统时钟。
2. 在管理端创建节点（默认 `POST /api/admin/nodes`），填唯一代号、地区、显示名称、用户能访问的公网 IP 或域名、控制端口、端口池、带宽和实际定价。代号建议 1～50 位英文字母、数字、下划线、点、短横线，以字母或数字开头。建议统一填 `7000`、`55000–55999`。管理 API 的池默认是 10001–65535，Agent 允许使用其子集，偏好端口才会按实际分配结果更新。显示名称如需保留，请在安装时指定相同的 `--name` 或 `NODE_NAME`。
3. 也可以由平台管理员在后端执行以下任一组命令。请按平台定价替换示例价格 37，确认没有同代号节点后执行一次。终端会打印仅显示一次的节点密钥，勿重定向到日志。

```bash
# 后端 Docker，在 22Frp-Backend 根目录
docker compose -f deploy/compose.yaml exec api python -m app.cli create-node \
  --code hk01 --name 香港一号 --host node.example.com --address HK \
  --control-port 7000 --min-port 55000 --max-port 55999 --price 37

# 后端原生，在后端主机
cd /opt/22frp/current
runuser -u frp22 -- env -i APP_ENV=production APP_ENV_FILE=/var/lib/22frp/app.env \
  .venv/bin/python -m app.cli create-node --code hk01 --name 香港一号 \
  --host node.example.com --address HK --control-port 7000 --min-port 55000 --max-port 55999 --price 37
```

**凭据二选一**。推荐只给节点管理员该节点的密钥，至少 16 字符。也可由受信平台管理员在后端 `/var/lib/22frp/app.env` 配置临时 `NODE_ENROLL_TOKEN` 并重启 API，安装时选 enroll。此令牌可给任意已登记节点换密钥，不能交给普通租户，使用后在后端关闭并重启 API。重复入网会使原密钥和原启动会话失效。已有配置重启只用保存的节点密钥换新会话。

## 2. 准备主机与文件

- Linux amd64 或 arm64，推荐独立服务器。实测 WSL2 Ubuntu 24.04 amd64，arm64 已交叉编译打包。宝塔面板本身及公网未实测。
- 云安全组和主机防火墙放行入站 TCP 7000 供 frpc 连接，按业务放行池内 TCP、UDP。只用 TCP 时无需放行 UDP。默认绑定全部地址。NAT 环境要逐一保持公网与本地端口一致。不要把 7400（Dashboard）、7500（鉴权插件）、7600（本机管理）开放到外网。避免不可信本地用户或容器访问这些回环服务。确认端口池与 SSH、面板、数据库、系统临时端口范围无冲突。
- 以下命令仅查看。若提示占用，请先调整节点登记和配置。默认池可能位于 Linux 临时端口范围，按主机策略另选或合并配置 `ip_local_reserved_ports`，避免覆盖现有值。脚本不改防火墙和内核设置。

```bash
uname -m
ss -lntup
cat /proc/sys/net/ipv4/ip_local_port_range /proc/sys/net/ipv4/ip_local_reserved_ports
curl -fsS https://hub.example.com/.well-known/plan-key
```

没有远程发布地址。已有本地发布包可直接跳到 A 或 B。自行构建时在 Linux 文件系统中的 Agent 根目录使用 Go 1.26+、Git、Bash、GNU Make、tar、gzip 和 coreutils。构建机需可访问 Go 模块源和校验服务。无需把 Go 或 Python 安装到原生运行节点。

```bash
make build package
(cd dist && sha256sum -c 22frp-node_0.2.1_linux_*.tar.gz.sha256)
# 可信构建机额外生成单文件安装器（不会把 .run 纳入 Git）
make onboarding
```

构建固定 frp v0.61.0 模块摘要，并依次应用 `third_party/frp/patches`。发布包内为 Agent、frps、frp 许可证、systemd 单元、安装脚本。安装前通过可信渠道取得包和 SHA-256 文件。校验和只验证一致性，不能代替可信分发。

## A. 宝塔终端原生安装

在宝塔终端以 root 操作。需 systemd、Bash、tar、gzip、coreutils、awk、util-linux、useradd、CA 根证书等。脚本会检查环境，缺少时安装对应系统包后重试。常见 Debian / Ubuntu 可执行 `apt-get update && apt-get install -y ca-certificates tar gzip coreutils gawk util-linux passwd`。RHEL 系可执行 `dnf install -y ca-certificates tar gzip coreutils gawk util-linux shadow-utils`。

上传匹配架构的发布包和同名 `.sha256` 到 `/root/node`。可以一并上传新版 `node.sh`，也可以校验后只从包里解出该脚本（如下）。脚本默认使用同目录或相邻 dist 的包。以下命令只执行与当前架构匹配的本地文件：

```bash
cd /root/node
case "$(uname -m)" in
  x86_64|amd64) pkg=22frp-node_0.2.1_linux_amd64.tar.gz ;;
  aarch64|arm64) pkg=22frp-node_0.2.1_linux_arm64.tar.gz ;;
  *) echo '不支持该架构'; exit 1 ;;
esac
sha256sum -c "$pkg.sha256" && tar -xzf "$pkg" node.sh && bash node.sh install --package "$pkg"
```

按提示输入后端根地址、代号、凭据类型和凭据，密钥不回显。也可预先通过安全渠道将节点密钥保存为 `/root/node.secret`，权限 0600，只有一行，然后执行一条命令。

```bash
cd /root/node && bash node.sh install --master https://hub.example.com --node-id hk01 \
  --name 香港一号 --control-port 7000 --port-range 55000-55999 --secret-file /root/node.secret
```

使用安装令牌时把最后一项换成 `--enroll-token-file /root/enroll.token`。公钥默认从后端获取，建议通过独立可信渠道核对，用 `--public-key` 固定公钥。`--no-start` 只配置并启用开机自启。切勿在公网用 `--insecure-skip-verify`。成功后按密钥管理要求移除临时凭据文件，不要删除生成的配置。

### A.1 单文件接入安装器

管理员先按上文登记节点，并通过独立安全渠道把该节点专属密钥交给节点操作者。可信构建机执行 `make onboarding` 后，只上传与目标架构匹配的一个 `.run` 文件；构建器已把发布包、同名 SHA-256 校验和及 `node.sh` 嵌入文件。安装器不会联网下载，也不携带 GitHub、管理员或全局入网凭据。

```bash
# 目标主机只需一个文件；文件名中的架构必须匹配 uname -m
chmod 700 22frp-node_0.2.1_linux_amd64.run
sudo bash ./22frp-node_0.2.1_linux_amd64.run install \
  --master https://hub.example.com --node-id hk01 --name 香港一号 \
  --control-port 7000 --port-range 55000-55999
```

省略 `--secret-file` 和 `--enroll-token-file` 时，脚本会在终端隐藏读取节点密钥；也可以把权限为 0600 的临时密钥文件作为其中一个选项传入。凭据不放入命令行参数或环境变量，安装器拒绝覆盖 `--package`，并在执行前验证嵌入包摘要和目标架构。`--help` 只显示帮助，不解包；安装结束后会清理临时目录并保留原密钥文件。重复执行会复用 `node.sh` 的身份与配置保护逻辑。

首次启动未通过就绪检查时，`node.sh` 会停止并禁用服务，同时在受保护的节点目录写入首装恢复标记；修复原因后再次执行同一安装器会先恢复启用状态，且只在就绪检查成功后删除标记。管理员手工禁用一个已成功安装的服务不会被普通重跑覆盖；请勿删除恢复标记或节点数据来绕过失败。

构建机可用 `bash deploy/build-onboard.sh --package dist/22frp-node_0.2.1_linux_amd64.tar.gz --output /tmp/node.run --arch amd64 --version 0.2.1` 单独生成一个架构文件。`.run` 是自解包脚本，摘要用于完整性校验，不等同于签名认证；请通过可信渠道分发并核对文件。

| 位置 | 用途 |
|---|---|
| `/opt/22frp-node/current` | 当前二进制软链接，历史版本按包摘要保存在 releases |
| `/etc/22frp-node/config.toml` | 节点密钥、Plan 公钥、Dashboard 密码和端口配置，root 与服务组可读，0640 |
| `/var/lib/22frp-node` | SQLite、WAL、node.identity、frps.toml。只授权服务用户，0700 |
| `/etc/systemd/system/22frp-node.service` | 开机启动、异常重启，日志由 journald 管理 |

```bash
cd /root/node
bash node.sh status
bash node.sh doctor
bash node.sh logs                       # Ctrl+C 退出
bash node.sh stop
bash node.sh start
bash node.sh restart
systemctl is-enabled 22frp-node
/opt/22frp-node/current/22frp-node drain --config /etc/22frp-node/config.toml
/opt/22frp-node/current/22frp-node undrain --config /etc/22frp-node/config.toml
```

升级时先排空并确认后台停售，保存当前包及校验文件，停机备份完整配置和数据。升级会断开现有连接，安排维护窗口。示例用环境变量指定已上传的新包。回滚仅切换兼容的程序版本，数据库保持最新。

```bash
cd /root/node
read -rp '新版 tar.gz 绝对路径: ' NEW_PACKAGE
bash node.sh update --package "$NEW_PACKAGE"
# 必要时切回先前保存且经确认兼容的发布包
read -rp '旧版 tar.gz 绝对路径: ' OLD_PACKAGE
bash node.sh update --package "$OLD_PACKAGE"
# 卸载服务与程序，保留配置、用户与数据
bash node.sh uninstall
```

同包重复安装不会覆盖配置或重启活跃服务，更新未就绪会尝试切回原程序。修改端口需在后台同步修改，编辑原配置再重启。旧系统 `/opt/22frp`、`/var/lib/22frp` 可能同时含后端数据，脚本检测到旧节点会停止。旧节点迁移先排空、停止、备份并核对原数据库和密钥，单独迁移节点文件到新路径，调整 `data_dir`、`frp.bin`、`frp.config_path` 及属主，归档旧单元和旧节点文件后再安装。禁止递归删除后端目录。仅在平台已完成退役、退款和证据归档后，确认要彻底删除专用节点目录时执行 `bash node.sh --purge`。

## B. Docker 或宝塔 Docker 管理器

需要 Linux Docker Engine 和支持 `up --wait` 的 Compose v2+。使用宿主机网络，动态端口可直接绑定，Compose 不写 ports。不要同时启动原生节点、第二个同端口容器或复用同一个数据卷。容器以 UID/GID 22022 运行，根文件系统只读，日志每份 10 MB、保留 3 份。healthcheck 检查本机 frps、Dashboard、近期心跳和已同步版本。`unless-stopped` 在进程退出后重启，单纯 unhealthy 不触发 Docker 重启，便于后端暂时离线时保留隧道。

将 `deploy/`、`.dockerignore` 和匹配架构的 `dist/` 包与校验文件按原目录结构放到节点，或使用下方离线镜像。以下在 Agent 根目录执行，先填写非敏感配置，凭据文件单独准备。

```bash
cp -n deploy/.env.example deploy/.env
vi deploy/.env
# 设置 MASTER_URL、NODE_ID、NODE_NAME、CONTROL_PORT、PORT_RANGE，节点密钥用 CREDENTIAL_KIND=secret
# 仅受信管理员使用安装令牌时改为 CREDENTIAL_KIND=enroll
chmod 600 /root/node.secret
bash deploy/docker.sh --credential-file /root/node.secret
```

一键脚本找不到本地镜像会用发布包构建，首次构建需 Alpine 3.22 基础镜像。只把凭据临时放到 `deploy/bootstrap/credential`，容器只读访问，脚本退出时删除该副本（强制杀进程或掉电例外）。如果报告残留，先确认没有并发安装，再核对并移除临时副本。不要将密钥放入 .env、镜像、构建参数或命令行。配置只在空卷初始化，后续 `bash deploy/docker.sh` 即可，首次之后改 .env 中初始化字段不会改动已有身份或配置。

**离线传输**。在同架构构建机执行下列第一组，已取得离线镜像可跳过。将镜像、校验文件和部署文件带到目标机，保持 `NODE_IMAGE=frp22-node:0.2.1`。arm64 用同架构构建机并替换归档名中的 `amd64`。

```bash
docker build -f deploy/Dockerfile -t frp22-node:0.2.1 .
docker save -o dist/frp22-node_0.2.1_amd64.docker.tar frp22-node:0.2.1
(cd dist && sha256sum frp22-node_0.2.1_amd64.docker.tar > frp22-node_0.2.1_amd64.docker.tar.sha256)
# 目标节点
(cd dist && sha256sum -c frp22-node_0.2.1_amd64.docker.tar.sha256)
docker load -i dist/frp22-node_0.2.1_amd64.docker.tar
bash deploy/docker.sh --credential-file /root/node.secret
```

**宝塔 Docker 管理器**。推荐在宝塔终端用上述脚本启动，在面板按项目 `frp22-node` 管理。若用编排导入，先构建或导入镜像，使用 `deploy/compose.yaml` 和同目录 .env。若面板复制 YAML 到其他目录，改用绝对挂载路径，已导入镜像时可移除 build 段，保留 host 网络和卷名。首次启动前执行下列命令，健康后删除临时副本。面板仅填非敏感参数。

```bash
install -d -o root -g 22022 -m 750 deploy/bootstrap
install -o 22022 -g 22022 -m 400 /root/node.secret deploy/bootstrap/credential
# 面板启动，确认 healthy 后
rm -f deploy/bootstrap/credential
```

**管理、备份、升级与回滚**。默认卷 `frp22-node-data` 持久化 `/var/lib/22frp` 下的 config.toml、node.identity、node.db 及 WAL、生成的 frps 配置。容器重建会重新 register，新 boot_id 配合同一 instance_id，正常情况下不会再次 enroll。保留固定卷名。确认对应宿主机上的 Docker 数据目录没有对无关用户开放。

```bash
dc=(docker compose --env-file deploy/.env -f deploy/compose.yaml)
"${dc[@]}" ps
"${dc[@]}" logs --tail 100 -f node
"${dc[@]}" exec node 22frp-node status --config /var/lib/22frp/config.toml
"${dc[@]}" exec node 22frp-node drain --config /var/lib/22frp/config.toml
"${dc[@]}" stop node
umask 077
docker run --rm --network none -v frp22-node-data:/data:ro --entrypoint tar \
  frp22-node:0.2.1 -C /data -czf - . > "/root/node-$(date +%Y%m%d-%H%M%S).tgz"
"${dc[@]}" start node
"${dc[@]}" restart node
# 升级前保留旧镜像和配置，编辑 .env，改为新包版本 NODE_VERSION 和新的唯一 NODE_IMAGE
cp deploy/.env deploy/.env.previous
vi deploy/.env
bash deploy/docker.sh --build
# 回滚时恢复旧标签和配置，保留当前数据库
cp deploy/.env.previous deploy/.env
bash deploy/docker.sh
"${dc[@]}" exec node 22frp-node undrain --config /var/lib/22frp/config.toml
# 卸载容器，保留数据
"${dc[@]}" down
```

备份命令按默认卷名和镜像编写，请跟随实际设置调整。项目和卷可用 `COMPOSE_PROJECT_NAME`、`NODE_VOLUME` 指定；首次安装后保持两者不变。离线升级先 docker load 新标签，再运行无 `--build` 的脚本。升级失败时脚本尝试用实际旧镜像 ID 生成的回滚标签恢复，并以失败状态退出；即使恢复成功，也应将 `.env` 的 `NODE_IMAGE` 改回旧标签或脚本报告的回滚标签，避免下次再次切到故障版本。禁止无备份使用 `down -v` 或删除卷。需要调整已初始化的配置时先停机备份，再在受控环境编辑卷内文件并保持 22022:22022、0600，勿输出配置到日志。

## 3. 验收与排错

| 现象 | 排查步骤 |
|---|---|
| 首次上线 | 观察日志中注册、Plan 已应用，status 中 frps.running、sync.connected 为 true，revision 正数，last_heartbeat 持续更新，后端在线且容量正确。旧版本重启可能要等一次约 20 秒的 304 |
| 入网 403 / 404 | 安装令牌未启用或节点未登记。核对根地址和代号，使用已创建节点的密钥 |
| 401 | 核对节点密钥、是否重复入网或另一个进程使用相同身份。会话过期会自动重新注册。切勿在命令行打印密钥 |
| 409 | 查看失败接口。heartbeat 核对控制端口和端口池上下界，register 核对恢复冻结。traffic 核对重复批次摘要。先保存现场，禁止删除数据库绕过冻结 |
| Plan 验签失败或 502 | 核对公钥、系统时间、代理域名和请求路径，禁用响应改写与缓存，延长超时 |
| 隧道分配失败或一直 deleting | 查看 `ss -lntup`，检查监听占用、TCP/UDP、客户端 TLS 与 tcpMux、云安全组。释放必须等待旧监听退出。可在本机执行 `curl -fsS http://127.0.0.1:7600/tunnels` |
| 流量暂未更新 | 采样默认 30 秒，上报 60 秒。查 `curl -fsS 'http://127.0.0.1:7600/traffic?hours=24'`、磁盘空间和批次错误。不要手工删除游标、队列或小时桶 |
| 容器无法读凭据 | 确认使用 Linux 本地文件系统、目录允许 GID 22022 遍历、文件 UID 22022 可读。启用 SELinux 时按本机策略给绑定目录配置私有容器标签 |
| 恢复或迁移 | 停写并备份完整目录，核对节点代号、Plan 公钥、实例、版本、履约和流水。后端管理员按 operations.md 执行恢复检查。缺少 node.db、node.identity 或残留 .init 文件时先查清原因 |

安装验收后用测试订单和真实 frpc 验证一次创建、访问、关闭与释放。排空只停售，正式下线应通过平台退役流程。协议字段和验证边界见 [协议](node-protocol.md) 与 [评估报告](compatibility.md)。
