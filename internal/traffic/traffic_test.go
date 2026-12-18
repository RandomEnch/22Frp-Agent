package traffic_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"log/slog"
	"path/filepath"
	"testing"
	"time"

	"github.com/RandomEnch/22frp-node/internal/frps"
	"github.com/RandomEnch/22frp-node/internal/store"
	"github.com/RandomEnch/22frp-node/internal/traffic"
)

type fakeSource struct {
	stats []frps.ProxyStat
}

func (f *fakeSource) Proxies(_ context.Context, proxyType string) ([]frps.ProxyStat, error) {
	if proxyType != "tcp" {
		return nil, nil
	}
	return f.stats, nil
}

func TestPollAccumulatesDeltaIntoHourlyBucket(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "node.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	if err := st.SetCursor("t_8f3a-10000", "t_8f3a", 100, 200); err != nil {
		t.Fatal(err)
	}

	src := &fakeSource{stats: []frps.ProxyStat{{Name: "t_8f3a-10000", TodayTrafficIn: 150, TodayTrafficOut: 260}}}
	c := traffic.New(src, st, slog.New(slog.NewTextHandler(io.Discard, nil)), time.Second)

	now := time.Now().Unix()
	if err := c.Poll(context.Background()); err != nil {
		t.Fatalf("采集失败: %v", err)
	}
	rx, tx, err := st.TrafficSum("t_8f3a", now-3600, now+3600)
	if err != nil {
		t.Fatal(err)
	}
	if rx != 50 || tx != 60 {
		t.Fatalf("期望 50/60，实际 %d/%d", rx, tx)
	}

	// 计数没变：不应重复累加。
	if err := c.Poll(context.Background()); err != nil {
		t.Fatal(err)
	}
	rx, tx, _ = st.TrafficSum("t_8f3a", now-3600, now+3600)
	if rx != 50 || tx != 60 {
		t.Fatalf("重复采集不应累加，实际 %d/%d", rx, tx)
	}

	// frps 重启/跨天导致计数回退：以当前值为增量。
	src.stats[0].TodayTrafficIn = 10
	src.stats[0].TodayTrafficOut = 20
	if err := c.Poll(context.Background()); err != nil {
		t.Fatal(err)
	}
	rx, tx, _ = st.TrafficSum("t_8f3a", now-3600, now+3600)
	if rx != 60 || tx != 80 {
		t.Fatalf("计数回退处理后期望 60/80，实际 %d/%d", rx, tx)
	}
}

func TestPollIgnoresUnknownProxy(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "node.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	src := &fakeSource{stats: []frps.ProxyStat{{Name: "not-a-tunnel", TodayTrafficIn: 999}}}
	c := traffic.New(src, st, slog.New(slog.NewTextHandler(io.Discard, nil)), time.Second)
	if err := c.Poll(context.Background()); err != nil {
		t.Fatal(err)
	}
	rows, err := st.TrafficSince(time.Now().Add(-time.Hour).Unix())
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 0 {
		t.Fatalf("无法识别的代理不应记账，实际 %+v", rows)
	}
}

func TestFreshFrpsCountsEvenWhenFirstSampleExceedsOldTotal(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "node.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if err := st.SetCursor("p", "t", 100, 10); err != nil {
		t.Fatal(err)
	}
	src := &fakeSource{stats: []frps.ProxyStat{{Name: "p", TodayTrafficIn: 150, TodayTrafficOut: 20}}}
	c := traffic.New(src, st, slog.Default(), time.Second)
	if err := c.ResetCounters(); err != nil {
		t.Fatal(err)
	}
	if err := c.Poll(t.Context()); err != nil {
		t.Fatal(err)
	}
	rx, tx, err := st.TrafficSum("t", 0, time.Now().Unix()+3600)
	if err != nil || rx != 150 || tx != 20 {
		t.Fatalf("fresh process: %d/%d %v", rx, tx, err)
	}
}

func TestContinuousCountersAcrossMidnight(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "node.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if err := st.SetCursor("p", "t", 100, 10); err != nil {
		t.Fatal(err)
	}
	src := &fakeSource{}
	if err := json.Unmarshal([]byte(`[{"name":"p","todayTrafficIn":150,"todayTrafficOut":20,"payloadIn":260,"payloadOut":35}]`), &src.stats); err != nil {
		t.Fatal(err)
	}
	c := traffic.New(src, st, slog.Default(), time.Second)
	if err := c.Poll(t.Context()); err != nil {
		t.Fatal(err)
	}
	rx, tx, err := st.TrafficSum("t", 0, time.Now().Unix()+3600)
	if err != nil || rx != 160 || tx != 25 {
		t.Fatalf("day boundary: %d/%d %v", rx, tx, err)
	}
}

func TestPollCountsRecreatedProxyFromZero(t *testing.T) {
	c, src, st := newGenerationCollector(t)
	pollGeneration(t, c, src, `[{"name":"p","generation":1,"payloadIn":100,"payloadOut":30}]`)
	assertTotals(t, st, 100, 30)

	// A missing row does not imply the underlying statistics object was replaced.
	pollGeneration(t, c, src, `[]`)
	pollGeneration(t, c, src, `[{"name":"p","generation":1,"payloadIn":105,"payloadOut":35}]`)
	assertTotals(t, st, 105, 35)

	pollGeneration(t, c, src, `[{"name":"p","generation":2,"payloadIn":150,"payloadOut":50}]`)
	assertTotals(t, st, 255, 85)
	pollGeneration(t, c, src, `[{"name":"p","generation":2,"payloadIn":155,"payloadOut":52}]`)
	assertTotals(t, st, 260, 87)
}

func TestPollRetriesNewGenerationAfterCursorWriteFails(t *testing.T) {
	c, src, st := newGenerationCollector(t)
	pollGeneration(t, c, src, `[{"name":"p","generation":1,"payloadIn":100,"payloadOut":30}]`)

	if err := st.InTx(func(tx *sql.Tx) error {
		_, err := tx.Exec(`CREATE TRIGGER reject_cursor BEFORE UPDATE ON proxy_cursor
			BEGIN SELECT RAISE(ABORT, 'cursor unavailable'); END`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	pollGeneration(t, c, src, `[{"name":"p","generation":2,"payloadIn":150,"payloadOut":50}]`)
	assertTotals(t, st, 100, 30)

	if err := st.InTx(func(tx *sql.Tx) error {
		_, err := tx.Exec(`DROP TRIGGER reject_cursor`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	pollGeneration(t, c, src, `[{"name":"p","generation":2,"payloadIn":160,"payloadOut":60}]`)
	assertTotals(t, st, 260, 90)
}

func TestPollDoesNotAssumeResetWhenGenerationMissing(t *testing.T) {
	c, src, st := newGenerationCollector(t)
	pollGeneration(t, c, src, `[{"name":"p","generation":1,"payloadIn":100,"payloadOut":30}]`)
	pollGeneration(t, c, src, `[{"name":"p","payloadIn":120,"payloadOut":40}]`)
	assertTotals(t, st, 120, 40)
}

func newGenerationCollector(t *testing.T) (*traffic.Collector, *fakeSource, *store.Store) {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "node.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	if err := st.SetCursor("p", "t", 0, 0); err != nil {
		t.Fatal(err)
	}
	src := &fakeSource{}
	return traffic.New(src, st, slog.Default(), time.Second), src, st
}

func pollGeneration(t *testing.T, c *traffic.Collector, src *fakeSource, payload string) {
	t.Helper()
	// json.Unmarshal reuses slice elements and leaves omitted fields alone.
	src.stats = nil
	if err := json.Unmarshal([]byte(payload), &src.stats); err != nil {
		t.Fatal(err)
	}
	if err := c.Poll(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func assertTotals(t *testing.T, st *store.Store, wantIn, wantOut int64) {
	t.Helper()
	rx, tx, err := st.TrafficSum("t", 0, time.Now().Unix()+3600)
	if err != nil || rx != wantIn || tx != wantOut {
		t.Fatalf("traffic = %d/%d (%v), want %d/%d", rx, tx, err, wantIn, wantOut)
	}
}
