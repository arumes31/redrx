package store

import (
	"context"
	"os"
	"testing"
	"time"
)

// openPostgres connects to the scratch database REDRX_TEST_POSTGRES_URL names.
// Row-lock behaviour cannot be reproduced on SQLite's single connection.
func openPostgres(t *testing.T) *DB {
	t.Helper()
	dsn := os.Getenv("REDRX_TEST_POSTGRES_URL")
	if dsn == "" {
		t.Skip("REDRX_TEST_POSTGRES_URL is not set")
	}
	db, err := Open(t.Context(), dsn)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := db.Migrate(t.Context()); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	return db
}

// TestDeletingALinkSurvivesAConcurrentClick guards against a click committed
// between the two deletes: the foreign key then rejects removing the link, so
// a link under traffic could not be deleted.
func TestDeletingALinkSurvivesAConcurrentClick(t *testing.T) {
	db := openPostgres(t)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()

	deletes := map[string]func(*User, *URL) error{
		"DeleteURL": func(_ *User, u *URL) error { return db.DeleteURL(ctx, u.ID) },
		"DeleteUserURLs": func(o *User, u *URL) error {
			_, err := db.DeleteUserURLs(ctx, o.ID, []int64{u.ID})
			return err
		},
		"DeleteUser": func(o *User, _ *URL) error { return db.DeleteUser(ctx, o.ID) },
	}
	for name, del := range deletes {
		t.Run(name, func(t *testing.T) {
			owner := &User{Username: name, Email: name + "@example.com", PasswordHash: "x"}
			if err := db.CreateUser(ctx, owner); err != nil {
				t.Fatalf("create user: %v", err)
			}
			t.Cleanup(func() { _ = db.DeleteUser(context.Background(), owner.ID) })
			link := &URL{ShortCode: name, LongURL: "https://example.com/", UserID: &owner.ID}
			if err := db.CreateURL(ctx, link); err != nil {
				t.Fatalf("create url: %v", err)
			}

			// A click that has been inserted but not committed yet.
			click, err := db.BeginTx(ctx, nil)
			if err != nil {
				t.Fatalf("begin click: %v", err)
			}
			defer func() { _ = click.Rollback() }()
			if _, err := click.ExecContext(ctx, "INSERT INTO clicks (url_id) VALUES ($1)", link.ID); err != nil {
				t.Fatalf("insert click: %v", err)
			}

			done := make(chan error, 1)
			go func() { done <- del(owner, link) }()

			// Commit it once the delete is waiting on the click's row lock.
			for waiting := false; !waiting; {
				if err := db.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_stat_activity
					WHERE datname = current_database() AND wait_event_type = 'Lock')`).Scan(&waiting); err != nil {
					t.Fatalf("wait for the delete to block: %v", err)
				}
			}
			if err := click.Commit(); err != nil {
				t.Fatalf("commit click: %v", err)
			}
			if err := <-done; err != nil {
				t.Errorf("delete failed: %v", err)
			}
		})
	}
}
