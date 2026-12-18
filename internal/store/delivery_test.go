package store_test

import (
	"path/filepath"
	"testing"

	"github.com/RandomEnch/22frp-node/internal/store"
)

func TestDeliveryNeedsPublishedRules(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "node.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if err := st.SaveTunnels([]store.Tunnel{{ID: "order", State: "active"}}, 100); err != nil {
		t.Fatal(err)
	}
	if stamp, err := st.DeliveryTime("order", "change"); err != nil || stamp != 0 {
		t.Fatalf("saved configuration is insufficient: %d %v", stamp, err)
	}
	for _, now := range []int64{111, 222} {
		if err := st.RecordDeliveries(map[string]string{"order": "change"}, now); err != nil {
			t.Fatal(err)
		}
	}
	if stamp, err := st.DeliveryTime("order", "change"); err != nil || stamp != 111 {
		t.Fatalf("lost first delivery: %d %v", stamp, err)
	}
}

func TestAmbiguousPublicationIsNotNegativeEvidence(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "node.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if absent, err := st.NeverPublished("a"); err != nil || !absent {
		t.Fatalf("unexpected intent: %v", err)
	}
	if err := st.PrepareDeliveries(map[string]string{"order": "a"}); err != nil {
		t.Fatal(err)
	}
	if absent, err := st.NeverPublished("a"); err != nil || absent {
		t.Fatalf("interrupted publication cannot prove non-delivery: %v", err)
	}
}
