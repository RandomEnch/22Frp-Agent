package store

import (
	"path/filepath"
	"testing"
	"time"
)

func TestTrafficDelivery(t *testing.T) {
	path := filepath.Join(t.TempDir(), "delivery.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	h := time.Now().Add(-9 * time.Hour).Unix()
	for _, name := range []string{"A", "B"} {
		if err = s.RecordTraffic(name, name, h, 7, 8, 7, 8); err != nil {
			t.Fatal(err)
		}
	}
	rows, err := s.UnsentTraffic(1)
	if err != nil || len(rows) != 1 {
		t.Fatalf("%v %v", rows, err)
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err = s.RecordTraffic("A", "A", h, 1, 1, 8, 9); err != nil {
		t.Fatal(err)
	}
	if err = s.AckTraffic(rows); err != nil {
		t.Fatal(err)
	}
	next, err := s.UnsentTraffic(5)
	if err != nil || len(next) != 2 || next[0].Rx != 8 {
		t.Fatal(err, next)
	}
	if err = s.AckTraffic(next); err != nil {
		t.Fatal(err)
	}
	next, err = s.UnsentTraffic(1)
	if err != nil || len(next) != 0 {
		t.Fatal(err, next)
	}
	if _, err = s.db.Exec("CREATE TRIGGER fail_cursor BEFORE UPDATE ON proxy_cursor BEGIN SELECT RAISE(ABORT,'test'); END"); err != nil {
		t.Fatal(err)
	}
	if err = s.RecordTraffic("A", "A", h, 1, 1, 9, 10); err == nil {
		t.Fatal("cursor failure ignored")
	}
	if next, err = s.UnsentTraffic(1); err != nil || len(next) != 0 {
		t.Fatal("partial write", err, next)
	}
}
