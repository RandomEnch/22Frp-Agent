package plan_test

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"testing"

	"github.com/RandomEnch/22frp-node/internal/plan"
)

func samplePlan() plan.Plan {
	return plan.Plan{
		NodeID:    "us2",
		Revision:  7,
		Etag:      "sha256:abc",
		IssuedAt:  1700000000,
		ExpiresAt: 1700003600,
		Policy:    plan.Policy{MaxTunnels: 100, LimitMode: "split"},
		Tunnels: []plan.Tunnel{{
			ID: "t_8f3a", Number: "1024", Action: plan.ActionUpsert,
			Proto: "tcp", BandMbps: 20, Ports: 1, PreferPort: 55000,
			TokenSHA256: "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
		}},
	}
}

func TestVerifyRoundTripAndTamper(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}

	raw, err := json.Marshal(samplePlan())
	if err != nil {
		t.Fatal(err)
	}
	sig := base64.StdEncoding.EncodeToString(ed25519.Sign(priv, raw))

	if err := plan.Verify(raw, sig, pub); err != nil {
		t.Fatalf("正常签名应通过: %v", err)
	}

	tampered := append([]byte(nil), raw...)
	tampered[0] = 'x'
	if err := plan.Verify(tampered, sig, pub); !errors.Is(err, plan.ErrBadSignature) {
		t.Fatalf("篡改后应验签失败，实际 %v", err)
	}

	if err := plan.Verify(raw, "not-base64!!", pub); !errors.Is(err, plan.ErrBadSignature) {
		t.Fatalf("非法签名应报错，实际 %v", err)
	}
}

func TestParseValidation(t *testing.T) {
	p := samplePlan()
	raw, _ := json.Marshal(p)
	if _, err := plan.Parse(raw); err != nil {
		t.Fatalf("合法 plan 不应报错: %v", err)
	}

	bad := samplePlan()
	bad.Tunnels[0].Ports = 2
	raw, _ = json.Marshal(bad)
	if _, err := plan.Parse(raw); err == nil {
		t.Fatal("应拒绝多端口隧道")
	}

	bad = samplePlan()
	bad.Tunnels[0].ID = "../../etc"
	raw, _ = json.Marshal(bad)
	if _, err := plan.Parse(raw); err == nil {
		t.Fatal("非法 tunnel_id 应被拒绝")
	}

	bad = samplePlan()
	bad.Tunnels[0].Proto = "http"
	raw, _ = json.Marshal(bad)
	if _, err := plan.Parse(raw); err == nil {
		t.Fatal("http 协议应被拒绝（节点只做端口隧道）")
	}

	bad = samplePlan()
	bad.Tunnels = append(bad.Tunnels, bad.Tunnels[0])
	raw, _ = json.Marshal(bad)
	if _, err := plan.Parse(raw); err == nil {
		t.Fatal("重复 tunnel_id 应被拒绝")
	}

	bad = samplePlan()
	bad.Revision = 0
	raw, _ = json.Marshal(bad)
	if _, err := plan.Parse(raw); err == nil {
		t.Fatal("revision 为 0 应被拒绝")
	}
}

func TestParsePublicKey(t *testing.T) {
	pub, _, _ := ed25519.GenerateKey(rand.Reader)
	got, err := plan.ParsePublicKey(base64.StdEncoding.EncodeToString(pub))
	if err != nil {
		t.Fatalf("解析公钥失败: %v", err)
	}
	if !got.Equal(pub) {
		t.Fatal("公钥不一致")
	}
	if _, err := plan.ParsePublicKey("abcd"); err == nil {
		t.Fatal("错误长度应报错")
	}
}

func TestMaxTunnelsCountsOnlyUpserts(t *testing.T) {
	p := samplePlan()
	p.Policy.MaxTunnels = 1
	p.Tunnels = append(p.Tunnels, plan.Tunnel{ID: "old", Action: plan.ActionDelete})
	if err := p.Validate(); err != nil {
		t.Fatalf("删除指令不占用隧道名额: %v", err)
	}
	p.Tunnels[1] = p.Tunnels[0]
	p.Tunnels[1].ID = "second"
	if err := p.Validate(); err == nil {
		t.Fatal("实际隧道数超限应拒绝")
	}
}

func TestReducedCapacityRequiresExactExecutionLimit(t *testing.T) {
	p := samplePlan()
	raw, _ := json.Marshal(p)
	var body map[string]any
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatal(err)
	}
	policy := body["policy"].(map[string]any)
	policy["admission_capacity"] = 0
	for limit, valid := range map[int]bool{0: false, 1: true, 2: false} {
		policy["max_tunnels"] = limit
		raw, _ = json.Marshal(body)
		if _, err := plan.Parse(raw); (err == nil) != valid {
			t.Errorf("limit=%d valid=%t err=%v", limit, valid, err)
		}
	}
}

func TestIncompleteSnapshotCannotEraseRules(t *testing.T) {
	for _, raw := range []string{
		`{"node_id":"us2","revision":2,"issued_at":1}`,
		`{"node_id":"us2","revision":2,"issued_at":1,"tunnels":null}`,
		`{"node_id":"us2","revision":2,"issued_at":1,"tunnels":[]}{}`,
	} {
		if _, err := plan.Parse([]byte(raw)); err == nil {
			t.Errorf("accepted invalid full snapshot %s", raw)
		}
	}
}
