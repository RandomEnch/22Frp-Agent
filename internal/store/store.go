// Package store 提供节点端的本地持久化（SQLite，纯 Go 实现，无 CGO）。
//
// 设计要点：
//   - 单连接串行化写入，避免 database is locked；
//   - WAL 模式，读不阻塞写；
//   - 所有时间戳统一为 Unix 秒（UTC）。
package store

import (
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	_ "modernc.org/sqlite" // 纯 Go SQLite 驱动
)

// ErrNotFound 表示记录不存在。
var ErrNotFound = errors.New("记录不存在")

const schema = `
CREATE TABLE IF NOT EXISTS node_meta(
  key   TEXT PRIMARY KEY,
  value TEXT NOT NULL
);

-- 履约证据独立于隧道及端口生命周期。NULL 为历史未知，0 为可确认从未激活。
CREATE TABLE IF NOT EXISTS tunnel_fulfillment(
  tunnel_id          TEXT PRIMARY KEY,
  fulfillment_id     TEXT NOT NULL,
  first_activated_at INTEGER
);

CREATE TABLE IF NOT EXISTS service_delivery(
  change_id TEXT PRIMARY KEY,
  tunnel_id TEXT NOT NULL,
  first_applied_at INTEGER NOT NULL CHECK(first_applied_at > 0)
);

CREATE TABLE IF NOT EXISTS service_delivery_intent(change_id TEXT PRIMARY KEY);

CREATE TABLE IF NOT EXISTS tunnels(
  tunnel_id     TEXT PRIMARY KEY,
  number        TEXT NOT NULL DEFAULT '',
  proto         TEXT NOT NULL,
  band_mbps     INTEGER NOT NULL DEFAULT 0,
  ports_wanted  INTEGER NOT NULL DEFAULT 1,
  prefer_port   INTEGER NOT NULL DEFAULT 0,
  token_sha256  TEXT NOT NULL DEFAULT '',
  expire_at     INTEGER NOT NULL DEFAULT 0,
  limit_mode    TEXT NOT NULL DEFAULT '',
  state         TEXT NOT NULL DEFAULT 'pending',
  last_error    TEXT NOT NULL DEFAULT '',
  revision      INTEGER NOT NULL DEFAULT 0,
  created_at    INTEGER NOT NULL,
  updated_at    INTEGER NOT NULL
);

-- 回退到不写履约记录的旧版时，任何直接激活都应使旧的未激活证据失效。
-- 新版在同一事务中先写入首次激活时间，因此不会命中这两个保护条件。
CREATE TRIGGER IF NOT EXISTS fulfillment_legacy_insert AFTER INSERT ON tunnels
WHEN NEW.state = 'active' BEGIN
  UPDATE tunnel_fulfillment SET first_activated_at = NULL
    WHERE tunnel_id = NEW.tunnel_id AND first_activated_at = 0;
END;
CREATE TRIGGER IF NOT EXISTS fulfillment_legacy_update AFTER UPDATE OF state ON tunnels
WHEN NEW.state = 'active' BEGIN
  UPDATE tunnel_fulfillment SET first_activated_at = NULL
    WHERE tunnel_id = NEW.tunnel_id AND first_activated_at = 0;
END;

CREATE TABLE IF NOT EXISTS tunnel_ports(
  proto       TEXT NOT NULL,
  port        INTEGER NOT NULL,
  tunnel_id   TEXT NOT NULL,
  reserved_at INTEGER NOT NULL,
  PRIMARY KEY(proto, port)
);
CREATE INDEX IF NOT EXISTS idx_tunnel_ports_tunnel ON tunnel_ports(tunnel_id);

CREATE TABLE IF NOT EXISTS traffic_ack(
  tunnel_id TEXT NOT NULL, hour_utc INTEGER NOT NULL, rx INTEGER NOT NULL, tx INTEGER NOT NULL,
  PRIMARY KEY(tunnel_id,hour_utc)
);

CREATE TABLE IF NOT EXISTS traffic_hourly(
  tunnel_id TEXT NOT NULL,
  hour_utc  INTEGER NOT NULL,
  rx_bytes  INTEGER NOT NULL DEFAULT 0,
  tx_bytes  INTEGER NOT NULL DEFAULT 0,
  updated_at INTEGER NOT NULL,
  PRIMARY KEY(tunnel_id, hour_utc)
);

CREATE TABLE IF NOT EXISTS proxy_cursor(
  proxy_name TEXT PRIMARY KEY,
  tunnel_id  TEXT NOT NULL,
  last_in    INTEGER NOT NULL DEFAULT 0,
  last_out   INTEGER NOT NULL DEFAULT 0,
  updated_at INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS outbox(
  id         INTEGER PRIMARY KEY AUTOINCREMENT,
  kind       TEXT NOT NULL,
  payload    TEXT NOT NULL,
  attempts   INTEGER NOT NULL DEFAULT 0,
  next_at    INTEGER NOT NULL DEFAULT 0,
  created_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_outbox_next ON outbox(next_at);

CREATE TABLE IF NOT EXISTS events(
  id     INTEGER PRIMARY KEY AUTOINCREMENT,
  ts     INTEGER NOT NULL,
  kind   TEXT NOT NULL,
  detail TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_events_ts ON events(ts);
`

// Store 是节点端数据库句柄。
type Store struct {
	db         *sql.DB
	path       string
	instanceID string
}

// InstanceID 随数据库保留，数据库重建后变更。
func (s *Store) InstanceID() string { return s.instanceID }

// Open 打开（必要时创建）数据库并完成建表。
func Open(path string) (*Store, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		return nil, fmt.Errorf("创建数据目录失败: %w", err)
	}
	dsn := "file:" + path + "?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=foreign_keys(1)&_pragma=synchronous(FULL)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("打开数据库失败: %w", err)
	}
	// 单连接：写操作天然串行，避免 SQLITE_BUSY。
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	db.SetConnMaxLifetime(0)

	if _, err := db.Exec(schema); err != nil {
		db.Close()
		return nil, fmt.Errorf("初始化表结构失败: %w", err)
	}
	var id [16]byte
	rand.Read(id[:])
	if _, err := db.Exec(`INSERT OR IGNORE INTO node_meta(key,value) VALUES('instance_id',?)`, hex.EncodeToString(id[:])); err != nil {
		db.Close()
		return nil, fmt.Errorf("初始化节点实例失败: %w", err)
	}
	s := &Store{db: db, path: path}
	s.instanceID, err = s.Meta("instance_id")
	if err != nil || s.instanceID == "" {
		db.Close()
		return nil, fmt.Errorf("读取节点实例失败: %v", err)
	}
	return s, nil
}

// Close 关闭数据库。
func (s *Store) Close() error { return s.db.Close() }

// Path 返回数据库文件路径。
func (s *Store) Path() string { return s.path }

// InTx 在一个事务中执行 fn；fn 返回错误则回滚。
func (s *Store) InTx(fn func(tx *sql.Tx) error) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	if err := fn(tx); err != nil {
		_ = tx.Rollback()
		return err
	}
	return tx.Commit()
}

// now 返回当前 Unix 秒。
func now() int64 { return time.Now().Unix() }

// bucketHour 把时间戳归一到 UTC 整点。
func bucketHour(ts int64) int64 { return ts - ts%3600 }

// --- node_meta ---

// Meta 读取一个元数据值；不存在返回空串。
func (s *Store) Meta(key string) (string, error) {
	var v string
	err := s.db.QueryRow(`SELECT value FROM node_meta WHERE key = ?`, key).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return v, err
}

// SetMeta 写入元数据。
func (s *Store) SetMeta(key, value string) error {
	_, err := s.db.Exec(`INSERT INTO node_meta(key, value) VALUES(?, ?)
		ON CONFLICT(key) DO UPDATE SET value = excluded.value`, key, value)
	return err
}

// --- tunnels ---

// Tunnel 是一条隧道的持久化形态。
type Tunnel struct {
	ID          string
	Number      string
	Proto       string
	BandMbps    int
	PortsWanted int
	PreferPort  int
	TokenSHA256 string
	ExpireAt    int64
	LimitMode   string
	State       string
	LastError   string
	Revision    int64
	CreatedAt   int64
	UpdatedAt   int64
}

const tunnelCols = `tunnel_id, number, proto, band_mbps, ports_wanted, prefer_port,
	token_sha256, expire_at, limit_mode, state, last_error, revision, created_at, updated_at`

func scanTunnel(row interface{ Scan(...any) error }) (Tunnel, error) {
	var t Tunnel
	err := row.Scan(&t.ID, &t.Number, &t.Proto, &t.BandMbps, &t.PortsWanted, &t.PreferPort,
		&t.TokenSHA256, &t.ExpireAt, &t.LimitMode, &t.State, &t.LastError, &t.Revision,
		&t.CreatedAt, &t.UpdatedAt)
	return t, err
}

// UpsertTunnel 写入/更新期望状态（保留首次创建时间与已分配端口）。
func (s *Store) UpsertTunnel(t Tunnel) error {
	return s.InTx(func(tx *sql.Tx) error { return upsertTunnel(tx, t) })
}

func upsertTunnel(tx *sql.Tx, t Tunnel) error {
	ts := now()
	_, err := tx.Exec(`INSERT INTO tunnels(`+tunnelCols+`) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT(tunnel_id) DO UPDATE SET
			number = excluded.number,
			proto = excluded.proto,
			band_mbps = excluded.band_mbps,
			ports_wanted = excluded.ports_wanted,
			prefer_port = excluded.prefer_port,
			token_sha256 = excluded.token_sha256,
			expire_at = excluded.expire_at,
			limit_mode = excluded.limit_mode,
			state = excluded.state,
			last_error = excluded.last_error,
			revision = excluded.revision,
			updated_at = excluded.updated_at`,
		t.ID, t.Number, t.Proto, t.BandMbps, t.PortsWanted, t.PreferPort,
		t.TokenSHA256, t.ExpireAt, t.LimitMode, t.State, t.LastError, t.Revision, ts, ts)
	return err
}

// SetTunnelState 更新隧道状态与错误信息。
func (s *Store) SetTunnelState(id, state, lastErr string) error {
	_, err := s.db.Exec(`UPDATE tunnels SET state = ?, last_error = ?, updated_at = ? WHERE tunnel_id = ?`,
		state, lastErr, now(), id)
	return err
}

// DeleteTunnel 删除隧道记录（端口由调用方负责释放）。
func (s *Store) DeleteTunnel(id string) error {
	_, err := s.db.Exec(`DELETE FROM tunnels WHERE tunnel_id = ?`, id)
	return err
}

// GetTunnel 按 ID 读取隧道。
func (s *Store) GetTunnel(id string) (Tunnel, error) {
	t, err := scanTunnel(s.db.QueryRow(`SELECT `+tunnelCols+` FROM tunnels WHERE tunnel_id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return Tunnel{}, ErrNotFound
	}
	return t, err
}

// LocalTunnelIDs 包含已预留端口但尚未来得及写入隧道记录的 ID。
func (s *Store) LocalTunnelIDs() ([]string, error) {
	rows, err := s.db.Query(`SELECT tunnel_id FROM tunnels UNION SELECT tunnel_id FROM tunnel_ports`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// ListTunnels 返回所有隧道。
func (s *Store) ListTunnels() ([]Tunnel, error) {
	rows, err := s.db.Query(`SELECT ` + tunnelCols + ` FROM tunnels ORDER BY tunnel_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Tunnel
	for rows.Next() {
		t, err := scanTunnel(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// CountByState 统计某状态的隧道数量。
func (s *Store) CountByState(state string) (int, error) {
	var n int
	err := s.db.QueryRow(`SELECT COUNT(*) FROM tunnels WHERE state = ?`, state).Scan(&n)
	return n, err
}

// --- 端口 ---

// ReservedPorts 返回某协议下已被预留的端口集合。
func (s *Store) ReservedPorts(proto string) (map[int]string, error) {
	rows, err := s.db.Query(`SELECT port, tunnel_id FROM tunnel_ports WHERE proto = ?`, proto)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[int]string)
	for rows.Next() {
		var p int
		var id string
		if err := rows.Scan(&p, &id); err != nil {
			return nil, err
		}
		out[p] = id
	}
	return out, rows.Err()
}

// ReservePorts 在事务内预留端口；任一端口已被占用则整体失败。
func (s *Store) ReservePorts(tunnelID, proto string, ports []int) error {
	return s.InTx(func(tx *sql.Tx) error {
		ts := now()
		for _, p := range ports {
			if _, err := tx.Exec(`INSERT INTO tunnel_ports(proto, port, tunnel_id, reserved_at) VALUES(?,?,?,?)`,
				proto, p, tunnelID, ts); err != nil {
				return fmt.Errorf("预留端口 %d/%s 失败: %w", p, proto, err)
			}
		}
		return nil
	})
}

// ReleasePorts 释放某隧道的全部端口。
func (s *Store) ReleasePorts(tunnelID string) error {
	_, err := s.db.Exec(`DELETE FROM tunnel_ports WHERE tunnel_id = ?`, tunnelID)
	return err
}

// Binding 保留端口预留时的协议，不依赖隧道记录是否已写入。
type Binding struct {
	Proto string
	Port  int
}

// TunnelBindings 返回某隧道的实际端口预留（升序）。
func (s *Store) TunnelBindings(tunnelID string) ([]Binding, error) {
	rows, err := s.db.Query(`SELECT proto, port FROM tunnel_ports WHERE tunnel_id = ? ORDER BY port`, tunnelID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Binding
	for rows.Next() {
		var p Binding
		if err := rows.Scan(&p.Proto, &p.Port); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// TunnelPorts 返回某隧道已分配的端口（升序）。
func (s *Store) TunnelPorts(tunnelID string) ([]int, error) {
	bindings, err := s.TunnelBindings(tunnelID)
	if err != nil {
		return nil, err
	}
	ports := make([]int, len(bindings))
	for i, b := range bindings {
		ports[i] = b.Port
	}
	return ports, nil
}

// AllPorts 返回全部端口分配（用于上报与自检）。
func (s *Store) AllPorts() (map[string][]int, error) {
	rows, err := s.db.Query(`SELECT tunnel_id, port FROM tunnel_ports ORDER BY tunnel_id, port`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[string][]int)
	for rows.Next() {
		var id string
		var p int
		if err := rows.Scan(&id, &p); err != nil {
			return nil, err
		}
		out[id] = append(out[id], p)
	}
	return out, rows.Err()
}

// HasPort 判断某端口是否已分配给指定隧道。
func (s *Store) HasPort(tunnelID, proto string, port int) (bool, error) {
	var n int
	err := s.db.QueryRow(`SELECT COUNT(*) FROM tunnel_ports WHERE tunnel_id = ? AND proto = ? AND port = ?`,
		tunnelID, proto, port).Scan(&n)
	return n > 0, err
}

// --- 流量 ---

// AddTraffic 把增量累加到指定小时桶。
func (s *Store) AddTraffic(tunnelID string, hour, rx, tx int64) error {
	if rx == 0 && tx == 0 {
		return nil
	}
	_, err := s.db.Exec(`INSERT INTO traffic_hourly(tunnel_id, hour_utc, rx_bytes, tx_bytes, updated_at)
		VALUES(?,?,?,?,?)
		ON CONFLICT(tunnel_id, hour_utc) DO UPDATE SET
			rx_bytes = rx_bytes + excluded.rx_bytes,
			tx_bytes = tx_bytes + excluded.tx_bytes,
			updated_at = excluded.updated_at`,
		tunnelID, bucketHour(hour), rx, tx, now())
	return err
}

// TrafficSum 返回时间区间内的流量汇总。
func (s *Store) TrafficSum(tunnelID string, from, to int64) (rx, tx int64, err error) {
	q := `SELECT COALESCE(SUM(rx_bytes),0), COALESCE(SUM(tx_bytes),0) FROM traffic_hourly WHERE hour_utc >= ? AND hour_utc < ?`
	args := []any{from, to}
	if tunnelID != "" {
		q += ` AND tunnel_id = ?`
		args = append(args, tunnelID)
	}
	err = s.db.QueryRow(q, args...).Scan(&rx, &tx)
	return rx, tx, err
}

// TrafficHour 返回某小时的全部隧道流量明细。
func (s *Store) TrafficHour(hour int64) (map[string][2]int64, error) {
	rows, err := s.db.Query(`SELECT tunnel_id, rx_bytes, tx_bytes FROM traffic_hourly WHERE hour_utc = ?`, bucketHour(hour))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[string][2]int64)
	for rows.Next() {
		var id string
		var rx, tx int64
		if err := rows.Scan(&id, &rx, &tx); err != nil {
			return nil, err
		}
		out[id] = [2]int64{rx, tx}
	}
	return out, rows.Err()
}

// --- 流量差分游标 ---

// Cursor 是某个 proxy 上次读到的累计计数。
type Cursor struct {
	TunnelID string
	LastIn   int64
	LastOut  int64
}

// GetCursor 读取游标。
func (s *Store) GetCursor(name string) (Cursor, bool, error) {
	var c Cursor
	err := s.db.QueryRow(`SELECT tunnel_id, last_in, last_out FROM proxy_cursor WHERE proxy_name = ?`, name).
		Scan(&c.TunnelID, &c.LastIn, &c.LastOut)
	if errors.Is(err, sql.ErrNoRows) {
		return Cursor{}, false, nil
	}
	return c, err == nil, err
}

// SetCursor 写入游标。
func (s *Store) SetCursor(name, tunnelID string, in, out int64) error {
	_, err := s.db.Exec(`INSERT INTO proxy_cursor(proxy_name, tunnel_id, last_in, last_out, updated_at)
		VALUES(?,?,?,?,?)
		ON CONFLICT(proxy_name) DO UPDATE SET
			tunnel_id = excluded.tunnel_id, last_in = excluded.last_in,
			last_out = excluded.last_out, updated_at = excluded.updated_at`,
		name, tunnelID, in, out, now())
	return err
}

// DeleteCursor 删除游标（隧道下线时清理）。
func (s *Store) DeleteCursor(name string) error {
	_, err := s.db.Exec(`DELETE FROM proxy_cursor WHERE proxy_name = ?`, name)
	return err
}

// ResetProxyCounters starts a new frps generation without losing ownership or hourly totals.
func (s *Store) ResetProxyCounters() error {
	_, err := s.db.Exec("UPDATE proxy_cursor SET last_in = 0, last_out = 0")
	return err
}

// TrafficRow 是小时桶的一行。
type TrafficRow struct {
	TunnelID string `json:"tunnel_id"`
	Hour     int64  `json:"hour"`
	Rx       int64  `json:"rx_bytes"`
	Tx       int64  `json:"tx_bytes"`
}

// TrafficSince 返回 from（含）之后的所有小时桶。
func (s *Store) TrafficSince(from int64) ([]TrafficRow, error) {
	rows, err := s.db.Query(`SELECT tunnel_id, hour_utc, rx_bytes, tx_bytes
		FROM traffic_hourly WHERE hour_utc >= ? ORDER BY hour_utc, tunnel_id`, bucketHour(from))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []TrafficRow
	for rows.Next() {
		var r TrafficRow
		if err := rows.Scan(&r.TunnelID, &r.Hour, &r.Rx, &r.Tx); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// --- outbox ---

// OutboxItem 是一条待上报的消息。
type OutboxItem struct {
	ID       int64
	Kind     string
	Payload  string
	Attempts int
}

// CommitPlan 将待上报结果和版本号一起提交，避免重启后跳过未入队的回执。
func (s *Store) CommitPlan(revision int64, report []byte, pendingReleases bool) error {
	return s.InTx(func(tx *sql.Tx) error {
		if len(report) != 0 {
			if _, err := tx.Exec(`INSERT INTO outbox(kind, payload, created_at) VALUES('report', ?, ?)`, string(report), now()); err != nil {
				return err
			}
		}
		_, err := tx.Exec(`INSERT INTO node_meta(key, value) VALUES('plan_revision', ?), ('pending_releases', ?)
			ON CONFLICT(key) DO UPDATE SET value = excluded.value`, revision, pendingReleases)
		return err
	})
}

// Pending 取出一批到期的待上报消息。
func (s *Store) Pending(limit int) ([]OutboxItem, error) {
	rows, err := s.db.Query(`SELECT id, kind, payload, attempts FROM outbox
		WHERE next_at <= ? ORDER BY id LIMIT ?`, now(), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []OutboxItem
	for rows.Next() {
		var it OutboxItem
		if err := rows.Scan(&it.ID, &it.Kind, &it.Payload, &it.Attempts); err != nil {
			return nil, err
		}
		out = append(out, it)
	}
	return out, rows.Err()
}

// Done 删除已成功上报的消息。
func (s *Store) Done(ids []int64) error {
	for _, id := range ids {
		if _, err := s.db.Exec(`DELETE FROM outbox WHERE id = ?`, id); err != nil {
			return err
		}
	}
	return nil
}

// Retry 给失败的消息安排下一次尝试（指数退避，上限 5 分钟）。
func (s *Store) Retry(id int64) error {
	var attempts int
	if err := s.db.QueryRow(`SELECT attempts FROM outbox WHERE id = ?`, id).Scan(&attempts); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		return err
	}
	backoff := int64(1) << min(attempts, 8) // 1,2,4,...,256 秒
	if backoff > 300 {
		backoff = 300
	}
	_, err := s.db.Exec(`UPDATE outbox SET attempts = attempts + 1, next_at = ? WHERE id = ?`, now()+backoff, id)
	return err
}

// Len 返回待上报队列长度。
func (s *Store) Len() (int, error) {
	var n int
	err := s.db.QueryRow(`SELECT COUNT(*) FROM outbox`).Scan(&n)
	return n, err
}

// --- events ---

// AddEvent 记录一条审计事件。
func (s *Store) AddEvent(kind, detail string) {
	_, _ = s.db.Exec(`INSERT INTO events(ts, kind, detail) VALUES(?,?,?)`, now(), kind, detail)
}

// RecentEvents 返回最近 n 条事件。
func (s *Store) RecentEvents(n int) ([]string, error) {
	rows, err := s.db.Query(`SELECT ts || ' ' || kind || ' ' || detail FROM events ORDER BY id DESC LIMIT ?`, n)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var line string
		if err := rows.Scan(&line); err != nil {
			return nil, err
		}
		out = append(out, line)
	}
	return out, rows.Err()
}
