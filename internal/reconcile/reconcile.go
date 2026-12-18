// Package reconcile 把「期望状态」收敛成「实际状态」。
//
// 它不做网络 I/O，只碰 SQLite 和内存规则快照，因此可以被单测完全覆盖。
package reconcile

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/RandomEnch/22frp-node/internal/alloc"
	"github.com/RandomEnch/22frp-node/internal/plan"
	"github.com/RandomEnch/22frp-node/internal/rules"
	"github.com/RandomEnch/22frp-node/internal/store"
)

// Result 是单条隧道的执行结果，会回传给后端。
type Result struct {
	TunnelID         string `json:"tunnel_id"`
	InstanceID       string `json:"instance_id"`
	FulfillmentID    string `json:"fulfillment_id,omitempty"`
	ChangeID         string `json:"change_id,omitempty"`
	FirstAppliedAt   int64  `json:"first_applied_at,omitempty"`
	NeverApplied     bool   `json:"never_applied,omitempty"`
	EverActivated    *bool  `json:"ever_activated,omitempty"`
	FirstActivatedAt int64  `json:"first_activated_at,omitempty"`
	State            string `json:"state"`
	Ports            []int  `json:"ports,omitempty"`
	Error            string `json:"error,omitempty"`
	ErrorCode        string `json:"error_code,omitempty"`
}

// Summary 是一次对账的汇总。
type Summary struct {
	Results         []Result `json:"results"`
	Active          int      `json:"active"`
	Failed          int      `json:"failed"`
	Deleted         int      `json:"deleted"`
	PendingReleases bool     `json:"pending_releases"`
	Revision        int64    `json:"revision"`
}

// Reconciler 是收敛器。
type Reconciler struct {
	mu           sync.Mutex
	needsRefresh atomic.Bool
	st           *store.Store
	alloc        *alloc.Allocator
	rules        *rules.Set
	defaultMode  string
	log          *slog.Logger
	now          func() time.Time
	staged       map[string]*rules.Rule
}

// New 创建收敛器。
func New(st *store.Store, a *alloc.Allocator, rs *rules.Set, defaultLimitMode string, log *slog.Logger) *Reconciler {
	return &Reconciler{st: st, alloc: a, rules: rs, defaultMode: defaultLimitMode, log: log, now: time.Now}
}

// Apply 应用一份 plan。
func (r *Reconciler) Apply(ctx context.Context, p *plan.Plan) (Summary, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	sum := Summary{Revision: p.Revision}

	listed := make(map[string]string, len(p.Tunnels))
	changes := make(map[string]string)
	var upserts []plan.Tunnel
	var removals []string
	now := r.now().Unix()
	for _, t := range p.Tunnels {
		listed[t.ID] = t.FulfillmentID
		if t.ChangeID != "" {
			changes[t.ID] = t.ChangeID
		}
		switch t.Action {
		case plan.ActionUpsert:
			if t.RetryAfter > now {
				old, err := r.st.GetTunnel(t.ID)
				if err != nil && !errors.Is(err, store.ErrNotFound) {
					return sum, err
				}
				if old.State == plan.StateFailed {
					continue
				}
			}
			upserts = append(upserts, t)
		case plan.ActionDelete:
			// 即使本地已无隧道记录，也要清理可能残留的预留并回执。
			removals = append(removals, t.ID)
		}
	}

	if err := r.st.PrepareFulfillments(listed); err != nil {
		return sum, fmt.Errorf("初始化履约证据失败: %w", err)
	}
	existing, err := r.st.LocalTunnelIDs()
	if err != nil {
		return sum, fmt.Errorf("读取本地隧道失败: %w", err)
	}

	// 先删后建：先释放端口，避免新隧道被旧端口挡住。
	for _, id := range existing {
		if _, ok := listed[id]; !ok {
			removals = append(removals, id)
		}
	}
	releasing := make(map[string]bool)
	for _, id := range removals {
		if err := ctx.Err(); err != nil {
			return sum, err
		}
		state := plan.StateDeleted
		if err := r.remove(id); errors.Is(err, alloc.ErrStillListening) {
			state = plan.StateDeleting
			sum.PendingReleases = true
			bindings, err := r.st.TunnelBindings(id)
			if err != nil {
				return sum, err
			}
			for _, binding := range bindings {
				releasing[binding.Proto] = true
			}
		} else if err != nil {
			return sum, fmt.Errorf("删除隧道 %s 失败: %w", id, err)
		} else {
			sum.Deleted++
		}
		if _, ok := listed[id]; ok {
			sum.Results = append(sum.Results, Result{TunnelID: id, State: state})
		}
	}

	limitMode := p.Policy.LimitMode
	if limitMode == "" {
		limitMode = r.defaultMode
	}

	// 无法生成有效规则的配置不能占用新端口，也不能算作履约。
	var valid []plan.Tunnel
	invalid := make(map[string]error)
	for _, t := range upserts {
		if _, err := decodeToken(t.TokenSHA256); err != nil {
			invalid[t.ID] = err
		} else if t.ExpireAt > 0 && t.ExpireAt <= now {
			invalid[t.ID] = fmt.Errorf("%w: tunnel expired", alloc.ErrInvalidRequest)
		} else {
			valid = append(valid, t)
		}
	}
	assignments, err := r.alloc.AllocateBatch(ctx, valid)
	if err != nil {
		return sum, err
	}
	for id, err := range invalid {
		assignments[id] = alloc.Assignment{Err: err}
	}
	next := make(map[string]*rules.Rule, len(valid))
	records := make([]store.Tunnel, 0, len(upserts))
	activatedAt := r.now().Unix()
	for _, t := range upserts {
		if err := ctx.Err(); err != nil {
			return sum, err
		}
		assignment := assignments[t.ID]
		// 释放期间尚无法判定耗尽。不报 failed，避免消耗履约重试次数；
		// pending_releases 心跳让后端在本版本确认后推进 Plan 重试。
		if releasing[t.Proto] && errors.Is(assignment.Err, alloc.ErrPoolExhausted) {
			continue
		}
		if assignment.Err == nil && t.ExpireAt > 0 && t.ExpireAt <= activatedAt {
			assignment = alloc.Assignment{Err: fmt.Errorf("%w: tunnel expired", alloc.ErrInvalidRequest)}
		}
		rec, res := r.applyTunnel(t, limitMode, p.Revision, assignment)
		records = append(records, rec)
		sum.Results = append(sum.Results, res)
		if res.State == plan.StateActive {
			rule, err := r.buildRule(rec)
			if err != nil {
				return sum, err
			}
			next[t.ID] = rule
			sum.Active++
		}
		if res.State == plan.StateFailed {
			sum.Failed++
		}
	}

	delivered := make(map[string]string)
	for id, change := range changes {
		if next[id] != nil {
			delivered[id] = change
		}
	}
	if err := r.st.PrepareDeliveries(delivered); err != nil {
		return sum, err
	}
	if err := r.st.SaveTunnels(records, activatedAt); err != nil {
		return sum, err
	}
	// 数据库写入和规则发布之间可能跨过过期时间；最终发布前再次检查。
	finalNow := r.now().Unix()
	for i := range records {
		if records[i].State != plan.StateActive || records[i].ExpireAt == 0 || finalNow < records[i].ExpireAt {
			continue
		}
		if err := r.st.SetTunnelState(records[i].ID, plan.StateFailed, "tunnel expired"); err != nil {
			return sum, err
		}
		delete(next, records[i].ID)
		delete(delivered, records[i].ID)
		for j := range sum.Results {
			if sum.Results[j].TunnelID == records[i].ID && sum.Results[j].State == plan.StateActive {
				sum.Results[j].State = plan.StateFailed
				sum.Results[j].Error = "tunnel expired"
				sum.Results[j].ErrorCode = "INVALID_CONFIG"
				sum.Active--
				sum.Failed++
			}
		}
	}
	previous := make(map[string]*rules.Rule, len(existing))
	for _, id := range existing {
		if rule, ok := r.rules.Get(id); ok {
			previous[id] = rule
		}
	}
	r.rules.Replace(next)
	activatedIDs := make([]string, 0, len(next))
	for id := range next {
		activatedIDs = append(activatedIDs, id)
	}
	if err := r.st.RecordPublication(activatedIDs, delivered, finalNow); err != nil {
		r.rules.Replace(previous)
		return sum, err
	}
	r.needsRefresh.Store(false)
	for i := range sum.Results {
		res := &sum.Results[i]
		res.InstanceID = r.st.InstanceID()
		res.FulfillmentID = listed[res.TunnelID]
		if change := changes[res.TunnelID]; change != "" {
			ts, err := r.st.DeliveryTime(res.TunnelID, change)
			if err != nil {
				return sum, err
			}
			res.ChangeID, res.FirstAppliedAt = change, ts
			if ts == 0 && res.State == plan.StateDeleted {
				res.NeverApplied, err = r.st.NeverPublished(change)
				if err != nil {
					return sum, err
				}
			}
		}
		if res.State == plan.StateActive {
			r.st.AddEvent("tunnel_active", fmt.Sprintf("%s ports=%v", res.TunnelID, res.Ports))
		}
		if res.FulfillmentID == "" {
			continue
		}
		ts, known, err := r.st.FirstActivation(res.TunnelID, res.FulfillmentID)
		if err != nil {
			return sum, err
		}
		if known {
			active := ts > 0
			res.EverActivated = &active
			res.FirstActivatedAt = ts
		}
	}
	return sum, nil
}

func (r *Reconciler) applyTunnel(t plan.Tunnel, limitMode string, revision int64, assignment alloc.Assignment) (store.Tunnel, Result) {
	rec := store.Tunnel{
		ID:          t.ID,
		Number:      t.Number,
		Proto:       t.Proto,
		BandMbps:    t.BandMbps,
		PortsWanted: t.Ports,
		PreferPort:  t.PreferPort,
		TokenSHA256: t.TokenSHA256,
		ExpireAt:    t.ExpireAt,
		LimitMode:   limitMode,
		State:       plan.StateActive,
		Revision:    revision,
	}
	if t.LimitMode != "" {
		rec.LimitMode = t.LimitMode
	}

	code := ""
	if assignment.Err != nil {
		rec.State = plan.StateFailed
		rec.LastError = assignment.Err.Error()
		switch {
		case errors.Is(assignment.Err, alloc.ErrPoolExhausted):
			code = "PORT_POOL_EXHAUSTED"
		case errors.Is(assignment.Err, alloc.ErrInvalidRequest):
			code = "INVALID_CONFIG"
		default:
			code = "TEMPORARY_ERROR"
		}
		r.st.AddEvent("apply_failed", t.ID+": "+rec.LastError)
		r.log.Warn("隧道端口分配失败", "tunnel", t.ID, "error", assignment.Err)
	}
	return rec, Result{TunnelID: t.ID, State: rec.State, Ports: assignment.Ports, Error: rec.LastError, ErrorCode: code}
}

// remove 释放端口并删除本地记录（流量小时桶保留，用于账单）。
func (r *Reconciler) remove(tunnelID string) error {
	// 先禁止新代理并等待 frps 经 Ping 退出旧监听。删除中状态在重启后也不加载。
	if err := r.st.SetTunnelState(tunnelID, plan.StateDeleting, ""); err != nil {
		return err
	}
	r.rules.Delete(tunnelID)
	if err := r.alloc.Release(tunnelID); err != nil {
		return fmt.Errorf("释放端口失败: %w", err)
	}
	// frps 保留离线代理及当日累计量。游标必须存活到 frps 进程更替。
	if err := r.st.DeleteTunnel(tunnelID); err != nil {
		return fmt.Errorf("删除隧道记录失败: %w", err)
	}
	r.st.AddEvent("tunnel_removed", tunnelID)
	return nil
}

// NeedsPlanRefresh 表示重建规则时发现有活跃隧道无法复用原来的端口。
func (r *Reconciler) NeedsPlanRefresh() bool {
	return r.needsRefresh.Load()
}

func decodeToken(token string) ([32]byte, error) {
	raw, err := hex.DecodeString(token)
	if err != nil || len(raw) != 32 {
		return [32]byte{}, fmt.Errorf("%w: 隧道令牌哈希非法", alloc.ErrInvalidRequest)
	}
	return [32]byte(raw), nil
}

func (r *Reconciler) buildRule(t store.Tunnel) (*rules.Rule, error) {
	bindings, err := r.st.TunnelBindings(t.ID)
	if err != nil {
		return nil, err
	}
	if !r.alloc.Reusable(bindings, t.Proto, t.PortsWanted) {
		return nil, fmt.Errorf("%w: 隧道端口预留与配置不一致", alloc.ErrInvalidRequest)
	}
	hash, err := decodeToken(t.TokenSHA256)
	if err != nil {
		return nil, err
	}
	portSet := make(map[int]struct{}, len(bindings))
	for _, b := range bindings {
		portSet[b.Port] = struct{}{}
	}
	return &rules.Rule{
		ID:          t.ID,
		Number:      t.Number,
		Proto:       t.Proto,
		BandMbps:    t.BandMbps,
		LimitMode:   t.LimitMode,
		TokenSHA256: hash,
		Ports:       portSet,
		ExpireAt:    t.ExpireAt,
		Active:      true,
	}, nil
}

// ReloadRules 从数据库重建内存规则快照。
func (r *Reconciler) ReloadRules() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.restoreRules(); err != nil {
		return err
	}
	return r.publishRestoredRules()
}

// RestoreRules rebuilds candidates without exposing them or confirming activation.
func (r *Reconciler) RestoreRules() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.restoreRules()
}

func (r *Reconciler) restoreRules() error {
	tunnels, err := r.st.ListTunnels()
	if err != nil {
		return err
	}
	next := make(map[string]*rules.Rule, len(tunnels))
	needsRefresh := false
	for _, t := range tunnels {
		if t.State != plan.StateActive {
			continue
		}
		if t.ExpireAt > 0 && r.now().Unix() >= t.ExpireAt {
			continue
		}
		rule, err := r.buildRule(t)
		if errors.Is(err, alloc.ErrInvalidRequest) {
			needsRefresh = true
			r.log.Warn("无效隧道规则，跳过", "tunnel", t.ID, "error", err)
			continue
		}
		if err != nil {
			return err
		}
		next[t.ID] = rule
	}
	r.staged = next
	r.needsRefresh.Store(needsRefresh)
	return nil
}

// PublishRestoredRules atomically exposes staged rules and confirms activation.
func (r *Reconciler) PublishRestoredRules() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.publishRestoredRules()
}

func (r *Reconciler) publishRestoredRules() error {
	now := r.now().Unix()
	next := make(map[string]*rules.Rule, len(r.staged))
	for id, rule := range r.staged {
		if rule.ExpireAt == 0 || now < rule.ExpireAt {
			next[id] = rule
		}
	}
	previous := make(map[string]*rules.Rule)
	r.rules.Replace(next)
	ids := make([]string, 0, len(next))
	for id := range next {
		ids = append(ids, id)
	}
	if err := r.st.RecordActivations(ids, now); err != nil {
		r.rules.Replace(previous)
		return err
	}
	r.staged = next
	return nil
}

// Expire 把已过期的隧道标记为失败并移出规则表（Ping 会踢掉对应客户端）。
func (r *Reconciler) Expire() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	tunnels, err := r.st.ListTunnels()
	if err != nil {
		return err
	}
	now := r.now().Unix()
	changed := false
	for _, t := range tunnels {
		if t.ExpireAt > 0 && now >= t.ExpireAt && t.State == plan.StateActive {
			if err := r.st.SetTunnelState(t.ID, plan.StateFailed, "tunnel expired"); err != nil {
				return err
			}
			r.st.AddEvent("tunnel_expired", t.ID)
			changed = true
		}
	}
	if changed {
		if err := r.restoreRules(); err != nil {
			return err
		}
		return r.publishRestoredRules()
	}
	return nil
}
