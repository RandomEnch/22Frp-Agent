// Package sync 负责与后端（控制面）通信：注册、拉取期望状态、心跳、上报。
//
// 完整协议（字段含义、错误处理、后端实现检查清单）见 docs/node-protocol.md。
//
// 契约（v1，JSON over HTTPS）：
//
//	POST /v1/node/register   Authorization: Bearer <node_secret>
//	  req  {node_id, name, version, frp_version, boot_id, instance_id, started_at, capabilities, plan_revision, durable_revision}
//	  resp {session_token, ttl_seconds, plan_revision, traffic_max_rows}
//
//	GET  /v1/node/plan?revision=N   Authorization: Bearer <session_token>
//	  resp 200: Plan（原始字节）+ Header X-Plan-Signature（base64 Ed25519，签的是原始字节）
//	  resp 304: 无变更
//
//	POST /v1/node/heartbeat  Authorization: Bearer <session_token>
//	POST /v1/node/report     Authorization: Bearer <session_token>
//	POST /v1/node/traffic    Authorization: Bearer <session_token>
//
// 节点只主动外连，不监听入向控制端口。
package sync

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/RandomEnch/22frp-node/internal/config"
	"github.com/RandomEnch/22frp-node/internal/metrics"
	"github.com/RandomEnch/22frp-node/internal/plan"
	"github.com/RandomEnch/22frp-node/internal/reconcile"
	"github.com/RandomEnch/22frp-node/internal/store"
	"github.com/RandomEnch/22frp-node/internal/version"
)

const (
	headerSignature = "X-Plan-Signature"
	headerNodeID    = "X-Node-ID"
)

// Status 是同步状态快照。
type Status struct {
	Connected      bool      `json:"connected"`
	SessionExpiry  time.Time `json:"session_expiry,omitempty"`
	Revision       int64     `json:"revision"`
	LastPoll       time.Time `json:"last_poll,omitempty"`
	LastError      string    `json:"last_error,omitempty"`
	Drained        bool      `json:"drained"`
	LastHeartbeat  time.Time `json:"last_heartbeat"`
	HeartbeatError string    `json:"heartbeat_error,omitempty"`
	PendingReports int       `json:"pending_reports"`
}

// Client 是后端同步客户端。
type Client struct {
	cfg     *config.Config
	st      *store.Store
	rec     *reconcile.Reconciler
	pub     ed25519.PublicKey
	log     *slog.Logger
	hc      *http.Client
	machine func(ctx context.Context) metrics.Snapshot

	mu            sync.Mutex
	session       string
	sessionExp    time.Time
	trafficLimit  int
	revision      int64
	drained       bool
	lastPoll      time.Time
	lastErr       string
	lastHeartbeat time.Time
	heartbeatErr  string
	beatMu        sync.Mutex
	Ready         func(context.Context) error
}

// New 创建客户端。
func New(cfg *config.Config, st *store.Store, rec *reconcile.Reconciler, pub ed25519.PublicKey,
	log *slog.Logger, machine func(context.Context) metrics.Snapshot) *Client {
	hc := &http.Client{Timeout: cfg.Master.PollTimeout.Std() + 15*time.Second}
	if cfg.Master.InsecureSkipVerify {
		hc.Transport = &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}
	}
	hc.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &Client{cfg: cfg, st: st, rec: rec, pub: pub, log: log, hc: hc, machine: machine}
}

// Enabled 表示是否配置了后端；未配置时节点以离线模式运行（不拉 plan）。
func (c *Client) Enabled() bool { return strings.TrimSpace(c.cfg.Master.URL) != "" }

// Drain 设置排空标记（排空后不再接受新隧道，现有隧道继续）。
func (c *Client) Drain(v bool) {
	c.mu.Lock()
	c.drained = v
	c.mu.Unlock()
	if err := c.st.SetMeta("drained", boolStr(v)); err != nil {
		c.log.Warn("写入排空标记失败", "error", err)
	}
}

// Status 返回状态快照。
func (c *Client) Status() Status {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := 0
	if c.st != nil {
		if v, err := c.st.Len(); err == nil {
			n = v
		}
	}
	return Status{
		Connected:      c.session != "" && time.Now().Before(c.sessionExp),
		SessionExpiry:  c.sessionExp,
		Revision:       c.revision,
		LastPoll:       c.lastPoll,
		LastError:      c.lastErr,
		Drained:        c.drained,
		PendingReports: n,
		LastHeartbeat:  c.lastHeartbeat,
		HeartbeatError: c.heartbeatErr,
	}
}

// Run 启动同步循环，直至 ctx 取消。
func (c *Client) Run(ctx context.Context) {
	if !c.Enabled() {
		c.log.Warn("未配置 master.url，节点以离线模式运行（不拉取期望状态）")
		<-ctx.Done()
		return
	}

	// 恢复上次已应用的 revision，避免重启后重复全量应用。
	c.mu.Lock()
	if v, err := c.st.Meta("plan_revision"); err == nil && v != "" {
		var rev int64
		if _, err := fmt.Sscanf(v, "%d", &rev); err == nil {
			c.revision = rev
		}
	}
	// 端口池等本地配置变化时，即使后端版本未变也必须重新分配。
	if c.rec != nil && c.rec.NeedsPlanRefresh() {
		c.revision = 0
		c.log.Warn("活跃隧道端口与本机配置不符，重新拉取全量计划")
	}
	if v, _ := c.st.Meta("drained"); v == "1" {
		c.drained = true
	}
	c.mu.Unlock()

	var wg sync.WaitGroup
	wg.Add(3)
	go func() { defer wg.Done(); c.pollLoop(ctx) }()
	go func() { defer wg.Done(); c.heartbeatLoop(ctx) }()
	go func() { defer wg.Done(); c.reportLoop(ctx) }()
	wg.Wait()
}

func (c *Client) pollLoop(ctx context.Context) {
	backoff := time.Second
	for {
		if ctx.Err() != nil {
			return
		}
		err := c.pollOnce(ctx)
		c.mu.Lock()
		c.lastPoll = time.Now()
		c.lastErr = e2s(err)
		c.mu.Unlock()

		if err == nil {
			backoff = time.Second
			continue
		}
		c.log.Warn("拉取期望状态失败", "error", err, "backoff", backoff.String())
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
		backoff = min(30*time.Second, backoff*2)
	}
}

// errNeedLogin 表示会话失效，需要重新注册。
type errNeedLogin struct{ msg string }

func (e errNeedLogin) Error() string { return e.msg }

type postStatusError struct {
	path string
	code int
}

func (e postStatusError) Error() string { return fmt.Sprintf("%s HTTP %d", e.path, e.code) }

func (c *Client) pollOnce(ctx context.Context) error {
	if c.Ready != nil {
		if err := c.Ready(ctx); err != nil {
			return err
		}
	}
	if c.currentSession() == "" {
		if err := c.register(ctx); err != nil {
			return err
		}
	}

	c.mu.Lock()
	needsBeat := c.lastHeartbeat.IsZero() || c.heartbeatErr != ""
	c.mu.Unlock()
	if needsBeat {
		if err := c.heartbeatOnce(ctx); err != nil {
			return err
		}
	}
	token := c.currentSession()
	url := fmt.Sprintf("%s/v1/node/plan?revision=%d", strings.TrimRight(c.cfg.Master.URL, "/"), c.rev())
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set(headerNodeID, c.cfg.NodeID)

	resp, err := c.hc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	switch resp.StatusCode {
	case http.StatusNotModified:
		return nil
	case http.StatusUnauthorized:
		c.clearSession(token)
		return errNeedLogin{"会话已失效，将重新注册"}
	case http.StatusOK:
	default:
		return fmt.Errorf("plan 接口返回 %d", resp.StatusCode)
	}

	raw, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if err != nil {
		return fmt.Errorf("读取 plan 失败: %w", err)
	}
	if len(c.pub) == ed25519.PublicKeySize {
		if err := plan.Verify(raw, resp.Header.Get(headerSignature), c.pub); err != nil {
			c.log.Error("plan 验签失败，已丢弃", "error", err)
			c.st.AddEvent("plan_bad_signature", err.Error())
			return err
		}
	} else {
		return fmt.Errorf("未配置后端公钥，拒绝应用 plan")
	}

	p, err := plan.Parse(raw)
	if err != nil {
		c.st.AddEvent("plan_invalid", err.Error())
		return err
	}
	if p.NodeID != c.cfg.NodeID {
		c.st.AddEvent("plan_node_mismatch", p.NodeID)
		return fmt.Errorf("plan 的 node_id %q 与本节点 %q 不一致", p.NodeID, c.cfg.NodeID)
	}
	if p.Revision <= c.revision {
		return nil
	}

	sum, err := c.rec.Apply(ctx, p)
	if err != nil {
		return fmt.Errorf("应用 plan 失败: %w", err)
	}

	if err := c.commitPlan(sum); err != nil {
		return fmt.Errorf("保存 plan 版本和上报结果失败: %w", err)
	}
	c.mu.Lock()
	c.revision = p.Revision
	c.mu.Unlock()

	c.log.Info("plan 已应用", "revision", p.Revision, "active", sum.Active, "failed", sum.Failed, "deleted", sum.Deleted)
	return nil
}

func (c *Client) register(ctx context.Context) error {
	stored, err := c.st.Meta("plan_revision")
	if err != nil {
		return fmt.Errorf("读取持久化版本: %w", err)
	}
	var durable int64
	if stored != "" {
		durable, err = strconv.ParseInt(stored, 10, 64)
		if err != nil || durable < 0 {
			return fmt.Errorf("持久化版本无效")
		}
	}
	frpVersion := c.cfg.FRP.Version
	if frpVersion == "" {
		frpVersion = version.FRP
	}
	body := map[string]any{
		"durable_revision": durable,
		"node_id":          c.cfg.NodeID,
		"name":             c.cfg.Name,
		"version":          version.Version,
		"frp_version":      frpVersion,
		"boot_id":          bootID(),
		"instance_id":      c.st.InstanceID(),
		"started_at":       time.Now().Unix(),
		"capabilities":     []string{"port_preference_v1", "port_release_ack", "fulfillment_v1", "capacity_v1", "service_delivery_v1"},
		"plan_revision":    c.rev(),
	}
	var out struct {
		SessionToken string `json:"session_token"`
		TTLSeconds   int    `json:"ttl_seconds"`
		PlanRevision int64  `json:"plan_revision"`
		TrafficLimit int    `json:"traffic_max_rows"`
	}
	if err := c.post(ctx, "/v1/node/register", c.cfg.Master.Secret, body, &out); err != nil {
		return fmt.Errorf("注册失败: %w", err)
	}
	if out.SessionToken == "" {
		return fmt.Errorf("注册失败: 后端未返回会话令牌")
	}
	ttl := time.Duration(out.TTLSeconds) * time.Second
	if ttl <= 0 {
		ttl = 10 * time.Minute
	}
	c.mu.Lock()
	c.lastHeartbeat = time.Time{}
	c.session = out.SessionToken
	c.trafficLimit = out.TrafficLimit
	c.sessionExp = time.Now().Add(ttl)
	c.mu.Unlock()

	c.log.Info("节点注册成功", "node_id", c.cfg.NodeID, "ttl", ttl.String())
	c.st.AddEvent("registered", c.cfg.NodeID)
	return nil
}

func (c *Client) currentSession() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.session == "" || time.Now().After(c.sessionExp) {
		return ""
	}
	return c.session
}

func (c *Client) clearSession(token string) {
	c.mu.Lock()
	if c.session == token {
		c.session = ""
	}
	c.mu.Unlock()
}

func (c *Client) heartbeatLoop(ctx context.Context) {
	t := time.NewTicker(c.cfg.Master.Heartbeat.Std())
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		c.heartbeatOnce(ctx)
	}
}

func (c *Client) heartbeatOnce(ctx context.Context) (err error) {
	c.beatMu.Lock()
	defer c.beatMu.Unlock()
	token := c.currentSession()
	if token == "" {
		return nil
	}
	defer func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		if token != c.session {
			return
		}
		c.heartbeatErr = e2s(err)
		if err == nil {
			c.lastHeartbeat = time.Now()
		} else {
			c.log.Warn("心跳失败", "error", err)
		}
	}()
	if c.Ready != nil {
		if err := c.Ready(ctx); err != nil {
			return err
		}
	}
	var snap metrics.Snapshot
	if c.machine != nil {
		snap = c.machine(ctx)
	}
	tunnels, _ := c.st.CountByState(plan.StateActive)
	pending, _ := c.st.Meta("pending_releases")
	ranges, capacity, err := c.cfg.PortRanges()
	if err != nil {
		return err
	}
	body := map[string]any{
		"node_id":          c.cfg.NodeID,
		"plan_revision":    c.rev(),
		"active_tunnels":   tunnels,
		"capacity":         capacity,
		"min_port":         ranges[0].Start,
		"max_port":         ranges[len(ranges)-1].End,
		"control_port":     c.cfg.FRP.ControlPort,
		"pending_releases": pending == "1",
		"metrics":          snap,
		"drained":          c.isDrained(),
		"at":               time.Now().Unix(),
	}
	var ack struct {
		OK bool `json:"ok"`
	}
	if err := c.post(ctx, "/v1/node/heartbeat", token, body, &ack); err != nil {
		return err
	}
	if !ack.OK {
		return fmt.Errorf("后端未确认心跳")
	}
	return nil
}

func (c *Client) reportLoop(ctx context.Context) {
	report := time.NewTicker(10 * time.Second)
	traffic := time.NewTicker(60 * time.Second)
	defer report.Stop()
	defer traffic.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-report.C:
			c.flushReports(ctx)
		case <-traffic.C:
			c.flushTraffic(ctx)
		}
	}
}

func (c *Client) commitPlan(sum reconcile.Summary) error {
	if len(sum.Results) == 0 {
		return c.st.CommitPlan(sum.Revision, nil, sum.PendingReleases)
	}
	payload, err := json.Marshal(map[string]any{
		"node_id":       c.cfg.NodeID,
		"plan_revision": sum.Revision,
		"results":       sum.Results,
		"at":            time.Now().Unix(),
	})
	if err != nil {
		return err
	}
	return c.st.CommitPlan(sum.Revision, payload, sum.PendingReleases)
}

func (c *Client) flushReports(ctx context.Context) {
	token := c.currentSession()
	if token == "" {
		return
	}
	items, err := c.st.Pending(20)
	if err != nil {
		return
	}
	for _, it := range items {
		if it.Kind != "report" {
			continue
		}
		var ack struct {
			OK bool `json:"ok"`
		}
		err := c.post(ctx, "/v1/node/report", token, json.RawMessage(it.Payload), &ack)
		if err == nil && !ack.OK {
			err = fmt.Errorf("后端未确认回执")
		}
		if err != nil {
			c.log.Warn("上报隧道结果失败", "error", err)
			_ = c.st.Retry(it.ID)
			continue
		}
		_ = c.st.Done([]int64{it.ID})
	}
}

func (c *Client) flushTraffic(ctx context.Context) {
	c.mu.Lock()
	limit := c.trafficLimit
	c.mu.Unlock()
	if limit <= 0 || limit > 250 {
		limit = 250 // 兼容未声明上限的旧后端，限制单次请求大小。
	}
	for page := 0; page < 16 && c.currentSession() != ""; page++ {
		rows, err := c.st.UnsentTraffic(limit)
		if err != nil {
			c.log.Warn("读取待上报流量失败", "error", err)
			return
		}
		if len(rows) == 0 {
			return
		}
		raw, err := json.Marshal(rows)
		if err != nil {
			c.log.Warn("流量序列化失败", "error", err)
			return
		}
		id := fmt.Sprintf("%x", sha256.Sum256(raw))
		body := map[string]any{"node_id": c.cfg.NodeID, "plan_revision": c.rev(), "traffic": rows, "batch_id": id, "at": time.Now().Unix()}
		var ack struct {
			OK      *bool  `json:"ok"`
			ID      string `json:"batch_id"`
			Count   int    `json:"acknowledged"`
			Ignored int    `json:"ignored"`
		}
		err = c.post(ctx, "/v1/node/traffic", c.currentSession(), body, &ack)
		var status postStatusError
		if errors.As(err, &status) && status.code == http.StatusUnprocessableEntity && len(rows) > 1 {
			// 422 不会提交该批次。行按小时升序，缩小页面优先确认过去的桶。
			limit = len(rows) / 2
			continue
		}
		if err != nil || ack.ID != id || ack.Count != len(rows) ||
			(ack.OK != nil && !*ack.OK) || ack.Ignored < 0 || ack.Ignored > len(rows) {
			c.log.Warn("流量批次未获完整确认", "error", err)
			return
		}
		if ack.Ignored > 0 {
			c.log.Warn("流量缺口待核对", "batch", id, "count", ack.Ignored)
		}
		if err := c.st.AckTraffic(rows); err != nil {
			c.log.Warn("保存流量确认失败", "error", err)
			return
		}
		if len(rows) < limit {
			return
		}
	}
}

func (c *Client) isDrained() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.drained
}

// rev 返回当前已应用的 plan revision。
func (c *Client) rev() int64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.revision
}

// post 发送 JSON 请求。
func (c *Client) post(ctx context.Context, path, token string, body, out any) error {
	ctx, cancel := context.WithTimeout(ctx, c.cfg.Master.RequestTimeout.Std())
	defer cancel()
	data, err := json.Marshal(body)
	if err != nil {
		return err
	}
	url := strings.TrimRight(c.cfg.Master.URL, "/") + path
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(data))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set(headerNodeID, c.cfg.NodeID)

	resp, err := c.hc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode == http.StatusUnauthorized {
		if path != "/v1/node/register" {
			c.clearSession(token)
		}
		return errNeedLogin{"HTTP 401"}
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return postStatusError{path: path, code: resp.StatusCode}
	}
	if out != nil {
		return json.Unmarshal(raw, out)
	}
	return nil
}

// 会话续期沿用同一启动标识，重启进程才重新生成。
var processBootID = base64.RawURLEncoding.EncodeToString([]byte(fmt.Sprintf("%d", time.Now().UnixNano())))

func bootID() string { return processBootID }

func boolStr(b bool) string {
	if b {
		return "1"
	}
	return "0"
}

func e2s(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}
