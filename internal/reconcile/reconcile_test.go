package reconcile_test

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"log/slog"
	"path/filepath"
	"slices"
	"testing"

	"github.com/RandomEnch/22frp-node/internal/alloc"
	"github.com/RandomEnch/22frp-node/internal/config"
	"github.com/RandomEnch/22frp-node/internal/plan"
	"github.com/RandomEnch/22frp-node/internal/reconcile"
	"github.com/RandomEnch/22frp-node/internal/rules"
	"github.com/RandomEnch/22frp-node/internal/store"
)

const tokenHash = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

func newRec(t *testing.T) (*reconcile.Reconciler, *store.Store, *rules.Set) {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "node.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })

	set := rules.NewSet()
	r := reconcile.New(st, alloc.New(st, []config.Range{{Start: 30000, End: 30010}}, 8, nil),
		set, "split", slog.New(slog.NewTextHandler(io.Discard, nil)))
	return r, st, set
}

func TestApplyCreatesPortsAndRules(t *testing.T) {
	r, st, set := newRec(t)
	ctx := context.Background()

	p := &plan.Plan{
		NodeID: "us2", Revision: 1, IssuedAt: 1, Policy: plan.Policy{LimitMode: "split"},
		Tunnels: []plan.Tunnel{{
			ID: "t_8f3a", Action: plan.ActionUpsert, Proto: "tcp",
			BandMbps: 20, Ports: 2, TokenSHA256: tokenHash,
		}},
	}
	sum, err := r.Apply(ctx, p)
	if err != nil {
		t.Fatal(err)
	}
	if sum.Active != 1 {
		t.Fatalf("应有 1 条活跃隧道，实际 %d（results=%+v）", sum.Active, sum.Results)
	}

	ports, err := st.TunnelPorts("t_8f3a")
	if err != nil {
		t.Fatal(err)
	}
	if len(ports) != 2 {
		t.Fatalf("应分配 2 个端口，实际 %v", ports)
	}
	if set.Len() != 1 {
		t.Fatalf("规则表应有 1 条，实际 %d", set.Len())
	}
	rule, _ := set.Get("t_8f3a")
	if !rule.Active || rule.BandMbps != 20 {
		t.Fatalf("规则内容不正确: %+v", rule)
	}

	// 改带宽不应重分配端口。
	p.Revision = 2
	p.Tunnels[0].BandMbps = 50
	if _, err := r.Apply(ctx, p); err != nil {
		t.Fatal(err)
	}
	again, _ := st.TunnelPorts("t_8f3a")
	if len(again) != 2 || again[0] != ports[0] {
		t.Fatalf("改带宽不应改变端口，%v -> %v", ports, again)
	}

	// 删隧道应释放端口并移除规则。
	p.Revision = 3
	p.Tunnels = []plan.Tunnel{{ID: "t_8f3a", Action: plan.ActionDelete}}
	sum, err = r.Apply(ctx, p)
	if err != nil {
		t.Fatal(err)
	}
	if sum.Deleted != 1 {
		t.Fatalf("应删除 1 条，实际 %d", sum.Deleted)
	}
	if ports, _ := st.TunnelPorts("t_8f3a"); len(ports) != 0 {
		t.Fatalf("端口未释放: %v", ports)
	}
	if set.Len() != 0 {
		t.Fatalf("规则未清理: %d", set.Len())
	}
}

func TestApplyReportsPortExhaustion(t *testing.T) {
	r, _, _ := newRec(t)
	p := &plan.Plan{
		NodeID: "us2", Revision: 1, IssuedAt: 1,
		Tunnels: []plan.Tunnel{{
			ID: "t_big", Action: plan.ActionUpsert, Proto: "tcp",
			BandMbps: 10, Ports: 8, TokenSHA256: tokenHash,
		}},
	}
	if _, err := r.Apply(context.Background(), p); err != nil {
		t.Fatal(err)
	}
	// 再要 8 个（池子只有 11 个）→ 应失败并上报原因。
	p.Revision = 2
	p.Tunnels = append(p.Tunnels, plan.Tunnel{
		ID: "t_big2", Action: plan.ActionUpsert, Proto: "tcp",
		BandMbps: 10, Ports: 8, TokenSHA256: tokenHash,
	})
	sum, err := r.Apply(context.Background(), p)
	if err != nil {
		t.Fatal(err)
	}
	if sum.Failed != 1 {
		t.Fatalf("应上报 1 条失败，实际 %+v", sum)
	}
	var failed *reconcile.Result
	for i := range sum.Results {
		if sum.Results[i].State == plan.StateFailed {
			failed = &sum.Results[i]
		}
	}
	if failed == nil || failed.TunnelID != "t_big2" || failed.Error == "" {
		t.Fatalf("失败结果不正确: %+v", sum.Results)
	}
}

func TestExpireMarksTunnelFailed(t *testing.T) {
	r, st, set := newRec(t)
	p := &plan.Plan{
		NodeID: "us2", Revision: 1, IssuedAt: 1,
		Tunnels: []plan.Tunnel{{
			ID: "t_old", Action: plan.ActionUpsert, Proto: "tcp",
			BandMbps: 10, Ports: 1, TokenSHA256: tokenHash, ExpireAt: 1,
		}},
	}
	if _, err := r.Apply(context.Background(), p); err != nil {
		t.Fatal(err)
	}
	if err := r.Expire(); err != nil {
		t.Fatal(err)
	}
	tun, _ := st.GetTunnel("t_old")
	if tun.State != plan.StateFailed {
		t.Fatalf("过期隧道应变为 failed，实际 %q", tun.State)
	}
	if set.Len() != 0 {
		t.Fatal("过期隧道应从规则表移除")
	}
}

func TestApplyPrioritizesFreePreferences(t *testing.T) {
	r, st, _ := newRec(t)
	p := &plan.Plan{Revision: 1, Tunnels: []plan.Tunnel{
		{ID: "keep", Action: plan.ActionUpsert, Proto: "tcp", Ports: 1, PreferPort: 30010, TokenSHA256: tokenHash},
	}}
	if _, err := r.Apply(t.Context(), p); err != nil {
		t.Fatal(err)
	}
	p.Revision++
	p.Tunnels = []plan.Tunnel{
		{ID: "auto", Action: plan.ActionUpsert, Proto: "tcp", Ports: 1, TokenSHA256: tokenHash},
		{ID: "busy", Action: plan.ActionUpsert, Proto: "tcp", Ports: 1, PreferPort: 30010, TokenSHA256: tokenHash},
		{ID: "outside", Action: plan.ActionUpsert, Proto: "tcp", Ports: 1, PreferPort: 40000, TokenSHA256: tokenHash},
		{ID: "preferred", Action: plan.ActionUpsert, Proto: "tcp", Ports: 7, PreferPort: 30000, TokenSHA256: tokenHash},
		{ID: "udp", Action: plan.ActionUpsert, Proto: "udp", Ports: 1, PreferPort: 30000, TokenSHA256: tokenHash},
		{ID: "keep", Action: plan.ActionUpsert, Proto: "tcp", Ports: 1, PreferPort: 30001, TokenSHA256: tokenHash},
	}
	sum, err := r.Apply(t.Context(), p)
	if err != nil || sum.Active != 6 {
		t.Fatalf("应能分配所有隧道: %+v, %v", sum, err)
	}
	ports, err := st.AllPorts()
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(ports["preferred"], []int{30000, 30001, 30002, 30003, 30004, 30005, 30006}) ||
		!slices.Equal(ports["keep"], []int{30010}) || !slices.Equal(ports["udp"], []int{30000}) {
		t.Fatalf("应优先保留旧分配并满足空闲端口偏好: %v", ports)
	}
}

func TestApplyReleasesChangedProtocolBeforeAllocation(t *testing.T) {
	r, st, _ := newRec(t)
	p := &plan.Plan{Revision: 1, Tunnels: []plan.Tunnel{
		{ID: "change", Action: plan.ActionUpsert, Proto: "tcp", Ports: 1, PreferPort: 30005, TokenSHA256: tokenHash},
	}}
	if _, err := r.Apply(t.Context(), p); err != nil {
		t.Fatal(err)
	}
	p.Revision++
	p.Tunnels[0].ID = "new"
	p.Tunnels = append(p.Tunnels, plan.Tunnel{
		ID: "change", Action: plan.ActionUpsert, Proto: "udp", Ports: 1, PreferPort: 30006, TokenSHA256: tokenHash,
	})
	if _, err := r.Apply(t.Context(), p); err != nil {
		t.Fatal(err)
	}
	tcp, _ := st.ReservedPorts("tcp")
	udp, _ := st.ReservedPorts("udp")
	if len(tcp) != 1 || tcp[30005] != "new" || len(udp) != 1 || udp[30006] != "change" {
		t.Fatalf("协议变更应释放原端口并按新协议分配: tcp=%v udp=%v", tcp, udp)
	}
}

func TestApplyUpdatesRulesAfterAllocationRecovers(t *testing.T) {
	r, st, set := newRec(t)
	p := &plan.Plan{Revision: 1, Tunnels: []plan.Tunnel{
		{ID: "retry", Action: plan.ActionUpsert, Proto: "tcp", Ports: 1, TokenSHA256: tokenHash},
	}}
	for _, count := range []int{1, 9, 2} {
		p.Tunnels[0].Ports = count
		sum, err := r.Apply(t.Context(), p)
		if err != nil {
			t.Fatal(err)
		}
		tun, err := st.GetTunnel("retry")
		if err != nil || tun.State != sum.Results[0].State || sum.Active != set.Len() || (count == 9) != (tun.LastError != "") {
			t.Fatalf("端口数 %d 的规则和状态不一致: %+v %+v %v", count, sum, tun, err)
		}
		p.Revision++
	}
}

func TestDeleteAcknowledgesAbsentTunnelAfterRelease(t *testing.T) {
	r, st, _ := newRec(t)
	// 模拟预留成功但隧道记录还未写入时进程退出。
	if err := st.ReservePorts("gone", "tcp", []int{30001}); err != nil {
		t.Fatal(err)
	}
	p := &plan.Plan{Revision: 1, Tunnels: []plan.Tunnel{{ID: "gone", Action: plan.ActionDelete}}}
	for range 2 {
		sum, err := r.Apply(t.Context(), p)
		if err != nil || sum.Deleted != 1 || len(sum.Results) != 1 || sum.Results[0].TunnelID != "gone" || sum.Results[0].State != "deleted" {
			t.Fatalf("删除和重复删除均需回执: %+v, %v", sum, err)
		}
		if ports, err := st.TunnelPorts("gone"); err != nil || len(ports) != 0 {
			t.Fatalf("残留端口应释放: %v, %v", ports, err)
		}
		p.Revision++
	}
}

func TestEmptyPlanReleasesOrphanReservations(t *testing.T) {
	r, st, _ := newRec(t)
	if err := st.ReservePorts("gone", "tcp", []int{30001, 30002}); err != nil {
		t.Fatal(err)
	}
	sum, err := r.Apply(t.Context(), &plan.Plan{Revision: 1})
	if err != nil || sum.Deleted != 1 || len(sum.Results) != 0 {
		t.Fatalf("全量计划应按隧道清理遗漏的预留，不回报隐式删除: %+v, %v", sum, err)
	}
	if ports, err := st.TunnelPorts("gone"); err != nil || len(ports) != 0 {
		t.Fatalf("空计划后仍有预留: %v, %v", ports, err)
	}
}

func TestTunnelWriteFailureRequiresRetry(t *testing.T) {
	r, st, set := newRec(t)
	if err := st.InTx(func(tx *sql.Tx) error {
		_, err := tx.Exec("CREATE TRIGGER block_write BEFORE INSERT ON tunnels BEGIN SELECT RAISE(ABORT, 'blocked'); END")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	p := &plan.Plan{Revision: 1, Tunnels: []plan.Tunnel{
		{ID: "new", Action: plan.ActionUpsert, Proto: "tcp", Ports: 1, TokenSHA256: tokenHash},
	}}
	if sum, err := r.Apply(t.Context(), p); err == nil {
		t.Fatalf("写入隧道失败应重试当前计划: %+v", sum)
	}
	if err := st.InTx(func(tx *sql.Tx) error {
		_, err := tx.Exec("DROP TRIGGER block_write")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if sum, err := r.Apply(t.Context(), p); err != nil || sum.Active != 1 || set.Len() != 1 {
		t.Fatalf("重试失败: %+v, %v", sum, err)
	}
}

func TestReloadRulesSkipsInterruptedPortChange(t *testing.T) {
	r, st, set := newRec(t)
	// 重启时，如果只有端口变更已落盘，不能用旧的隧道记录建立规则。
	for _, id := range []string{"changedProto", "changedCount"} {
		if err := st.UpsertTunnel(store.Tunnel{
			ID: id, Proto: "tcp", PortsWanted: 1, TokenSHA256: tokenHash, State: plan.StateActive,
		}); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.ReservePorts("changedProto", "udp", []int{30001}); err != nil {
		t.Fatal(err)
	}
	if err := st.ReservePorts("changedCount", "tcp", []int{30001, 30002}); err != nil {
		t.Fatal(err)
	}
	if err := r.ReloadRules(); err != nil || set.Len() != 0 {
		t.Fatalf("不应加载协议或数量不匹配的规则: n=%d err=%v", set.Len(), err)
	}
}

func TestDeleteFailureRequiresRetry(t *testing.T) {
	r, st, _ := newRec(t)
	p := &plan.Plan{Revision: 1, Tunnels: []plan.Tunnel{
		{ID: "old", Action: plan.ActionUpsert, Proto: "tcp", Ports: 1, TokenSHA256: tokenHash},
	}}
	if _, err := r.Apply(t.Context(), p); err != nil {
		t.Fatal(err)
	}
	if err := st.InTx(func(tx *sql.Tx) error {
		_, err := tx.Exec("CREATE TRIGGER block_release BEFORE DELETE ON tunnel_ports BEGIN SELECT RAISE(ABORT, 'blocked'); END")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	p.Revision++
	p.Tunnels = []plan.Tunnel{{ID: "old", Action: plan.ActionDelete}}
	sum, err := r.Apply(t.Context(), p)
	if err == nil || sum.Deleted != 0 || len(sum.Results) != 0 {
		t.Fatalf("释放失败不应确认删除或推进版本: %+v, %v", sum, err)
	}
}

func TestDeleteWaitsForListenerWhileOtherTunnelsProceed(t *testing.T) {
	_, st, set := newRec(t)
	busy := false
	probe := func(proto string, port int) error {
		if busy && port == 30001 && proto == "udp" {
			if _, ok := set.Get("old"); ok {
				t.Fatal("探测前应先撤销删除中的规则")
			}
			return errors.New("still listening")
		}
		return nil
	}
	newReconciler := func() *reconcile.Reconciler {
		return reconcile.New(st, alloc.New(st, []config.Range{{Start: 30000, End: 30002}}, 2, probe),
			set, "split", slog.New(slog.NewTextHandler(io.Discard, nil)))
	}
	r := newReconciler()
	p := &plan.Plan{Revision: 1, Tunnels: []plan.Tunnel{
		{ID: "old", Action: plan.ActionUpsert, Proto: "udp", Ports: 2, PreferPort: 30000, TokenSHA256: tokenHash},
	}}
	if _, err := r.Apply(t.Context(), p); err != nil {
		t.Fatal(err)
	}
	busy = true
	p.Revision++
	p.Tunnels = []plan.Tunnel{
		{ID: "old", Action: plan.ActionDelete},
		{ID: "new", Action: plan.ActionUpsert, Proto: "udp", Ports: 1, PreferPort: 30000, TokenSHA256: tokenHash},
	}
	sum, err := r.Apply(t.Context(), p)
	if err != nil || sum.Deleted != 0 || sum.Active != 1 || len(sum.Results) != 2 ||
		sum.Results[0].State != "deleting" || len(sum.Results[0].Ports) != 0 || !slices.Equal(sum.Results[1].Ports, []int{30002}) {
		t.Fatalf("监听未关闭应保留全部预留，同时应用其它隧道: %+v, %v", sum, err)
	}
	r = newReconciler()
	if err := r.ReloadRules(); err != nil || set.Len() != 1 {
		t.Fatalf("重启不应恢复待删除规则: n=%d %v", set.Len(), err)
	}
	if _, ok := set.Get("new"); !ok {
		t.Fatal("重启后应保留其他隧道规则")
	}
	busy = false
	p.Revision++
	sum, err = r.Apply(t.Context(), p)
	if err != nil || sum.Deleted != 1 || len(sum.Results) != 2 || sum.Results[0].State != "deleted" {
		t.Fatalf("监听关闭后必须确认释放: %+v, %v", sum, err)
	}
}

func TestPoolWaitingForReleaseDoesNotTerminatePurchase(t *testing.T) {
	_, st, set := newRec(t)
	busy := false
	probe := func(string, int) error {
		if busy {
			return errors.New("listener closing")
		}
		return nil
	}
	makeRec := func() *reconcile.Reconciler {
		return reconcile.New(st, alloc.New(st, []config.Range{{Start: 30000, End: 30000}}, 1, probe), set, "split", slog.Default())
	}
	r := makeRec()
	old := plan.Tunnel{ID: "a", Action: plan.ActionUpsert, Proto: "tcp", Ports: 1, TokenSHA256: tokenHash}
	if _, err := r.Apply(t.Context(), &plan.Plan{Revision: 1, Tunnels: []plan.Tunnel{old}}); err != nil {
		t.Fatal(err)
	}
	busy = true
	next := old
	next.ID = "b"
	p := &plan.Plan{Revision: 2, Tunnels: []plan.Tunnel{{ID: "a", Action: plan.ActionDelete}, next}}
	sum, err := r.Apply(t.Context(), p)
	if err != nil || !sum.PendingReleases || len(sum.Results) != 1 || sum.Failed != 0 || sum.Results[0].State != plan.StateDeleting {
		t.Fatalf("pending release: %+v %v", sum, err)
	}
	busy = false
	r = makeRec()
	if err := r.ReloadRules(); err != nil {
		t.Fatal(err)
	}
	p.Revision++
	sum, err = r.Apply(t.Context(), p)
	if err != nil || sum.PendingReleases || sum.Active != 1 || !slices.Equal(sum.Results[1].Ports, []int{30000}) {
		t.Fatalf("after restart: %+v %v", sum, err)
	}
}
