// Package store is the SQLite persistence layer (modernc.org/sqlite, no cgo).
package store

import (
	"context"
	"database/sql"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

//go:embed migrations/*.sql
var migrationsFS embed.FS

var ErrNotFound = errors.New("not found")

type Store struct {
	db *sql.DB
}

// Open opens (and creates) the database and applies pending migrations.
// path ":memory:" gives a private in-memory database (tests).
func Open(path string) (*Store, error) {
	dsn := path
	if path == ":memory:" {
		dsn = "file::memory:?mode=memory&cache=private"
	} else {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return nil, fmt.Errorf("create db dir: %w", err)
		}
		dsn = "file:" + path
	}
	dsn += sep(dsn) + "_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)&_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	if path == ":memory:" {
		db.SetMaxOpenConns(1) // every connection would get its own empty database
	}
	s := &Store{db: db}
	if err := s.migrate(context.Background()); err != nil {
		db.Close()
		return nil, err
	}
	return s, nil
}

func sep(dsn string) string {
	if strings.Contains(dsn, "?") {
		return "&"
	}
	return "?"
}

func (s *Store) Close() error { return s.db.Close() }

func (s *Store) migrate(ctx context.Context) error {
	if _, err := s.db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS schema_migrations (name TEXT PRIMARY KEY, applied_at INTEGER NOT NULL)`); err != nil {
		return fmt.Errorf("migrations table: %w", err)
	}
	names, err := fs.Glob(migrationsFS, "migrations/*.sql")
	if err != nil {
		return err
	}
	sort.Strings(names)
	for _, name := range names {
		var one int
		err := s.db.QueryRowContext(ctx, `SELECT 1 FROM schema_migrations WHERE name = ?`, name).Scan(&one)
		if err == nil {
			continue
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		body, err := migrationsFS.ReadFile(name)
		if err != nil {
			return err
		}
		tx, err := s.db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, string(body)); err != nil {
			tx.Rollback()
			return fmt.Errorf("migration %s: %w", name, err)
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO schema_migrations (name, applied_at) VALUES (?, ?)`, name, ms(time.Now())); err != nil {
			tx.Rollback()
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
	}
	return nil
}

func ms(t time.Time) int64 { return t.UnixMilli() }

func fromMs(v sql.NullInt64) *time.Time {
	if !v.Valid {
		return nil
	}
	t := time.UnixMilli(v.Int64).UTC()
	return &t
}

func nullMs(t *time.Time) any {
	if t == nil {
		return nil
	}
	return t.UnixMilli()
}

func nullStr(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// ---- devices ----

type Device struct {
	ID         string
	Name       string
	Platform   string
	PushToken  string
	PushEnv    string
	SecretHash string
	AppVersion string
	CreatedAt  time.Time
	LastSeenAt *time.Time
}

const deviceCols = `id, name, platform, push_token, push_env, secret_hash, app_version, created_at, last_seen_at`

func scanDevice(row interface{ Scan(...any) error }) (*Device, error) {
	var d Device
	var created int64
	var seen sql.NullInt64
	if err := row.Scan(&d.ID, &d.Name, &d.Platform, &d.PushToken, &d.PushEnv, &d.SecretHash, &d.AppVersion, &created, &seen); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	d.CreatedAt = time.UnixMilli(created).UTC()
	d.LastSeenAt = fromMs(seen)
	return &d, nil
}

// PairDevice consumes a pairing code and creates the device in one
// transaction. A device that already has the name is replaced (re-pairing
// after a reinstall). Returns ErrNotFound when the code is unknown, used,
// expired or made for another name.
func (s *Store) PairDevice(ctx context.Context, codeHash string, d *Device, now time.Time) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, `UPDATE pair_codes SET used_at = ? WHERE code_hash = ? AND name = ? AND used_at IS NULL AND expires_at > ?`,
		ms(now), codeHash, d.Name, ms(now))
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return ErrNotFound
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM devices WHERE name = ?`, d.Name); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO devices (`+deviceCols+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		d.ID, d.Name, d.Platform, d.PushToken, d.PushEnv, d.SecretHash, d.AppVersion, ms(d.CreatedAt), nullMs(d.LastSeenAt)); err != nil {
		return err
	}
	return tx.Commit()
}

// InsertDevice adds a device directly (tests, fake-device bootstrap).
func (s *Store) InsertDevice(ctx context.Context, d *Device) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO devices (`+deviceCols+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		d.ID, d.Name, d.Platform, d.PushToken, d.PushEnv, d.SecretHash, d.AppVersion, ms(d.CreatedAt), nullMs(d.LastSeenAt))
	return err
}

func (s *Store) GetDevice(ctx context.Context, id string) (*Device, error) {
	return scanDevice(s.db.QueryRowContext(ctx, `SELECT `+deviceCols+` FROM devices WHERE id = ?`, id))
}

func (s *Store) GetDeviceByName(ctx context.Context, name string) (*Device, error) {
	return scanDevice(s.db.QueryRowContext(ctx, `SELECT `+deviceCols+` FROM devices WHERE name = ?`, name))
}

// FindDevice accepts an id or a name.
func (s *Store) FindDevice(ctx context.Context, idOrName string) (*Device, error) {
	if strings.HasPrefix(idOrName, "d_") {
		if d, err := s.GetDevice(ctx, idOrName); err == nil {
			return d, nil
		}
	}
	return s.GetDeviceByName(ctx, idOrName)
}

func (s *Store) ListDevices(ctx context.Context) ([]*Device, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+deviceCols+` FROM devices ORDER BY created_at`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Device
	for rows.Next() {
		d, err := scanDevice(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

func (s *Store) DeleteDevice(ctx context.Context, id string) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM devices WHERE id = ?`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// UpdateDeviceToken stores a new push token; env/appVersion are kept when empty.
func (s *Store) UpdateDeviceToken(ctx context.Context, id, token, env, appVersion string, now time.Time) error {
	res, err := s.db.ExecContext(ctx, `UPDATE devices SET push_token = ?, push_env = COALESCE(?, push_env),
		app_version = COALESCE(?, app_version), last_seen_at = ? WHERE id = ?`,
		token, nullStr(env), nullStr(appVersion), ms(now), id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *Store) TouchDevice(ctx context.Context, id string, now time.Time) error {
	_, err := s.db.ExecContext(ctx, `UPDATE devices SET last_seen_at = ? WHERE id = ?`, ms(now), id)
	return err
}

// ---- pair codes ----

func (s *Store) InsertPairCode(ctx context.Context, codeHash, name string, expires time.Time) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO pair_codes (code_hash, name, expires_at) VALUES (?, ?, ?)`, codeHash, name, ms(expires))
	return err
}

// ---- calls ----

type Call struct {
	ID           string
	DeviceID     string
	APIKeyName   string
	CallerName   string
	Mode         string
	Priority     string
	Status       string
	EndReason    string
	Attempt      int
	RequestJSON  string
	MetadataJSON string
	CreatedAt    time.Time
	AnsweredAt   *time.Time
	EndedAt      *time.Time
	// Callback: set when the user heard this (missed) call in a callback.
	CallbackAt         *time.Time
	CallbackResultJSON string
}

const callCols = `id, device_id, api_key_name, caller_name, mode, priority, status, end_reason, attempt, request_json, metadata_json, created_at, answered_at, ended_at`
const callReadCols = callCols + `, callback_at, callback_result_json`

func (s *Store) InsertCall(ctx context.Context, c *Call) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO calls (`+callCols+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		c.ID, c.DeviceID, c.APIKeyName, c.CallerName, c.Mode, c.Priority, c.Status, nullStr(c.EndReason), c.Attempt,
		c.RequestJSON, nullStr(c.MetadataJSON), ms(c.CreatedAt), nullMs(c.AnsweredAt), nullMs(c.EndedAt))
	return err
}

// UpdateCallState writes the mutable columns.
func (s *Store) UpdateCallState(ctx context.Context, c *Call) error {
	_, err := s.db.ExecContext(ctx, `UPDATE calls SET status = ?, end_reason = ?, attempt = ?, answered_at = ?, ended_at = ? WHERE id = ?`,
		c.Status, nullStr(c.EndReason), c.Attempt, nullMs(c.AnsweredAt), nullMs(c.EndedAt), c.ID)
	return err
}

func scanCall(row interface{ Scan(...any) error }) (*Call, error) {
	var c Call
	var endReason, meta, cbResult sql.NullString
	var created int64
	var answered, ended, cbAt sql.NullInt64
	err := row.Scan(&c.ID, &c.DeviceID, &c.APIKeyName, &c.CallerName, &c.Mode, &c.Priority, &c.Status, &endReason, &c.Attempt,
		&c.RequestJSON, &meta, &created, &answered, &ended, &cbAt, &cbResult)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	c.EndReason = endReason.String
	c.MetadataJSON = meta.String
	c.CreatedAt = time.UnixMilli(created).UTC()
	c.AnsweredAt = fromMs(answered)
	c.EndedAt = fromMs(ended)
	c.CallbackAt = fromMs(cbAt)
	c.CallbackResultJSON = cbResult.String
	return &c, nil
}

func (s *Store) GetCall(ctx context.Context, id string) (*Call, error) {
	return scanCall(s.db.QueryRowContext(ctx, `SELECT `+callReadCols+` FROM calls WHERE id = ?`, id))
}

// MissedForCallback returns the device's missed calls since t that were not
// called back yet: the newest `limit` of them, oldest first.
func (s *Store) MissedForCallback(ctx context.Context, deviceID string, since time.Time, limit int) ([]*Call, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+callReadCols+` FROM calls
		WHERE device_id = ? AND end_reason = 'missed' AND callback_at IS NULL AND created_at >= ?
		ORDER BY created_at DESC LIMIT ?`, deviceID, ms(since), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Call
	for rows.Next() {
		c, err := scanCall(rows)
		if err != nil {
			return nil, err
		}
		out = append([]*Call{c}, out...)
	}
	return out, rows.Err()
}

// MarkCalledBack records that the user heard a missed call (and their answer).
func (s *Store) MarkCalledBack(ctx context.Context, id string, at time.Time, resultJSON string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE calls SET callback_at = ?, callback_result_json = ? WHERE id = ?`, ms(at), nullStr(resultJSON), id)
	return err
}

// CountCallsSince counts calls created by an API key since t (rate limit).
func (s *Store) CountCallsSince(ctx context.Context, apiKeyName string, t time.Time) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM calls WHERE api_key_name = ? AND created_at >= ?`, apiKeyName, ms(t)).Scan(&n)
	return n, err
}

// MarkUnfinishedCalls ends calls left open by a previous process (crash/restart).
func (s *Store) MarkUnfinishedCalls(ctx context.Context, now time.Time) (int64, error) {
	res, err := s.db.ExecContext(ctx, `UPDATE calls SET status = 'ended', end_reason = 'error', ended_at = ? WHERE status != 'ended'`, ms(now))
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// ---- turns ----

type Turn struct {
	ID         string
	CallID     string
	Idx        int
	SayJSON    string
	ListenJSON string
	ResultJSON string
	StartedAt  time.Time
	EndedAt    *time.Time
}

func (s *Store) InsertTurn(ctx context.Context, t *Turn) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO turns (id, call_id, idx, say_json, listen_json, result_json, started_at, ended_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		t.ID, t.CallID, t.Idx, nullStr(t.SayJSON), nullStr(t.ListenJSON), nullStr(t.ResultJSON), ms(t.StartedAt), nullMs(t.EndedAt))
	return err
}

func (s *Store) FinishTurn(ctx context.Context, id, resultJSON string, ended time.Time) error {
	_, err := s.db.ExecContext(ctx, `UPDATE turns SET result_json = ?, ended_at = ? WHERE id = ?`, nullStr(resultJSON), ms(ended), id)
	return err
}

func (s *Store) ListTurns(ctx context.Context, callID string) ([]*Turn, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, call_id, idx, say_json, listen_json, result_json, started_at, ended_at FROM turns WHERE call_id = ? ORDER BY idx`, callID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Turn
	for rows.Next() {
		var t Turn
		var say, listen, result sql.NullString
		var started int64
		var ended sql.NullInt64
		if err := rows.Scan(&t.ID, &t.CallID, &t.Idx, &say, &listen, &result, &started, &ended); err != nil {
			return nil, err
		}
		t.SayJSON, t.ListenJSON, t.ResultJSON = say.String, listen.String, result.String
		t.StartedAt = time.UnixMilli(started).UTC()
		t.EndedAt = fromMs(ended)
		out = append(out, &t)
	}
	return out, rows.Err()
}

// ---- events ----

type Event struct {
	ID       int64
	CallID   string
	Type     string
	DataJSON string
	TS       time.Time
}

func (s *Store) InsertEvent(ctx context.Context, e *Event) error {
	res, err := s.db.ExecContext(ctx, `INSERT INTO events (call_id, type, data_json, ts) VALUES (?, ?, ?, ?)`, e.CallID, e.Type, e.DataJSON, ms(e.TS))
	if err != nil {
		return err
	}
	e.ID, err = res.LastInsertId()
	return err
}

func (s *Store) ListEvents(ctx context.Context, callID string, afterID int64) ([]*Event, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, call_id, type, data_json, ts FROM events WHERE call_id = ? AND id > ? ORDER BY id`, callID, afterID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Event
	for rows.Next() {
		var e Event
		var ts int64
		if err := rows.Scan(&e.ID, &e.CallID, &e.Type, &e.DataJSON, &ts); err != nil {
			return nil, err
		}
		e.TS = time.UnixMilli(ts).UTC()
		out = append(out, &e)
	}
	return out, rows.Err()
}

// ---- recordings ----

type Recording struct {
	ID         string
	CallID     string
	TurnID     string
	Path       string
	DurationMs int
	CreatedAt  time.Time
}

func (s *Store) InsertRecording(ctx context.Context, r *Recording) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO recordings (id, call_id, turn_id, path, duration_ms, created_at) VALUES (?, ?, ?, ?, ?, ?)`,
		r.ID, r.CallID, nullStr(r.TurnID), r.Path, r.DurationMs, ms(r.CreatedAt))
	return err
}

func (s *Store) GetRecording(ctx context.Context, id string) (*Recording, error) {
	var r Recording
	var turn sql.NullString
	var created int64
	err := s.db.QueryRowContext(ctx, `SELECT id, call_id, turn_id, path, duration_ms, created_at FROM recordings WHERE id = ?`, id).
		Scan(&r.ID, &r.CallID, &turn, &r.Path, &r.DurationMs, &created)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	r.TurnID = turn.String
	r.CreatedAt = time.UnixMilli(created).UTC()
	return &r, nil
}

// PurgeBefore deletes recordings and events older than t and returns the
// recording file paths so the caller can remove them from disk. Call and
// turn rows are kept (they are small and hold the transcripts).
func (s *Store) PurgeBefore(ctx context.Context, t time.Time) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT path FROM recordings WHERE created_at < ?`, ms(t))
	if err != nil {
		return nil, err
	}
	var paths []string
	for rows.Next() {
		var p string
		if err := rows.Scan(&p); err != nil {
			rows.Close()
			return nil, err
		}
		paths = append(paths, p)
	}
	rows.Close()
	if _, err := s.db.ExecContext(ctx, `DELETE FROM recordings WHERE created_at < ?`, ms(t)); err != nil {
		return nil, err
	}
	if _, err := s.db.ExecContext(ctx, `DELETE FROM events WHERE ts < ?`, ms(t)); err != nil {
		return nil, err
	}
	if _, err := s.db.ExecContext(ctx, `DELETE FROM pair_codes WHERE expires_at < ?`, ms(t)); err != nil {
		return nil, err
	}
	return paths, nil
}
