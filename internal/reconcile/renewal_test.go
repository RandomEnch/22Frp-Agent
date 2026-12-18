package reconcile

import (
	"io"
	"log/slog"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/RandomEnch/22frp-node/internal/alloc"
	"github.com/RandomEnch/22frp-node/internal/config"
	"github.com/RandomEnch/22frp-node/internal/plan"
	"github.com/RandomEnch/22frp-node/internal/rules"
	"github.com/RandomEnch/22frp-node/internal/store"
)

func TestExpireCannotOverwriteConcurrentRenewal(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "node.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	set := rules.NewSet()
	r := New(st, alloc.New(st, []config.Range{{Start: 30000, End: 30001}}, 1, nil),
		set, "split", slog.New(slog.NewTextHandler(io.Discard, nil)))
	r.now = func() time.Time { return time.Unix(0, 0) }
	p := &plan.Plan{Revision: 1, Tunnels: []plan.Tunnel{{
		ID: "renew", Action: plan.ActionUpsert, Proto: "tcp", Ports: 1, ExpireAt: 1,
		TokenSHA256: "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
	}}}
	if _, err := r.Apply(t.Context(), p); err != nil {
		t.Fatal(err)
	}
	read, resume := make(chan struct{}), make(chan struct{})
	var once sync.Once
	r.now = func() time.Time {
		once.Do(func() {
			close(read)
			<-resume
		})
		return time.Unix(2, 0)
	}
	expired, renewed := make(chan error, 1), make(chan error, 1)
	go func() { expired <- r.Expire() }()
	<-read
	p.Revision++
	p.Tunnels[0].ExpireAt = 3
	ctx := t.Context()
	go func() {
		_, err := r.Apply(ctx, p)
		renewed <- err
	}()
	// 暂停在过期扫描读到旧数据之后，尝试同步续期。
	select {
	case err := <-renewed:
		close(resume)
		<-expired
		t.Fatalf("续期不应在旧的过期扫描结束前完成: %v", err)
	case <-time.After(100 * time.Millisecond):
		close(resume)
	}
	if err := <-expired; err != nil {
		t.Fatal(err)
	}
	if err := <-renewed; err != nil {
		t.Fatal(err)
	}
	if rule, ok := set.Get("renew"); !ok || rule.ExpireAt != 3 {
		t.Fatalf("续期被过期扫描覆盖: %+v", rule)
	}
}
