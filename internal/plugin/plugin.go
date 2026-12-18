// Package plugin 实现 frps 的 server plugin 协议（Login / NewProxy / CloseProxy / Ping）。
//
// 这是整个节点端唯一的热路径：frpc 每次登录、建代理、心跳都会回调到这里。
// 因此这里只做「内存规则查询 + 常数时间比较 + 内存会话」，不碰网络、不做重活。
package plugin

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/RandomEnch/22frp-node/internal/rules"
	"github.com/RandomEnch/22frp-node/internal/store"
)

// APIVersion 是 frps 期望的插件协议版本。
const APIVersion = "0.1.0"

// 会话空闲多久后丢弃。
const sessionTTL = 10 * time.Minute

type envelope struct {
	Version string          `json:"version"`
	Op      string          `json:"op"`
	Content json.RawMessage `json:"content"`
}

type response struct {
	Reject       bool   `json:"reject"`
	RejectReason string `json:"reject_reason,omitempty"`
	Unchange     bool   `json:"unchange"`
	Content      any    `json:"content,omitempty"`
}

// Handler 实现 http.Handler。
type Handler struct {
	rules *rules.Set
	st    *store.Store
	log   *slog.Logger
	sess  *sessions
	now   func() time.Time
}

// New 创建插件处理器。
func New(set *rules.Set, st *store.Store, log *slog.Logger) *Handler {
	return &Handler{rules: set, st: st, log: log, sess: newSessions(), now: time.Now}
}

// ServeHTTP 解析 op 并分发。
func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	op := r.URL.Query().Get("op")

	body, err := io.ReadAll(io.LimitReader(r.Body, 2<<20))
	if err != nil {
		http.Error(w, "read body failed", http.StatusBadRequest)
		return
	}
	var env envelope
	if err := json.Unmarshal(body, &env); err != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
		return
	}

	var res response
	switch op {
	case "Login":
		res = h.login(env.Content)
	case "NewProxy":
		res = h.newProxy(env.Content)
	case "CloseProxy":
		res = h.closeProxy(env.Content)
	case "Ping":
		res = h.ping(env.Content)
	default:
		res = response{Reject: true, RejectReason: "unsupported op"}
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(res)
}

type loginContent struct {
	User          string            `json:"user"`
	RunID         string            `json:"run_id"`
	Version       string            `json:"version"`
	Metas         map[string]string `json:"metas"`
	ClientAddress string            `json:"client_address"`
	Timestamp     int64             `json:"timestamp"`
}

func (h *Handler) login(raw json.RawMessage) response {
	var c loginContent
	if err := json.Unmarshal(raw, &c); err != nil {
		return reject("invalid login content")
	}
	if c.User == "" {
		return reject("missing user")
	}

	// 注意：frps 在认证通过之后才分配 run_id，所以登录阶段 run_id 可能为空，
	// 这里只做鉴权；会话绑定推迟到第一次 NewProxy（那时 run_id 已就绪）。
	rule, ok := h.authenticate(c.User, c.Metas)
	if !ok {
		return reject("invalid tunnel credentials")
	}
	if c.RunID != "" {
		h.sess.bind(c.RunID, rule)
	}

	h.log.Info("客户端登录成功",
		"tunnel", c.User, "version", c.Version, "addr", c.ClientAddress)
	return response{Reject: false, Unchange: true}
}

// authenticate 校验隧道令牌与可用性。返回的规则是当前快照。
func (h *Handler) authenticate(tunnelID string, metas map[string]string) (*rules.Rule, bool) {
	rule, ok := h.rules.Get(tunnelID)
	if !ok {
		return nil, false
	}
	if !rule.Active || rule.Expired(h.now().Unix()) {
		return nil, false
	}
	if !tokenMatches(metas["token"], rule.TokenSHA256) {
		return nil, false
	}
	return rule, true
}

// sessionRule 取会话对应的规则；会话不存在时用请求里的 user/metas 补齐。
func (h *Handler) sessionRule(u userInfo) (*rules.Rule, *session, bool) {
	if sess, ok := h.sess.get(u.RunID); ok {
		rule, ok := h.rules.Get(sess.TunnelID)
		if ok && u.User == sess.TunnelID && rule.Active && !rule.Expired(h.now().Unix()) &&
			sess.matches(rule) && (u.Metas["token"] == "" || tokenMatches(u.Metas["token"], rule.TokenSHA256)) {
			return rule, sess, true
		}
		return nil, nil, false
	}
	rule, ok := h.authenticate(u.User, u.Metas)
	if !ok {
		return nil, nil, false
	}
	if u.RunID != "" {
		return rule, h.sess.bind(u.RunID, rule), true
	}
	return nil, nil, false
}

type userInfo struct {
	User  string            `json:"user"`
	Metas map[string]string `json:"metas"`
	RunID string            `json:"run_id"`
}

type newProxyView struct {
	User       userInfo `json:"user"`
	ProxyName  string   `json:"proxy_name"`
	ProxyType  string   `json:"proxy_type"`
	RemotePort int      `json:"remote_port"`
}

func (h *Handler) newProxy(raw json.RawMessage) response {
	var view newProxyView
	if err := json.Unmarshal(raw, &view); err != nil {
		return reject("invalid proxy content")
	}
	rule, sess, ok := h.sessionRule(view.User)
	if !ok {
		return reject("unauthorized or session expired")
	}

	if view.ProxyName == "" {
		return reject("proxy_name is required")
	}
	if view.ProxyType != rule.Proto {
		return reject("proxy type " + view.ProxyType + " not allowed for this tunnel")
	}
	if view.ProxyType != "tcp" && view.ProxyType != "udp" {
		return reject("only tcp/udp tunnels are supported")
	}
	if !rule.AllowsPort(view.RemotePort) {
		return reject("port " + strconv.Itoa(view.RemotePort) + " is not allocated to this tunnel")
	}

	// 原样保留客户端提交的所有字段，只覆盖限速相关项。
	var content map[string]any
	if err := json.Unmarshal(raw, &content); err != nil {
		return reject("invalid proxy content")
	}
	if lim := rule.PerProxyLimitMbps(); lim > 0 {
		content["bandwidth_limit"] = rules.FormatBandwidth(lim)
		content["bandwidth_limit_mode"] = "server"
	} else {
		delete(content, "bandwidth_limit")
		delete(content, "bandwidth_limit_mode")
	}

	if !sess.addProxy(view.ProxyName, view.RemotePort, rule) {
		return reject("proxy count exceeds allocated ports for this tunnel")
	}
	h.ensureCursor(view.ProxyName, rule.ID)

	h.log.Info("代理创建通过",
		"tunnel", rule.ID, "proxy", view.ProxyName, "type", view.ProxyType,
		"port", view.RemotePort, "limit_mbps", rule.PerProxyLimitMbps())
	return response{Reject: false, Unchange: false, Content: content}
}

func (h *Handler) closeProxy(raw json.RawMessage) response {
	var view struct {
		User      userInfo `json:"user"`
		ProxyName string   `json:"proxy_name"`
	}
	if err := json.Unmarshal(raw, &view); err != nil {
		return response{Reject: false, Unchange: true}
	}
	if sess, ok := h.sess.get(view.User.RunID); ok {
		sess.removeProxy(view.ProxyName)
	}
	h.log.Debug("代理关闭", "run_id", short(view.User.RunID), "proxy", view.ProxyName)
	return response{Reject: false, Unchange: true}
}

// ping 在隧道被删除/停用/过期后拒绝，frps 会断开该客户端连接。
// 注意：仅在 frp.transport.tcpMux=false（应用层心跳开启）时 frps 才会调用本 op。
func (h *Handler) ping(raw json.RawMessage) response {
	var view struct {
		User userInfo `json:"user"`
	}
	if err := json.Unmarshal(raw, &view); err != nil {
		return reject("invalid ping content")
	}
	if _, _, ok := h.sessionRule(view.User); !ok {
		return reject("tunnel is not active")
	}
	return response{Reject: false, Unchange: true}
}

func (h *Handler) ensureCursor(proxyName, tunnelID string) {
	if h.st == nil {
		return
	}
	if _, found, err := h.st.GetCursor(proxyName); err == nil && found {
		return
	}
	if err := h.st.SetCursor(proxyName, tunnelID, 0, 0); err != nil {
		h.log.Debug("写入流量游标失败", "proxy", proxyName, "error", err)
	}
}

func tokenMatches(token string, want [32]byte) bool {
	if token == "" {
		return false
	}
	got := sha256.Sum256([]byte(token))
	return subtle.ConstantTimeCompare(got[:], want[:]) == 1
}

func reject(reason string) response {
	return response{Reject: true, RejectReason: reason}
}

// Sessions 返回当前活跃会话数。
func (h *Handler) Sessions() int { return h.sess.Count() }

func short(s string) string {
	if len(s) <= 8 {
		return s
	}
	return s[:8]
}

// --- 会话 ---

type session struct {
	mu       sync.Mutex
	TunnelID string
	token    [32]byte
	proxies  map[string]int
	proto    string
	limit    float64
	LastSeen time.Time // protected by sessions.mu
}

// frps 在 NewProxy 时固定限速。旧连接必须重新建代理才能取得新规则。
func (s *session) matches(r *rules.Rule) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.token != r.TokenSHA256 {
		return false
	}
	for _, port := range s.proxies {
		if s.proto != r.Proto || s.limit != r.PerProxyLimitMbps() || !r.AllowsPort(port) {
			return false
		}
	}
	return true
}

func (s *session) addProxy(name string, port int, r *rules.Rule) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.proxies[name]; !exists && len(s.proxies) >= len(r.Ports) {
		return false
	}
	s.proxies[name] = port
	s.proto, s.limit = r.Proto, r.PerProxyLimitMbps()
	return true
}

func (s *session) removeProxy(name string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.proxies, name)
}

type sessions struct {
	mu sync.Mutex
	m  map[string]*session
}

func newSessions() *sessions { return &sessions{m: make(map[string]*session)} }

func (s *sessions) bind(runID string, rule *rules.Rule) *session {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := &session{TunnelID: rule.ID, token: rule.TokenSHA256, proxies: make(map[string]int), LastSeen: time.Now()}
	s.m[runID] = st
	return st
}

func (s *sessions) get(runID string) (*session, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	st, ok := s.m[runID]
	if !ok {
		return nil, false
	}
	if time.Since(st.LastSeen) > sessionTTL {
		delete(s.m, runID)
		return nil, false
	}
	st.LastSeen = time.Now()
	return st, true
}

// Count 返回活跃会话数（用于状态展示）。
func (s *sessions) Count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	for k, st := range s.m {
		if time.Since(st.LastSeen) > sessionTTL {
			delete(s.m, k)
		}
	}
	return len(s.m)
}
