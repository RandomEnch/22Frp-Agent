// Package adminapi 提供只绑定回环地址的本地运维接口。
//
// 这些接口不对外暴露，仅用于 `22frp-node status/drain`、巡检脚本和排障。
package adminapi

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/RandomEnch/22frp-node/internal/frps"
	"github.com/RandomEnch/22frp-node/internal/metrics"
	"github.com/RandomEnch/22frp-node/internal/plugin"
	"github.com/RandomEnch/22frp-node/internal/rules"
	"github.com/RandomEnch/22frp-node/internal/store"
	"github.com/RandomEnch/22frp-node/internal/sync"
	"github.com/RandomEnch/22frp-node/internal/version"
)

// Deps 是管理接口的依赖。
type Deps struct {
	NodeID     string
	FRPVersion string
	StartedAt  time.Time
	Store      *store.Store
	Supervisor *frps.Supervisor
	Dashboard  *frps.Dashboard
	Sync       *sync.Client
	Rules      *rules.Set
	Plugin     *plugin.Handler
	Metrics    func(context.Context) metrics.Snapshot
	Drain      func(bool)
}

// API 是管理接口集合。
type API struct {
	d Deps
}

// New 创建管理接口。
func New(d Deps) *API { return &API{d: d} }

// Handler 返回路由。
func (a *API) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/status", a.status)
	mux.HandleFunc("/tunnels", a.tunnels)
	mux.HandleFunc("/traffic", a.traffic)
	mux.HandleFunc("/drain", a.drain(true))
	mux.HandleFunc("/undrain", a.drain(false))
	return mux
}

func (a *API) status(w http.ResponseWriter, r *http.Request) {
	var snap metrics.Snapshot
	if a.d.Metrics != nil {
		snap = a.d.Metrics(r.Context())
	}

	active, _ := a.d.Store.CountByState("active")
	total, _ := a.d.Store.ListTunnels()
	failed, _ := a.d.Store.CountByState("failed")
	ports, _ := a.d.Store.AllPorts()
	portCount := 0
	for _, ps := range ports {
		portCount += len(ps)
	}

	resp := map[string]any{
		"node_id":        a.d.NodeID,
		"version":        version.Version,
		"frp_version":    a.d.FRPVersion,
		"uptime_seconds": int64(time.Since(a.d.StartedAt).Seconds()),
		"tunnels": map[string]int{
			"active": active,
			"failed": failed,
			"total":  len(total),
		},
		"ports_in_use": portCount,
		"rules":        a.d.Rules.Len(),
		"sessions":     a.d.Plugin.Sessions(),
		"frps":         a.d.Supervisor.Status(),
		"sync":         a.d.Sync.Status(),
		"metrics":      snap,
		"server_time":  time.Now().Unix(),
	}
	writeJSON(w, resp)
}

func (a *API) tunnels(w http.ResponseWriter, r *http.Request) {
	list, err := a.d.Store.ListTunnels()
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	ports, _ := a.d.Store.AllPorts()
	out := make([]map[string]any, 0, len(list))
	for _, t := range list {
		out = append(out, map[string]any{
			"tunnel_id":  t.ID,
			"number":     t.Number,
			"proto":      t.Proto,
			"band_mbps":  t.BandMbps,
			"ports":      ports[t.ID],
			"state":      t.State,
			"last_error": t.LastError,
			"expire_at":  t.ExpireAt,
			"updated_at": t.UpdatedAt,
		})
	}
	writeJSON(w, map[string]any{"tunnels": out})
}

func (a *API) traffic(w http.ResponseWriter, r *http.Request) {
	hours := int64(24)
	if v := r.URL.Query().Get("hours"); v != "" {
		if n, err := strconv.ParseInt(v, 10, 64); err == nil && n > 0 && n <= 24*30 {
			hours = n
		}
	}
	from := time.Now().Add(-time.Duration(hours) * time.Hour).Unix()
	rows, err := a.d.Store.TrafficSince(from)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(w, map[string]any{"hours": hours, "rows": rows})
}

func (a *API) drain(v bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		a.d.Drain(v)
		writeJSON(w, map[string]any{"drained": v})
	}
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		slog.Default().Warn("写管理接口响应失败", "error", err)
	}
}
