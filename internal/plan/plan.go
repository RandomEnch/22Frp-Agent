// Package plan 定义后端下发的「期望状态」及其签名校验。
//
// 安全模型：后端用 Ed25519 私钥对**原始响应体字节**签名，签名放在 HTTP 头
// X-Plan-Signature（base64）。节点先验签再解析，验签失败一律丢弃，不降级执行。
package plan

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
)

// 隧道动作。
const (
	ActionUpsert = "upsert"
	ActionDelete = "delete"
)

// 隧道状态（节点侧观察到的实际状态）。
const (
	StatePending  = "pending"
	StateActive   = "active"
	StateFailed   = "failed"
	StateDeleting = "deleting"
	StateDeleted  = "deleted"
)

// 隧道 ID 不允许出现 "."：frps 会用 "<user>." 前缀包装代理名，点号会破坏命名解析。
var tunnelIDRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$`)

// Plan 是后端下发的期望状态快照。
type Plan struct {
	NodeID    string   `json:"node_id"`
	Revision  int64    `json:"revision"`
	Etag      string   `json:"etag"`
	IssuedAt  int64    `json:"issued_at"`
	ExpiresAt int64    `json:"expires_at"`
	Policy    Policy   `json:"policy"`
	Tunnels   []Tunnel `json:"tunnels"`
}

// Policy 是节点级策略。
type Policy struct {
	MaxTunnels        int    `json:"max_tunnels"`
	AdmissionCapacity *int   `json:"admission_capacity,omitempty"`
	LimitMode         string `json:"limit_mode"`
}

// Tunnel 是一条隧道的期望配置。
type Tunnel struct {
	ID            string `json:"tunnel_id"`
	FulfillmentID string `json:"fulfillment_id,omitempty"`
	ChangeID      string `json:"change_id,omitempty"`
	RetryAfter    int64  `json:"retry_after,omitempty"`
	Number        string `json:"number"`
	Action        string `json:"action"`
	Proto         string `json:"proto"`
	BandMbps      int    `json:"band_mbps"`
	Ports         int    `json:"ports"`
	PreferPort    int    `json:"prefer_port"`
	TokenSHA256   string `json:"token_sha256"`
	ExpireAt      int64  `json:"expire_at"`
	LimitMode     string `json:"limit_mode"`
}

// ErrBadSignature 表示签名校验失败。
var ErrBadSignature = errors.New("plan 签名校验失败")

// ParsePublicKey 解析 base64 的 Ed25519 公钥。
func ParsePublicKey(b64 string) (ed25519.PublicKey, error) {
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(b64))
	if err != nil {
		return nil, fmt.Errorf("公钥 base64 解码失败: %w", err)
	}
	if len(raw) != ed25519.PublicKeySize {
		return nil, fmt.Errorf("公钥长度应为 %d 字节，实际 %d", ed25519.PublicKeySize, len(raw))
	}
	return ed25519.PublicKey(raw), nil
}

// Verify 校验原始响应体与签名。
func Verify(raw []byte, sigB64 string, pub ed25519.PublicKey) error {
	if len(pub) != ed25519.PublicKeySize {
		return errors.New("未配置有效的后端公钥")
	}
	sig, err := base64.StdEncoding.DecodeString(strings.TrimSpace(sigB64))
	if err != nil {
		return fmt.Errorf("%w: 签名不是合法 base64", ErrBadSignature)
	}
	if !ed25519.Verify(pub, raw, sig) {
		return ErrBadSignature
	}
	return nil
}

// Parse 解析并校验 plan 结构。
func Parse(raw []byte) (*Plan, error) {
	var p Plan
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, fmt.Errorf("plan 反序列化失败: %w", err)
	}
	if p.Tunnels == nil {
		return nil, errors.New("全量 plan 必须携带 tunnels 数组")
	}
	if err := p.Validate(); err != nil {
		return nil, err
	}
	return &p, nil
}

// Validate 校验 plan 的必填项与取值范围。
func (p *Plan) Validate() error {
	var errs []error
	add := func(f string, a ...any) { errs = append(errs, fmt.Errorf(f, a...)) }

	if p.NodeID == "" {
		add("node_id 不能为空")
	}
	if p.Revision <= 0 {
		add("revision 必须为正数")
	}
	if p.IssuedAt <= 0 {
		add("issued_at 缺失")
	}
	if p.ExpiresAt != 0 && p.ExpiresAt < p.IssuedAt {
		add("expires_at 早于 issued_at")
	}
	if p.Policy.MaxTunnels < 0 {
		add("policy.max_tunnels 不能为负")
	}
	switch p.Policy.LimitMode {
	case "", "tunnel", "split", "full":
	default:
		add("policy.limit_mode 只支持 tunnel/split/full，当前 %q", p.Policy.LimitMode)
	}

	seen := make(map[string]bool, len(p.Tunnels))
	upserts := 0
	for i, t := range p.Tunnels {
		if t.Action == ActionUpsert {
			upserts++
		}
		if err := t.Validate(); err != nil {
			add("tunnels[%d]: %v", i, err)
		}
		if seen[t.ID] {
			add("tunnels[%d]: 重复的 tunnel_id %q", i, t.ID)
		}
		seen[t.ID] = true
	}
	if capacity := p.Policy.AdmissionCapacity; capacity != nil {
		if *capacity < 0 || *capacity > 1_000_000 || p.Policy.MaxTunnels != max(*capacity, upserts) {
			add("可售容量 %d、执行上限 %d 和存量 %d 不一致", *capacity, p.Policy.MaxTunnels, upserts)
		}
	} else if p.Policy.MaxTunnels > 0 && upserts > p.Policy.MaxTunnels {
		add("隧道数量 %d 超过节点上限 %d", upserts, p.Policy.MaxTunnels)
	}
	if len(errs) > 0 {
		return errors.Join(errs...)
	}
	return nil
}

// Validate 校验单条隧道。
func (t *Tunnel) Validate() error {
	var errs []error
	add := func(f string, a ...any) { errs = append(errs, fmt.Errorf(f, a...)) }

	if t.ChangeID != "" && !tunnelIDRe.MatchString(t.ChangeID) {
		add("change_id 不合法")
	}
	if !tunnelIDRe.MatchString(t.ID) {
		add("tunnel_id %q 不合法（字母数字与 _ -，1..64 位）", t.ID)
	}
	switch t.Action {
	case ActionUpsert:
		if t.Proto != "tcp" && t.Proto != "udp" {
			add("proto 只支持 tcp/udp，当前 %q", t.Proto)
		}
		if t.Ports != 1 {
			add("ports 必须为 1，当前 %d", t.Ports)
		}
		if t.BandMbps < 0 || t.BandMbps > 1_000_000 {
			add("band_mbps 越界: %d", t.BandMbps)
		}
		if t.PreferPort < 0 || t.PreferPort > 65535 {
			add("prefer_port 越界: %d", t.PreferPort)
		}
		if t.TokenSHA256 == "" {
			add("token_sha256 不能为空")
		}
		switch t.LimitMode {
		case "", "tunnel", "split", "full":
		default:
			add("limit_mode 只支持 tunnel/split/full，当前 %q", t.LimitMode)
		}
	case ActionDelete:
	default:
		add("action 只支持 upsert/delete，当前 %q", t.Action)
	}
	if len(errs) > 0 {
		return errors.Join(errs...)
	}
	return nil
}
