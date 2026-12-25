package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
)

const urlColumns = `id, user_id, short_code, long_url, COALESCE(rotate_targets, ''),
	COALESCE(ios_target_url, ''), COALESCE(android_target_url, ''), COALESCE(password_hash, ''),
	preview_mode, stats_enabled, is_enabled, is_draft, COALESCE(clicks, 0),
	COALESCE(qr_color, ''), COALESCE(qr_background, ''),
	created_at, expires_at, start_at, end_at, last_accessed_at`

func scanURL(row interface{ Scan(...any) error }) (*URL, error) {
	var (
		u                              URL
		userID                         sql.NullInt64
		rotateRaw                      string
		preview, stats, enabled, draft nullBool
		createdAt, expiresAt           NullTime
		startAt, endAt, lastAccessedAt NullTime
	)
	err := row.Scan(
		&u.ID, &userID, &u.ShortCode, &u.LongURL, &rotateRaw,
		&u.IOSTargetURL, &u.AndroidTargetURL, &u.PasswordHash,
		&preview, &stats, &enabled, &draft, &u.ClicksCount,
		&u.QRColor, &u.QRBackground,
		&createdAt, &expiresAt, &startAt, &endAt, &lastAccessedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}

	if userID.Valid {
		id := userID.Int64
		u.UserID = &id
	}
	u.RotateTargets = decodeRotateTargets(rotateRaw)
	// The Python models defaulted these to true; NULL rows predate the columns.
	u.PreviewMode = preview.orDefault(true)
	u.StatsEnabled = stats.orDefault(true)
	u.IsEnabled = enabled.orDefault(true)
	u.IsDraft = draft.orDefault(false)
	u.CreatedAt = createdAt.Time
	u.ExpiresAt = expiresAt.Ptr()
	u.StartAt = startAt.Ptr()
	u.EndAt = endAt.Ptr()
	u.LastAccessedAt = lastAccessedAt.Ptr()
	return &u, nil
}

func (d *DB) URLByShortCode(ctx context.Context, code string) (*URL, error) {
	// A NUL byte cannot occur in a stored code — short codes are alphanumerics —
	// and Postgres rejects it in a text parameter outright, turning what should
	// be a plain miss into a query error and a 500. Every lookup path funnels
	// through here, so guarding once covers the redirect, stats, QR and API
	// handlers. Treat it as simply not found.
	if strings.IndexByte(code, 0) >= 0 {
		return nil, ErrNotFound
	}
	return scanURL(d.QueryRow(ctx, "SELECT "+urlColumns+" FROM urls WHERE short_code = ?", code))
}

// ShortCodeTaken reports whether userID cannot have code, because a link uses it
// or someone else's deleted link did. A userID of 0 stands for no account.
func (d *DB) ShortCodeTaken(ctx context.Context, code string, userID int64) (bool, error) {
	return d.exists(ctx, `SELECT (SELECT COUNT(*) FROM urls WHERE short_code = ?) +
		(SELECT COUNT(*) FROM retired_codes WHERE short_code = ? AND (user_id IS NULL OR user_id <> ?))`,
		code, code, userID)
}

func (d *DB) CreateURL(ctx context.Context, u *URL) error {
	createdAt := NewTime(d.dialect, now())
	u.CreatedAt = createdAt.Time

	const q = `INSERT INTO urls (
		user_id, short_code, long_url, rotate_targets, ios_target_url, android_target_url,
		password_hash, preview_mode, stats_enabled, is_enabled, is_draft, clicks,
		qr_color, qr_background,
		created_at, expires_at, start_at, end_at, last_accessed_at
	) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`

	id, err := d.insertReturningID(ctx, q, "urls",
		nullInt64(u.UserID), u.ShortCode, u.LongURL, encodeRotateTargets(u.RotateTargets),
		nullString(u.IOSTargetURL), nullString(u.AndroidTargetURL), nullString(u.PasswordHash),
		u.PreviewMode, u.StatsEnabled, u.IsEnabled, u.IsDraft, u.ClicksCount,
		nullString(u.QRColor), nullString(u.QRBackground),
		createdAt, NewNullTime(d.dialect, u.ExpiresAt), NewNullTime(d.dialect, u.StartAt),
		NewNullTime(d.dialect, u.EndAt), NewNullTime(d.dialect, u.LastAccessedAt),
	)
	if err != nil {
		return fmt.Errorf("create url: %w", err)
	}
	u.ID = id
	return nil
}

// UpdateURL persists the fields the edit form can change.
//
// is_enabled is deliberately absent: no edit-form field sets it, so writing it
// back would carry whatever value was read when the form was opened and undo a
// toggle made from the dashboard in the meantime.
func (d *DB) UpdateURL(ctx context.Context, u *URL) error {
	const q = `UPDATE urls SET
		long_url = ?, ios_target_url = ?, android_target_url = ?, rotate_targets = ?,
		preview_mode = ?, stats_enabled = ?, expires_at = ?, start_at = ?, end_at = ?, is_draft = ?
		WHERE id = ?`
	_, err := d.Exec(ctx, q,
		u.LongURL, nullString(u.IOSTargetURL), nullString(u.AndroidTargetURL),
		encodeRotateTargets(u.RotateTargets),
		u.PreviewMode, u.StatsEnabled,
		NewNullTime(d.dialect, u.ExpiresAt), NewNullTime(d.dialect, u.StartAt),
		NewNullTime(d.dialect, u.EndAt), u.IsDraft, u.ID)
	return err
}

// PublishURL makes a saved draft eligible for normal schedule-aware routing.
func (d *DB) PublishURL(ctx context.Context, id int64) error {
	_, err := d.Exec(ctx, "UPDATE urls SET is_draft = ?, is_enabled = ? WHERE id = ?", false, true, id)
	return err
}

func (d *DB) TouchLastAccessed(ctx context.Context, id int64, at time.Time) error {
	_, err := d.Exec(ctx, "UPDATE urls SET last_accessed_at = ? WHERE id = ?",
		NewTime(d.dialect, at), id)
	return err
}

// DeleteURL removes a link and its click history in one transaction, so an
// interruption between the two statements cannot leave the link live with its
// history gone — which is the opposite of what every caller intends.
func (d *DB) DeleteURL(ctx context.Context, id int64) error {
	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	if _, err := d.deleteURLs(ctx, tx, "id = ?", id); err != nil {
		return err
	}
	return tx.Commit()
}

// deleteURLs deletes the links matching cond with their clicks, retires their
// codes and returns how many links it deleted.
func (d *DB) deleteURLs(ctx context.Context, tx *sql.Tx, cond string, args ...any) (int64, error) {
	// Recording a click needs a share lock on its link, so with the links locked
	// no click can appear between the last two steps, where the foreign key would
	// reject deleting the link. SQLite needs no lock: it has a single connection.
	if d.dialect == Postgres {
		if _, err := tx.ExecContext(ctx,
			d.rebind("SELECT id FROM urls WHERE "+cond+" ORDER BY id FOR UPDATE"), args...); err != nil {
			return 0, fmt.Errorf("lock urls: %w", err)
		}
	}
	if _, err := tx.ExecContext(ctx, d.rebind(
		"INSERT INTO retired_codes (short_code, user_id) SELECT short_code, user_id FROM urls WHERE "+cond+
			" ON CONFLICT (short_code) DO NOTHING"), args...); err != nil {
		return 0, fmt.Errorf("retire codes: %w", err)
	}
	// The clicks go first; SQLite files created by SQLAlchemy have no ON DELETE
	// CASCADE on this foreign key.
	if _, err := tx.ExecContext(ctx, d.rebind(
		"DELETE FROM clicks WHERE url_id IN (SELECT id FROM urls WHERE "+cond+")"), args...); err != nil {
		return 0, fmt.Errorf("delete clicks: %w", err)
	}
	res, err := tx.ExecContext(ctx, d.rebind("DELETE FROM urls WHERE "+cond), args...)
	if err != nil {
		return 0, fmt.Errorf("delete urls: %w", err)
	}
	return res.RowsAffected()
}

// PurgeExpiredURLs deletes anonymous links that expired before cutoff and
// reports how many. Links of an account stay: their owner can still extend or
// delete them. It works in batches for the reason purgeClicks does.
func (d *DB) PurgeExpiredURLs(ctx context.Context, cutoff time.Time) (int64, error) {
	const cond = "user_id IS NULL AND expires_at < ?"
	at := NewTime(d.dialect, cutoff)
	var total int64
	for {
		ids, err := d.queryIDs(ctx, "SELECT id FROM urls WHERE "+cond+" ORDER BY id LIMIT 100", at)
		if err != nil || len(ids) == 0 {
			return total, err
		}
		placeholders, args := idList(ids)
		// First and separately, because a link can have any number of clicks.
		if _, err := d.purgeClicks(ctx, "url_id IN ("+placeholders+")", args...); err != nil {
			return total, err
		}
		n, err := d.purgeURLs(ctx, "id IN ("+placeholders+") AND "+cond, append(args, at)...)
		total += n
		if err != nil {
			return total, err
		}
	}
}

func (d *DB) purgeURLs(ctx context.Context, cond string, args ...any) (int64, error) {
	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()

	n, err := d.deleteURLs(ctx, tx, cond, args...)
	if err != nil {
		return 0, err
	}
	return n, tx.Commit()
}

// SetURLEnabledToggle flips is_enabled in a single statement and reports the new
// value. Read-modify-write across two requests loses updates: two toggles racing
// both read the old value and both write the same new one, so the link ends up
// in the state one click should have produced, and the JSON response describes a
// state the row may not be in.
func (d *DB) SetURLEnabledToggle(ctx context.Context, id int64) (bool, error) {
	if d.dialect == Postgres {
		// RETURNING reads back the value this UPDATE wrote, in the same
		// statement, so an interleaving toggle cannot slip between the write and
		// the read.
		var enabled nullBool
		if err := d.QueryRow(ctx,
			"UPDATE urls SET is_enabled = NOT COALESCE(is_enabled, ?) WHERE id = ? RETURNING is_enabled",
			true, id).Scan(&enabled); err != nil {
			return false, err
		}
		return enabled.orDefault(true), nil
	}

	// SQLite has no NOT operator for its integer booleans in this position, so
	// the flip and the read-back go in one transaction — otherwise two toggles
	// racing could each read the other's value and report a state this call did
	// not produce.
	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback() }()

	if _, err := tx.ExecContext(ctx,
		d.rebind("UPDATE urls SET is_enabled = CASE WHEN COALESCE(is_enabled, ?) THEN 0 ELSE 1 END WHERE id = ?"),
		true, id); err != nil {
		return false, err
	}
	var enabled nullBool
	if err := tx.QueryRowContext(ctx,
		d.rebind("SELECT is_enabled FROM urls WHERE id = ?"), id).Scan(&enabled); err != nil {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	return enabled.orDefault(true), nil
}

// deleteBatchSize caps how many ids go into one IN clause, so a large
// multi-select stays within the driver's bind-parameter ceiling (SQLite is a
// few hundred to ~32k depending on the build; Postgres is 65535). Each id costs
// one parameter and the query adds one for user_id, so 500 is safe everywhere.
const deleteBatchSize = 500

// idList returns the placeholders and arguments of an IN clause.
func idList(ids []int64) (placeholders string, args []any) {
	for _, id := range ids {
		args = append(args, id)
	}
	return strings.TrimSuffix(strings.Repeat("?,", len(ids)), ","), args
}

// DeleteUserURLs removes the given links, ignoring any not owned by the user.
// It returns the number of links actually deleted. Everything runs in one
// transaction, matching DeleteURL, so an interruption cannot leave a link's
// click history deleted while the link itself survives.
func (d *DB) DeleteUserURLs(ctx context.Context, userID int64, ids []int64) (int64, error) {
	if len(ids) == 0 {
		return 0, nil
	}

	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()

	var deleted int64
	for chunk := range slices.Chunk(ids, deleteBatchSize) {
		placeholders, args := idList(chunk)
		n, err := d.deleteURLs(ctx, tx, "id IN ("+placeholders+") AND user_id = ?", append(args, userID)...)
		if err != nil {
			return 0, err
		}
		deleted += n
	}

	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return deleted, nil
}

// UserURLs returns one page of a user's links, newest first.
func (d *DB) UserURLs(ctx context.Context, userID int64, limit, offset int) ([]*URL, error) {
	rows, err := d.Query(ctx, "SELECT "+urlColumns+
		" FROM urls WHERE user_id = ? ORDER BY created_at DESC, id DESC LIMIT ? OFFSET ?",
		userID, limit, offset)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return collectURLs(rows)
}

// EachUserURL calls fn for every link of a user, newest first, for CSV export.
func (d *DB) EachUserURL(ctx context.Context, userID int64, fn func(*URL) error) error {
	return d.eachURL(ctx, fn, "SELECT id FROM urls WHERE user_id = ? ORDER BY created_at DESC, id DESC", userID)
}

func collectURLs(rows *sql.Rows) ([]*URL, error) {
	var out []*URL
	for rows.Next() {
		u, err := scanURL(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

// DashboardStats is the summary shown above the link table.
type DashboardStats struct {
	TotalLinks   int64
	TotalClicks  int64
	ActiveLinks  int64
	TopPerformer *URL
}

func (d *DB) DashboardStats(ctx context.Context, userID int64) (*DashboardStats, error) {
	var s DashboardStats

	if err := d.QueryRow(ctx,
		"SELECT COUNT(*), COALESCE(SUM(clicks), 0) FROM urls WHERE user_id = ?", userID,
	).Scan(&s.TotalLinks, &s.TotalClicks); err != nil {
		return nil, err
	}

	// Mirror URL.IsActive(), not just the enable flag, so the count matches the
	// rows the table below renders as active: an enabled link that has expired or
	// not yet started is inactive. COALESCE keeps a NULL is_enabled reading as
	// true, as scanURL does — Migrate adds the column with no default, so every
	// pre-existing row is NULL, and `NULL = TRUE` is unknown.
	nowT := NewTime(d.dialect, now())
	if err := d.QueryRow(ctx,
		`SELECT COUNT(*) FROM urls
		 WHERE user_id = ?
		   AND COALESCE(is_enabled, ?) = ?
		   AND COALESCE(is_draft, ?) = ?
		   AND (start_at IS NULL OR start_at <= ?)
		   AND (end_at IS NULL OR end_at >= ?)
		   AND (expires_at IS NULL OR expires_at >= ?)`,
		userID, true, true, false, false, nowT, nowT, nowT,
	).Scan(&s.ActiveLinks); err != nil {
		return nil, err
	}

	top, err := scanURL(d.QueryRow(ctx, "SELECT "+urlColumns+
		" FROM urls WHERE user_id = ? ORDER BY clicks DESC, id ASC LIMIT 1", userID))
	if err != nil && !errors.Is(err, ErrNotFound) {
		return nil, err
	}
	if err == nil {
		s.TopPerformer = top
	}
	return &s, nil
}

// EachURL calls fn for every link, for the phishing sweep.
func (d *DB) EachURL(ctx context.Context, fn func(*URL) error) error {
	return d.eachURL(ctx, fn, "SELECT id FROM urls ORDER BY created_at DESC, id DESC")
}

// eachURL calls fn for every link idQuery selects. A link with all its rotation
// targets can take 200 KB, so only the ids are read at once and the links in
// small batches. No query is open while fn runs: on SQLite's single connection
// it would block every other request while fn waits for a slow client, and
// deadlock an fn that uses the database.
func (d *DB) eachURL(ctx context.Context, fn func(*URL) error, idQuery string, args ...any) error {
	ids, err := d.queryIDs(ctx, idQuery, args...)
	if err != nil {
		return err
	}
	for chunk := range slices.Chunk(ids, 100) {
		urls, err := d.urlsByID(ctx, chunk)
		if err != nil {
			return err
		}
		for _, u := range urls {
			if err := fn(u); err != nil {
				return err
			}
		}
	}
	return nil
}

func (d *DB) queryIDs(ctx context.Context, query string, args ...any) ([]int64, error) {
	rows, err := d.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

func (d *DB) urlsByID(ctx context.Context, ids []int64) ([]*URL, error) {
	placeholders, args := idList(ids)
	rows, err := d.Query(ctx, "SELECT "+urlColumns+" FROM urls WHERE id IN ("+placeholders+
		") ORDER BY created_at DESC, id DESC", args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return collectURLs(rows)
}

func nullInt64(v *int64) any {
	if v == nil {
		return nil
	}
	return *v
}

func nullString(v string) any {
	if v == "" {
		return nil
	}
	return v
}
