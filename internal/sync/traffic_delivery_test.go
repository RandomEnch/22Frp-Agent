package sync

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func TestTrafficPagingAndBadAck(t *testing.T) {
	c, st := newTestClient(t, nil, "")
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var data struct {
			ID   string            `json:"batch_id"`
			Rows []json.RawMessage `json:"traffic"`
		}
		if err := json.NewDecoder(r.Body).Decode(&data); err != nil || len(data.Rows) > 250 || data.ID == "" {
			t.Error(err)
		}
		if calls.Add(1) == 1 {
			data.ID = "wrong"
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"batch_id": data.ID, "acknowledged": len(data.Rows)})
	}))
	defer srv.Close()
	c.cfg.Master.URL = srv.URL
	c.session = "test"
	c.sessionExp = time.Now().Add(time.Hour)
	for i := 0; i < 501; i++ {
		if err := st.AddTraffic(fmt.Sprint(i), time.Now().Add(-12*time.Hour).Unix(), 1, 2); err != nil {
			t.Fatal(err)
		}
	}
	c.flushTraffic(t.Context())
	if rows, err := st.UnsentTraffic(600); err != nil || len(rows) != 501 {
		t.Fatal(err, len(rows))
	}
	c.flushTraffic(t.Context())
	if rows, err := st.UnsentTraffic(600); err != nil || len(rows) != 0 || calls.Load() != 4 {
		t.Fatal(err, len(rows), calls.Load())
	}
}

func TestTrafficHonorsRegisteredPageLimit(t *testing.T) {
	c, st := newTestClient(t, nil, "")
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/node/register" {
			fmt.Fprint(w, `{"session_token":"s","ttl_seconds":600,"traffic_max_rows":3}`)
			return
		}
		var body struct {
			ID   string            `json:"batch_id"`
			Rows []json.RawMessage `json:"traffic"`
		}
		if json.NewDecoder(r.Body).Decode(&body) != nil || len(body.Rows) > 3 {
			w.WriteHeader(400)
			return
		}
		calls.Add(1)
		fmt.Fprintf(w, `{"ok":true,"batch_id":%q,"acknowledged":%d,"handled":%d,"ignored":0}`, body.ID, len(body.Rows), len(body.Rows))
	}))
	defer srv.Close()
	c.cfg.Master.URL = srv.URL
	if err := c.register(t.Context()); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 7; i++ {
		if err := st.AddTraffic(fmt.Sprint(i), time.Now().Unix(), 1, 2); err != nil {
			t.Fatal(err)
		}
	}
	c.flushTraffic(t.Context())
	if rows, err := st.UnsentTraffic(10); err != nil || len(rows) != 0 || calls.Load() != 3 {
		t.Fatalf("pending=%d pages=%d err=%v", len(rows), calls.Load(), err)
	}
}

func TestTrafficDrainsValidBucketsBeforeFutureBucket(t *testing.T) {
	c, st := newTestClient(t, nil, "")
	const past, future = 3600, 14400
	var corrected atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var data struct {
			ID   string                 `json:"batch_id"`
			Rows []struct{ Hour int64 } `json:"traffic"`
		}
		if err := json.NewDecoder(r.Body).Decode(&data); err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		for _, row := range data.Rows {
			if row.Hour == future && !corrected.Load() {
				w.WriteHeader(http.StatusUnprocessableEntity)
				return
			}
		}
		fmt.Fprintf(w, `{"ok":true,"batch_id":%q,"acknowledged":%d,"ignored":0}`, data.ID, len(data.Rows))
	}))
	defer srv.Close()
	c.cfg.Master.URL, c.session, c.sessionExp = srv.URL, "test", time.Now().Add(time.Hour)
	for _, hour := range []int64{past, past + 3600, future} {
		if err := st.AddTraffic("tunnel", hour, 1, 2); err != nil {
			t.Fatal(err)
		}
	}
	c.flushTraffic(t.Context())
	if rows, err := st.UnsentTraffic(10); err != nil || len(rows) != 1 || rows[0].Hour != future {
		t.Fatalf("只保留未来桶: %+v %v", rows, err)
	}
	corrected.Store(true)
	c.flushTraffic(t.Context())
	if rows, err := st.UnsentTraffic(10); err != nil || len(rows) != 0 {
		t.Fatalf("校时后应补传: %+v %v", rows, err)
	}
}
