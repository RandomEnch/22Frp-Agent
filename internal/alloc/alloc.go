// Package alloc 负责端口池的分配与回收。
//
// 分配权威在节点侧：只有节点知道本机哪些端口被 sshd/nginx/其它进程占用。
// 分配流程固定为「查预留表 → 真实 bind 探测 → 事务预留 → 返回」，顺序不可交换。
package alloc

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"net"
	"runtime"
	"slices"
	"sync"
	"syscall"

	"github.com/RandomEnch/22frp-node/internal/config"
	"github.com/RandomEnch/22frp-node/internal/plan"
	"github.com/RandomEnch/22frp-node/internal/store"
)

// ErrPoolExhausted 表示端口池已无可用连续端口。
var ErrPoolExhausted = errors.New("端口池已耗尽")

// ErrInvalidRequest 表示请求参数不合法。
var ErrInvalidRequest = errors.New("端口分配请求不合法")

// ErrStillListening 表示原端口尚不能重新绑定，需保留预留等待下次计划。
var ErrStillListening = errors.New("端口仍在占用中")

var errProbeFailed = errors.New("端口探测失败")

// Probe 判断端口是否真的可用；返回 nil 表示可绑定。
type Probe func(proto string, port int) error

// Allocator 是端口分配器。
type Allocator struct {
	mu           sync.Mutex
	st           *store.Store
	pool         []config.Range
	probe        Probe
	maxPerTunnel int
	pick         func(int) int
}

// New 创建分配器。probe 为 nil 时只做本地表检查（仅用于测试/离线模式）。
func New(st *store.Store, pool []config.Range, maxPerTunnel int, probe Probe) *Allocator {
	if maxPerTunnel <= 0 {
		maxPerTunnel = 1
	}
	return &Allocator{st: st, pool: pool, probe: probe, maxPerTunnel: maxPerTunnel, pick: rand.IntN}
}

// Assignment 是单条隧道的分配结果。
type Assignment struct {
	Ports []int
	Err   error
}

// Allocate 为一条隧道分配连续端口。
func (a *Allocator) Allocate(tunnelID, proto string, count, prefer int) ([]int, error) {
	t := plan.Tunnel{ID: tunnelID, Proto: proto, Ports: max(count, 1), PreferPort: prefer}
	results, err := a.AllocateBatch(context.Background(), []plan.Tunnel{t})
	if err != nil {
		return nil, err
	}
	return results[tunnelID].Ports, results[tunnelID].Err
}

// AllocateBatch 为同一份 plan 中的 upsert 分配端口。先复用旧分配，再满足
// 所有可用的首选窗口，最后才随机分配，避免回退时抢占其它隧道的首选端口。
func (a *Allocator) AllocateBatch(ctx context.Context, tunnels []plan.Tunnel) (map[string]Assignment, error) {
	a.mu.Lock()
	defer a.mu.Unlock()

	reserved := make(map[string]map[int]string)
	existing := make(map[string][]store.Binding)
	for _, proto := range []string{"tcp", "udp"} {
		ports, err := a.st.ReservedPorts(proto)
		if err != nil {
			return nil, fmt.Errorf("读取端口预留表失败: %w", err)
		}
		reserved[proto] = ports
		for p, id := range ports {
			existing[id] = append(existing[id], store.Binding{Proto: proto, Port: p})
		}
	}

	results := make(map[string]Assignment, len(tunnels))
	var pending []plan.Tunnel
	for _, t := range tunnels {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if t.ID == "" || reserved[t.Proto] == nil || t.Ports < 1 {
			results[t.ID] = Assignment{Err: fmt.Errorf("%w: tunnel_id=%q proto=%q ports=%d", ErrInvalidRequest, t.ID, t.Proto, t.Ports)}
			continue
		}
		old := existing[t.ID]
		slices.SortFunc(old, func(a, b store.Binding) int { return a.Port - b.Port })
		if a.Reusable(old, t.Proto, t.Ports) {
			ports := make([]int, len(old))
			for i, b := range old {
				ports[i] = b.Port
			}
			results[t.ID] = Assignment{Ports: ports}
			continue
		}
		if len(old) > 0 {
			if err := a.st.ReleasePorts(t.ID); err != nil {
				return nil, fmt.Errorf("释放旧端口失败: %w", err)
			}
			for _, b := range old {
				delete(reserved[b.Proto], b.Port)
			}
		}
		if t.Ports > a.maxPerTunnel {
			results[t.ID] = Assignment{Err: fmt.Errorf("%w: 单隧道端口数 %d 超过上限 %d", ErrInvalidRequest, t.Ports, a.maxPerTunnel)}
			continue
		}
		pending = append(pending, t)
	}

	for _, t := range pending {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if t.PreferPort > 0 && a.inPool(t.PreferPort, t.Ports) {
			ports, err := a.reserve(t, t.PreferPort, reserved[t.Proto])
			if errors.Is(err, errProbeFailed) {
				results[t.ID] = Assignment{Err: err}
				continue
			}
			if err != nil {
				return nil, err
			}
			if ports != nil {
				results[t.ID] = Assignment{Ports: ports}
			}
		}
	}

	// 释放阶段已结束，已探测的窗口在这批分配中无需重试。按协议和长度
	// 分组做不放回的随机抽样，即使池已耗尽也只扫描一次。
	type windowKey struct {
		proto string
		count int
	}
	windows := make(map[windowKey][]int)
	for _, t := range pending {
		if _, ok := results[t.ID]; ok {
			continue
		}
		key := windowKey{t.Proto, t.Ports}
		starts, ok := windows[key]
		if !ok {
			for _, r := range a.pool {
				for s := r.Start; s+t.Ports-1 <= r.End; s++ {
					starts = append(starts, s)
				}
			}
		}
		for len(starts) > 0 {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			n := len(starts)
			i := a.pick(n)
			start := starts[i]
			starts[i] = starts[n-1]
			starts = starts[:n-1]
			if start == t.PreferPort {
				continue
			}
			ports, err := a.reserve(t, start, reserved[t.Proto])
			if errors.Is(err, errProbeFailed) {
				// 探测本身失败不能证明窗口不可用，留给后续隧道重试。
				starts = append(starts, start)
				results[t.ID] = Assignment{Err: err}
				break
			}
			if err != nil {
				return nil, err
			}
			if ports != nil {
				results[t.ID] = Assignment{Ports: ports}
				break
			}
		}
		windows[key] = starts
		if _, ok := results[t.ID]; !ok {
			results[t.ID] = Assignment{Err: fmt.Errorf("%w: 无法在 %s 池中为隧道 %s 找到 %d 个连续端口",
				ErrPoolExhausted, t.Proto, t.ID, t.Ports)}
		}
	}
	return results, nil
}

// Reusable 校验已按端口升序排列的预留是否仍满足本机配置和隧道要求。
// 不重复 bind，正常服务中的代理本就可能占用这些端口。
func (a *Allocator) Reusable(bindings []store.Binding, proto string, count int) bool {
	if count < 1 || count > a.maxPerTunnel || len(bindings) != count || !a.inPool(bindings[0].Port, count) {
		return false
	}
	for i, b := range bindings {
		if b.Proto != proto || b.Port != bindings[0].Port+i {
			return false
		}
	}
	return true
}

func (a *Allocator) inPool(start, count int) bool {
	for _, r := range a.pool {
		if r.Contains(start) && start+count-1 <= r.End {
			return true
		}
	}
	return false
}

// reserve 返回 nil, nil 表示窗口已被占用，可继续尝试其它窗口。
func (a *Allocator) reserve(t plan.Tunnel, start int, reserved map[int]string) ([]int, error) {
	for p := start; p < start+t.Ports; p++ {
		if _, used := reserved[p]; used {
			return nil, nil
		}
	}
	ports := make([]int, t.Ports)
	for i := range ports {
		ports[i] = start + i
		if a.probe != nil {
			if err := a.probe(t.Proto, ports[i]); err != nil {
				if probeUnavailable(err) {
					return nil, fmt.Errorf("%w: %w", errProbeFailed, err)
				}
				return nil, nil
			}
		}
	}
	if err := a.st.ReservePorts(t.ID, t.Proto, ports); err != nil {
		return nil, err
	}
	for _, p := range ports {
		reserved[p] = t.ID
	}
	return ports, nil
}

// 实际 bind 返回的系统错误需区分端口已占用和探测器故障（如文件描述符不足）。
// 自定义探测器仅返回普通错误时，沿用端口不可用的语义。
func probeUnavailable(err error) bool {
	if errors.Is(err, syscall.EADDRINUSE) {
		return false
	}
	// Windows Winsock 的 WSAEADDRINUSE 与独占监听下的 WSAEACCES。
	if runtime.GOOS == "windows" && (errors.Is(err, syscall.Errno(10048)) || errors.Is(err, syscall.Errno(10013))) {
		return false
	}
	var op *net.OpError
	var errno syscall.Errno
	return errors.As(err, &op) || errors.As(err, &errno)
}

// Release 只有在全部端口都可重新绑定时才释放预留。
func (a *Allocator) Release(tunnelID string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.probe != nil {
		bindings, err := a.st.TunnelBindings(tunnelID)
		if err != nil {
			return err
		}
		for _, b := range bindings {
			if err := a.probe(b.Proto, b.Port); err != nil {
				return ErrStillListening
			}
		}
	}
	return a.st.ReleasePorts(tunnelID)
}

// Ports 返回隧道已分配的端口。
func (a *Allocator) Ports(tunnelID string) ([]int, error) {
	return a.st.TunnelPorts(tunnelID)
}
