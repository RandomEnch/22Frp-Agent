# 22Frp Python 后端与 Go Agent 兼容性评估

适用版本：Agent 0.2.1、frps 0.61.0-22frp2（**三份补丁均已应用**），后端当前工作树。本次修改无新增数据库迁移。以路由、服务和测试为准，历史 Python Agent 不作为上线契约。安装步骤见[节点管理员手册](deployment.md)，字段定义见[节点协议](node-protocol.md)。

## 架构和数据流

```text
管理端创建节点 / 用户下单、续期、升降配、停止
    → FastAPI / PostgreSQL：节点身份、订单、资金流水、端口预留、Plan revision
    → Scheduler：续期、超时履约、离线判定、过期与后续收敛
    → Agent 主动出站 HTTPS：入网（可选）→ 注册 → 心跳 → 长轮询全量签名 Plan
    → SQLite：实例、已应用版本、预留端口、履约证据、outbox、计量游标与小时桶
    → frps + 本机鉴权插件：校验 Login、NewProxy、Ping；绑定 TCP/UDP 实际端口
    → Agent：回报对账结果、从 Dashboard 采样、幂等补报小时累计值
    → 后端：校验当前实例/履约 ID/修订号，维护实际状态、结算和审计
```

## 对照表

代码位置：下表 `后` 为同级 `22Frp-Backend/`，`节` 为 `Agent/`。结论指本次适配后；“保留”表示原实现已经满足当前业务契约，不代表所有生产边界已实测。

| 项目 | 结论 | 代码位置、差异、影响与处理 |
|---|---|---|
| 入网、认证、密钥 | 兼容 | 后 `app/api/node/router.py`、`app/services/node/session.py`、`app/cli.py`；节 `cmd/22frp-node/main.go`、`internal/enroll/client.go`。平台先建节点；可用节点密钥直注册，或 `POST /v1/node/enroll` 换密钥。平台安装令牌不是单节点凭据，重复入网会轮换密钥；已配置实例不得重复入网。计划公钥可走 `/.well-known/plan-key` 或独立固定。保存配置与数据，不只备份密钥。 |
| 方法、请求头和会话 | 兼容 | 后 `app/api/node/router.py`；节 `internal/sync/client.go`。注册 Bearer 节点密钥，其余接口用会话令牌，Agent 带 `X-Node-ID`；除 Plan 用 GET，其余控制接口用 POST JSON。401 触发续注册，403/404 多见于入网开关/节点不存在，409 表示配置、恢复或批次冲突，422 表示当前不能接受该流量批次。错误不应按成功消费。 |
| 版本和能力 | 部分兼容 | 后注册要求 `port_preference_v1`、`port_release_ack`、`fulfillment_v1`、`capacity_v1`、`service_delivery_v1`；节注册声明全部并上报实际 frps 版本、`boot_id`、`instance_id`、`durable_revision`。新 Agent 可与未返回 `traffic_max_rows` 的兼容后端通信（默认 250）；协议不负责自动升级或兼容缺能力的旧 Python 节点。旧 Agent 不跟随新批次上限；滚动升级期间该上限保持至少 250。 |
| Plan 签名、版本与全量同步 | 兼容 | 后 `app/services/node/plan_builder.py`、`plan_signer.py`、`app/models/node.py`；节 `internal/plan/plan.go`、`internal/sync/client.go`。Ed25519 签原始响应体，`X-Plan-Signature`，200 全量或 304；已应用版本持久化，拒绝错误签名、节点代号和旧版本。反代不得重写/缓存快照；禁止通过删库绕过后端恢复冻结。 |
| 创建、续期、改带宽 | 部分兼容 | 后 `app/services/tunnel/fulfillment.py`、`billing_service.py`、`delivery.py`、`app/services/node/report_handler.py`；节 `internal/reconcile/reconcile.go`、`internal/plugin/plugin.go`。单隧道单 TCP 或 UDP 端口。创建/升级证明的是规则可用，不是用户服务已连通；已有代理在 Ping 被拒后重新连接并应用新带宽。降配退款与实际代理切换不是原子事务，本次不改变计费契约。 |
| 暂停、恢复 | 部分兼容 | 后 `app/services/tunnel/lifecycle.py`、`app/services/node/plan_builder.py`；节 `internal/reconcile/reconcile.go`、`internal/plugin/plugin.go`。退订、封禁、过期会撤销规则，后续恢复以平台明确允许的业务状态和新 Plan 为准；当前协议没有独立暂停/恢复指令，不用排空或停进程替代有账务语义的操作。 |
| 释放、复用、过期 | 兼容 | 后 `app/services/tunnel/reservations.py`、`app/services/node/plan_builder.py`、`report_handler.py`；节 `internal/alloc/alloc.go`、`internal/reconcile/reconcile.go`。删除先撤销规则，真实监听仍在则仅报 `deleting`。同协议的端口耗尽若可能只是等待释放，推迟新单回执、不消费订单重试；心跳推进后续快照，真实退出后报 `deleted` 并复用。过期规则不继续接收新连接；已建代理退出依赖控制连接心跳或断连。 |
| 容量、端口池、排空 | 兼容 | 后 `app/services/node/admission.py`、`app/api/node/router.py`，节 `internal/config/config.go`、`internal/alloc/alloc.go`。登记范围可包含本机实际池，控制端口必须一致；心跳报告边界和容量；可售容量与执行上限分开，排空和容量下调不删除已有隧道。TCP/UDP 按各自协议 bind 探测；实际可用性仍受系统和外部进程影响。 |
| 流量采样与精度 | 部分兼容 | 节 `internal/frps/dashboard.go`、`internal/traffic/traffic.go`、`internal/store/traffic_delivery.go`、`third_party/frp/patches/`。TCP 计目的端实际成功写入的字节，统计项销毁重建用代号识别，常规代理重连不复记历史值；游标和小时桶一起提交。计量按 UTC 采样时点归桶；硬杀或掉电时未采样的尾数无法重建，不是逐包或端到端收包证明。 |
| 流量补报、回执、审计 | 兼容 | 后 `app/api/node/router.py`、`app/services/traffic/service.py`；节 `internal/sync/client.go`、`internal/store/traffic_delivery.go`。注册协商上限，累计桶取逐列最大值，批次及摘要重复自洽。明显超前的新批次不确认，Agent 拆分并先发送正常桶，保留未来桶待服务端时间追上。归属缺口作为永久 `ignored` 需人工审计；TopN 先按 rx+tx 排序再截断。 |
| 心跳、指标、离线恢复 | 兼容 | 后 `app/api/node/router.py`、`app/services/node/monitor_service.py`、`app/tasks/`；节 `internal/metrics/`、`internal/sync/client.go`、`internal/app/app.go`。本机 frps 就绪后注册/心跳，后端维护节点在线、排空和容量。API 临时不可达时保持未过期的本地规则，恢复后补传，不按一次失败迁移订单。 |
| frps 配置、插件、补丁 | 兼容 | 节 `internal/frps/`、`internal/plugin/`、`deploy/build-frps.sh`、`Makefile`。公网控制端口强制 TLS；Dashboard、插件、管理接口默认回环；两端 `tcpMux=false` 保持应用层 Ping。固定上游摘要、隔离复制、依次应用聚合限速、负载统计、统计代号与 TCP 写入计数补丁；不得只凭 `frps -v` 替代对包来源和校验和的验证。 |
| 并发、幂等、崩溃与恢复 | 部分兼容 | 后 `app/api/node/router.py`、`app/services/node/report_handler.py`；节 `internal/store/`、`internal/reconcile/`。会话绑定实例和启动代号，结果按 revision/实例/业务 ID 幂等，Plan revision 和 outbox 一并提交。首开阶段未知与从未生效区分；本地恢复等待 frps 就绪。即使正常重启也应保留完整数据目录；失去实例、回滚数据库、网络分区或断电需要人工复核。禁止多个实例共用节点身份。 |
| 运维与平台范围 | 部分兼容 | 节 `deploy/node.sh`、`deploy/22frp-node.service`、`deploy/Dockerfile`、`deploy/compose.yaml`、`deploy/docker.sh`。原生和容器均使用带补丁包、专用非 root 运行身份、持久配置及 SQLite；升级不重新入网。Docker 使用宿主网络和固定数据卷。宝塔 UI、公网、原生真实系统服务及 arm64 运行不等同于脚本、镜像和交叉编译验收。 |

## 发布与回滚边界

- 建议先部署兼容后端，再滚动更新 Agent。升级前停售、备份配置与全量 SQLite 目录，升级后核对实例不变、控制面同步和一条真实业务隧道。
- 回滚只换程序或镜像，**不回滚数据库**。0.2.1 的不确定首开证据不能由更旧程序可靠解释，若仍有未完成或争议履约，先停机保留现场，由平台管理员对账后决策。不要把 `up` 或 `systemctl restart` 返回成功等同于业务健康。
- 计费触点仍以平台协议定义的规则发布为准。如果产品要保证升降配按端到端生效时刻结算，需要独立设计 frps 生效证据、退款补偿与客户端断线策略，本次未改动资金语义。
- 首开与交付证据合并提交，失败回退内存规则；内存和磁盘不能同事务提交，故障窗口内规则可能短暂可见。此时缺少证据不等于从未使用，继续按协议保守处理，不自动全退。

## 验收记录

| 检查 | 结果 |
|---|---|
| 后端 `uv run --frozen ruff check` | 通过。 |
| 后端 `uv run --frozen python -m pytest tests -m "not integration"` | Windows/SQLite 最终运行：489 通过、134 跳过、5 个集成用例未选。WSL Linux、隔离 PostgreSQL 16 回归：621 通过、2 跳过（增加独立 Compose 集成用例前，4 个集成用例未选）。 |
| `go test ./...`、`go vet ./...` | Windows 和 WSL Linux amd64 通过。Windows `go test -race ./...` 也通过；WSL 未装 C 编译器，未运行 Linux 竞态检查。 |
| `make build frp-test-bins`、`make package` | Go 1.26.0、WSL Linux amd64 通过；frps 补丁相关上游测试通过，两种架构 ELF 和归档 SHA-256 已核对；arm64 未执行二进制或构建/运行镜像。 |
| 真实 TCP/UDP | amd64，使用发布构建对应的 frps/frpc，Go `TestEndToEndTunnel` 的 TCP、UDP 均通过，各方向实测 16 字节。 |
| Python 后端 ↔ Agent ↔ frps/frpc | amd64、回环、临时 SQLite。入网、注册、心跳、创建、后端离线/恢复、更新、重启保持身份、转发与累计对账、删除释放及单端口复用均通过。测试用明文回环，**未验证生产 TLS、反代、公网和防火墙**。 |
| 原生安装脚本 | `bash -n` 通过；一次性容器模拟 systemd，覆盖同包重装、原服务启停、单元切换失败回退、停机/禁用状态保留、同包启动失败和卸载保留数据。未运行真实 systemd 安装、开机自启或宝塔界面。 |
| Docker / Compose | `bash -n` 与 `docker compose config -q` 通过。amd64 镜像实际构建并在本地 Docker Engine 验证首次入网、凭据副本清理、重复运行、强制重建及更换镜像升级不丢身份。失败回滚和并发拒绝由模拟测试覆盖，未注入真实容器升级失败。未发布镜像。 |

复现真实转发测试时，将 `FRPS_BIN`、`FRPC_BIN` 分别指向 `make frp-test-bins` 产出的相应架构可执行文件。后端 `tests/test_agent_live.py` 需 `FRP_TEST_BIN_DIR` 指向含 `22frp-node`、`frps`、`frpc` 的目录；Compose 子测试另需 `FRP_TEST_DOCKER_IMAGE` 为已构建的本地镜像，使用 Linux root 和空闲的本机 7400/7500/7600 端口，仅在隔离环境运行。

## 本次涉及文件

| 范围 | 文件 |
|---|---|
| 后端实现 | `app/api/node/router.py`、`app/services/traffic/service.py` |
| 后端测试 | `tests/test_node_http.py`、`tests/test_monitor.py`、`tests/test_agent_live.py` |
| Agent 运行时及持久化 | `internal/app/app.go`、`internal/reconcile/reconcile.go`、`internal/store/fulfillment.go`、`internal/store/delivery.go`、`internal/sync/client.go`、`internal/frps/dashboard.go`、`internal/traffic/traffic.go`、`internal/version/version.go` |
| Agent 回归测试 | `internal/app/activation_startup_test.go`、`internal/reconcile/activation_publication_test.go`、`internal/reconcile/activation_staging_test.go`、`internal/reconcile/fulfillment_test.go`、`internal/reconcile/reconcile_test.go`、`internal/sync/traffic_delivery_test.go`、`internal/traffic/traffic_test.go` |
| frps 构建与补丁 | `Makefile`、`deploy/build-frps.sh`、`third_party/frp/patches/0003-counter-generation-and-tcp-writes.patch` |
| 部署与测试 | `deploy/node.sh`、`deploy/docker.sh`、`deploy/entrypoint.sh`、`deploy/.env.example`、`deploy/compose.yaml`、`deploy/Dockerfile`、`deploy/tests/native-smoke.sh`、`deploy/tests/docker-deploy.test.sh`。复用现有 `deploy/22frp-node.service`。 |
| 说明与产物 | `docs/compatibility.md`、`docs/node-protocol.md`、`docs/deployment.md`，`dist/` 下两份 0.2.1 Linux 发布包及 SHA-256 文件。 |
