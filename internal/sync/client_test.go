package sync

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/RandomEnch/22frp-node/internal/alloc"
	"github.com/RandomEnch/22frp-node/internal/config"
	"github.com/RandomEnch/22frp-node/internal/plan"
	"github.com/RandomEnch/22frp-node/internal/reconcile"
	"github.com/RandomEnch/22frp-node/internal/rules"
	"github.com/RandomEnch/22frp-node/internal/store"
)

func samplePlan() plan.Plan {
	return plan.Plan{
		NodeID: "us2", Revision: 5, Etag: "e1", IssuedAt: 1,
		Policy: plan.Policy{LimitMode: "split"},
		Tunnels: []plan.Tunnel{{
			ID: "t_8f3a", Action: plan.ActionUpsert, Proto: "tcp",
			BandMbps: 20, Ports: 1, TokenSHA256: "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
		}},
	}
}

func newTestClient(t *testing.T, planBody []byte, sig string) (*Client, *store.Store) {
	return newTestClientAt(t, planBody, sig, t.TempDir())
}

func newTestClientAt(t *testing.T, planBody []byte, sig, dir string) (*Client, *store.Store) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/node/register":
			_ = json.NewEncoder(w).Encode(map[string]any{"session_token": "sess-1", "ttl_seconds": 600, "plan_revision": 0})
		case "/v1/node/plan":
			w.Header().Set(headerSignature, sig)
			_, _ = w.Write(planBody)
		case "/v1/node/report", "/v1/node/heartbeat":
			io.WriteString(w, `{"ok":true}`)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)

	cfg := config.Default()
	cfg.NodeID = "us2"
	cfg.DataDir = dir
	cfg.Master.URL = srv.URL
	cfg.Master.Secret = "0123456789abcdef"

	st, err := store.Open(filepath.Join(cfg.DataDir, "node.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })

	set := rules.NewSet()
	rec := reconcile.New(st, alloc.New(st, []config.Range{{Start: 30000, End: 30010}}, 8, nil), set, "split",
		slog.New(slog.NewTextHandler(io.Discard, nil)))

	pub, _, _ := ed25519.GenerateKey(rand.Reader)
	c := New(cfg, st, rec, pub, slog.New(slog.NewTextHandler(io.Discard, nil)), nil)
	return c, st
}

func TestPollOnceAppliesSignedPlan(t *testing.T) {
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	body, _ := json.Marshal(samplePlan())
	sig := base64.StdEncoding.EncodeToString(ed25519.Sign(priv, body))

	c, st := newTestClient(t, body, sig)
	c.pub = pub

	if err := c.pollOnce(context.Background()); err != nil {
		t.Fatalf("拉取 plan 失败: %v", err)
	}
	if c.rev() != 5 {
		t.Fatalf("revision 期望 5，实际 %d", c.rev())
	}
	tun, err := st.GetTunnel("t_8f3a")
	if err != nil {
		t.Fatalf("隧道未落地: %v", err)
	}
	if tun.State != plan.StateActive {
		t.Fatalf("隧道状态期望 active，实际 %s", tun.State)
	}
	if n, _ := st.Len(); n == 0 {
		t.Fatal("应用后应有待上报的结果")
	}
}

func TestStartupRefreshesInvalidActiveAllocation(t *testing.T) {
	for _, tc := range []struct {
		name         string
		start        int
		register     int64
		wantRevision int64
	}{
		{"unchanged", 30000, 5, 5},
		{"narrowed", 30010, 0, 6},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, st := newTestClient(t, nil, "")
			p := samplePlan()
			p.Tunnels[0].PreferPort = 30000
			if _, err := c.rec.Apply(t.Context(), &p); err != nil {
				t.Fatal(err)
			}
			if err := st.CommitPlan(5, nil, false); err != nil {
				t.Fatal(err)
			}
			set := rules.NewSet()
			rec := reconcile.New(st, alloc.New(st, []config.Range{{Start: tc.start, End: 30010}}, 8, nil), set, "split", c.log)
			if err := rec.ReloadRules(); err != nil {
				t.Fatal(err)
			}
			pub, priv, _ := ed25519.GenerateKey(rand.Reader)
			p.Revision = 6
			body, _ := json.Marshal(p)
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				switch req.URL.Path {
				case "/v1/node/register":
					var data struct {
						Revision *int64 `json:"plan_revision"`
						Durable  *int64 `json:"durable_revision"`
					}
					if err := json.NewDecoder(req.Body).Decode(&data); err != nil || data.Revision == nil {
						t.Errorf("注册未携带版本: %v", err)
					} else if data.Durable == nil || *data.Durable != 5 {
						t.Error("注册缺少独立的持久化版本")
					} else if *data.Revision != tc.register {
						t.Errorf("注册版本期望 %d，实际 %d", tc.register, *data.Revision)
					}
					_, _ = io.WriteString(w, `{"session_token":"sess-1","ttl_seconds":600}`)
				case "/v1/node/heartbeat":
					io.WriteString(w, `{"ok":true}`)
				case "/v1/node/plan":
					if req.URL.Query().Get("revision") == "0" {
						w.Header().Set(headerSignature, base64.StdEncoding.EncodeToString(ed25519.Sign(priv, body)))
						_, _ = w.Write(body)
						return
					}
					w.WriteHeader(http.StatusNotModified)
					cancel()
				default:
					http.NotFound(w, req)
				}
			}))
			defer srv.Close()
			c.cfg.Master.URL = srv.URL
			restarted := New(c.cfg, st, rec, pub, c.log, nil)
			restarted.Run(ctx)
			rule, ok := set.Get("t_8f3a")
			if ctx.Err() == context.DeadlineExceeded || restarted.rev() != tc.wantRevision || !ok ||
				!rule.AllowsPort(tc.start) || rule.AllowsPort(tc.start+1) {
				t.Fatalf("启动后端口和版本不匹配: revision=%d rule=%+v", restarted.rev(), rule)
			}
		})
	}
}

func TestPollOnceRejectsBadSignature(t *testing.T) {
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	body, _ := json.Marshal(samplePlan())
	sig := base64.StdEncoding.EncodeToString(ed25519.Sign(priv, body))

	tampered := append([]byte(nil), body...)
	tampered[2] ^= 0xff

	c, st := newTestClient(t, tampered, sig)
	c.pub = pub

	if err := c.pollOnce(context.Background()); err == nil {
		t.Fatal("验签失败应返回错误")
	}
	if c.rev() != 0 {
		t.Fatal("验签失败不应推进 revision")
	}
	if _, err := st.GetTunnel("t_8f3a"); err == nil {
		t.Fatal("验签失败不应落地隧道")
	}
}

func TestPollOnceIgnoresSameRevision(t *testing.T) {
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	body, _ := json.Marshal(samplePlan())
	sig := base64.StdEncoding.EncodeToString(ed25519.Sign(priv, body))

	c, _ := newTestClient(t, body, sig)
	c.pub = pub
	c.revision = 5 // 已应用

	if err := c.pollOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	if c.rev() != 5 {
		t.Fatalf("相同 revision 不应重复应用，实际 %d", c.rev())
	}
}

func TestRegisterAnnouncesPortCapabilities(t *testing.T) {
	started := bootID()
	instances := make(chan string, 3)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Capabilities []string `json:"capabilities"`
			Revision     int64    `json:"plan_revision"`
			InstanceID   string   `json:"instance_id"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		if !slices.Contains(body.Capabilities, "port_preference_v1") || !slices.Contains(body.Capabilities, "port_release_ack") {
			t.Errorf("注册缺少端口能力: %v", body.Capabilities)
		}
		if !slices.Contains(body.Capabilities, "fulfillment_v1") || len(body.InstanceID) != 32 {
			t.Errorf("注册缺少履约能力或实例标识: %+v", body)
		}
		if !slices.Contains(body.Capabilities, "capacity_v1") {
			t.Errorf("注册缺少容量协议: %v", body.Capabilities)
		}
		instances <- body.InstanceID
		if body.Revision != 8 {
			t.Errorf("注册缺少本地版本: %d", body.Revision)
		}
		_, _ = io.WriteString(w, `{"session_token":"sess-1"}`)
	}))
	defer srv.Close()
	c, st := newTestClient(t, nil, "")
	c.cfg.Master.URL = srv.URL
	c.revision = 8
	if err := c.register(t.Context()); err != nil {
		t.Fatal(err)
	}
	first := <-instances
	if started == "" || bootID() != started {
		t.Fatal("同一进程重复注册必须保留 boot_id")
	}
	p, err := plan.Parse([]byte(`{"node_id":"us2","revision":9,"issued_at":1,"tunnels":[{"tunnel_id":"gone","action":"delete","fulfillment_id":"fresh"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	sum, err := c.rec.Apply(t.Context(), p)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.commitPlan(sum); err != nil {
		t.Fatal(err)
	}
	items, err := st.Pending(1)
	if err != nil || len(items) != 1 {
		t.Fatalf("删除回执未入队: %+v %v", items, err)
	}
	var pending struct {
		Results []map[string]any `json:"results"`
	}
	if err := json.Unmarshal([]byte(items[0].Payload), &pending); err != nil || len(pending.Results) != 1 ||
		pending.Results[0]["instance_id"] != first || pending.Results[0]["fulfillment_id"] != "fresh" || pending.Results[0]["ever_activated"] != false {
		t.Errorf("待发送回执缺少实例或未激活证据: %+v %v", pending, err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	for i, path := range []string{st.Path(), filepath.Join(t.TempDir(), "new.db")} {
		db, err := store.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		restarted := New(c.cfg, db, nil, c.pub, c.log, nil)
		restarted.revision = 8
		if err := restarted.register(t.Context()); err != nil {
			t.Fatal(err)
		}
		if same := <-instances == first; same != (i == 0) {
			t.Fatalf("重启应保留原实例，重建数据库应更换实例: %s", path)
		}
	}
}

func TestHeartbeatReportsPendingImplicitRelease(t *testing.T) {
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	body := []byte(`{"node_id":"us2","revision":5,"issued_at":1,"tunnels":[]}`)
	c, st := newTestClient(t, body, base64.StdEncoding.EncodeToString(ed25519.Sign(priv, body)))
	c.pub = pub
	if err := st.ReservePorts("orphan", "tcp", []int{30001}); err != nil {
		t.Fatal(err)
	}
	busy := true
	probe := func(proto string, port int) error {
		if busy {
			return io.ErrClosedPipe
		}
		return nil
	}
	c.rec = reconcile.New(st, alloc.New(st, []config.Range{{Start: 30000, End: 30010}}, 8, probe), rules.NewSet(), "split", c.log)
	if err := c.pollOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
	check := func(want bool) {
		t.Helper()
		received := make(chan bool, 1)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var payload struct {
				Pending     bool `json:"pending_releases"`
				ControlPort int  `json:"control_port"`
			}
			if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
				t.Error(err)
			}
			if payload.ControlPort != c.cfg.FRP.ControlPort || payload.ControlPort == 0 {
				t.Errorf("心跳控制端口不匹配: %d", payload.ControlPort)
			}
			io.WriteString(w, `{"ok":true}`)
			received <- payload.Pending
		}))
		defer srv.Close()
		c.cfg.Master.URL = srv.URL
		c.heartbeatOnce(t.Context())
		select {
		case got := <-received:
			if got != want {
				t.Fatalf("pending_releases=%v，期望 %v", got, want)
			}
		default:
			t.Fatal("未收到心跳")
		}
	}
	check(true)
	busy = false
	sum, err := c.rec.Apply(t.Context(), &plan.Plan{Revision: 6})
	if err != nil {
		t.Fatal(err)
	}
	if err := c.commitPlan(sum); err != nil {
		t.Fatal(err)
	}
	check(false)
}

func TestHeartbeatKeepsSessionOnUnrelatedErrorContaining401(t *testing.T) {
	c, _ := newTestClient(t, nil, "")
	if err := c.register(t.Context()); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "temporary error 1401", http.StatusServiceUnavailable)
	}))
	defer srv.Close()
	c.cfg.Master.URL = srv.URL
	c.heartbeatOnce(t.Context())
	if c.currentSession() == "" {
		t.Fatal("503 响应中的 401 字样不应清除会话")
	}
}

func TestFailedOutboxWriteDoesNotAdvanceRevision(t *testing.T) {
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	body, _ := json.Marshal(samplePlan())
	c, st := newTestClient(t, body, base64.StdEncoding.EncodeToString(ed25519.Sign(priv, body)))
	c.pub = pub
	if err := st.InTx(func(tx *sql.Tx) error {
		_, err := tx.Exec("CREATE TRIGGER block_enqueue BEFORE INSERT ON outbox BEGIN SELECT RAISE(ABORT, 'blocked'); END")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	err := c.pollOnce(t.Context())
	rev, readErr := st.Meta("plan_revision")
	if err == nil || readErr != nil || c.rev() != 0 || rev != "" {
		t.Fatalf("回执入队失败后应保留旧版本: memory=%d disk=%q err=%v read=%v", c.rev(), rev, err, readErr)
	}
}

func TestDeleteReportRetriedAfterRestart(t *testing.T) {
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	body := []byte(`{"node_id":"us2","revision":5,"issued_at":1,"tunnels":[{"tunnel_id":"gone","action":"delete"}]}`)
	c, st := newTestClient(t, body, base64.StdEncoding.EncodeToString(ed25519.Sign(priv, body)))
	c.pub = pub
	if err := c.pollOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
	var attempts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var payload struct {
			Revision int64              `json:"plan_revision"`
			Results  []reconcile.Result `json:"results"`
		}
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil || payload.Revision != 5 ||
			len(payload.Results) != 1 || payload.Results[0].TunnelID != "gone" || payload.Results[0].State != "deleted" {
			t.Errorf("删除回执错误: %+v %v", payload, err)
		}
		if attempts.Add(1) == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		io.WriteString(w, `{"ok":true,"handled":1}`)
	}))
	defer srv.Close()
	c.cfg.Master.URL = srv.URL
	c.flushReports(t.Context())
	if n, err := st.Len(); err != nil || n != 1 || attempts.Load() != 1 {
		t.Fatalf("上报失败应留在队列: n=%d attempts=%d err=%v", n, attempts.Load(), err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := store.Open(st.Path())
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	// 让已退避的记录立即到期，不依赖真实时钟。
	if err := reopened.InTx(func(tx *sql.Tx) error {
		_, err := tx.Exec("UPDATE outbox SET next_at = 0 WHERE attempts = 1")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	restarted := New(c.cfg, reopened, nil, pub, c.log, nil)
	restarted.session, restarted.sessionExp = c.session, c.sessionExp
	restarted.flushReports(t.Context())
	if n, err := reopened.Len(); err != nil || n != 0 || attempts.Load() != 2 {
		t.Fatalf("重启并上报成功后应清除回执: n=%d attempts=%d err=%v", n, attempts.Load(), err)
	}
}

func TestReportRequiresPositiveAck(t *testing.T) {
	c, st := newTestClient(t, nil, "")
	if err := c.register(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := st.CommitPlan(8, []byte(`{"plan_revision":8}`), false); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"ok":false}`)
	}))
	defer srv.Close()
	c.cfg.Master.URL = srv.URL
	c.flushReports(t.Context())
	if n, err := st.Len(); err != nil || n != 1 {
		t.Fatal("negative acknowledgement lost report")
	}
}

func TestFirstPollChecksHeartbeatBeforePlan(t *testing.T) {
	c, _ := newTestClient(t, nil, "")
	var beats atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/node/register":
			io.WriteString(w, `{"session_token":"sess","ttl_seconds":600}`)
		case "/v1/node/heartbeat":
			var h map[string]any
			if err := json.NewDecoder(r.Body).Decode(&h); err != nil || h["min_port"] != float64(55000) || h["max_port"] != float64(55999) || h["capacity"] != float64(1000) {
				t.Error("missing pool bounds", err)
			}
			beats.Add(1)
			w.WriteHeader(409)
		case "/v1/node/plan":
			t.Error("plan reached with invalid control port")
			w.WriteHeader(304)
		}
	}))
	defer srv.Close()
	c.cfg.Master.URL = srv.URL
	if err := c.pollOnce(t.Context()); err == nil || beats.Load() != 1 {
		t.Fatal("invalid heartbeat not surfaced")
	}
}

func TestFailedHeartbeatResponseStopsFirstPlan(t *testing.T) {
	c, _ := newTestClient(t, nil, "")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/node/register":
			io.WriteString(w, `{"session_token":"sess","ttl_seconds":600}`)
		case "/v1/node/heartbeat":
			io.WriteString(w, `{"ok":false}`)
		case "/v1/node/plan":
			t.Error("invalid heartbeat accepted")
			w.WriteHeader(304)
		}
	}))
	defer srv.Close()
	c.cfg.Master.URL = srv.URL
	if err := c.pollOnce(t.Context()); err == nil {
		t.Fatal("negative heartbeat accepted")
	}
}
