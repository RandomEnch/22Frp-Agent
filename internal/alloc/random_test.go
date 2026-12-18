package alloc

import (
	"errors"
	"path/filepath"
	"slices"
	"testing"

	"github.com/RandomEnch/22frp-node/internal/config"
	"github.com/RandomEnch/22frp-node/internal/store"
)

func TestRandomWindowForAutoAndFallback(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "node.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	probe := func(proto string, port int) error {
		if port == 20001 {
			return errors.New("in use")
		}
		return nil
	}
	a := New(st, []config.Range{{Start: 10000, End: 10002}, {Start: 20000, End: 20003}}, 2, probe)
	// 固定随机抽样，覆盖多段池及偏好窗口中间被占用的情况。
	a.pick = func(n int) int { return n - 1 }
	for _, prefer := range []int{0, 20000, 40000} {
		ports, err := a.Allocate("test", "tcp", 2, prefer)
		if err != nil || !slices.Equal(ports, []int{20002, 20003}) {
			t.Fatalf("prefer=%d 应采用随机窗口: %v, %v", prefer, ports, err)
		}
		if err := a.Release("test"); err != nil {
			t.Fatal(err)
		}
	}
}
