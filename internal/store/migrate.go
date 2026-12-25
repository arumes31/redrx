package store

import (
	"context"
	"fmt"
	"strings"
)

// column describes one column of the expected schema, with the type used both
// when creating a table and when adding it to an existing table.
type column struct {
	name       string
	sqliteType string
	pgType     string
}

type table struct {
	name    string
	columns []column
	// extra holds constraints appended after the column list at CREATE time.
	extra []string
}

// schema mirrors the SQLAlchemy models the Python application declared. The
// column names are load-bearing: `urls.clicks` is the click counter and
// `urls.rotate_targets` is a JSON array, both inherited from that schema.
var schema = []table{
	{
		name: "users",
		columns: []column{
			{"id", "INTEGER NOT NULL PRIMARY KEY AUTOINCREMENT", "SERIAL PRIMARY KEY"},
			{"username", "VARCHAR(80) NOT NULL", "VARCHAR(80) NOT NULL"},
			{"email", "VARCHAR(120) NOT NULL", "VARCHAR(120) NOT NULL"},
			{"password_hash", "VARCHAR(255) NOT NULL", "VARCHAR(255) NOT NULL"},
			// api_key holds the hex SHA-256 of the key, never the key itself.
			{"api_key", "VARCHAR(64)", "VARCHAR(64)"},
			{"totp_secret", "TEXT", "TEXT"},
			{"totp_enabled", "BOOLEAN", "BOOLEAN"},
			{"created_at", "DATETIME", "TIMESTAMP"},
			// session_epoch is embedded in every session cookie; bumping it
			// revokes all of the user's existing sessions at once.
			{"session_epoch", "INTEGER", "INTEGER"},
			// totp_last_step is the last accepted TOTP time-step, so a code
			// cannot be replayed inside its validity window.
			{"totp_last_step", "BIGINT", "BIGINT"},
		},
	},
	{
		name: "urls",
		columns: []column{
			{"id", "INTEGER NOT NULL PRIMARY KEY AUTOINCREMENT", "SERIAL PRIMARY KEY"},
			{"user_id", "INTEGER", "INTEGER"},
			{"short_code", "VARCHAR(20) NOT NULL", "VARCHAR(20) NOT NULL"},
			{"long_url", "TEXT NOT NULL", "TEXT NOT NULL"},
			{"rotate_targets", "TEXT", "TEXT"},
			{"ios_target_url", "TEXT", "TEXT"},
			{"android_target_url", "TEXT", "TEXT"},
			{"password_hash", "VARCHAR(255)", "VARCHAR(255)"},
			{"qr_color", "VARCHAR(32)", "VARCHAR(32)"},
			{"qr_background", "VARCHAR(32)", "VARCHAR(32)"},
			{"preview_mode", "BOOLEAN", "BOOLEAN"},
			{"stats_enabled", "BOOLEAN", "BOOLEAN"},
			{"is_enabled", "BOOLEAN", "BOOLEAN"},
			{"is_draft", "BOOLEAN", "BOOLEAN"},
			{"clicks", "INTEGER", "INTEGER"},
			{"created_at", "DATETIME", "TIMESTAMP"},
			{"expires_at", "DATETIME", "TIMESTAMP"},
			{"start_at", "DATETIME", "TIMESTAMP"},
			{"end_at", "DATETIME", "TIMESTAMP"},
			{"last_accessed_at", "DATETIME", "TIMESTAMP"},
		},
		extra: []string{"FOREIGN KEY(user_id) REFERENCES users (id)"},
	},
	{
		name: "recovery_codes",
		columns: []column{
			{"id", "INTEGER NOT NULL PRIMARY KEY AUTOINCREMENT", "SERIAL PRIMARY KEY"},
			{"user_id", "INTEGER NOT NULL", "INTEGER NOT NULL"},
			{"code_hash", "VARCHAR(64) NOT NULL", "VARCHAR(64) NOT NULL"},
			{"created_at", "DATETIME", "TIMESTAMP"},
		},
		extra: []string{"FOREIGN KEY(user_id) REFERENCES users (id)"},
	},
	{
		name: "clicks",
		columns: []column{
			{"id", "INTEGER NOT NULL PRIMARY KEY AUTOINCREMENT", "SERIAL PRIMARY KEY"},
			{"url_id", "INTEGER NOT NULL", "INTEGER NOT NULL"},
			{"timestamp", "DATETIME", "TIMESTAMP"},
			{"ip_address", "VARCHAR(45)", "VARCHAR(45)"},
			{"country", "VARCHAR(100)", "VARCHAR(100)"},
			{"browser", "VARCHAR(50)", "VARCHAR(50)"},
			{"platform", "VARCHAR(50)", "VARCHAR(50)"},
			{"referrer", "VARCHAR(255)", "VARCHAR(255)"},
		},
		extra: []string{"FOREIGN KEY(url_id) REFERENCES urls (id)"},
	},
	{
		// revoked_sessions remembers the ids of cookies ended by an ordinary
		// logout until they would have expired anyway. Only a digest is kept.
		name: "revoked_sessions",
		columns: []column{
			{"sid_hash", "VARCHAR(64) NOT NULL PRIMARY KEY", "VARCHAR(64) PRIMARY KEY"},
			{"expires_at", "DATETIME NOT NULL", "TIMESTAMP NOT NULL"},
		},
	},
	{
		name: "used_pow_challenges",
		columns: []column{
			{"challenge_hash", "VARCHAR(64) NOT NULL PRIMARY KEY", "VARCHAR(64) PRIMARY KEY"},
			{"expires_at", "DATETIME NOT NULL", "TIMESTAMP NOT NULL"},
		},
	},
	{
		// retired_codes holds the codes of deleted links, so nobody else can claim
		// one and receive the visitors of the old link. They are not hashed: every
		// six-character code can be tried in seconds.
		name: "retired_codes",
		columns: []column{
			{"short_code", "VARCHAR(20) NOT NULL PRIMARY KEY", "VARCHAR(20) PRIMARY KEY"},
			// The owner of the deleted link, who may use the code again. NULL for
			// anonymous links and deleted accounts.
			{"user_id", "INTEGER", "INTEGER"},
		},
	},
}

// indexes reproduces the indexes the SQLAlchemy models declared. Names match so
// they are recognised as already present on an existing database.
var indexes = []struct{ name, ddl string }{
	{"ix_users_username", "CREATE UNIQUE INDEX IF NOT EXISTS ix_users_username ON users (username)"},
	{"ix_users_email", "CREATE UNIQUE INDEX IF NOT EXISTS ix_users_email ON users (email)"},
	{"ix_users_api_key", "CREATE UNIQUE INDEX IF NOT EXISTS ix_users_api_key ON users (api_key)"},
	{"ix_urls_short_code", "CREATE UNIQUE INDEX IF NOT EXISTS ix_urls_short_code ON urls (short_code)"},
	{"idx_url_user_created", "CREATE INDEX IF NOT EXISTS idx_url_user_created ON urls (user_id, created_at)"},
	{"idx_url_code_enabled", "CREATE INDEX IF NOT EXISTS idx_url_code_enabled ON urls (short_code, is_enabled)"},
	{"idx_click_url_timestamp", "CREATE INDEX IF NOT EXISTS idx_click_url_timestamp ON clicks (url_id, timestamp)"},
	// For the retention purge, which selects by age across all links.
	{"idx_click_timestamp", "CREATE INDEX IF NOT EXISTS idx_click_timestamp ON clicks (timestamp)"},
	{"idx_recovery_user_hash", "CREATE UNIQUE INDEX IF NOT EXISTS idx_recovery_user_hash ON recovery_codes (user_id, code_hash)"},
	{"idx_used_pow_expires", "CREATE INDEX IF NOT EXISTS idx_used_pow_expires ON used_pow_challenges (expires_at)"},
	{"idx_revoked_sessions_expires", "CREATE INDEX IF NOT EXISTS idx_revoked_sessions_expires ON revoked_sessions (expires_at)"},
}

// Migrate creates any missing tables, columns and indexes. It is additive only:
// an existing database keeps all of its rows, and columns that are already
// present are left untouched.
func (d *DB) Migrate(ctx context.Context) error {
	// Serialise migrating instances. The checks below are read-then-act, so two
	// replicas starting together can both see a column missing and both try to
	// add it; the loser's error propagates out of run() and exits the process,
	// flapping a rolling deploy. SQLite needs nothing here — it already allows
	// a single connection.
	if d.dialect == Postgres {
		// An arbitrary but stable key, scoped to this application.
		const migrationLockID = 0x7265647278 // "redrx"

		// A session-scoped advisory lock is released only by a pg_advisory_unlock
		// on the same connection that acquired it. Going through the pool could
		// unlock on a different connection — leaving the real lock held for the
		// life of the process and blocking the next replica's migration — so pin
		// one connection for both. It stays open for the whole migration, so the
		// lock is held throughout even though the DDL below runs on the pool.
		conn, err := d.Conn(ctx)
		if err != nil {
			return fmt.Errorf("acquire migration connection: %w", err)
		}
		defer func() { _ = conn.Close() }()

		if _, err := conn.ExecContext(ctx, "SELECT pg_advisory_lock($1)", migrationLockID); err != nil {
			return fmt.Errorf("acquire migration lock: %w", err)
		}
		defer func() {
			if _, err := conn.ExecContext(ctx, "SELECT pg_advisory_unlock($1)", migrationLockID); err != nil {
				// The lock is released when the pinned connection closes regardless.
				_ = err
			}
		}()
	}

	for _, t := range schema {
		exists, err := d.tableExists(ctx, t.name)
		if err != nil {
			return err
		}
		if !exists {
			if _, err := d.ExecContext(ctx, d.createTableDDL(t)); err != nil {
				return fmt.Errorf("create table %s: %w", t.name, err)
			}
			continue
		}
		if err := d.addMissingColumns(ctx, t); err != nil {
			return err
		}
	}

	if err := d.hashLegacyAPIKeys(ctx); err != nil {
		return err
	}

	for _, idx := range indexes {
		if _, err := d.ExecContext(ctx, idx.ddl); err != nil {
			return fmt.Errorf("create index %s: %w", idx.name, err)
		}
	}
	return nil
}

// legacyAPIKeys maps user id to each key not yet in hashed form. They are
// collected before any are updated, since SQLite allows only one connection
// and the open result set would hold it.
func (d *DB) legacyAPIKeys(ctx context.Context) (map[int64]string, error) {
	rows, err := d.Query(ctx,
		"SELECT id, api_key FROM users WHERE api_key IS NOT NULL AND LENGTH(api_key) <> ?", apiKeyHashLen)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]string{}
	for rows.Next() {
		var (
			id    int64
			plain string
		)
		if err := rows.Scan(&id, &plain); err != nil {
			return nil, err
		}
		out[id] = plain
	}
	return out, rows.Err()
}

// hashLegacyAPIKeys replaces API keys stored in clear by earlier versions with
// their SHA-256, so existing keys keep working while a database leak no longer
// exposes usable ones. A stored hash is always 64 hex characters and a legacy
// key (a UUID) never is, which makes the conversion idempotent.
func (d *DB) hashLegacyAPIKeys(ctx context.Context) error {
	if d.dialect == Postgres {
		// The column was VARCHAR(36), too narrow for a hex digest. Widening a
		// varchar is a catalog-only change, but it still takes a brief exclusive
		// lock, so it is skipped once done.
		var width *int64
		if err := d.QueryRow(ctx,
			"SELECT character_maximum_length FROM information_schema.columns "+
				"WHERE table_schema=current_schema() AND table_name='users' AND column_name='api_key'",
		).Scan(&width); err != nil {
			return fmt.Errorf("inspect users.api_key: %w", err)
		}
		if width != nil && *width < apiKeyHashLen {
			if _, err := d.ExecContext(ctx, "ALTER TABLE users ALTER COLUMN api_key TYPE VARCHAR(64)"); err != nil {
				return fmt.Errorf("widen users.api_key: %w", err)
			}
		}
	}

	legacy, err := d.legacyAPIKeys(ctx)
	if err != nil {
		return fmt.Errorf("find legacy api keys: %w", err)
	}
	for id, plain := range legacy {
		if _, err := d.Exec(ctx, "UPDATE users SET api_key = ? WHERE id = ? AND api_key = ?",
			HashAPIKey(plain), id, plain); err != nil {
			return fmt.Errorf("hash api key for user %d: %w", id, err)
		}
	}
	return nil
}

func (d *DB) createTableDDL(t table) string {
	parts := make([]string, 0, len(t.columns)+len(t.extra))
	for _, c := range t.columns {
		typ := c.sqliteType
		if d.dialect == Postgres {
			typ = c.pgType
		}
		parts = append(parts, fmt.Sprintf("%s %s", c.name, typ))
	}
	parts = append(parts, t.extra...)
	return fmt.Sprintf("CREATE TABLE IF NOT EXISTS %s (\n\t%s\n)", t.name, strings.Join(parts, ",\n\t"))
}

func (d *DB) addMissingColumns(ctx context.Context, t table) error {
	existing, err := d.columnNames(ctx, t.name)
	if err != nil {
		return err
	}
	for _, c := range t.columns {
		if _, ok := existing[c.name]; ok {
			continue
		}
		typ := c.sqliteType
		if d.dialect == Postgres {
			typ = c.pgType
		}
		// A column added to a populated table cannot carry PRIMARY KEY or a
		// NOT NULL without default, so strip those qualifiers.
		typ = stripUnaddableQualifiers(typ)
		stmt := fmt.Sprintf("ALTER TABLE %s ADD COLUMN %s %s", t.name, c.name, typ)
		if _, err := d.ExecContext(ctx, stmt); err != nil {
			// Another instance may have added it between the inspection above
			// and this statement. That is the outcome we wanted either way.
			if isDuplicateColumn(err) {
				continue
			}
			return fmt.Errorf("add column %s.%s: %w", t.name, c.name, err)
		}
	}
	return nil
}

func stripUnaddableQualifiers(typ string) string {
	for _, bad := range []string{"PRIMARY KEY", "AUTOINCREMENT", "NOT NULL", "SERIAL"} {
		typ = strings.ReplaceAll(typ, bad, "")
	}
	typ = strings.Join(strings.Fields(typ), " ")
	if typ == "" {
		typ = "TEXT"
	}
	return typ
}

func (d *DB) tableExists(ctx context.Context, name string) (bool, error) {
	var query string
	if d.dialect == SQLite {
		query = "SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name=?"
	} else {
		query = "SELECT COUNT(*) FROM information_schema.tables WHERE table_schema=current_schema() AND table_name=?"
	}
	var n int
	if err := d.QueryRow(ctx, query, name).Scan(&n); err != nil {
		return false, fmt.Errorf("check table %s: %w", name, err)
	}
	return n > 0, nil
}

func (d *DB) columnNames(ctx context.Context, table string) (map[string]struct{}, error) {
	out := map[string]struct{}{}

	if d.dialect == SQLite {
		// PRAGMA does not accept bind parameters; the table name is a package
		// constant, never user input.
		rows, err := d.QueryContext(ctx, fmt.Sprintf("PRAGMA table_info(%s)", table))
		if err != nil {
			return nil, fmt.Errorf("inspect %s: %w", table, err)
		}
		defer rows.Close()
		for rows.Next() {
			var (
				cid       int
				name, typ string
				notNull   int
				dfltValue any
				pk        int
			)
			if err := rows.Scan(&cid, &name, &typ, &notNull, &dfltValue, &pk); err != nil {
				return nil, fmt.Errorf("inspect %s: %w", table, err)
			}
			out[name] = struct{}{}
		}
		return out, rows.Err()
	}

	rows, err := d.Query(ctx,
		"SELECT column_name FROM information_schema.columns WHERE table_schema=current_schema() AND table_name=?",
		table)
	if err != nil {
		return nil, fmt.Errorf("inspect %s: %w", table, err)
	}
	defer rows.Close()
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, fmt.Errorf("inspect %s: %w", table, err)
		}
		out[name] = struct{}{}
	}
	return out, rows.Err()
}
