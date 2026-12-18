// Package e2e 用真实的 frps/frpc 二进制做端到端验证。
//
// 需要环境变量：
//
//	FRPS_BIN  配套 frps 0.61.0-22frp2 路径
//	FRPC_BIN  官方 frpc v0.61.x 路径
//
// 未设置时自动跳过（CI 里由 release 流水线注入）。
package e2e

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/RandomEnch/22frp-node/internal/alloc"
	"github.com/RandomEnch/22frp-node/internal/app"
	"github.com/RandomEnch/22frp-node/internal/config"
	"github.com/RandomEnch/22frp-node/internal/frps"
	"github.com/RandomEnch/22frp-node/internal/plan"
	"github.com/RandomEnch/22frp-node/internal/plugin"
	"github.com/RandomEnch/22frp-node/internal/reconcile"
	"github.com/RandomEnch/22frp-node/internal/rules"
	"github.com/RandomEnch/22frp-node/internal/store"
	"github.com/RandomEnch/22frp-node/internal/traffic"
)

const (
	tunnelID = "t_e2e"
	token    = "e2e-secret-token"
)

func TestEndToEndTunnel(t *testing.T) {
	for _, proto := range []string{"tcp", "udp"} {
		t.Run(proto, func(t *testing.T) { exerciseTunnel(t, proto) })
	}
}

func exerciseTunnel(t *testing.T, proto string) {
	if testing.Short() {
		t.Skip("short 模式跳过端到端测试")
	}
	frpsBin := os.Getenv("FRPS_BIN")
	frpcBin := os.Getenv("FRPC_BIN")
	if frpsBin == "" || frpcBin == "" {
		t.Skip("未设置 FRPS_BIN / FRPC_BIN，跳过端到端测试")
	}

	dir := t.TempDir()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	// 1. 端口规划
	controlPort := mustFreePort(t)
	dashPort := mustFreePort(t)
	poolStart := mustFreeRange(t, 3)

	// 2. 本地状态 + 规则
	st, err := store.Open(filepath.Join(dir, "node.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	set := rules.NewSet()
	cfg := config.Default()
	rec := reconcile.New(st, alloc.New(st, []config.Range{{Start: poolStart, End: poolStart + 2}}, 1, app.PortProbe(cfg.FRP.BindAddr)),
		set, "split", logger)

	// 3. 插件服务
	plugLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	plugHandler := plugin.New(set, st, logger)
	plugSrv := &http.Server{Handler: plugHandler}
	go func() { _ = plugSrv.Serve(plugLn) }()
	defer plugSrv.Close()

	// 4. 应用期望状态：一条单端口、10Mbps 的隧道
	hash := sha256.Sum256([]byte(token))
	_, err = rec.Apply(context.Background(), &plan.Plan{
		NodeID: "e2e", Revision: 1, IssuedAt: time.Now().Unix(),
		Tunnels: []plan.Tunnel{{
			ID: tunnelID, Action: plan.ActionUpsert, Proto: proto,
			BandMbps: 10, Ports: 1, TokenSHA256: hex.EncodeToString(hash[:]),
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	ports, _ := st.TunnelPorts(tunnelID)
	if len(ports) != 1 {
		t.Fatalf("端口分配失败: %v", ports)
	}
	remotePort := ports[0]

	// 5. frps
	cfg.NodeID = "e2e"
	cfg.DataDir = dir
	cfg.FRP.Bin = frpsBin
	cfg.FRP.ConfigPath = filepath.Join(dir, "frps.toml")
	cfg.FRP.ControlPort = controlPort
	cfg.FRP.DashboardPort = dashPort
	cfg.FRP.DashboardUser = "e2e"
	cfg.FRP.DashboardPassword = "e2e-pass"
	cfg.FRP.MaxPoolCount = 2
	cfg.FRP.LogLevel = "info"
	cfg.Plugin.Addr = plugLn.Addr().String()
	cfg.Ports.Ranges = []string{fmt.Sprintf("%d-%d", poolStart, poolStart+2)}

	if err := frps.WriteConfig(cfg.FRP.ConfigPath, frps.RenderConfig(cfg, []config.Range{{Start: poolStart, End: poolStart + 2}})); err != nil {
		t.Fatal(err)
	}
	if err := frps.Verify(context.Background(), frpsBin, cfg.FRP.ConfigPath); err != nil {
		t.Fatal(err)
	}

	frpsCmd := exec.Command(frpsBin, "-c", cfg.FRP.ConfigPath)
	var frpsLog strings.Builder
	frpsCmd.Stdout = &frpsLog
	frpsCmd.Stderr = &frpsLog
	if err := frpsCmd.Start(); err != nil {
		t.Fatalf("启动 frps 失败: %v", err)
	}
	defer kill(frpsCmd)
	waitPort(t, fmt.Sprintf("127.0.0.1:%d", controlPort), 10*time.Second, &frpsLog)

	// 6. 本地回显服务（被穿透的目标）
	var echoPort int
	if proto == "udp" {
		pc, err := net.ListenPacket("udp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer pc.Close()
		echoPort = pc.LocalAddr().(*net.UDPAddr).Port
		go func() {
			buf := make([]byte, 1024)
			for {
				n, addr, err := pc.ReadFrom(buf)
				if err != nil {
					return
				}
				_, _ = pc.WriteTo(buf[:n], addr)
			}
		}()
	} else {
		echoLn, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer echoLn.Close()
		go echo(echoLn)
		echoPort = echoLn.Addr().(*net.TCPAddr).Port
	}

	// 7. frpc
	frpcCfg := filepath.Join(dir, "frpc.toml")
	writeFile(t, frpcCfg, fmt.Sprintf(`serverAddr = "127.0.0.1"
serverPort = %d
user = %q
metadatas.token = %q
transport.tcpMux = false

[[proxies]]
name = %q
type = %q
localIP = "127.0.0.1"
localPort = %d
remotePort = %d
`, controlPort, tunnelID, token, fmt.Sprintf("%s-%d", tunnelID, remotePort), proto, echoPort, remotePort))

	frpcCmd := exec.Command(frpcBin, "-c", frpcCfg)
	var frpcLog strings.Builder
	frpcCmd.Stdout = &frpcLog
	frpcCmd.Stderr = &frpcLog
	if err := frpcCmd.Start(); err != nil {
		t.Fatalf("启动 frpc 失败: %v", err)
	}
	defer kill(frpcCmd)

	dash := frps.NewDashboard("127.0.0.1", dashPort, cfg.FRP.DashboardUser, cfg.FRP.DashboardPassword)

	// 8. 等代理上线
	wantSuffix := fmt.Sprintf("%s-%d", tunnelID, remotePort)
	deadline := time.Now().Add(15 * time.Second)
	for {
		list, err := dash.Proxies(context.Background(), proto)
		if err == nil {
			for _, p := range list {
				// frps 会把代理名包装成 "<user>.<name>"
				if strings.HasSuffix(p.Name, wantSuffix) && p.Status == "online" {
					goto online
				}
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("代理未上线\nfrps:\n%s\nfrpc:\n%s", frpsLog.String(), frpcLog.String())
		}
		time.Sleep(200 * time.Millisecond)
	}
online:

	// 9. 通过隧道访问回显服务
	conn, err := net.DialTimeout(proto, fmt.Sprintf("127.0.0.1:%d", remotePort), 5*time.Second)
	if err != nil {
		t.Fatalf("连接隧道端口失败: %v", err)
	}
	if _, err := conn.Write([]byte("ping-over-tunnel")); err != nil {
		t.Fatal(err)
	}
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	buf := make([]byte, 64)
	n, err := conn.Read(buf)
	if err != nil {
		t.Fatalf("读取回显失败: %v", err)
	}
	if string(buf[:n]) != "ping-over-tunnel" {
		t.Fatalf("回显内容不一致: %q", string(buf[:n]))
	}
	if proto == "tcp" {
		time.Sleep(100 * time.Millisecond)
		dashStats, err := dash.Proxies(t.Context(), proto)
		if err != nil || len(dashStats) != 1 || dashStats[0].TodayTrafficOut != 16 {
			t.Errorf("open connection traffic missing: %v", err)
		}
	}
	conn.Close()

	// 10. 连接关闭后不应重复结算
	time.Sleep(1500 * time.Millisecond)
	// 等待 Dashboard 与本地统计一致。
	collector := traffic.New(dash, st, logger, time.Second)
	var rx, tx int64
	for i := 0; i < 25; i++ {
		if err := collector.Poll(context.Background()); err != nil {
			t.Fatalf("流量采集失败: %v", err)
		}
		rx, tx, _ = st.TrafficSum(tunnelID, time.Now().Add(-time.Hour).Unix(), time.Now().Add(time.Hour).Unix())
		if rx > 0 || tx > 0 {
			break
		}
		time.Sleep(200 * time.Millisecond)
	}
	if rx != 16 || tx != 16 {
		t.Fatalf("流量未记账: rx=%d tx=%d", rx, tx)
	}

	// 11. 检查服务端连接数和规则变更。
	info, err := dash.ServerInfo(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if info.CurConns != 0 {
		t.Fatalf("连接已关闭，curConns 期望 0，实际 %d", info.CurConns)
	}
	t.Logf("端到端通过：隧道端口=%d 流量 rx=%d tx=%d", remotePort, rx, tx)
	update := plan.Tunnel{ID: tunnelID, Action: plan.ActionUpsert, Proto: proto, BandMbps: 20,
		Ports: 1, TokenSHA256: hex.EncodeToString(hash[:]), ChangeID: "upgrade-1"}
	apply := func(revision int64, tunnel plan.Tunnel) reconcile.Summary {
		result, err := rec.Apply(t.Context(), &plan.Plan{NodeID: "e2e", Revision: revision,
			IssuedAt: time.Now().Unix(), Tunnels: []plan.Tunnel{tunnel}})
		if err != nil || len(result.Results) != 1 {
			t.Fatalf("apply %d: %+v %v", revision, result, err)
		}
		return result
	}
	changed := apply(2, update)
	if rule, ok := set.Get(tunnelID); !ok || rule.BandMbps != 20 || changed.Results[0].FirstAppliedAt == 0 {
		t.Fatalf("未确认带宽变更: %+v", changed)
	}
	stop := plan.Tunnel{ID: tunnelID, Action: plan.ActionDelete}
	pending := apply(3, stop)
	if !pending.PendingReleases || pending.Results[0].State != plan.StateDeleting {
		t.Fatalf("监听期间提前确认释放: %+v", pending)
	}
	if err := frpcCmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	deadline = time.Now().Add(10 * time.Second)
	for rev := int64(4); ; rev++ {
		time.Sleep(100 * time.Millisecond)
		result := apply(rev, stop)
		if result.Results[0].State == plan.StateDeleted && !result.PendingReleases {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("未完成释放: %+v", result)
		}
	}
	if ports, err := st.TunnelPorts(tunnelID); err != nil || len(ports) != 0 {
		t.Fatalf("残留端口: %v %v", ports, err)
	}
	if err := collector.Poll(t.Context()); err != nil {
		t.Fatal(err)
	}
	afterRx, afterTx, err := st.TrafficSum(tunnelID, 0, time.Now().Unix()+3600)
	if err != nil || afterRx != rx || afterTx != tx {
		t.Fatalf("offline dashboard counted again: %d/%d -> %d/%d (%v)", rx, tx, afterRx, afterTx, err)
	}
}

// Keep the echo connection alive while sampling.
func echo(ln net.Listener) {
	for {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		go func() {
			defer c.Close()
			buf := make([]byte, 1024)
			n, err := c.Read(buf)
			if err != nil {
				return
			}
			_, _ = c.Write(buf[:n])
			_, _ = io.Copy(io.Discard, c)
		}()
	}
}

func kill(cmd *exec.Cmd) {
	if cmd == nil || cmd.Process == nil {
		return
	}
	_ = cmd.Process.Kill()
	_, _ = cmd.Process.Wait()
}

func mustFreePort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	return ln.Addr().(*net.TCPAddr).Port
}

func mustFreeRange(t *testing.T, n int) int {
	t.Helper()
	for base := 20000; base < 60000-n; base += 7 {
		ok := true
		for i := 0; i < n; i++ {
			ln, err := net.Listen("tcp", fmt.Sprintf("0.0.0.0:%d", base+i))
			if err != nil {
				ok = false
				break
			}
			ln.Close()
		}
		if ok {
			return base
		}
	}
	t.Fatal("找不到连续空闲端口")
	return 0
}

func waitPort(t *testing.T, addr string, timeout time.Duration, logs *strings.Builder) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		c, err := net.DialTimeout("tcp", addr, 200*time.Millisecond)
		if err == nil {
			c.Close()
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("等待 %s 超时\n%s", addr, logs.String())
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}
