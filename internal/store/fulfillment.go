package store

import (
	"database/sql"
	"errors"
)

// PrepareFulfillments 在修改任何预留或删除隧道之前，先固定履约标识和证据起点。
// 旧隧道（包括只有预留的隧道）即使被隐式删除，之后也不能当作全新订单。
func (s *Store) PrepareFulfillments(ids map[string]string) error {
	return s.InTx(func(tx *sql.Tx) error {
		if _, err := tx.Exec(`INSERT OR IGNORE INTO tunnel_fulfillment(tunnel_id, fulfillment_id)
			SELECT tunnel_id, '' FROM tunnels UNION ALL SELECT tunnel_id, '' FROM tunnel_ports`); err != nil {
			return err
		}
		for id, fid := range ids {
			if fid == "" {
				continue
			}
			if _, err := tx.Exec(`INSERT OR IGNORE INTO tunnel_fulfillment(tunnel_id, fulfillment_id, first_activated_at)
				VALUES(?, ?, 0)`, id, fid); err != nil {
				return err
			}
		}
		return nil
	})
}

// SaveTunnels 在同一个事务中提交本批隧道状态和待发布标记。
// 负时间仅表示发布结果待确认；规则快照可见后由 RecordActivations 确认时间。
func (s *Store) SaveTunnels(tunnels []Tunnel, _ int64) error {
	return s.InTx(func(tx *sql.Tx) error {
		for _, t := range tunnels {
			if t.State == "active" {
				if _, err := tx.Exec(`UPDATE tunnel_fulfillment SET first_activated_at = -1
					WHERE tunnel_id = ? AND first_activated_at = 0`, t.ID); err != nil {
					return err
				}
			}
			if err := upsertTunnel(tx, t); err != nil {
				return err
			}
		}
		return nil
	})
}

// RecordActivations confirms pending activation only after rules are published.
// Repeating the call cannot replace the original timestamp.
func (s *Store) RecordActivations(ids []string, activatedAt int64) error {
	return s.RecordPublication(ids, nil, activatedAt)
}

// RecordPublication confirms activation and service changes for one published
// snapshot together. A failing change must not leave a partial billing receipt.
func (s *Store) RecordPublication(ids []string, changes map[string]string, at int64) error {
	if len(ids) == 0 && len(changes) == 0 {
		return nil
	}
	return s.InTx(func(tx *sql.Tx) error {
		for _, id := range ids {
			if _, err := tx.Exec(`UPDATE tunnel_fulfillment SET first_activated_at = ?
				WHERE tunnel_id = ? AND first_activated_at < 0`, at, id); err != nil {
				return err
			}
		}
		return recordDeliveries(tx, changes, at)
	})
}

// FirstActivation 只返回属于该订单的证据，标识不一致时保留未知状态。
func (s *Store) FirstActivation(id, fid string) (int64, bool, error) {
	var ts sql.NullInt64
	err := s.db.QueryRow(`SELECT first_activated_at FROM tunnel_fulfillment
		WHERE tunnel_id = ? AND fulfillment_id = ?`, id, fid).Scan(&ts)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, false, nil
	}
	if err == nil && ts.Int64 < 0 {
		return 0, false, nil
	}
	return ts.Int64, ts.Valid, err
}
