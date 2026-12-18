// Package metrics 采集机器级指标（CPU / 内存 / 网络 / 负载 / 网卡速率）。
package metrics

import (
	"context"
	"sync"
	"time"

	"github.com/shirou/gopsutil/v4/cpu"
	"github.com/shirou/gopsutil/v4/load"
	"github.com/shirou/gopsutil/v4/mem"
	"github.com/shirou/gopsutil/v4/net"
)

// Snapshot 是一次机器指标的采样结果。
type Snapshot struct {
	CPUPercent   float64 `json:"cpu_percent"`
	MemUsed      uint64  `json:"mem_used_bytes"`
	MemTotal     uint64  `json:"mem_total_bytes"`
	MemPercent   float64 `json:"mem_percent"`
	Load1        float64 `json:"load1"`
	NetRxBps     float64 `json:"net_rx_bps"`
	NetTxBps     float64 `json:"net_tx_bps"`
	NicSpeedMbps int     `json:"nic_speed_mbps"`
	Timestamp    int64   `json:"ts"`
}

// Collector 维护上一次网络计数，用于计算速率。
type Collector struct {
	iface string

	mu       sync.Mutex
	prevRx   uint64
	prevTx   uint64
	prevTime time.Time
}

// New 创建采集器；iface 为空时统计所有网卡合计。
func New(iface string) *Collector {
	return &Collector{iface: iface}
}

// Sample 返回当前快照。
func (c *Collector) Sample(ctx context.Context) Snapshot {
	var s Snapshot
	s.Timestamp = time.Now().Unix()

	if pcts, err := cpu.PercentWithContext(ctx, 0, false); err == nil && len(pcts) > 0 {
		s.CPUPercent = round2(pcts[0])
	}
	if vm, err := mem.VirtualMemoryWithContext(ctx); err == nil {
		s.MemUsed = vm.Used
		s.MemTotal = vm.Total
		s.MemPercent = round2(vm.UsedPercent)
	}
	if avg, err := load.AvgWithContext(ctx); err == nil {
		s.Load1 = round2(avg.Load1)
	}

	var rx, tx uint64
	if counters, err := net.IOCountersWithContext(ctx, c.iface != ""); err == nil {
		for _, ct := range counters {
			if c.iface != "" && ct.Name != c.iface {
				continue
			}
			rx += ct.BytesRecv
			tx += ct.BytesSent
		}
	}

	c.mu.Lock()
	now := time.Now()
	if !c.prevTime.IsZero() {
		if dt := now.Sub(c.prevTime).Seconds(); dt > 0 {
			if rx >= c.prevRx {
				s.NetRxBps = round2(float64(rx-c.prevRx) / dt)
			}
			if tx >= c.prevTx {
				s.NetTxBps = round2(float64(tx-c.prevTx) / dt)
			}
		}
	}
	c.prevRx, c.prevTx, c.prevTime = rx, tx, now
	c.mu.Unlock()

	s.NicSpeedMbps = nicSpeedMbps(c.iface)
	return s
}

func round2(v float64) float64 {
	return float64(int64(v*100+0.5)) / 100
}
