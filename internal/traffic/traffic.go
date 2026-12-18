// Package traffic 从 frps 的本地接口采集每个代理的累计流量，差分后写入小时桶。
//
// 为什么不直接用 psutil：那个方案按连接数比例瓜分全机流量，是估算不是计量。
// 这里拿到的是 frps 自己统计的真实字节数，误差只来自采样间隔。
//
// 配套 frps 提供跨天累计的 payloadIn/Out，旧版本退回当天计数。
// 上报按采样所在 UTC 小时分桶，非逐包计费。
package traffic

import (
	"context"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/RandomEnch/22frp-node/internal/frps"
	"github.com/RandomEnch/22frp-node/internal/store"
)

// ProxySource 是采集数据源（frps dashboard 或测试替身）。
type ProxySource interface {
	Proxies(ctx context.Context, proxyType string) ([]frps.ProxyStat, error)
}

// Collector 周期性采集并落库。
type Collector struct {
	src      ProxySource
	st       *store.Store
	log      *slog.Logger
	interval time.Duration
	now      func() time.Time

	pollMu      sync.Mutex
	generations map[string]uint64 // last committed statistics generation; scoped to the managed frps process
	mu          sync.Mutex
	known       map[string]string // proxy_name -> tunnel_id
}

// New 创建采集器。
func New(src ProxySource, st *store.Store, log *slog.Logger, interval time.Duration) *Collector {
	if interval <= 0 {
		interval = 30 * time.Second
	}
	return &Collector{
		src: src, st: st, log: log, interval: interval, now: time.Now,
		known: make(map[string]string), generations: make(map[string]uint64),
	}
}

// Run 阻塞采集直至 ctx 取消。
func (c *Collector) Run(ctx context.Context) {
	// 给 frps 一点启动时间，避免刚起来就刷「连接被拒绝」的噪声日志。
	select {
	case <-ctx.Done():
		return
	case <-time.After(5 * time.Second):
	}

	t := time.NewTicker(c.interval)
	defer t.Stop()
	for {
		if err := c.Poll(ctx); err != nil && ctx.Err() == nil {
			c.log.Debug("流量采集失败", "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// ResetCounters is called between frps processes. A fresh counter may exceed the last sample.
func (c *Collector) ResetCounters() error {
	c.pollMu.Lock()
	defer c.pollMu.Unlock()
	if err := c.st.ResetProxyCounters(); err != nil {
		return err
	}
	clear(c.generations)
	return nil
}

// Poll 执行一次采集。
func (c *Collector) Poll(ctx context.Context) error {
	c.pollMu.Lock()
	defer c.pollMu.Unlock()
	var firstErr error
	for _, typ := range []string{"tcp", "udp"} {
		proxies, err := c.src.Proxies(ctx, typ)
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		for _, p := range proxies {
			c.consume(p)
		}
	}
	return firstErr
}

func (c *Collector) consume(p frps.ProxyStat) {
	tunnelID := c.tunnelFor(p.Name)
	if tunnelID == "" {
		return
	}

	prev, found, err := c.st.GetCursor(p.Name)
	if err != nil {
		c.log.Debug("读取流量游标失败", "proxy", p.Name, "error", err)
		return
	}
	var lastIn, lastOut int64
	if found {
		lastIn, lastOut = prev.LastIn, prev.LastOut
	}
	if previous := c.generations[p.Name]; previous != 0 && p.Generation != 0 && previous != p.Generation {
		lastIn, lastOut = 0, 0
	}

	in, out := p.TodayTrafficIn, p.TodayTrafficOut
	if p.PayloadIn != nil && p.PayloadOut != nil {
		in, out = *p.PayloadIn, *p.PayloadOut
	}
	dIn := delta(lastIn, in)
	dOut := delta(lastOut, out)
	if err := c.st.RecordTraffic(p.Name, tunnelID, c.now().Unix(), dIn, dOut, in, out); err != nil {
		c.log.Warn("流量和游标写入失败", "proxy", p.Name, "error", err)
		return
	}
	// Advance the generation only after the delta and cursor have committed.
	if p.Generation == 0 {
		delete(c.generations, p.Name)
	} else {
		c.generations[p.Name] = p.Generation
	}
}

// tunnelFor 先查内存/数据库映射，再退回「<tunnel_id>-<port>」命名约定。
func (c *Collector) tunnelFor(proxyName string) string {
	c.mu.Lock()
	if id, ok := c.known[proxyName]; ok {
		c.mu.Unlock()
		return id
	}
	c.mu.Unlock()

	if cur, found, err := c.st.GetCursor(proxyName); err == nil && found && cur.TunnelID != "" {
		c.remember(proxyName, cur.TunnelID)
		return cur.TunnelID
	}

	id := parseTunnelID(proxyName)
	if id == "" {
		return ""
	}
	if _, err := c.st.GetTunnel(id); err != nil {
		return ""
	}
	c.remember(proxyName, id)
	return id
}

func (c *Collector) remember(proxy, tunnel string) {
	c.mu.Lock()
	c.known[proxy] = tunnel
	c.mu.Unlock()
}

// parseTunnelID 从 "t_8f3a-55012" 或 "user.t_8f3a-55012" 里取出 "t_8f3a"。
func parseTunnelID(proxyName string) string {
	// frps 默认给代理名加 "<user>." 前缀，先剥掉。
	if i := strings.Index(proxyName, "."); i >= 0 {
		proxyName = proxyName[i+1:]
	}
	i := strings.LastIndex(proxyName, "-")
	if i <= 0 || i == len(proxyName)-1 {
		return ""
	}
	suffix := proxyName[i+1:]
	for _, r := range suffix {
		if r < '0' || r > '9' {
			return ""
		}
	}
	return proxyName[:i]
}

// delta 计算增量；计数回退（frps 重启/跨天）时以当前值为增量。
func delta(prev, cur int64) int64 {
	if cur >= prev {
		return cur - prev
	}
	return cur
}
