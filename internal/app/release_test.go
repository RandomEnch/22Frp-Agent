package app

import (
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"testing"

	"github.com/RandomEnch/22frp-node/internal/alloc"
	"github.com/RandomEnch/22frp-node/internal/config"
	"github.com/RandomEnch/22frp-node/internal/plan"
	"github.com/RandomEnch/22frp-node/internal/reconcile"
	"github.com/RandomEnch/22frp-node/internal/rules"
	"github.com/RandomEnch/22frp-node/internal/store"
)

func TestReleaseAckRequiresSuccessfulBind(t *testing.T) {
	for _, host := range []string{"127.0.0.1", config.Default().FRP.BindAddr} {
		for _, proto := range []string{"tcp", "udp"} {
			t.Run(host+"/"+proto, func(t *testing.T) {
				st, err := store.Open(filepath.Join(t.TempDir(), "node.db"))
				if err != nil {
					t.Fatal(err)
				}
				defer st.Close()
				var listener io.Closer
				var port int
				if proto == "tcp" {
					ln, err := net.Listen("tcp", net.JoinHostPort(host, "0"))
					if err != nil {
						t.Fatal(err)
					}
					listener, port = ln, ln.Addr().(*net.TCPAddr).Port
				} else {
					pc, err := net.ListenPacket("udp", net.JoinHostPort(host, "0"))
					if err != nil {
						t.Fatal(err)
					}
					listener, port = pc, pc.LocalAddr().(*net.UDPAddr).Port
				}
				defer listener.Close()
				if err := st.ReservePorts("old", proto, []int{port}); err != nil {
					t.Fatal(err)
				}
				a := alloc.New(st, []config.Range{{Start: port, End: port}}, 1, PortProbe(host))
				r := reconcile.New(st, a, rules.NewSet(), "split", slog.New(slog.NewTextHandler(io.Discard, nil)))
				p := &plan.Plan{Revision: 1, Tunnels: []plan.Tunnel{{ID: "old", Action: plan.ActionDelete}}}
				sum, err := r.Apply(t.Context(), p)
				if err != nil || !sum.PendingReleases || len(sum.Results) != 1 || sum.Results[0].State != "deleting" {
					t.Fatalf("监听期间不可确认释放: %+v, %v", sum, err)
				}
				if err := listener.Close(); err != nil {
					t.Fatal(err)
				}
				p.Revision++
				sum, err = r.Apply(t.Context(), p)
				if err != nil || sum.PendingReleases || len(sum.Results) != 1 || sum.Results[0].State != "deleted" {
					t.Fatalf("关闭监听后应确认释放: %+v, %v", sum, err)
				}
			})
		}
	}
}

func TestLostDatabaseMustNotSilentlyReplaceIdentity(t *testing.T) {
	cfg := config.Default()
	cfg.DataDir = t.TempDir()
	cfg.FRP.Bin = filepath.Join(cfg.DataDir, "not-installed")
	cfg.FRP.ConfigPath = filepath.Join(cfg.DataDir, "frps.toml")
	path := filepath.Join(cfg.DataDir, "node.db")
	_, _ = New(cfg, slog.Default())
	if _, err := os.Stat(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if _, err := New(cfg, slog.Default()); err == nil {
		t.Fatal("startup should fail")
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("missing identity database was recreated")
	}
}
