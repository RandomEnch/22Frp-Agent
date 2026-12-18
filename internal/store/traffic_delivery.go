package store

import "database/sql"

// RecordTraffic commits the FRP sampling cursor and its delta together.
func (s *Store) RecordTraffic(name, id string, hour, rx, tx, in, out int64) error {
	return s.InTx(func(t *sql.Tx) error {
		if rx != 0 || tx != 0 {
			if _, err := t.Exec(`INSERT INTO traffic_hourly(tunnel_id,hour_utc,rx_bytes,tx_bytes,updated_at)
 VALUES(?,?,?,?,?) ON CONFLICT(tunnel_id,hour_utc) DO UPDATE SET
 rx_bytes=rx_bytes+excluded.rx_bytes,tx_bytes=tx_bytes+excluded.tx_bytes,updated_at=excluded.updated_at`,
				id, bucketHour(hour), rx, tx, now()); err != nil {
				return err
			}
		}
		_, err := t.Exec(`INSERT INTO proxy_cursor(proxy_name,tunnel_id,last_in,last_out,updated_at)
 VALUES(?,?,?,?,?) ON CONFLICT(proxy_name) DO UPDATE SET tunnel_id=excluded.tunnel_id,
 last_in=excluded.last_in,last_out=excluded.last_out,updated_at=excluded.updated_at`,
			name, id, in, out, now())
		return err
	})
}

func (s *Store) UnsentTraffic(limit int) ([]TrafficRow, error) {
	rows, err := s.db.Query(`SELECT b.tunnel_id,b.hour_utc,b.rx_bytes,b.tx_bytes FROM traffic_hourly b
 LEFT JOIN traffic_ack a USING(tunnel_id,hour_utc)
 WHERE a.rx IS NULL OR a.rx<b.rx_bytes OR a.tx<b.tx_bytes ORDER BY b.hour_utc,b.tunnel_id LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []TrafficRow
	for rows.Next() {
		var r TrafficRow
		if err = rows.Scan(&r.TunnelID, &r.Hour, &r.Rx, &r.Tx); err != nil {
			return nil, err
		}
		result = append(result, r)
	}
	return result, rows.Err()
}

func (s *Store) AckTraffic(rows []TrafficRow) error {
	return s.InTx(func(t *sql.Tx) error {
		for _, r := range rows {
			if _, err := t.Exec(`INSERT INTO traffic_ack VALUES(?,?,?,?) ON CONFLICT(tunnel_id,hour_utc)
 DO UPDATE SET rx=max(rx,excluded.rx),tx=max(tx,excluded.tx)`, r.TunnelID, r.Hour, r.Rx, r.Tx); err != nil {
				return err
			}
		}
		return nil
	})
}
