package reconcile_test

import (
	"log/slog"
	"testing"
	"time"

	"github.com/RandomEnch/22frp-node/internal/alloc"
	"github.com/RandomEnch/22frp-node/internal/config"
	"github.com/RandomEnch/22frp-node/internal/plan"
	"github.com/RandomEnch/22frp-node/internal/reconcile"
	"github.com/RandomEnch/22frp-node/internal/rules"
	"github.com/RandomEnch/22frp-node/internal/store"
)

func TestPendingActivationIsConfirmedOnlyAfterRestartPublishesRule(t *testing.T) {
	r, st, set := newRec(t)
	if err := st.PrepareFulfillments(map[string]string{"order": "attempt-1"}); err != nil {
		t.Fatal(err)
	}
	if err := st.ReservePorts("order", "tcp", []int{30000}); err != nil {
		t.Fatal(err)
	}
	if err := st.SaveTunnels([]store.Tunnel{{ID: "order", Proto: "tcp", PortsWanted: 1, TokenSHA256: tokenHash, State: plan.StateActive}}, time.Now().Unix()); err != nil {
		t.Fatal(err)
	}
	if ts, known, err := st.FirstActivation("order", "attempt-1"); err != nil || known || ts != 0 {
		t.Fatalf("before publication activation must be unknown: ts=%d known=%v err=%v", ts, known, err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := store.Open(st.Path())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = reopened.Close() })
	set = rules.NewSet()
	r = reconcile.New(reopened, alloc.New(reopened, []config.Range{{Start: 30000, End: 30010}}, 8, nil), set, "split", slog.Default())
	if err := r.ReloadRules(); err != nil {
		t.Fatal(err)
	}
	ts, known, err := reopened.FirstActivation("order", "attempt-1")
	if err != nil || !known || ts <= 0 || set.Len() != 1 {
		t.Fatalf("restart publication must confirm activation: ts=%d known=%v rules=%d err=%v", ts, known, set.Len(), err)
	}
}

func TestExpiredPendingActivationRemainsUnknownAfterRestart(t *testing.T) {
	_, st, _ := newRec(t)
	if err := st.PrepareFulfillments(map[string]string{"order": "attempt-1"}); err != nil {
		t.Fatal(err)
	}
	if err := st.ReservePorts("order", "tcp", []int{30000}); err != nil {
		t.Fatal(err)
	}
	if err := st.SaveTunnels([]store.Tunnel{{ID: "order", Proto: "tcp", PortsWanted: 1, TokenSHA256: tokenHash, ExpireAt: time.Now().Unix() - 1, State: plan.StateActive}}, time.Now().Unix()); err != nil {
		t.Fatal(err)
	}
	r, set := reopenOrder(t, st)
	if set.Len() != 0 {
		t.Fatalf("expired rule must not be published during recovery, got %d", set.Len())
	}
	if err := r.Expire(); err != nil {
		t.Fatal(err)
	}
	check, err := store.Open(st.Path())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = check.Close() })
	ts, known, err := check.FirstActivation("order", "attempt-1")
	if err != nil || known || ts != 0 {
		t.Fatalf("expired unpublished activation must remain unknown: ts=%d known=%v err=%v", ts, known, err)
	}
}

func TestFirstFailedActivationRemainsKnownNeverActivated(t *testing.T) {
	r, st, _ := newRec(t)
	p := orderPlan(t, 1, createOrder)
	p.Tunnels[0].TokenSHA256 = "invalid"
	got := orderReport(t, r, p, "failed")
	if got["ever_activated"] != false || got["first_activated_at"] != nil {
		t.Fatalf("first failed activation must remain known inactive without a timestamp: %v", got)
	}
	ts, known, err := st.FirstActivation("order", "attempt-1")
	if err != nil || !known || ts != 0 {
		t.Fatalf("failed attempt evidence should be known inactive: ts=%d known=%v err=%v", ts, known, err)
	}
}
