package alloc_test

import (
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"testing"

	"github.com/RandomEnch/22frp-node/internal/alloc"
	"github.com/RandomEnch/22frp-node/internal/config"
	"github.com/RandomEnch/22frp-node/internal/plan"
	"github.com/RandomEnch/22frp-node/internal/store"
)

func newStore(t *testing.T) *store.Store {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "node.db"))
	if err != nil {
		t.Fatalf("打开测试数据库失败: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

func TestAllocateContiguousAndIdempotent(t *testing.T) {
	st := newStore(t)
	a := alloc.New(st, []config.Range{{Start: 10000, End: 10020}}, 8, nil)

	ports, err := a.Allocate("t1", "tcp", 3, 0)
	if err != nil {
		t.Fatalf("分配失败: %v", err)
	}
	if len(ports) != 3 || ports[0] < 10000 || ports[2] > 10020 || ports[1] != ports[0]+1 || ports[2] != ports[0]+2 {
		t.Fatalf("应分配池内连续端口，实际 %v", ports)
	}

	again, err := a.Allocate("t1", "tcp", 3, 0)
	if err != nil {
		t.Fatalf("重复分配应幂等: %v", err)
	}
	if !slices.Equal(again, ports) {
		t.Fatalf("幂等性被破坏: %v != %v", again, ports)
	}

	next, err := a.Allocate("t2", "tcp", 2, 0)
	if err != nil {
		t.Fatalf("第二次分配失败: %v", err)
	}
	if len(next) != 2 || next[1] != next[0]+1 || slices.Contains(ports, next[0]) || slices.Contains(ports, next[1]) {
		t.Fatalf("连续端口不应重叠，实际 %v %v", ports, next)
	}

	// udp 与 tcp 是不同的四层资源，可以复用同样的端口号。
	udp, err := a.Allocate("t3", "udp", 2, ports[0])
	if err != nil {
		t.Fatalf("udp 分配失败: %v", err)
	}
	if !slices.Equal(udp, ports[:2]) {
		t.Fatalf("udp 应能复用 tcp 端口，实际 %v", udp)
	}
}

func TestAllocateSkipsOSOccupiedPort(t *testing.T) {
	st := newStore(t)
	probe := func(proto string, port int) error {
		if port < 10003 {
			return errors.New("in use")
		}
		return nil
	}
	a := alloc.New(st, []config.Range{{Start: 10000, End: 10004}}, 4, probe)

	ports, err := a.Allocate("t1", "tcp", 2, 10002)
	if err != nil {
		t.Fatalf("分配失败: %v", err)
	}
	if fmt.Sprint(ports) != "[10003 10004]" {
		t.Fatalf("应跳过被占用端口，实际 %v", ports)
	}
}

func TestAllocateRechecksProtocol(t *testing.T) {
	st := newStore(t)
	a := alloc.New(st, []config.Range{{Start: 10000, End: 10001}}, 1, nil)
	if _, err := a.Allocate("same", "udp", 1, 10000); err != nil {
		t.Fatal(err)
	}
	got, err := a.Allocate("same", "tcp", 1, 10001)
	if err != nil || !slices.Equal(got, []int{10001}) {
		t.Fatalf("不同协议不能复用旧预留: %v, %v", got, err)
	}
}

func TestAllocateDoesNotReuseInvalidWindow(t *testing.T) {
	for _, old := range [][]int{{9999, 10000}, {10000, 10002}} {
		st := newStore(t)
		if err := st.ReservePorts("old", "tcp", old); err != nil {
			t.Fatal(err)
		}
		a := alloc.New(st, []config.Range{{Start: 10000, End: 10003}}, 2, nil)
		got, err := a.Allocate("old", "tcp", 2, 10002)
		if err != nil || !slices.Equal(got, []int{10002, 10003}) {
			t.Fatalf("不应复用越界或不连续的端口: %v -> %v, %v", old, got, err)
		}
	}
}

func TestBatchSkipsExhaustedWindowsPerProtocol(t *testing.T) {
	st := newStore(t)
	tcpProbes := 0
	a := alloc.New(st, []config.Range{{Start: 10000, End: 10002}}, 1, func(proto string, port int) error {
		if proto == "tcp" {
			tcpProbes++
			return errors.New("in use")
		}
		return nil
	})
	got, err := a.AllocateBatch(t.Context(), []plan.Tunnel{
		{ID: "tcp1", Proto: "tcp", Ports: 1},
		{ID: "tcp2", Proto: "tcp", Ports: 1},
		{ID: "udp", Proto: "udp", Ports: 1},
	})
	if err != nil || !errors.Is(got["tcp1"].Err, alloc.ErrPoolExhausted) ||
		!errors.Is(got["tcp2"].Err, alloc.ErrPoolExhausted) || len(got["udp"].Ports) != 1 {
		t.Fatalf("不同协议的可用窗口应独立: %+v, %v", got, err)
	}
	if tcpProbes != 3 {
		t.Fatalf("同一批次不应反复探测已耗尽的端口池，实际探测 %d 次", tcpProbes)
	}
}

func TestAllocatePreferAndExhaustion(t *testing.T) {
	st := newStore(t)
	a := alloc.New(st, []config.Range{{Start: 10000, End: 10005}}, 4, nil)

	ports, err := a.Allocate("t1", "tcp", 3, 10003)
	if err != nil {
		t.Fatalf("按 prefer 分配失败: %v", err)
	}
	if fmt.Sprint(ports) != "[10003 10004 10005]" {
		t.Fatalf("期望 [10003 10004 10005]，实际 %v", ports)
	}

	_, err = a.Allocate("t2", "tcp", 4, 0)
	if !errors.Is(err, alloc.ErrPoolExhausted) {
		t.Fatalf("应返回端口耗尽，实际 %v", err)
	}

	if err := a.Release("t1"); err != nil {
		t.Fatalf("释放失败: %v", err)
	}
	if _, err := a.Allocate("t2", "tcp", 4, 0); err != nil {
		t.Fatalf("释放后应能分配: %v", err)
	}
}

func TestAllocateRejectsBadRequest(t *testing.T) {
	st := newStore(t)
	a := alloc.New(st, []config.Range{{Start: 10000, End: 10010}}, 2, nil)

	if _, err := a.Allocate("t1", "sctp", 1, 0); !errors.Is(err, alloc.ErrInvalidRequest) {
		t.Fatalf("不支持的协议应报错，实际 %v", err)
	}
	if _, err := a.Allocate("t1", "tcp", 3, 0); !errors.Is(err, alloc.ErrInvalidRequest) {
		t.Fatalf("超过单隧道上限应报错，实际 %v", err)
	}
}
