package store

import (
	"database/sql"
	"errors"
)

// Persist intent before saving a rule that can become active on startup.
func (s *Store) PrepareDeliveries(changes map[string]string) error {
	if len(changes) == 0 {
		return nil
	}
	return s.InTx(func(tx *sql.Tx) error {
		for _, change := range changes {
			if _, err := tx.Exec("INSERT OR IGNORE INTO service_delivery_intent VALUES(?)", change); err != nil {
				return err
			}
		}
		return nil
	})
}

func (s *Store) NeverPublished(change string) (bool, error) {
	var absent bool
	err := s.db.QueryRow(`SELECT NOT EXISTS(SELECT 1 FROM service_delivery_intent WHERE change_id=?)
		AND NOT EXISTS(SELECT 1 FROM service_delivery WHERE change_id=?)`, change, change).Scan(&absent)
	return absent, err
}

// RecordDeliveries is called only after the rules are visible in memory.
func (s *Store) RecordDeliveries(delivered map[string]string, now int64) error {
	return s.RecordPublication(nil, delivered, now)
}

func recordDeliveries(tx *sql.Tx, delivered map[string]string, now int64) error {
	for id, change := range delivered {
		if _, err := tx.Exec(`INSERT INTO service_delivery(change_id,tunnel_id,first_applied_at)
			VALUES(?,?,?) ON CONFLICT(change_id) DO NOTHING`, change, id, now); err != nil {
			return err
		}
		var owner string
		if err := tx.QueryRow("SELECT tunnel_id FROM service_delivery WHERE change_id=?", change).Scan(&owner); err != nil {
			return err
		}
		if id != owner {
			return errors.New("service delivery owner mismatch")
		}
	}
	return nil
}

// Missing evidence means unknown, including a crash between publication and recording.
func (s *Store) DeliveryTime(id, change string) (int64, error) {
	var ts int64
	err := s.db.QueryRow("SELECT first_applied_at FROM service_delivery WHERE tunnel_id=? AND change_id=?", id, change).Scan(&ts)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	return ts, err
}
