package app

import (
	"context"
	"log/slog"
	"net"
	"path/filepath"
	"strings"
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

func stagedApp(t *testing.T) (*App, *store.Store, *rules.Set) {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "node.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if err := st.PrepareFulfillments(map[string]string{"order": "attempt"}); err != nil {
		t.Fatal(err)
	}
	if err := st.ReservePorts("order", "tcp", []int{30000}); err != nil {
		t.Fatal(err)
	}
	if err := st.SaveTunnels([]store.Tunnel{{ID: "order", Proto: "tcp", PortsWanted: 1, TokenSHA256: strings.Repeat("a", 64), State: plan.StateActive}}, time.Now().Unix()); err != nil {
		t.Fatal(err)
	}
	set := rules.NewSet()
	rec := reconcile.New(st, alloc.New(st, []config.Range{{Start: 30000, End: 30010}}, 8, nil), set, "split", slog.Default())
	if err := rec.RestoreRules(); err != nil {
		t.Fatal(err)
	}
	return &App{rec: rec, st: st, rules: set, log: slog.Default()}, st, set
}

func TestLocalReadinessGatesRestoredRulesUntilFRPSReady(t *testing.T) {
	a, st, set := stagedApp(t)
	var ready atomic.Bool
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		a.waitForLocalReady(ctx, func(context.Context) error {
			if !ready.Load() {
				return net.ErrClosed
			}
			return nil
		})
	}()
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		if set.Len() != 0 {
			t.Fatalf("rules exposed before FRPS readiness: %d", set.Len())
		}
		if _, known, err := st.FirstActivation("order", "attempt"); err != nil || known {
			t.Fatalf("activation confirmed before FRPS readiness: known=%v err=%v", known, err)
		}
		time.Sleep(5 * time.Millisecond)
		break
	}
	ready.Store(true)
	select {
	case <-done:
	case <-time.After(time.Second):
		cancel()
		t.Fatal("local readiness did not publish restored rules")
	}
	cancel()
	if set.Len() != 1 || !a.localReady.Load() {
		t.Fatalf("ready FRPS should publish rules and open sync gate: rules=%d localReady=%v", set.Len(), a.localReady.Load())
	}
	if ts, known, err := st.FirstActivation("order", "attempt"); err != nil || !known || ts <= 0 {
		t.Fatalf("ready local services should confirm activation: ts=%d known=%v err=%v", ts, known, err)
	}
}

func TestPluginListenFailureLeavesRestoredActivationUnknown(t *testing.T) {
	a, st, set := stagedApp(t)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	a.cfg = &config.Config{Plugin: config.PluginConfig{Addr: listener.Addr().String()}}
	if err := a.Run(t.Context()); err == nil {
		t.Fatal("Run should fail when plugin address cannot bind")
	}
	if set.Len() != 0 {
		t.Fatalf("failed plugin bind must not expose restored rules, got %d", set.Len())
	}
	if _, known, err := st.FirstActivation("order", "attempt"); err != nil || known {
		t.Fatalf("failed plugin bind must preserve unknown activation: known=%v err=%v", known, err)
	}
}
