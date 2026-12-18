package rules_test

import (
	"testing"

	"github.com/RandomEnch/22frp-node/internal/rules"
)

func TestPerProxyLimit(t *testing.T) {
	ports := map[int]struct{}{1: {}, 2: {}}

	// split：按端口数均分，聚合不超过隧道配额（默认，兼容原版 frps）。
	if got := (&rules.Rule{BandMbps: 20, Ports: ports, LimitMode: "split"}).PerProxyLimitMbps(); got != 10 {
		t.Fatalf("split 期望 10Mbps，实际 %v", got)
	}

	// tunnel：每个 proxy 配置全额，由打补丁的 frps 按隧道共享限速器。
	if got := (&rules.Rule{BandMbps: 20, Ports: ports, LimitMode: "tunnel"}).PerProxyLimitMbps(); got != 20 {
		t.Fatalf("tunnel 期望 20Mbps，实际 %v", got)
	}

	// full：与原版 frps 搭配时会超卖 N 倍，仅作显式选择。
	if got := (&rules.Rule{BandMbps: 20, Ports: ports, LimitMode: "full"}).PerProxyLimitMbps(); got != 20 {
		t.Fatalf("full 期望 20Mbps，实际 %v", got)
	}

	// 单端口时三种模式等价。
	single := map[int]struct{}{1: {}}
	if got := (&rules.Rule{BandMbps: 20, Ports: single, LimitMode: "split"}).PerProxyLimitMbps(); got != 20 {
		t.Fatalf("单端口期望全额 20Mbps，实际 %v", got)
	}

	// 0 表示不限速。
	if got := (&rules.Rule{BandMbps: 0, Ports: single}).PerProxyLimitMbps(); got != 0 {
		t.Fatalf("0 表示不限速，实际 %v", got)
	}
}

func TestFormatBandwidth(t *testing.T) {
	cases := []struct {
		mbps float64
		want string
	}{
		{0, ""},
		{20, "2.3842MB"},
		{10, "1.1921MB"},
		{0.25, "30.52KB"},
		{0.001, "1KB"}, // 小于 1KB 时保住最小可表达单位，避免退化成不限速
	}
	for _, c := range cases {
		if got := rules.FormatBandwidth(c.mbps); got != c.want {
			t.Errorf("FormatBandwidth(%v) = %q，期望 %q", c.mbps, got, c.want)
		}
	}
}

func TestSetAndExpiry(t *testing.T) {
	set := rules.NewSet()
	set.Replace(map[string]*rules.Rule{
		"t1": {ID: "t1", Active: true, ExpireAt: 100, Ports: map[int]struct{}{10000: {}}},
	})
	r, ok := set.Get("t1")
	if !ok {
		t.Fatal("应能查到规则")
	}
	if !r.AllowsPort(10000) || r.AllowsPort(10001) {
		t.Fatal("端口校验错误")
	}
	if r.Expired(99) {
		t.Fatal("未到期不应判为过期")
	}
	if !r.Expired(100) {
		t.Fatal("到期应判为过期")
	}
}
