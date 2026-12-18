// Package app 负责把所有组件装配起来并管理生命周期。
package app

import (
	"context"
	"crypto/ed25519"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/RandomEnch/22frp-node/internal/adminapi"
	"github.com/RandomEnch/22frp-node/internal/alloc"
	"github.com/RandomEnch/22frp-node/internal/config"
	"github.com/RandomEnch/22frp-node/internal/frps"
	"github.com/RandomEnch/22frp-node/internal/metrics"
	"github.com/RandomEnch/22frp-node/internal/plan"
	"github.com/RandomEnch/22frp-node/internal/plugin"
	"github.com/RandomEnch/22frp-node/internal/reconcile"
	"github.com/RandomEnch/22frp-node/internal/rules"
	"github.com/RandomEnch/22frp-node/internal/store"
	nodesync "github.com/RandomEnch/22frp-node/internal/sync"
	"github.com/RandomEnch/22frp-node/internal/traffic"
)

// App 是节点端运行时。
type App struct {
	cfg *config.Config
	log *slog.Logger

	st      *store.Store
	rec     *reconcile.Reconciler
	rules   *rules.Set
	sup     *frps.Supervisor
	plug    *plugin.Handler
	sync    *nodesync.Client
	metrics *metrics.Collector
	traffic *traffic.Collector

	pluginSrv  *http.Server
	adminSrv   *http.Server
	dash       *frps.Dashboard
	localReady atomic.Bool
}

// New 按配置装配运行时；任一步失败都会返回可读的错误。
func New(cfg *config.Config, log *slog.Logger) (*App, error) {
	ranges, _, err := cfg.PortRanges()
	if err != nil {
		return nil, err
	}

	dbPath := filepath.Join(cfg.DataDir, "node.db")
	identityPath := filepath.Join(cfg.DataDir, "node.identity")
	identity, err := os.ReadFile(identityPath)
	if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	if err == nil {
		if info, statErr := os.Stat(dbPath); statErr != nil || info.Size() == 0 {
			return nil, errors.New("已有节点身份但数据库缺失，请停机核查")
		}
	}
	st, err := store.Open(dbPath)
	if err != nil {
		return nil, err
	}
	expected := cfg.NodeID + "\n" + st.InstanceID() + "\n"
	if identity == nil {
		if err := os.WriteFile(identityPath, []byte(expected), 0600); err != nil {
			st.Close()
			return nil, err
		}
	} else if string(identity) != expected {
		st.Close()
		return nil, errors.New("节点代号或 SQLite 实例与 node.identity 不一致，请核对数据卷")
	}

	rs := rules.NewSet()
	a := &App{cfg: cfg, log: log, st: st, rules: rs}

	a.rec = reconcile.New(st, alloc.New(st, ranges, cfg.Ports.MaxPerTunnel, PortProbe(cfg.FRP.BindAddr)), rs, cfg.Limits.Mode, log)
	if err := a.rec.RestoreRules(); err != nil {
		st.Close()
		return nil, fmt.Errorf("加载本地隧道规则失败: %w", err)
	}

	actual, err := frps.Version(context.Background(), cfg.FRP.Bin)
	if err != nil {
		st.Close()
		return nil, err
	}
	if actual != "0.61.0-22frp2" && (actual != "0.61.0" && actual != "0.61.0-22frp1" || cfg.Limits.Mode == config.LimitModeTunnel) {
		st.Close()
		return nil, fmt.Errorf("不兼容的 frps 版本 %s，请使用 make package 配套版本", actual)
	}
	cfg.FRP.Version = "v" + actual
	// frps 配置：先生成、再校验、最后才启动。
	frpsCfg := frps.RenderConfig(cfg, ranges)
	if err := frps.WriteConfig(cfg.FRP.ConfigPath, frpsCfg); err != nil {
		st.Close()
		return nil, err
	}
	if err := frps.Verify(context.Background(), cfg.FRP.Bin, cfg.FRP.ConfigPath); err != nil {
		st.Close()
		return nil, fmt.Errorf("%w（提示：确认 frp.bin 指向可执行的 frps v0.61.x）", err)
	}

	a.plug = plugin.New(rs, st, log)
	a.dash = frps.NewDashboard(cfg.FRP.DashboardAddr, cfg.FRP.DashboardPort,
		cfg.FRP.DashboardUser, cfg.FRP.DashboardPassword)
	a.sup = frps.NewSupervisor(cfg.FRP.Bin, cfg.FRP.ConfigPath, log)
	a.metrics = metrics.New("")
	a.traffic = traffic.New(a.dash, st, log, 30*time.Second)

	a.sup.BeforeStart = a.traffic.ResetCounters
	var pub ed25519.PublicKey
	if cfg.Master.PublicKey != "" {
		pub, err = plan.ParsePublicKey(cfg.Master.PublicKey)
		if err != nil {
			st.Close()
			return nil, err
		}
	}
	a.sync = nodesync.New(cfg, st, a.rec, pub, log, a.metrics.Sample)

	a.sync.Ready = func(ctx context.Context) error {
		if !a.localReady.Load() {
			return errors.New("本机服务尚未就绪")
		}
		return a.frpsReady(ctx)
	}
	a.pluginSrv = &http.Server{
		Addr:              cfg.Plugin.Addr,
		Handler:           a.plug,
		ReadHeaderTimeout: 5 * time.Second,
	}
	a.adminSrv = &http.Server{
		Addr: cfg.Admin.Addr,
		Handler: adminapi.New(adminapi.Deps{
			NodeID:     cfg.NodeID,
			FRPVersion: cfg.FRP.Version,
			StartedAt:  time.Now(),
			Store:      st,
			Supervisor: a.sup,
			Dashboard:  a.dash,
			Sync:       a.sync,
			Rules:      rs,
			Plugin:     a.plug,
			Metrics:    a.metrics.Sample,
			Drain:      a.sync.Drain,
		}).Handler(),
		ReadHeaderTimeout: 5 * time.Second,
	}
	return a, nil
}

func (a *App) frpsReady(ctx context.Context) error {
	if !a.sup.Status().Running {
		return frps.ErrNotRunning
	}
	_, err := a.dash.ServerInfo(ctx)
	return err
}

// Run 启动所有组件并阻塞到 ctx 取消。
func (a *App) Run(ctx context.Context) error {
	plugLn, err := net.Listen("tcp", a.cfg.Plugin.Addr)
	if err != nil {
		return fmt.Errorf("监听插件地址 %s 失败: %w", a.cfg.Plugin.Addr, err)
	}
	adminLn, err := net.Listen("tcp", a.cfg.Admin.Addr)
	if err != nil {
		plugLn.Close()
		return fmt.Errorf("监听管理地址 %s 失败: %w", a.cfg.Admin.Addr, err)
	}

	var wg sync.WaitGroup
	run := func(name string, fn func()) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			fn()
			a.log.Debug("组件已退出", "name", name)
		}()
	}

	run("plugin", func() {
		if err := a.pluginSrv.Serve(plugLn); err != nil && !errors.Is(err, http.ErrServerClosed) {
			a.log.Error("插件服务异常退出", "error", err)
		}
	})
	run("admin", func() {
		if err := a.adminSrv.Serve(adminLn); err != nil && !errors.Is(err, http.ErrServerClosed) {
			a.log.Error("管理接口异常退出", "error", err)
		}
	})
	// Keep frps alive for the final sample when a managed service is stopped.
	frpsCtx, stopFRPS := context.WithCancel(context.WithoutCancel(ctx))
	defer stopFRPS()
	run("frps", func() { _ = a.sup.Run(frpsCtx) })
	run("local-ready", func() { a.waitForLocalReady(ctx, a.frpsReady) })
	run("traffic", func() { a.traffic.Run(ctx) })
	run("sync", func() { a.sync.Run(ctx) })
	run("expire", func() { a.expireLoop(ctx) })

	a.log.Info("节点已启动",
		"node_id", a.cfg.NodeID, "frp_control_port", a.cfg.FRP.ControlPort,
		"plugin", a.cfg.Plugin.Addr, "admin", a.cfg.Admin.Addr,
		"master", orOffline(a.cfg.Master.URL))

	<-ctx.Done()
	a.log.Info("收到退出信号，开始关闭")

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if a.sup.Status().Running {
		if err := a.traffic.Poll(shutdownCtx); err != nil {
			a.log.Warn("退出前流量采集失败", "error", err)
		}
	}
	stopFRPS()
	_ = a.pluginSrv.Shutdown(shutdownCtx)
	_ = a.adminSrv.Shutdown(shutdownCtx)

	wg.Wait()
	if err := a.st.Close(); err != nil {
		a.log.Warn("关闭数据库失败", "error", err)
	}
	a.log.Info("节点已退出")
	return nil
}

func (a *App) waitForLocalReady(ctx context.Context, ready func(context.Context) error) {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		if err := ctx.Err(); err != nil {
			return
		}
		if err := ready(ctx); err == nil {
			if err := a.rec.PublishRestoredRules(); err != nil {
				a.log.Warn("发布恢复规则失败，将重试", "error", err)
			} else {
				a.localReady.Store(true)
				return
			}
		} else {
			a.log.Debug("本机服务尚未就绪", "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// expireLoop 周期性把过期隧道置为失效；frpc 下一次 Ping 会被拒绝并断开。
func (a *App) expireLoop(ctx context.Context) {
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if err := a.rec.Expire(); err != nil {
				a.log.Warn("处理过期隧道失败", "error", err)
			}
		}
	}
}

// PortProbe 使用与 frps 相同的监听地址，避免在支持通配地址与具体地址
// 共用端口的系统上错误确认释放。
func PortProbe(bindAddr string) alloc.Probe {
	return func(proto string, port int) error {
		addr := net.JoinHostPort(bindAddr, strconv.Itoa(port))
		if proto == "udp" {
			pc, err := net.ListenPacket("udp", addr)
			if err != nil {
				return err
			}
			return pc.Close()
		}
		ln, err := net.Listen("tcp", addr)
		if err != nil {
			return err
		}
		return ln.Close()
	}
}

func orOffline(s string) string {
	if s == "" {
		return "offline"
	}
	return s
}
