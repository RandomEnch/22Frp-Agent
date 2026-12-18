package sync

import (
	"crypto/ed25519"
	"encoding/base64"
	"os"
	"strings"
	"testing"
)

// The backend process fixture provides a fresh isolated API, node and signing key.
func TestIsolatedBackendRecovery(t *testing.T) {
	url := os.Getenv("FRP_TEST_API")
	if url == "" {
		t.Skip("requires isolated backend process fixture")
	}
	if !strings.HasPrefix(url, "http://127.0.0.1:") {
		t.Fatal("loopback test only")
	}
	dir := os.Getenv("FRP_TEST_DIR")
	if dir == "" {
		t.Fatal("missing fixture directory")
	}
	c, st := newTestClientAt(t, nil, "", dir)
	c.cfg.NodeID = "cross-system"
	c.cfg.Master.URL = url
	c.cfg.Master.Secret = os.Getenv("FRP_TEST_NODE_SECRET")
	pub, err := base64.StdEncoding.DecodeString(os.Getenv("FRP_TEST_KEY"))
	if err != nil || len(pub) != ed25519.PublicKeySize {
		t.Fatal("test key")
	}
	c.pub = pub
	ctx := t.Context()
	if err = c.pollOnce(ctx); err != nil {
		t.Fatal(err)
	}
	c.heartbeatOnce(ctx)
	c.flushReports(ctx)
	if os.Getenv("FRP_TEST_RESUMED") == "1" {
		return
	}
	rev := c.rev()
	if rev < 1 {
		t.Fatal("missing revision")
	}
	if err = st.SetMeta("plan_revision", "0"); err != nil {
		t.Fatal(err)
	}
	if err = c.register(ctx); err == nil || !strings.Contains(err.Error(), "409") {
		t.Fatalf("rollback: %v", err)
	}
	if err = st.CommitPlan(rev, nil, false); err != nil {
		t.Fatal(err)
	}
	if err = c.register(ctx); err == nil {
		t.Fatal("hold cleared without approval")
	}
}
