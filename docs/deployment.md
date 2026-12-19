# 22Frp 节点管理员手册

适用 Go Agent 0.2.1 与配套三补丁 frps 0.61.0-22frp2。全新节点主流程使用 **Linux amd64 单文件 `.run`、预登记节点和该节点专属密钥**，每台主机默认只跑一个节点。历史 Python Agent 仅归档在 `backup/legacy-python/`。

完整部署顺序与验收门禁以 **Backend 仓库路径** `22Frp-Backend/docs/single-host-quickstart.md` 为准。本页补充节点安装、状态与故障处理细节。主流程从平台完成 Backend 初始化、HTTPS 验证、Plan 公钥核对和全新节点登记后开始。所有占位符必须替换为负责人批准的值。密钥只经受控带外渠道交付，保存在私有位置。

## 1. 平台交接与目标主机前置条件

- 平台管理员按上述 Backend 快速开始创建唯一节点，确认节点 code/name、公网主机名/IP、控制端口、TCP/UDP 端口池、容量和销售参数，并把仅显示一次的专属密钥交给对应操作者。安装使用相同 `--name`。登记池可包含本机实际池，控制端口必须一致。节点接入只使用该节点密钥。
- 取得经审核的完整 Agent 版本、构建提交、Linux amd64 `.run` 和通过独立受信渠道交付的**完整文件 SHA-256**。从受信 Backend 控制台取得非秘密 Plan 公钥，独立核对指纹，并与 HTTPS `/.well-known/plan-key` 返回值核对，安装时用 `--public-key` 固定。
- 目标必须是经负责人确认的 Linux amd64（`uname -m` 为 `x86_64` 或 `amd64`），root 终端、正在运行的 systemd、Bash、tar、gzip、coreutils、grep、awk、util-linux、useradd、runuser、getent、nologin 和系统 CA 根证书齐备。安装器检查依赖，发现缺失时退出，由操作者按发行版补齐后重试。原生运行节点无需 Go 或 Python。下方预检另需 `ss` 和 `curl`。
- 从目标节点确认 API 域名的 DNS、可信 HTTPS、系统时钟和出站访问。反代保留 `/v1/node/*`、`/.well-known/plan-key`、Authorization、X-Node-ID、X-Plan-Signature，不改写或缓存 Plan。长轮询默认 20 秒，反代读取超时建议 90 秒。
- 负责人确认云安全组、主机防火墙和 NAT 规则，放行批准的 frpc 控制 TCP 端口和业务池内 TCP/UDP。只提供 TCP 时只开放相应 TCP。默认监听全部地址，NAT 公网与本地端口须逐一一致。Dashboard 7400、鉴权插件 7500、管理接口 7600 保持本机回环，并限制不可信本地用户或容器访问。
- 检查控制端口和池与 SSH、面板、数据库、系统临时端口的冲突。安装脚本保持主机防火墙与内核设置由操作者管理。涉及 `ip_local_reserved_ports` 时按主机策略合并现有值。代码默认 `7000`、`55000–55999` 仅供识别默认行为，实际参数须经负责人批准。

以下命令在目标节点检查架构、监听和 API 可达性，所有占位符均使用批准值。架构、摘要、公钥或网络探针有任何不符时，停止后续安装并核查。

```bash
uname -m
ss -lntup
cat /proc/sys/net/ipv4/ip_local_port_range /proc/sys/net/ipv4/ip_local_reserved_ports
curl -fsS 'https://<API_DOMAIN>/health/ready'
curl -fsS 'https://<API_DOMAIN>/.well-known/plan-key'
```

## 2. 核验单文件制品后安装

由可信构建机按 Backend 快速开始的批准版本/提交构建和记录制品。构建使用 Go 1.26+、Git、Bash、GNU Make、tar、gzip 和 coreutils，需访问 Go 模块源和校验服务。`make onboarding` 经 `package` 生成两种架构的 `.run`，固定 frp v0.61.0 模块摘要并依次应用三份补丁。本流程只转移 amd64 文件。当前没有远程发布地址。

把 `.run` 与其完整文件摘要记录放在受保护目录，例如 `/root/node`。**首次执行 `.run`（包括帮助命令）之前**，先检查整个文件，然后把输出的 64 位摘要与独立受信渠道的值逐字核对。同目录摘要文件的检查通过后仍须完成该独立核对。

```bash
cd /root/node
sha256sum -c '22frp-node_<APPROVED_AGENT_VERSION>_linux_amd64.run.sha256'
sha256sum '22frp-node_<APPROVED_AGENT_VERSION>_linux_amd64.run'
```

核对成功后，以 root 在目标节点执行。`--public-key` 的 base64 公钥为前面独立核对的公开值。当前源码支持此选项，若批准制品拒绝该参数，停止并核对来源、版本和对应帮助，保留公钥固定要求。

```bash
sudo chmod 700 './22frp-node_<APPROVED_AGENT_VERSION>_linux_amd64.run'
sudo bash './22frp-node_<APPROVED_AGENT_VERSION>_linux_amd64.run' install \
  --master 'https://<API_DOMAIN>' --node-id '<UNIQUE_NODE_CODE>' \
  --name '<NODE_NAME>' --control-port '<CONTROL_PORT>' \
  --port-range '<PORT_MIN>-<PORT_MAX>' --public-key '<PLAN_PUBLIC_KEY_B64>'
```

命令省略凭据文件选项。看到“使用安装令牌？[y/N，默认节点密钥]”时选 **N 或直接回车**，再在隐藏提示中输入该节点专属密钥。凭据不得进入 argv、环境变量、shell 历史、宝塔任务记录、网页目录、聊天或日志。GitHub、管理员与全局 enrollment 凭据不得用于节点接入。保持 HTTPS 校验启用，禁止使用 `--insecure-skip-verify`。

`.run` 自带发布包、包摘要与 `node.sh`，安装时核对架构和嵌入包摘要，拒绝覆盖 `--package`，退出时清理临时目录。嵌入摘要只覆盖包，完整 `.run` 的独立核验须由操作者先完成。安装器无远程下载步骤。安装和验收时应确保 Agent 可访问 API。`--help` 只显示帮助。

首装会配置并启用 systemd 服务，等待 Agent 自身健康。`--no-start` 用于有意延后启动的首装，只配置并启用开机自启，随后须手工启动并完整验收。首装未就绪时，脚本尝试停止并禁用服务，写入 `/opt/22frp-node/.first-install-retry`。保存配置、身份、数据和该恢复标记，修复原因后使用**同一 `.run`、同一命令和同一节点身份**重试。恢复成功才删除标记。管理员有意停机或禁用的已安装服务在普通重跑时保留其状态，相同包的活跃服务跳过重启并检查健康。已有配置保留且忽略初始化参数，参数重传不能修改已有身份、公钥或端口配置。

## 3. 启动、状态与持久化

| 位置 | 用途 |
|---|---|
| `/opt/22frp-node/current` | 当前发布目录的软链接，发布目录按包摘要保存在 `/opt/22frp-node/releases/` |
| `/etc/22frp-node/config.toml` | 节点密钥、Plan 公钥、Dashboard 密码和端口配置，root 与服务组可读，0640 |
| `/var/lib/22frp-node` | SQLite、WAL、node.identity、frps.toml。只授权服务用户，0700 |
| `/etc/systemd/system/22frp-node.service` | 开机启动、异常重启，日志由 journald 管理 |

```bash
cd /root/node
sudo systemctl is-enabled 22frp-node
sudo systemctl status 22frp-node --no-pager
sudo bash './22frp-node_<APPROVED_AGENT_VERSION>_linux_amd64.run' status
sudo bash './22frp-node_<APPROVED_AGENT_VERSION>_linux_amd64.run' doctor
sudo bash './22frp-node_<APPROVED_AGENT_VERSION>_linux_amd64.run' logs # Ctrl+C 退出
```

`status` 须有 `frps.running`、`sync.connected` 为 true、正数 revision 与持续更新的 heartbeat。Backend 同时核对节点在线、容量、API ready、Scheduler 独立心跳/最近成功任务和 Plan listener。`doctor` 的诊断与进程启动成功仍需后续真实连通性、计量和业务验收。

## 4. 原生归档包与恢复参考

以下为已批准的替代制品和兼容当前版本维护参考。全新 amd64 接入优先完成第 1～3 节。arm64 已交叉编译打包，运行验收见 [兼容性评估](compatibility.md)。使用归档包时独立核对整个包的可信 SHA-256 后，才可解出并运行脚本，包内包含 Agent、frps、许可证和 systemd 单元。凭据提示同样选 N/Enter，固定已核对公钥并使用批准参数。

先在 root 终端确认当前目录、归档架构和摘要。

```bash
cd /root/node || exit 1
case "$(uname -m)" in
  x86_64|amd64) pkg='22frp-node_<APPROVED_AGENT_VERSION>_linux_amd64.tar.gz' ;;
  aarch64|arm64) pkg='22frp-node_<APPROVED_AGENT_VERSION>_linux_arm64.tar.gz' ;;
  *) echo '不支持该架构'; exit 1 ;;
esac
sha256sum -c "$pkg.sha256" && sha256sum "$pkg"
```

校验成功且输出摘要与独立受信渠道一致后，在同一终端执行。

```bash
tar -xzf "$pkg" node.sh && sudo bash node.sh install --package "$pkg" \
  --master 'https://<API_DOMAIN>' --node-id '<UNIQUE_NODE_CODE>' \
  --name '<NODE_NAME>' --control-port '<CONTROL_PORT>' \
  --port-range '<PORT_MIN>-<PORT_MAX>' --public-key '<PLAN_PUBLIC_KEY_B64>'
```

受控自动化可为 `--secret-file` 提供权限 0600 的临时单行专属密钥文件。安装器保留该原文件，由操作者按密钥管理要求清理。原生维护时，使用经核验的 `.run` 或 `node.sh`，按需选择 `stop`、`start` 或 `restart`。排空命令为 `sudo /opt/22frp-node/current/22frp-node drain --config /etc/22frp-node/config.toml`，恢复售卖用同一配置执行 `undrain`。

维护前先排空并确认后台停售，在维护窗口停机备份完整配置和 SQLite 目录（含 WAL、身份和履约证据），保留当前程序及摘要。只允许已确认与现有状态兼容的当前版本间程序/镜像切换，数据库保持最新。0.2.1 的未完成或争议履约先由平台管理员对账。可用 `bash node.sh update --package "$APPROVED_PACKAGE"` 指向已验证的兼容包，失败时脚本尝试切回原程序并恢复原启动状态，最终仍报告失败，须检查实际健康后处理。数据恢复应先停写、留存现场，再按 Backend 仓库 `22Frp-Backend/docs/operations.md` 完成隔离恢复和证据核对。

脚本发现旧节点配置/数据或同名单元不受管理时会停止，保留现场并转人工核查。旧节点替换与迁移另行规划。旧 `/opt/22frp`、`/var/lib/22frp` 可能同时含 Backend 数据，禁止递归删除。修改已初始化端口需停机备份、与后台同步并编辑原配置后重启。`bash node.sh uninstall` 保留配置、用户与数据。只有平台完成退役、退款和证据归档且确认专用节点目录可彻底删除后才可使用 `--purge`。

## 5. Docker 或宝塔 Docker 管理器替代参考

需要 Linux Docker Engine 和支持 `up --wait` 的 Compose v2+。使用宿主机网络，动态端口可直接绑定，Compose 不写 ports。不要同时启动原生节点、第二个同端口容器或复用同一个数据卷。容器以 UID/GID 22022 运行，根文件系统只读，日志每份 10 MB、保留 3 份。healthcheck 检查本机 frps、Dashboard、近期心跳和已同步版本。`unless-stopped` 在进程退出后重启，单纯 unhealthy 不触发 Docker 重启，便于后端暂时离线时保留隧道。

将 `deploy/`、`.dockerignore` 和匹配架构的 `dist/` 包与校验文件按原目录结构放到节点，或使用下方离线镜像。以下在 Agent 根目录执行，先填写非敏感配置，凭据文件单独准备。

```bash
cp -n deploy/.env.example deploy/.env
vi deploy/.env
# 用批准值设置 MASTER_URL、NODE_ID、NODE_NAME、CONTROL_PORT、PORT_RANGE
# PLAN_PUBLIC_KEY 填独立核对的公钥，CREDENTIAL_KIND 保持 secret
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
# 仅在已确认与当前数据库兼容时恢复先前镜像标签和配置
cp deploy/.env.previous deploy/.env
bash deploy/docker.sh
"${dc[@]}" exec node 22frp-node undrain --config /var/lib/22frp/config.toml
# 卸载容器，保留数据
"${dc[@]}" down
```

备份命令按默认卷名和镜像编写，请跟随实际设置调整。项目和卷可用 `COMPOSE_PROJECT_NAME`、`NODE_VOLUME` 指定；首次安装后保持两者不变。离线升级先 docker load 新标签，再运行无 `--build` 的脚本。升级失败时脚本尝试用实际旧镜像 ID 生成的回滚标签恢复，并以失败状态退出；即使恢复成功，也应将 `.env` 的 `NODE_IMAGE` 改回旧标签或脚本报告的回滚标签，避免下次再次切到故障版本。禁止无备份使用 `down -v` 或删除卷。需要调整已初始化的配置时先停机备份，再在受控环境编辑卷内文件并保持 22022:22022、0600，勿输出配置到日志。

## 6. 验收门禁与排错

按 Backend 仓库 `22Frp-Backend/docs/single-host-quickstart.md` 第 7～8 节执行真实 `frpc` 与业务闭环和两个上线门禁。隔离/新环境使用批准的测试账号与合成数据，fixture 与 frpc 在同一主机的 A/B 终端，独立外部客户端 C 访问节点公网端口。逐项保存规则发布、真实连接、累计流量 receipt、Backend 小时桶/账本、idempotency 以及自愿取消后保留期和真实释放证据。批准的 UDP 单独验证。服务状态、规则发布、连通性与计量分别取证。

“跑通”须具备该快速开始要求的完整隔离环境证据。“可上线”仍需负责人签署目标环境 TLS/续签、DNS、公网 ingress、firewall/NAT、节点与 Backend 完整备份和隔离恢复、RPO/RTO、回滚演练、告警送达与值守、真实消息渠道、容量并发和业务财务/履约门禁。本页与历史本地/WSL 测试记录提供参考，目标生产 systemd、TLS、公网入口、恢复和上述配套门禁保持待验证，见 [历史验证记录](compatibility.md#历史验收记录)。

| 现象 | 排查步骤 |
|---|---|
| 首次上线 | 观察日志中注册、Plan 已应用，status 中 frps.running、sync.connected 为 true，revision 正数，last_heartbeat 持续更新，后端在线且容量正确，再执行真实隧道与业务验收 |
| 403 / 404 | 核对 API 根地址、节点是否预登记及唯一代号，使用对应节点专属密钥 |
| 401 | 核对节点密钥、是否重复入网或另一个进程使用相同身份。会话过期会自动重新注册。切勿在命令行打印密钥 |
| 409 | 查看失败接口。heartbeat 核对控制端口和端口池上下界，register 核对恢复冻结。traffic 核对重复批次摘要。先保存现场，禁止删除数据库绕过冻结 |
| Plan 验签失败或 502 | 核对公钥、系统时间、代理域名和请求路径，禁用响应改写与缓存，延长超时 |
| 隧道分配失败或一直 deleting | 查看 `ss -lntup`，检查监听占用、TCP/UDP、客户端 TLS 与 tcpMux、云安全组。释放必须等待旧监听退出。可在本机执行 `curl -fsS http://127.0.0.1:7600/tunnels` |
| 流量暂未更新 | 采样默认 30 秒，上报 60 秒。查 `curl -fsS 'http://127.0.0.1:7600/traffic?hours=24'`、磁盘空间和批次错误。不要手工删除游标、队列或小时桶 |
| 容器无法读凭据 | 确认使用 Linux 本地文件系统、目录允许 GID 22022 遍历、文件 UID 22022 可读。启用 SELinux 时按本机策略给绑定目录配置私有容器标签 |
| 恢复 | 停写并备份完整目录，核对节点代号、Plan 公钥、实例、兼容版本、履约和流水。后端管理员按 Backend 仓库 `22Frp-Backend/docs/operations.md` 执行隔离恢复检查。缺少 node.db、node.identity 或残留 .init 文件时先查清原因 |

排空只停售，正式下线应通过平台退役流程。节点协议用于字段参考，接入步骤以本页及 Backend 快速开始为准。协议字段和验证边界见 [协议](node-protocol.md) 与 [评估报告](compatibility.md)。
