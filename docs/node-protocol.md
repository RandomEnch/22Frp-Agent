# 22Frp 节点端 · 后端对接文档（v1）

注册新增必填 durable_revision，来自 SQLite 已提交的 plan_revision，首次为空时为 0。端口池变化时可将拉取版本重置为 0，但仍必须提交独立的磁盘版本。收到恢复冻结 409 时保持现场，先核对后端与节点副本、密钥和流水增量，再由管理员恢复。禁止清空本地证据重试。

> 适用代码：`22frp-node` 0.2.1 与当前 Python 后端。安装与验收见 [部署手册](deployment.md) 和 [兼容性评估](compatibility.md)。
> 读者：后端（控制面）开发者、启动器开发者、节点运维。
> 相关实现：`internal/sync`（通信）、`internal/plan`（期望状态与验签）、`internal/plugin`（frp 鉴权）、`internal/reconcile`（对账）。

---

## C2 首次开通与释放证据

- 注册时在 `capabilities` 声明 `fulfillment_v1`、`port_release_ack`，同时发送持久化的 `instance_id`。进程重启保留该值，重建本地数据库会产生新值。它和每次启动的 `boot_id` 用途不同。
- Plan 的 `upsert` 和显式 `delete` 可带 `fulfillment_id`。已失败项在 `retry_after` 指定的 Unix 秒之前跳过，避免其他隧道变动触发提前重试。没有分配过端口的订单也必须回应显式删除。
- 每条结果带 `instance_id`，有履约标识时原样回传。明确有历史的结果带 `ever_activated=true` 与 `first_activated_at`（Unix 秒），确认从未开通时显式返回 false。证据不完整时省略该字段。缺字段不能按 false 处理。
- `error_code` 可为 `PORT_POOL_EXHAUSTED`、`INVALID_CONFIG` 或 `TEMPORARY_ERROR`。前两项首开直接停止，临时错误的退避由后端控制。节点不会直接修改余额。
- 本地 SQLite 使用 WAL 与 synchronous=FULL。先持久化配置和首开待发布标记，再发布规则，同一次发布的首次激活和交付证据一起提交；窗口内的崩溃不得凭标记猜测首开已发生或从未发生。证据写入失败会恢复上一规则快照，但内存与 SQLite 不能做同一事务；失败前短时间内插件可能已看到新规则。重启仅在本地 frps 已就绪且重新发布未过期规则后确认待发布项。删除保留首次记录。后端仅在匹配订单、原实例和删除版本且收到 `deleted` 与明确的未开通证据时自动全退。
- 不要在业务运行中恢复旧节点数据库。注册可检测已确认版本不符，但同版本备份也可能丢失后续证据和流量，应停写并人工核对。

## 1. 设计要点

1. **节点主动外连**：后端不直连节点。节点上只保留三个回环监听（frps、插件、本地管理），公网只暴露一个 frp 控制端口和端口池。
2. **期望状态 + 对账**：后端下发的是「节点应该有哪些隧道」的全量快照（带版本号），节点负责把它变成现实，并回报实际结果。后端不需要实现"创建成功/失败"的同步 RPC。
3. **端口分配权威在节点**：只有节点知道本机哪些端口被 sshd/nginx/其它进程占用。后端下发的是"要几个端口"，节点分配后回报具体端口号，后端落库展示。
4. **节点不认识用户**：Plan 里只有 `tunnel_id`，不含账号、邮箱、套餐名等任何用户资料，便于第三方节点托管。
5. **Plan 必须签名**：节点用内置 Ed25519 公钥验签，验签失败直接丢弃并记事件，不降级执行。

```
   ┌────────── 后端 ──────────┐
   │ 用户/套餐/隧道/端口池/账单 │
   └───▲──────────────┬───────┘
       │              │ (1) Plan（全量快照，Ed25519 签名）
       │ (3) 心跳/上报 │
       │              ▼
┌──────┴───────────────────────────────────┐
│ 22frp-node                               │
│  sync ── reconcile ── rules(内存)        │
│         │              │                 │
│         ▼              ▼                 │
│      SQLite        frps (v0.61.x)        │
│  端口/隧道/流量       ▲ 插件回调鉴权      │
└───────────────────────┼──────────────────┘
                        │ (2) frpc 连接
                  用户启动器（后端下发配置）
```

---

## 2. 传输与安全

| 项 | 约定 |
|---|---|
| 传输协议 | HTTPS；`master.url` 必须是 `https://`。明文调试需显式 `master.insecure_skip_verify = true` |
| 注册凭据 | `master.secret`（≥16 字符）；原生 `/etc/22frp-node/config.toml` 为 root:22frp-node 0640；容器 `/var/lib/22frp/config.toml` 为 22022:22022 0600。安装推荐 `--secret-file` 或 `--enroll-token-file` |
| 会话 | `register` 换取 `session_token` + `ttl_seconds`；节点在会话过期后自动重新注册 |
| Plan 签名 | 后端用 Ed25519 私钥对 **HTTP 响应体的原始字节** 签名，放在响应头 `X-Plan-Signature`（base64） |
| 节点公钥 | 节点配置的 `master.public_key`（RFC 4648 base64，解码后 32 字节） |
| 隧道令牌 | 后端生成高熵随机串；Plan 里**只放 `token_sha256`**（hex），原文只发给用户启动器 |
| 请求身份 | `/enroll` 用安装令牌，`/register` 用节点密钥；运行时接口用 `Authorization: Bearer <session_token>` + `X-Node-ID` |
| 未实现 | mTLS 双向认证、report 请求签名、时间戳防重放、节点证书轮换 |

> **签名注意**：节点校验的是它收到的**原始字节**。后端必须"先序列化 → 对这份字节签名 → 原样写出"，禁止签名后重新序列化（字段顺序/空格变化都会导致验签失败）。

---

## 3. 接口总览

| 方法 | 路径 | 用途 | 鉴权 | 频率 |
|---|---|---|---|---|
| POST | `/v1/node/enroll` | 安装时用安装令牌换取节点密钥（轮换 secret_hash） | 安装令牌（`NODE_ENROLL_TOKEN`） | 仅安装时 |
| POST | `/v1/node/register` | 注册并获取会话 | node_secret | 启动时 / 会话过期 |
| GET | `/v1/node/plan?revision=N` | 拉取期望状态（长轮询） | session | 持续 |
| POST | `/v1/node/heartbeat` | 心跳 + 机器指标 | session | 20s |
| POST | `/v1/node/report` | 上报对账结果 | session | 有结果时 |
| POST | `/v1/node/traffic` | 上报小时级流量 | session | 60s |

### 3.0 入网（安装时签发密钥）

安装脚本可使用文件中的安装令牌换取节点密钥；公钥从 `GET /.well-known/plan-key` 自动获取，也可通过可信渠道预先指定。入网只会轮换**已在后台登记**的节点密钥，不会创建新节点；旧密钥及既有会话失效。安装令牌是平台级权限，请勿交给普通租户。

```http
POST /v1/node/enroll
Authorization: Bearer <enroll_token>
Content-Type: application/json

{"node_id": "us2"}
```

```json
{
  "node": "us2",
  "node_secret": "…",
  "algorithm": "ed25519",
  "plan_public_key": "…"
}
```

错误：未配置安装令牌 403；令牌错误 401；节点未登记 404；缺 `node_id` 400。

### 3.1 注册

```http
POST /v1/node/register
Authorization: Bearer <node_secret>
Content-Type: application/json
X-Node-ID: us2
```

```json
{
  "node_id": "us2",
  "name": "美国",
  "version": "0.2.1",
  "instance_id": "a1b2c3d4",
  "capabilities": ["port_preference_v1", "port_release_ack", "fulfillment_v1", "capacity_v1", "service_delivery_v1"],
  "plan_revision": 0,
  "durable_revision": 0,
  "frp_version": "v0.61.0-22frp2",
  "boot_id": "MTc5NDY0NzA0NjIzNDU2Nzg5MA",
  "started_at": 1794647046
}
```

```json
{
  "session_token": "opaque-token",
  "ttl_seconds": 900,
  "plan_revision": 1842,
  "traffic_max_rows": 2000
}
```

- `boot_id` 是节点本次启动的随机标识，可用于识别"重启"与"重连"。
- 注册请求的 `plan_revision` 表示本地已应用版本。首次接入、重建本地数据库或需要恢复时发送 0，重新拉取全量计划。缺少以上任一能力、持久实例 ID 或进程启动 ID 将拒绝注册。会话绑定两项 ID，同一进程续期不刷新心跳。重启或替换实例必须重新心跳。旧节点须停写核对后重新部署并迁移存量。
- 心跳必须包含整数 capacity（0～1000000）和本地配置 control_port。0 表示停止新增。无效容量返回 400，不刷新心跳。控制端口不符返回 409 并停售。旧实例会话返回 401。
- service_delivery_v1 是必需的独立变更能力，缺少时拒绝注册及销售。Plan 的 change_id 对应一次变更，与原 fulfillment_id 分开。规则发布成功后持久化 first_applied_at（Unix 秒），重试沿用首次证据。只有配置落库不算交付，缺少证据不得解释为从未应用。
- 发布之前持久化变更意图，删除确认时仅在本实例既无发布意图也无生效证据时返回 never_applied=true。崩溃留下的意图、历史实例缺证和相互矛盾的回执均需人工核对。回滚配置使用独立 change_id，禁止沿用升级证据。
- 响应中的 `plan_revision` 目前节点**不采用**（以本地已应用版本为准），保留给将来做快进。
- `ttl_seconds` 是可配置会话时长；`traffic_max_rows` 是每批小时桶上限，旧后端可不返回（节点退回 250）。
- 返回非 2xx → 节点按 1s→30s 退避重试。

### 3.2 拉取期望状态（长轮询）

```http
GET /v1/node/plan?revision=1842
Authorization: Bearer <session_token>
X-Node-ID: us2
```

- 后端默认等待 20s；无变更返回 `304`（无 body）。
- 有变更返回 `200` + body + 响应头 `X-Plan-Signature`。
- `401` → 节点清空会话，立即重新注册。
- 节点接受的客户端超时为 `poll_timeout + 15s`（默认 40s），后端超过 40s 不响应会被节点取消。
- **只应用 `revision` 更大的快照**；相同或更小直接忽略（天然幂等）。

### 3.3 心跳

```http
POST /v1/node/heartbeat
Authorization: Bearer <session_token>
X-Node-ID: us2
```

```json
{
  "node_id": "us2",
  "plan_revision": 1842,
  "active_tunnels": 37,
  "capacity": 100,
  "min_port": 55000,
  "max_port": 55099,
  "control_port": 7000,
  "pending_releases": false,
  "drained": false,
  "at": 1794647046,
  "metrics": {
    "cpu_percent": 12.5,
    "mem_used_bytes": 14776500224,
    "mem_total_bytes": 51166117888,
    "mem_percent": 28.9,
    "load1": 0.42,
    "net_rx_bps": 104857600,
    "net_tx_bps": 52428800,
    "nic_speed_mbps": 1000,
    "ts": 1794647046
  }
}
```

- `net_*_bps` 是**字节/秒**（不是 bit/s），来自网卡累计计数差分。
- `nic_speed_mbps` 为网卡标称速率（读 `/sys/class/net/<if>/speed`），读不到则为 0。
- 后端必须回 `{"ok":true}`。端口池可为已登记范围的子集；控制端口必须一致。地址资源由本机操作系统与后端预留对账共同约束。

### 3.4 上报对账结果

```http
POST /v1/node/report
Authorization: Bearer <session_token>
```

```json
{
  "node_id": "us2",
  "plan_revision": 1842,
  "at": 1794647046,
  "results": [
    { "tunnel_id": "t_8f3a", "instance_id": "a1b2c3d4", "state": "active", "ports": [55012] },
    { "tunnel_id": "t_9c1b", "instance_id": "a1b2c3d4", "state": "deleting" }
  ]
}
```

- `state` ∈ `active` / `failed` / `deleting` / `deleted`。
- C1 节点注册时同时声明 `port_preference_v1` 和 `port_release_ack`。先复用有效分配，再满足全批可用偏好，最后对未满足偏好与自动订单按协议随机抽取端口。已分配订单恢复时，Plan 以现有预留为首选，用户原偏好保留在后端。
- 有待确认释放记录时，Plan 携带 `{"tunnel_id":"t_8f3a","action":"delete"}`。停用规则后若旧监听仍忙，报告 `deleting` 并在心跳中带上 `pending_releases=true`。后端仅在节点已应用当前版本时递增版本，触发重试。确认释放后返回 `deleted`，即使本地记录已不存在也应确认。后端只接受对应节点、隧道和有效版本的回执。
- 省略隧道仍触发本地清理。计划版本、待重试标记和上报结果在同一 SQLite 事务中持久化。
- `ports` 由节点实际分配，当前每条隧道恰好一个（按协议）。同协议旧监听待释放造成耗尽时，推迟新订单回执；不报 `failed`，也不消耗履约重试次数。
- 结果先写本地 `outbox` 再发送，只有 `{"ok":true}` 才确认；失败退避，进程重启后继续补报。

### 3.5 上报流量

```http
POST /v1/node/traffic
Authorization: Bearer <session_token>
```

```json
{
  "node_id": "us2",
  "plan_revision": 1842,
  "batch_id": "<64 hex SHA-256>",
  "at": 1794647046,
  "traffic": [
    { "tunnel_id": "t_8f3a", "hour": 1794643200, "rx_bytes": 1048576, "tx_bytes": 2097152 }
  ]
}
```

- `hour` 是 **UTC 整点**的 Unix 秒。
- 数值是**绝对值**（该小时累计），后端按 `(tunnel_id, hour)` 分方向取最大值，不能累加上报值。`rx_bytes` 为公网到 frpc，`tx_bytes` 为 frpc 到公网。
- 每 60 秒从最早未确认的小时桶发送，每批至多 `min(250, traffic_max_rows)`、每轮最多 16 批。`batch_id` 为本批序列化数组的 SHA-256。响应 `batch_id` 和 `acknowledged` 必须与请求一致；`handled` 是实际入账桶数，`ignored` 是服务端登记的缺口数。批次 ID 相同而内容不同返回 409。
- 超前服务器时间一小时的桶使新批次返回 422，**不建立回执**。Agent 遇 422 缩小批次，先补传较早可确认的小时桶。已产生的未来桶保留原时间，服务器时间追上后补传，不自动篡改历史桶；校时可避免继续产生异常桶。已有回执保持原样，历史缺口仍需人工核查。确认只推进本次快照的累计量，重启补传。影子账单有缺口时不结算。
- frps 采样周期 30s。配套补丁按 payload 统计，TCP 按目的端成功写入字节计，UDP 排除工作连接的 base64 外壳；统计对象被清理再重建有独立代号。字节按采样时间归桶，不是逐包归桶；崩溃前未采样部分不可重建。

---

## 4. Plan 数据结构

```json
{
  "node_id": "us2",
  "revision": 1842,
  "etag": "",
  "issued_at": 1794647046,
  "expires_at": 0,
  "policy": {
    "admission_capacity": 800,
    "max_tunnels": 800,
    "limit_mode": "split"
  },
  "tunnels": [
    {
      "tunnel_id": "t_8f3a",
      "number": "t_8f3a",
      "action": "upsert",
      "proto": "tcp",
      "band_mbps": 20,
      "ports": 1,
      "prefer_port": 55000,
      "token_sha256": "9f2c1b...64 个 hex 字符",
      "expire_at": 1795232646,
      "limit_mode": "split"
    },
    { "tunnel_id": "t_old", "action": "delete" }
  ]
}
```

### 4.1 顶层字段

| 字段 | 类型 | 必填 | 说明 |
|---|---|---|---|
| `node_id` | string | 是 | 必须与注册时一致，否则节点拒绝整份 Plan |
| `revision` | int64 | 是 | 单调递增；节点只接受更大的值 |
| `etag` | string | 否 | 内容哈希，保留字段；节点当前不校验 |
| `issued_at` | int64 | 是 | 签发时间（Unix 秒） |
| `expires_at` | int64 | 否 | 保留字段；节点当前只做"不得早于 issued_at"的校验 |
| `policy.admission_capacity` | int | 是 | 可售容量，0～1000000。超额停售，保留存量 |
| `policy.max_tunnels` | int | 是 | 签名执行上限，必须等于可售容量与快照 upsert 数两者中的较大值，删除不计数 |
| `policy.limit_mode` | string | 否 | 默认限速模式，见 §4.3 |
| `tunnels` | array | 是 | **全量快照** |

> **全量语义**：`tunnels` 是节点的完整期望集合。任何本地存在但未出现在列表中的隧道都会被删除（释放端口）。后端必须每次发全量，不能发增量。

### 4.2 隧道字段

| 字段 | 类型 | 必填 | 说明 |
|---|---|---|---|
| `tunnel_id` | string | 是 | `^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$`，**不允许点号**（见 §7 说明） |
| `number` | string | 否 | 展示用编号，节点只透传 |
| `action` | string | 是 | `upsert` 或 `delete` |
| `proto` | string | upsert 必填 | 只支持 `tcp` / `udp`（节点不接管 80/443，不支持 http/https 类型） |
| `band_mbps` | int | 否 | 隧道带宽（Mbps），0 = 不限速 |
| `ports` | int | upsert 必填 | 目前必须为 1；内部可分配多端口不等于协议支持 |
| `prefer_port` | int | 否 | 期望起始端口，节点尽量满足；被占用则自动换 |
| `token_sha256` | string | upsert 必填 | 隧道令牌的 SHA-256（hex，64 字符） |
| `expire_at` | int64 | 否 | 过期时间（Unix 秒），0 = 不过期 |
| `limit_mode` | string | 否 | 覆盖 `policy.limit_mode` |

### 4.3 限速模式

后端默认 `split`，接受 `split`、`tunnel`、`full`。当前 Plan 单隧道只有一个端口，因此有效代理使用 `band_mbps` 配额。发行包使用 `0.61.0-22frp2`，共享 limiter 按 frp `user` 建模，并包括 payload 计量、统计代号和 TCP 目的端写入补丁。不能据此恢复多端口销售或假定可热更新运行中的代理。

---

## 5. 节点对 Plan 的处理

1. **验签** → **反序列化** → **校验**（`node_id`、`revision`、字段白名单）。
2. **先删**：缺席或显式删除 → 撤销规则 → 检测旧监听 → 释放预留。保留小时桶及该 frps 实例的流量游标，以补采最后一段流量。
3. **再建**：
   - 端口数量未变 → 复用已分配端口（幂等）。
   - 端口数量变化 → 释放旧端口后重新分配。
   - 分配流程：查预留表 → 真实 `bind()` 探测 → 事务写入预留表；找不到连续端口则返回 `failed` 并带原因。
4. **重建内存规则表**（插件用），随后 `frpc` 才能登录。
5. 结果写入 `outbox`，异步上报。

状态机：`pending`（刚写入）→ `active` / `failed`。`failed` 会带上 `last_error`，后端应据此换端口或迁移节点。

---

## 6. 用户启动器（frpc）配置契约

后端给用户下发的是下面这份配置；**节点会覆盖其中的限速项**，其余字段请按约定填写。

```toml
serverAddr = "us2.example.com"
serverPort = 7000
user = "t_8f3a"
transport.tls.enable = true
transport.tcpMux = false
metadatas.token = "<token 原文>"

[[proxies]]
name = "t_8f3a-55012"
type = "tcp"
localIP = "127.0.0.1"
localPort = 22
remotePort = 55012
```

| 字段 | 约束 | 说明 |
|---|---|---|
| `user` | 必须等于 `tunnel_id` | 节点插件的鉴权键；frps 会用它给代理名前缀 |
| `metadatas.token` | 令牌原文 | 节点比对 `sha256(token)` 与 Plan 里的 `token_sha256` |
| `transport.tls.enable` | `true` | 节点 frps 强制 TLS，不加密会被拒绝 |
| `transport.tcpMux` | **必须 `false`** | 节点 frps 配了 `tcpMux = false`；frp 不做 mux 协商，两端必须一致，否则握手失败 |
| `proxies[].name` | 约定 `<tunnel_id>-<port>` | 节点用它做流量归属兜底（frps 实际名字是 `<user>.<name>`） |
| `proxies[].type` | `tcp` / `udp` | 必须等于 Plan 的 `proto` |
| `proxies[].remotePort` | 属于节点分配的端口块 | 不在块内会被插件拒绝 |
| `bandwidthLimit` | 留空即可 | 节点会把服务端限速改写进 `NewProxy` 响应 |

> `tcpMux = false` 是刻意的：开启 mux 后 frpc 不再发送应用层心跳，节点就无法在隧道停用/过期后把客户端踢下线。

---

## 7. 生命周期时序

### 7.1 创建

```
后端                          节点                         frps
 │ 生成 tunnel_id + token      │                            │
 │ token_sha256 写进 Plan      │                            │
 │ revision++                  │                            │
 │ ── GET /plan (200+签名) ──> │ 验签 → 分配端口 → active    │
 │ <─ POST /report(results) ── │                            │
 │ 落库 ports，下发启动器配置   │                            │
 │                             │ <──── frpc Login(metas) ───│
 │                             │ 插件校验 → 允许             │
 │                             │ <──── NewProxy(port) ──────│
 │                             │ 校验端口/协议/改写限速 → 允许│
```

### 7.2 修改带宽

- 改 `band_mbps` → `revision++` → 重新下发 Plan。
- 节点只更新规则；**已建立的代理在客户端重连后才会应用新限速**（frp 在创建 proxy 时固定 limiter）。
- 补丁的共享限速器在创建代理时配置，不提供 Plan 到在线代理的原子限速更新。后端的变更交付时间以规则发布为准，不代表旧连接已切换，包括降配退款时刻与旧带宽可能短暂重叠。

### 7.3 删除 / 过期

- 删除：Plan 移除该隧道（或 `action=delete`）→ 节点释放端口并清理规则。
- 过期：节点每分钟检查 `expire_at`，把隧道置为 `failed` 并从规则表移除。
- 节点在下一次 `Ping` 回调里拒绝该客户端（`tcpMux = false`），正常 frpc 收到错误后退出并重新鉴权；不保证秒级。旧端口监听未关闭时不能确认已释放。平台当前没有独立的可逆暂停状态；到期续期按后端规则恢复，不把删除或封禁当作暂停。

### 7.4 节点重启

- 节点从 SQLite 恢复：已应用的 `revision`、隧道、端口预留、小时流量、待上报队列。
- frps 随之重启，`frpc` 自动重连并重新 `Login`/`NewProxy`（插件规则已在内存中）。
- 正常重启先恢复本地未过期规则；若发现预留不兼容则从版本 0 拉全量（仍上报独立 `durable_revision`）。后端有恢复冻结时不会盲目追平。

### 7.5 后端不可达

- 节点保持现有隧道不动（fail-static），指数退避重连。
- 对账结果存在 outbox，流量存在小时桶，恢复后补发；历史心跳不入队，只发送新心跳。
- 后端不可达不会主动中断未过期隧道；本地过期和进程故障仍生效。

---

## 8. 错误与重试

| 场景 | 节点行为 | 后端应对 |
|---|---|---|
| Plan 验签失败 | 丢弃 + 记录 `plan_bad_signature` 事件，不推进 revision | 检查签名实现（是否签了原始字节） |
| `node_id` 不匹配 | 丢弃整份 Plan | 检查下发路由 |
| 端口池耗尽 | 该隧道 `failed` + 原因 | 换端口 / 迁移到其它节点 |
| 隧道数超 `max_tunnels` | 整份 Plan 被拒绝 | 扩容或拆分节点 |
| `401` | 清空会话并重新注册 | 检查会话签发 |
| 429 / 5xx | 指数退避（1s→30s） | 提供 `Retry-After` |
| report 失败 | outbox 退避重试（≤300s） | 保证接口幂等 |

---

## 9. 版本与兼容

- 节点上报 Agent 构建版本与实际 frps 版本。当前后端用五项能力及实例/版本证据设门槛，不下发自升级指令。
- Plan 忽略未知字段，可选字段可渐进加入；修改既有字段语义需协议协商。`revision` 只是期望状态版本，不是协议主版本。
- 节点侧已应用的 `revision` 持久化在 SQLite（`node_meta.plan_revision`），重启不回退。

---

## 10. 节点本地运维接口（不属于后端契约）

只监听 `127.0.0.1:7600`：

| 路径 | 用途 |
|---|---|
| `GET /status` | frps 状态、隧道数、端口占用数、会话数、机器指标、同步状态 |
| `GET /tunnels` | 本地隧道列表（含分配端口、状态、错误） |
| `GET /traffic?hours=24` | 最近 N 小时的流量桶 |
| `POST /drain` / `POST /undrain` | 排空标记（随心跳上报给后端） |

CLI：`22frp-node status | doctor | drain | undrain | version`。

---

## 附录 A：curl 快速验证

```bash
# 0) 安装时入网：用安装令牌换取节点密钥（后端已登记该 node_id）
curl -sS -X POST https://hub.example.com/v1/node/enroll \
  -H "Authorization: Bearer $NODE_ENROLL_TOKEN" -H 'Content-Type: application/json' \
  -d '{"node_id":"us2"}'

# 1) 注册
curl -sS -X POST https://hub.example.com/v1/node/register \
  -H "Authorization: Bearer $NODE_SECRET" \
  -H "X-Node-ID: us2" -H 'Content-Type: application/json' \
  -d '{"node_id":"us2","name":"美国","version":"0.2.1","frp_version":"v0.61.0-22frp2","boot_id":"test","instance_id":"example","capabilities":["port_preference_v1","port_release_ack","fulfillment_v1","capacity_v1","service_delivery_v1"],"plan_revision":0,"durable_revision":0,"started_at":0}'

# 2) 拉 plan（长轮询）
curl -sS -D - "https://hub.example.com/v1/node/plan?revision=0" \
  -H "Authorization: Bearer $SESSION" -H 'X-Node-ID: us2'

# 3) 上报结果
curl -sS -X POST https://hub.example.com/v1/node/report \
  -H "Authorization: Bearer $SESSION" -H 'X-Node-ID: us2' -H 'Content-Type: application/json' \
  -d '{"node_id":"us2","plan_revision":1,"results":[{"tunnel_id":"t_8f3a","state":"active","ports":[55012]}],"at":0}'
```

## 附录 B：Plan 签名实现

**Go（后端）**

```go
body, err := json.Marshal(p)             // 只序列化一次
if err != nil { return err }
sig := ed25519.Sign(priv, body)
w.Header().Set("X-Plan-Signature", base64.StdEncoding.EncodeToString(sig))
w.Header().Set("Content-Type", "application/json")
_, _ = w.Write(body)                     // 必须写与签名完全相同的字节
```

**Python（后端）**

```python
import base64, json
from cryptography.hazmat.primitives.asymmetric.ed25519 import Ed25519PrivateKey

body = json.dumps(plan, separators=(",", ":"), ensure_ascii=False).encode("utf-8")
sig = base64.b64encode(priv.sign(body)).decode()
# 响应体必须是 body 本身，不能重新 json.dumps
```

**节点公钥生成**（后端侧，一次性）：

```python
import base64
from cryptography.hazmat.primitives.asymmetric.ed25519 import Ed25519PrivateKey
from cryptography.hazmat.primitives import serialization

priv = Ed25519PrivateKey.generate()
pub = priv.public_key().public_bytes(
    encoding=serialization.Encoding.Raw,
    format=serialization.PublicFormat.Raw,
)
print("public_key =", base64.b64encode(pub).decode())
```

## 附录 C：后端实现检查清单

- [ ] 每次下发**全量** `tunnels`，`revision` 单调递增
- [ ] Plan 先序列化 → 再签名 → 再原样写出
- [ ] `tunnel_id` 符合 `[A-Za-z0-9][A-Za-z0-9_-]{0,63}`，不含点号
- [ ] `token_sha256` 是令牌原文的 SHA-256 hex；原文只发给启动器
- [ ] 收到 `results[].ports` 后落库并下发启动器
- [ ] 启动器配置带 `user`、`metadatas.token`、`transport.tcpMux=false`、`transport.tls.enable=true`
- [ ] 代理名 `<tunnel_id>-<port>`，`remotePort` 取自已分配端口
- [ ] 心跳超时（建议 3 个周期）判节点离线，但**不要**因此立即迁移隧道（节点可能只是网络抖动）
- [ ] `drained=true` 后停止向该节点下发新隧道
- [ ] 流量上报按 `(tunnel_id, hour)` 覆盖/取 max，别做累加
- [ ] 对 `state=failed` 的隧道做重排或迁移，并保留原因
- [ ] 校验必需能力、实例与会话绑定，以及已确认持久版本

## 附录 D：后续演进

| 方向 | 现状 | 计划 |
|---|---|---|
| 多端口聚合限速 | 当前协议只分配一端口 | 如有产品需求，再联动升级 Plan、预留、计费及限速实现 |
| 主动断连 | 依赖 `Ping` 拒绝 → frps 断开 | frp v0.61 无强制关代理 API；如需秒级，需在补丁里加管理接口 |
| 节点分片 | 单 frps | 端口池支持多段，再起一个 frps 绑另一段即可；分配器已按段建模 |
| 双向认证 | 单向 TLS + Bearer | mTLS：后端签发节点证书 |
| 上报防篡改 | Bearer + TLS | 增加 `X-Node-Signature`（HMAC）与时间戳 |
| 传输层 | HTTP/1.1 长轮询 | 可平滑替换为 gRPC 双向流，Plan/上报结构不变 |
