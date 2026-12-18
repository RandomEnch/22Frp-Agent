package reconcile_test

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"log/slog"
	"net"
	"syscall"
	"testing"
	"time"

	"github.com/RandomEnch/22frp-node/internal/alloc"
	"github.com/RandomEnch/22frp-node/internal/config"
	"github.com/RandomEnch/22frp-node/internal/plan"
	"github.com/RandomEnch/22frp-node/internal/reconcile"
	"github.com/RandomEnch/22frp-node/internal/rules"
	"github.com/RandomEnch/22frp-node/internal/store"
)

func orderPlan(t *testing.T, rev int64, fields string) *plan.Plan {
	t.Helper()
	p, err := plan.Parse(fmt.Appendf(nil, `{"node_id":"node","revision":%d,"issued_at":1,"tunnels":[{"tunnel_id":"order","fulfillment_id":"attempt-1",%s}]}`, rev, fields))
	if err != nil {
		t.Fatal(err)
	}
	return p
}

const (
	createOrder = `"action":"upsert","ports":1,"proto":"tcp","token_sha256":"` + tokenHash + `"`
	cancelOrder = `"action":"delete"`
)

func orderReport(t *testing.T, r *reconcile.Reconciler, p *plan.Plan, state string) map[string]any {
	t.Helper()
	sum, err := r.Apply(t.Context(), p)
	if err != nil || len(sum.Results) != 1 || sum.Results[0].State != state {
		t.Fatalf("期望 %s 回执，实际 %+v, %v", state, sum, err)
	}
	raw, err := json.Marshal(sum.Results[0])
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	if got["fulfillment_id"] != "attempt-1" || got["instance_id"] == nil || got["instance_id"] == "" {
		t.Fatalf("缺少履约标识或节点实例: %s", raw)
	}
	return got
}

func reopenOrder(t *testing.T, st *store.Store) (*reconcile.Reconciler, *rules.Set) {
	t.Helper()
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := store.Open(st.Path())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = reopened.Close() })
	set := rules.NewSet()
	r := reconcile.New(reopened, alloc.New(reopened, []config.Range{{Start: 30000, End: 30010}}, 8, nil), set, "split", slog.Default())
	if err := r.ReloadRules(); err != nil {
		t.Fatal(err)
	}
	return r, set
}

func TestFulfillmentSurvivesFailureRestartAndRepeatedDeletion(t *testing.T) {
	r, st, set := newRec(t)
	start := time.Now().Unix()
	first := orderReport(t, r, orderPlan(t, 1, createOrder), "active")
	ts, ok := first["first_activated_at"].(float64)
	if !ok || int64(ts) < start || int64(ts) > time.Now().Unix() || first["ever_activated"] != true || set.Len() != 1 {
		t.Fatalf("缺少首次激活证据: %v", first)
	}
	// 模拟一分钟前的首次激活，避免同秒重试掩盖时间戳被覆盖的问题。
	if err := st.InTx(func(tx *sql.Tx) error {
		_, err := tx.Exec("UPDATE tunnel_fulfillment SET first_activated_at=first_activated_at-60 WHERE tunnel_id='order'")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	ts -= 60
	p := orderPlan(t, 2, createOrder)
	p.Tunnels[0].Ports = 9
	failed := orderReport(t, r, p, "failed")
	if failed["error_code"] != "INVALID_CONFIG" || set.Len() != 0 {
		t.Fatalf("应报告本机端口上限: %v", failed)
	}
	again := orderReport(t, r, orderPlan(t, 3, createOrder), "active")
	deleted := orderReport(t, r, orderPlan(t, 4, cancelOrder), "deleted")
	r, _ = reopenOrder(t, st)
	repeated := orderReport(t, r, orderPlan(t, 5, cancelOrder), "deleted")
	for _, got := range []map[string]any{failed, again, deleted, repeated} {
		if got["first_activated_at"] != ts || got["ever_activated"] != true || got["instance_id"] != first["instance_id"] {
			t.Fatalf("首次激活证据改变: %v -> %v", first, got)
		}
	}
}

func TestDeliveryEvidenceIndependentOfOriginalOrder(t *testing.T) {
	r, st, _ := newRec(t)
	first := orderReport(t, r, orderPlan(t, 1, createOrder+`,"change_id":"one"`), "active")
	if first["change_id"] != "one" || first["first_applied_at"] == nil {
		t.Fatalf("missing first delivery: %+v", first)
	}
	if err := st.InTx(func(tx *sql.Tx) error {
		_, err := tx.Exec("UPDATE service_delivery SET first_applied_at=1 WHERE change_id='one'")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	r, _ = reopenOrder(t, st)
	retry := orderReport(t, r, orderPlan(t, 2, createOrder+`,"change_id":"one"`), "active")
	second := orderReport(t, r, orderPlan(t, 3, createOrder+`,"change_id":"two"`), "active")
	if retry["first_applied_at"] != float64(1) || second["first_applied_at"] == nil ||
		second["first_applied_at"] == retry["first_applied_at"] || second["first_activated_at"] != first["first_activated_at"] {
		t.Fatalf("delivery evidence mixed: %+v %+v", retry, second)
	}
}

func TestFulfillmentLegacyActivationInvalidatesEarlierNegative(t *testing.T) {
	r, st, _ := newRec(t)
	p := orderPlan(t, 1, createOrder)
	p.Tunnels[0].Ports = 9
	orderReport(t, r, p, "failed")
	// 回退旧版 Agent 后，旧版可以直接激活却不会更新履约证据。
	if err := st.ReservePorts("order", "tcp", []int{30001}); err != nil {
		t.Fatal(err)
	}
	if err := st.UpsertTunnel(store.Tunnel{ID: "order", Proto: "tcp", PortsWanted: 1, TokenSHA256: tokenHash, State: plan.StateActive}); err != nil {
		t.Fatal(err)
	}
	r, set := reopenOrder(t, st)
	if set.Len() != 1 {
		t.Fatal("旧版规则应该可恢复")
	}
	got := orderReport(t, r, orderPlan(t, 2, cancelOrder), "deleted")
	if got["ever_activated"] == false {
		t.Fatalf("旧版曾激活，不能继续声称从未激活: %v", got)
	}
}

func TestFulfillmentDeleteBeforeFirstPlanAndLegacyUnknown(t *testing.T) {
	for _, legacy := range []bool{false, true} {
		r, st, _ := newRec(t)
		var want any = false
		if legacy {
			want = nil
			if err := st.UpsertTunnel(store.Tunnel{ID: "order", Proto: "tcp", State: plan.StateFailed}); err != nil {
				t.Fatal(err)
			}
		}
		for rev := int64(1); rev <= 2; rev++ {
			got := orderReport(t, r, orderPlan(t, rev, cancelOrder), "deleted")
			if got["ever_activated"] != want || got["first_activated_at"] != nil {
				t.Fatalf("旧记录=%v，删除履约证据应为 %v: %v", legacy, want, got)
			}
		}
	}
}

func TestFulfillmentInvalidRuleNeverActivates(t *testing.T) {
	for _, reason := range []string{"bad-token", "expired"} {
		r, st, set := newRec(t)
		p := orderPlan(t, 1, createOrder)
		if reason == "bad-token" {
			p.Tunnels[0].TokenSHA256 = "oops"
		} else {
			p.Tunnels[0].ExpireAt = 1
		}
		got := orderReport(t, r, p, "failed")
		ports, err := st.TunnelPorts("order")
		if err != nil || len(ports) != 0 || set.Len() != 0 || got["error_code"] != "INVALID_CONFIG" || got["ever_activated"] != false || got["first_activated_at"] != nil {
			t.Fatalf("%s 不可激活: %v ports=%v err=%v", reason, got, ports, err)
		}
	}
}

func TestFulfillmentBackoffSkipsFailedTunnelOnly(t *testing.T) {
	r, st, _ := newRec(t)
	p := orderPlan(t, 1, createOrder)
	busy := plan.Tunnel{ID: "occupied", Action: plan.ActionUpsert, Proto: "tcp", Ports: 8, PreferPort: 30000, TokenSHA256: tokenHash}
	p.Tunnels[0].Ports = 8
	p.Tunnels = append(p.Tunnels, busy)
	sum, err := r.Apply(t.Context(), p)
	if err != nil || sum.Failed != 1 || sum.Active != 1 {
		t.Fatalf("应报告一次端口不足: %+v %v", sum, err)
	}
	raw, err := json.Marshal(sum.Results[0])
	var failed map[string]any
	if err != nil || json.Unmarshal(raw, &failed) != nil || failed["error_code"] != "PORT_POOL_EXHAUSTED" || failed["ever_activated"] != false {
		t.Errorf("池耗尽回执错误: %s %v", raw, err)
	}
	p = orderPlan(t, 2, createOrder+`,"retry_after":4102444800`)
	sum, err = r.Apply(t.Context(), p)
	if err != nil || sum.Failed != 0 || sum.Active != 0 || len(sum.Results) != 0 || sum.Deleted != 1 {
		t.Fatalf("其它隧道释放时不应提前重试或重复回报失败: %+v %v", sum, err)
	}
	old, err := st.GetTunnel("order")
	if err != nil || old.State != plan.StateFailed || old.Revision != 1 {
		t.Fatalf("退避期间应保留上次失败记录: %+v %v", old, err)
	}
	got := orderReport(t, r, orderPlan(t, 3, createOrder+`,"retry_after":1`), "active")
	if got["ever_activated"] != true || got["error_code"] != nil {
		t.Fatalf("退避结束后应激活: %v", got)
	}
}

func TestFulfillmentWriteFailureFailsClosedThenRestartConfirmsPublication(t *testing.T) {
	r, st, set := newRec(t)
	if err := st.InTx(func(tx *sql.Tx) error {
		_, err := tx.Exec(`CREATE TRIGGER block_activation BEFORE UPDATE OF first_activated_at ON tunnel_fulfillment
			WHEN NEW.first_activated_at > 0 BEGIN SELECT RAISE(ABORT, 'blocked'); END`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	p := orderPlan(t, 1, createOrder)
	if sum, err := r.Apply(t.Context(), p); err == nil || set.Len() != 0 {
		t.Fatalf("证据写入失败时不应发布规则: %+v %v", sum, err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := store.Open(st.Path())
	if err != nil {
		t.Fatal(err)
	}
	set = rules.NewSet()
	r = reconcile.New(reopened, alloc.New(reopened, []config.Range{{Start: 30000, End: 30010}}, 8, nil), set, "split", slog.Default())
	if err := r.ReloadRules(); err == nil || set.Len() != 0 {
		t.Fatalf("重启时正证据仍无法写入，不应保留可用规则: rules=%d err=%v", set.Len(), err)
	}
	if err := reopened.InTx(func(tx *sql.Tx) error {
		_, err := tx.Exec("DROP TRIGGER block_activation")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := reopened.Close(); err != nil {
		t.Fatal(err)
	}
	r, set = reopenOrder(t, reopened)
	if set.Len() != 1 {
		t.Fatal("重启发布待确认规则后应完成首次激活证据")
	}
	got := orderReport(t, r, orderPlan(t, 2, cancelOrder), "deleted")
	if got["ever_activated"] != true || got["first_activated_at"] == nil {
		t.Fatalf("重启发布规则后应保留首次激活正证据: %v", got)
	}
}

func TestDeliveryEvidenceFailureRollsBackPublishedRules(t *testing.T) {
	r, st, set := newRec(t)
	if err := st.InTx(func(tx *sql.Tx) error {
		_, err := tx.Exec(`CREATE TRIGGER block_delivery BEFORE INSERT ON service_delivery
			BEGIN SELECT RAISE(ABORT, 'delivery blocked'); END`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if sum, err := r.Apply(t.Context(), orderPlan(t, 1, createOrder+`,"change_id":"change"`)); err == nil || set.Len() != 0 {
		t.Fatalf("delivery evidence failure must roll back rules: summary=%+v rules=%d err=%v", sum, set.Len(), err)
	}
	if ts, known, err := st.FirstActivation("order", "attempt-1"); err != nil || known || ts != 0 {
		t.Fatalf("交付证据拒绝提交时不能单独提交首次激活: %d %v %v", ts, known, err)
	}
	if err := st.InTx(func(tx *sql.Tx) error {
		_, err := tx.Exec("DROP TRIGGER block_delivery")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	got := orderReport(t, r, orderPlan(t, 2, createOrder+`,"change_id":"change"`), "active")
	if set.Len() != 1 || got["first_applied_at"] == nil || got["ever_activated"] != true {
		t.Fatalf("retry after delivery evidence recovers publication: result=%v rules=%d", got, set.Len())
	}
}

func TestFulfillmentProbeFailureDoesNotProvePoolExhaustion(t *testing.T) {
	for _, tc := range []struct {
		probeErr error
		expected string
	}{
		{syscall.EMFILE, "TEMPORARY_ERROR"},
		{syscall.EADDRINUSE, "PORT_POOL_EXHAUSTED"},
	} {
		_, st, set := newRec(t)
		a := alloc.New(st, []config.Range{{Start: 30000, End: 30000}}, 1,
			func(proto string, port int) error { return &net.OpError{Op: "listen", Net: proto, Err: tc.probeErr} })
		r := reconcile.New(st, a, set, "split", slog.Default())
		got := orderReport(t, r, orderPlan(t, 1, createOrder), "failed")
		if got["error_code"] != tc.expected || got["ever_activated"] != false || set.Len() != 0 {
			t.Fatalf("探测错误 %v 的回执错误: %v", tc.probeErr, got)
		}
	}
}
