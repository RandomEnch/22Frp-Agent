package plugin_test

import (
	"crypto/sha256"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/RandomEnch/22frp-node/internal/plugin"
	"github.com/RandomEnch/22frp-node/internal/rules"
	"github.com/RandomEnch/22frp-node/internal/store"
)

func newHandler(t *testing.T, token string, band int, ports []int, active bool, expireAt int64) (*plugin.Handler, *rules.Set) {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "node.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })

	hash := sha256.Sum256([]byte(token))
	portSet := make(map[int]struct{}, len(ports))
	for _, p := range ports {
		portSet[p] = struct{}{}
	}
	set := rules.NewSet()
	set.Replace(map[string]*rules.Rule{
		"t_8f3a": {
			ID: "t_8f3a", Proto: "tcp", BandMbps: band, LimitMode: "split",
			TokenSHA256: hash, Ports: portSet, ExpireAt: expireAt, Active: active,
		},
	})
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	return plugin.New(set, st, log), set
}

type resp struct {
	Reject       bool           `json:"reject"`
	RejectReason string         `json:"reject_reason"`
	Unchange     bool           `json:"unchange"`
	Content      map[string]any `json:"content"`
}

func call(t *testing.T, h *plugin.Handler, op string, content any) resp {
	t.Helper()
	body, _ := json.Marshal(map[string]any{"version": plugin.APIVersion, "op": op, "content": content})
	req := httptest.NewRequest(http.MethodPost, "/handler?op="+op, strings.NewReader(string(body)))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("HTTP %d", rec.Code)
	}
	var out resp
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("解析响应失败: %v body=%s", err, rec.Body.String())
	}
	return out
}

func loginContent(token string) map[string]any {
	return map[string]any{
		"user":    "t_8f3a",
		"run_id":  "run-1",
		"version": "0.61.0",
		"metas":   map[string]string{"token": token},
	}
}

func TestLogin(t *testing.T) {
	h, _ := newHandler(t, "s3cret-token", 20, []int{10000, 10001}, true, 0)

	if r := call(t, h, "Login", loginContent("s3cret-token")); r.Reject {
		t.Fatalf("合法登录应通过: %s", r.RejectReason)
	}
	if r := call(t, h, "Login", loginContent("wrong")); !r.Reject {
		t.Fatal("错误令牌应被拒绝")
	}
	if r := call(t, h, "Login", map[string]any{"user": "nope", "run_id": "r", "metas": map[string]string{}}); !r.Reject {
		t.Fatal("不存在的隧道应被拒绝")
	}
}

func TestLoginRejectsInactiveAndExpired(t *testing.T) {
	h, _ := newHandler(t, "tok", 10, []int{10000}, false, 0)
	if r := call(t, h, "Login", loginContent("tok")); !r.Reject {
		t.Fatal("停用隧道应被拒绝")
	}

	h2, _ := newHandler(t, "tok", 10, []int{10000}, true, 1) // 1970 年过期
	if r := call(t, h2, "Login", loginContent("tok")); !r.Reject {
		t.Fatal("过期隧道应被拒绝")
	}
}

func TestNewProxyRewritesBandwidth(t *testing.T) {
	h, _ := newHandler(t, "tok", 20, []int{10000, 10001}, true, 0)
	if r := call(t, h, "Login", loginContent("tok")); r.Reject {
		t.Fatal("登录失败")
	}

	r := call(t, h, "NewProxy", map[string]any{
		"user":            map[string]any{"user": "t_8f3a", "run_id": "run-1", "metas": map[string]string{}},
		"proxy_name":      "t_8f3a-10000",
		"proxy_type":      "tcp",
		"remote_port":     10000,
		"bandwidth_limit": "999MB", // 客户端撒谎，必须被覆盖
	})
	if r.Reject {
		t.Fatalf("合法代理应通过: %s", r.RejectReason)
	}
	if got := r.Content["bandwidth_limit"]; got != "1.1921MB" { // 20/2 = 10Mbps
		t.Fatalf("限速未被覆盖为服务端值，实际 %v", got)
	}
	if got := r.Content["bandwidth_limit_mode"]; got != "server" {
		t.Fatalf("限速模式应为 server，实际 %v", got)
	}
}

func TestNewProxyRejectsUnallocatedPortAndWrongType(t *testing.T) {
	h, _ := newHandler(t, "tok", 20, []int{10000}, true, 0)
	_ = call(t, h, "Login", loginContent("tok"))

	r := call(t, h, "NewProxy", map[string]any{
		"user":        map[string]any{"user": "t_8f3a", "run_id": "run-1"},
		"proxy_name":  "t_8f3a-10009",
		"proxy_type":  "tcp",
		"remote_port": 10009,
	})
	if !r.Reject {
		t.Fatal("未分配的端口应被拒绝")
	}

	r = call(t, h, "NewProxy", map[string]any{
		"user":        map[string]any{"user": "t_8f3a", "run_id": "run-1"},
		"proxy_name":  "t_8f3a-http",
		"proxy_type":  "http",
		"remote_port": 10000,
	})
	if !r.Reject {
		t.Fatal("http 类型应被拒绝")
	}
}

func TestLoginWithoutRunID(t *testing.T) {
	// frps 在登录阶段还没分配 run_id，插件不能因此拒绝。
	h, _ := newHandler(t, "tok", 20, []int{10000}, true, 0)
	content := map[string]any{
		"user": "t_8f3a", "version": "0.61.0",
		"metas": map[string]string{"token": "tok"},
	}
	if r := call(t, h, "Login", content); r.Reject {
		t.Fatalf("无 run_id 的登录应通过: %s", r.RejectReason)
	}
}

func TestNewProxyAuthenticatesWithoutPriorLogin(t *testing.T) {
	// frpc 重连时可能跳过 Login 直接建代理，插件需能用 user.metas 自证身份。
	h, _ := newHandler(t, "tok", 20, []int{10000}, true, 0)
	r := call(t, h, "NewProxy", map[string]any{
		"user":        map[string]any{"user": "t_8f3a", "run_id": "run-9", "metas": map[string]string{"token": "tok"}},
		"proxy_name":  "t_8f3a-10000",
		"proxy_type":  "tcp",
		"remote_port": 10000,
	})
	if r.Reject {
		t.Fatalf("带合法令牌的代理应通过: %s", r.RejectReason)
	}
}

func TestNewProxyTunnelModeKeepsFullLimit(t *testing.T) {
	// tunnel 模式下每个 proxy 都配置隧道全额，聚合由 frps 侧共享限速器保证。
	h, set := newHandler(t, "tok", 20, []int{10000, 10001}, true, 0)
	_ = call(t, h, "Login", loginContent("tok"))

	hash := sha256.Sum256([]byte("tok"))
	set.Replace(map[string]*rules.Rule{
		"t_8f3a": {
			ID: "t_8f3a", Proto: "tcp", BandMbps: 20, LimitMode: "tunnel",
			TokenSHA256: hash, Active: true,
			Ports: map[int]struct{}{10000: {}, 10001: {}},
		},
	})

	r := call(t, h, "NewProxy", map[string]any{
		"user":        map[string]any{"user": "t_8f3a", "run_id": "run-1"},
		"proxy_name":  "t_8f3a-10000",
		"proxy_type":  "tcp",
		"remote_port": 10000,
	})
	if r.Reject {
		t.Fatalf("合法代理应通过: %s", r.RejectReason)
	}
	if got := r.Content["bandwidth_limit"]; got != "2.3842MB" { // 20Mbps 全额
		t.Fatalf("tunnel 模式应配置隧道全额，实际 %v", got)
	}
}

func TestNewProxyWithoutLogin(t *testing.T) {
	h, _ := newHandler(t, "tok", 20, []int{10000}, true, 0)
	r := call(t, h, "NewProxy", map[string]any{
		"user":        map[string]any{"user": "t_8f3a", "run_id": "unknown"},
		"proxy_name":  "x",
		"proxy_type":  "tcp",
		"remote_port": 10000,
	})
	if !r.Reject {
		t.Fatal("未登录的会话应被拒绝")
	}
}

func TestPingKicksInactiveTunnel(t *testing.T) {
	h, set := newHandler(t, "tok", 20, []int{10000}, true, 0)
	_ = call(t, h, "Login", loginContent("tok"))

	ping := map[string]any{"user": map[string]any{"user": "t_8f3a", "run_id": "run-1"}}
	if r := call(t, h, "Ping", ping); r.Reject {
		t.Fatal("活跃隧道心跳应通过")
	}

	set.Replace(map[string]*rules.Rule{
		"t_8f3a": {ID: "t_8f3a", Active: false, Ports: map[int]struct{}{10000: {}}},
	})
	if r := call(t, h, "Ping", ping); !r.Reject {
		t.Fatal("停用后心跳应被拒绝（frps 会断开客户端）")
	}
}

func TestPublishedChangesInvalidateOldProxy(t *testing.T) {
	for _, change := range []string{"token", "band", "port", "proto"} {
		t.Run(change, func(t *testing.T) {
			h, set := newHandler(t, "tok", 10, []int{10000}, true, 0)
			u := loginContent("tok")
			proxy := map[string]any{"user": u, "proxy_name": "t_8f3a.test", "proxy_type": "tcp", "remote_port": 10000}
			if r := call(t, h, "NewProxy", proxy); r.Reject {
				t.Fatal(r.RejectReason)
			}
			old, _ := set.Get("t_8f3a")
			next := *old
			switch change {
			case "band":
				next.BandMbps = 20
			case "token":
				next.TokenSHA256 = sha256.Sum256([]byte("new"))
			case "port":
				next.Ports = map[int]struct{}{10001: {}}
			case "proto":
				next.Proto = "udp"
			}
			set.Replace(map[string]*rules.Rule{next.ID: &next})
			if !call(t, h, "Ping", map[string]any{"user": u}).Reject {
				t.Fatal("stale proxy continued after rule change")
			}
		})
	}
}

func TestConcurrentProxyCallbacks(t *testing.T) {
	h, _ := newHandler(t, "tok", 10, []int{10000}, true, 0)
	u := loginContent("tok")
	if call(t, h, "Login", u).Reject {
		t.Fatal("login")
	}
	p := map[string]any{"user": u, "proxy_name": "t_8f3a.test", "proxy_type": "tcp", "remote_port": 10000}
	for range 8 {
		t.Run("callbacks", func(t *testing.T) {
			t.Parallel()
			if call(t, h, "NewProxy", p).Reject || call(t, h, "Ping", p).Reject {
				t.Error("valid proxy rejected")
			}
			call(t, h, "CloseProxy", p)
		})
	}
}
