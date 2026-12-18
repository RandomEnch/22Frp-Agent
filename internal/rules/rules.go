// Package rules 维护节点内存中的隧道规则快照，供 frp 插件在热路径上查询。
//
// 快照由对账器在 plan 应用后整体替换，读路径无锁竞争（RWMutex 读锁）。
package rules

import (
	"fmt"
	"sync"
)

// Rule 是一条隧道在鉴权/限速时需要的全部信息。
type Rule struct {
	ID          string
	Number      string
	Proto       string
	BandMbps    int
	LimitMode   string
	TokenSHA256 [32]byte
	Ports       map[int]struct{}
	ExpireAt    int64
	Active      bool
}

// AllowsPort 判断端口是否属于该隧道。
func (r *Rule) AllowsPort(p int) bool {
	_, ok := r.Ports[p]
	return ok
}

// Expired 判断是否已过期（expireAt 为 0 表示不过期）。
func (r *Rule) Expired(now int64) bool {
	return r.ExpireAt > 0 && now >= r.ExpireAt
}

// PerProxyLimitMbps 返回单个 frp proxy 应设置的限速（Mbps）。
//
// 产品语义：一条隧道分配一个端口段（1..N 个端口），用户可任选其中若干端口，
// 限速作用于**整条隧道**（所有端口流量之和）。
//
// frp 上游的限速器是 proxy 粒度，所以：
//   - tunnel（默认，需配套 frps 补丁）：每个 proxy 都配置隧道全额，
//     由 frps 侧按 user 共享同一个 rate.Limiter，聚合即为隧道限额；
//   - full：同上但使用原版 frps，N 个端口同时打满会超卖 N 倍；
//   - split：每个 proxy 分到 限额/N，单端口只能用到 1/N（仅作降级手段）。
//
// 返回 0 表示不限速。
func (r *Rule) PerProxyLimitMbps() float64 {
	if r.BandMbps <= 0 {
		return 0
	}
	if r.LimitMode == "split" && len(r.Ports) > 1 {
		return float64(r.BandMbps) / float64(len(r.Ports))
	}
	return float64(r.BandMbps)
}

// FormatBandwidth 把 Mbps 转成 frp 认识的限速字符串。
//
// frp 的 BandwidthQuantity 只接受 KB/MB 后缀（浮点可用），语义是字节/秒。
func FormatBandwidth(mbps float64) string {
	if mbps <= 0 {
		return ""
	}
	const bytesPerMbps = 125000.0 // 1e6/8
	const mib = 1024.0 * 1024.0
	bps := mbps * bytesPerMbps
	if bps >= mib {
		return fmt.Sprintf("%.4fMB", bps/mib)
	}
	if bps >= 1024 {
		return fmt.Sprintf("%.2fKB", bps/1024)
	}
	return "1KB" // frp 的最小可表达单位，避免退化成不限速
}

// Set 是只读规则快照。
type Set struct {
	mu sync.RWMutex
	m  map[string]*Rule
}

// NewSet 创建空快照。
func NewSet() *Set { return &Set{m: make(map[string]*Rule)} }

// Replace 整体替换快照。
func (s *Set) Replace(next map[string]*Rule) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.m = next
}

// Delete 撤销规则，避免等待旧监听退出时又接受新的代理。
func (s *Set) Delete(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.m, id)
}

// Get 按隧道 ID 查询。
func (s *Set) Get(id string) (*Rule, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	r, ok := s.m[id]
	return r, ok
}

// Len 返回规则数量。
func (s *Set) Len() int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return len(s.m)
}
