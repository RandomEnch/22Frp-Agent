package reconcile

import (
	"context"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/RandomEnch/22frp-node/internal/alloc"
	"github.com/RandomEnch/22frp-node/internal/config"
	"github.com/RandomEnch/22frp-node/internal/plan"
	"github.com/RandomEnch/22frp-node/internal/rules"
	"github.com/RandomEnch/22frp-node/internal/store"
)

func TestRestoreRulesStagesUntilPublished(t *testing.T) {
	st, err := store.Open(t.TempDir() + "/node.db")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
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
	r := New(st, alloc.New(st, []config.Range{{Start: 30000, End: 30010}}, 8, nil), set, "split", slog.Default())
	if err := r.RestoreRules(); err != nil {
		t.Fatal(err)
	}
	if set.Len() != 0 {
		t.Fatalf("restore must not expose rules before readiness, got %d", set.Len())
	}
	if _, known, err := st.FirstActivation("order", "attempt"); err != nil || known {
		t.Fatalf("staging must not confirm activation: known=%v err=%v", known, err)
	}
	if err := r.PublishRestoredRules(); err != nil {
		t.Fatal(err)
	}
	if set.Len() != 1 {
		t.Fatalf("publish should expose restored rule, got %d", set.Len())
	}
	if ts, known, err := st.FirstActivation("order", "attempt"); err != nil || !known || ts <= 0 {
		t.Fatalf("publish should confirm activation: ts=%d known=%v err=%v", ts, known, err)
	}
}

func TestApplyExpiresBetweenPersistenceAndPublication(t *testing.T) {
	st, err := store.Open(t.TempDir() + "/node.db")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	set := rules.NewSet()
	r := New(st, alloc.New(st, []config.Range{{Start: 30000, End: 30010}}, 8, nil), set, "split", slog.Default())
	if err := st.PrepareFulfillments(map[string]string{"order": "attempt"}); err != nil {
		t.Fatal(err)
	}
	first := time.Unix(100, 0)
	deadline := int64(102)
	calls := 0
	r.now = func() time.Time {
		calls++
		if calls >= 3 {
			return time.Unix(deadline, 0)
		}
		return first
	}
	p := &plan.Plan{Revision: 1, Tunnels: []plan.Tunnel{{ID: "order", FulfillmentID: "attempt", ChangeID: "change", Action: plan.ActionUpsert, Proto: "tcp", Ports: 1, ExpireAt: deadline, TokenSHA256: strings.Repeat("a", 64)}}}
	sum, err := r.Apply(context.Background(), p)
	if err != nil {
		t.Fatal(err)
	}
	if sum.Active != 0 || sum.Failed != 1 || len(sum.Results) != 1 || sum.Results[0].State != plan.StateFailed || set.Len() != 0 {
		t.Fatalf("expired tunnel must not be reported or published active: summary=%+v rules=%d", sum, set.Len())
	}
	if ts, _, err := st.FirstActivation("order", "attempt"); err != nil || ts != 0 {
		t.Fatalf("expired tunnel must not receive first-activation timestamp: ts=%d err=%v", ts, err)
	}
	if ts, err := st.DeliveryTime("order", "change"); err != nil || ts != 0 {
		t.Fatalf("expired tunnel must not receive delivery timestamp: ts=%d err=%v", ts, err)
	}
	if absent, err := st.NeverPublished("change"); err != nil || absent {
		t.Fatalf("after writing delivery intent the conservative result is unknown: absent=%v err=%v", absent, err)
	}
}
