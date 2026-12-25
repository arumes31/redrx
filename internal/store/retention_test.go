package store

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"
)

// forEachDatabase runs test on SQLite and on the PostgreSQL that
// REDRX_TEST_POSTGRES_URL names. unique makes codes and names that no earlier run
// on that shared database has used.
func forEachDatabase(t *testing.T, test func(t *testing.T, db *DB, unique func(string) string)) {
	unique := func(name string) string {
		return name + strings.ToUpper(strconv.FormatInt(time.Now().UnixNano(), 36))
	}
	t.Run("sqlite", func(t *testing.T) { test(t, openLegacyFixture(t), unique) })
	t.Run("postgres", func(t *testing.T) { test(t, openPostgres(t), unique) })
}

func mustCreateUser(t *testing.T, db *DB, name string) *User {
	t.Helper()
	u := &User{Username: name, Email: name + "@example.com", PasswordHash: "x"}
	if err := db.CreateUser(t.Context(), u); err != nil {
		t.Fatalf("create user: %v", err)
	}
	t.Cleanup(func() { _ = db.DeleteUser(context.Background(), u.ID) })
	return u
}

func mustCreateURL(t *testing.T, db *DB, code string, owner *User, expiresAt *time.Time) *URL {
	t.Helper()
	u := &URL{ShortCode: code, LongURL: "https://example.com/" + code, ExpiresAt: expiresAt}
	if owner != nil {
		u.UserID = &owner.ID
	}
	if err := db.CreateURL(t.Context(), u); err != nil {
		t.Fatalf("create url: %v", err)
	}
	return u
}

// TestCodesOfDeletedLinksStayReserved: whoever registers the code of a deleted
// link would receive its visitors, so only the previous owner may have it back.
func TestCodesOfDeletedLinksStayReserved(t *testing.T) {
	forEachDatabase(t, func(t *testing.T, db *DB, unique func(string) string) {
		ctx := t.Context()
		owner, other := mustCreateUser(t, db, unique("owner")), mustCreateUser(t, db, unique("other"))
		const nobody = 0
		check := func(when, code string, userID int64, want bool) {
			t.Helper()
			got, err := db.ShortCodeTaken(ctx, code, userID)
			if err != nil {
				t.Fatalf("ShortCodeTaken: %v", err)
			}
			if got != want {
				t.Errorf("%s: taken for user %d = %v, want %v", when, userID, got, want)
			}
		}

		check("never used", unique("NEW"), nobody, false)

		single, bulk, anonymous := unique("ONE"), unique("BULK"), unique("ANON")
		link := mustCreateURL(t, db, single, owner, nil)
		check("in use", single, owner.ID, true)
		if err := db.DeleteURL(ctx, link.ID); err != nil {
			t.Fatalf("DeleteURL: %v", err)
		}
		link = mustCreateURL(t, db, bulk, owner, nil)
		if n, err := db.DeleteUserURLs(ctx, owner.ID, []int64{link.ID}); err != nil || n != 1 {
			t.Fatalf("DeleteUserURLs = %d, %v, want 1", n, err)
		}
		for _, code := range []string{single, bulk} {
			check("deleted", code, owner.ID, false)
			check("deleted", code, other.ID, true)
			check("deleted", code, nobody, true)
		}
		if err := db.DeleteURL(ctx, mustCreateURL(t, db, anonymous, nil, nil).ID); err != nil {
			t.Fatalf("DeleteURL: %v", err)
		}
		check("anonymous link deleted", anonymous, owner.ID, true)
		check("anonymous link deleted", anonymous, nobody, true)

		// The owner uses one code again, and then the account goes. Its id can come
		// back in databases of the Python version, so it must not open the codes.
		mustCreateURL(t, db, single, owner, nil)
		if err := db.DeleteUser(ctx, owner.ID); err != nil {
			t.Fatalf("DeleteUser: %v", err)
		}
		for _, code := range []string{single, bulk} {
			check("account deleted", code, owner.ID, true)
			check("account deleted", code, other.ID, true)
		}
	})
}

func TestPurgeExpiredURLsKeepsAllButOldAnonymousLinks(t *testing.T) {
	forEachDatabase(t, func(t *testing.T, db *DB, unique func(string) string) {
		ctx := t.Context()
		now := time.Now().UTC()
		cutoff, old, recent := now.AddDate(0, 0, -30), now.AddDate(0, 0, -31), now.AddDate(0, 0, -29)
		if _, err := db.PurgeExpiredURLs(ctx, cutoff); err != nil { // what the fixture brings along
			t.Fatalf("first purge: %v", err)
		}

		owner := mustCreateUser(t, db, unique("owner"))
		keep := []*URL{
			mustCreateURL(t, db, unique("OWNED"), owner, &old),
			mustCreateURL(t, db, unique("RECENT"), nil, &recent),
			mustCreateURL(t, db, unique("NEVER"), nil, nil),
		}
		var expired []*URL
		for range 101 { // more than one batch
			expired = append(expired, mustCreateURL(t, db, unique("X"), nil, &old))
		}
		if err := db.RecordClick(ctx, &Click{URLID: expired[0].ID}); err != nil {
			t.Fatalf("record click: %v", err)
		}

		if n, err := db.PurgeExpiredURLs(ctx, cutoff); err != nil || n != int64(len(expired)) {
			t.Errorf("PurgeExpiredURLs = %d, %v, want %d", n, err, len(expired))
		}
		for _, u := range keep {
			if _, err := db.URLByShortCode(ctx, u.ShortCode); err != nil {
				t.Errorf("%s: %v, want it kept", u.ShortCode, err)
			}
		}
		for _, u := range []*URL{expired[0], expired[100]} {
			if _, err := db.URLByShortCode(ctx, u.ShortCode); !errors.Is(err, ErrNotFound) {
				t.Errorf("%s: %v, want ErrNotFound", u.ShortCode, err)
			}
			if taken, err := db.ShortCodeTaken(ctx, u.ShortCode, 0); err != nil || !taken {
				t.Errorf("code of the purged %s: taken = %v, %v, want true", u.ShortCode, taken, err)
			}
		}
		if clicks, err := db.RecentClicks(ctx, expired[0].ID, 1); err != nil || len(clicks) != 0 {
			t.Errorf("purged link still has %d clicks (%v)", len(clicks), err)
		}
	})
}

// TestEachUserURLReadsInBatches also uses the database inside the callback, which
// deadlocks on SQLite's single connection if a query is still open.
func TestEachUserURLReadsInBatches(t *testing.T) {
	forEachDatabase(t, func(t *testing.T, db *DB, unique func(string) string) {
		owner, other := mustCreateUser(t, db, unique("owner")), mustCreateUser(t, db, unique("other"))
		mustCreateURL(t, db, unique("OTHER"), other, nil)
		var want []string
		for i := range 101 {
			u := mustCreateURL(t, db, unique(fmt.Sprintf("L%d", i)), owner, nil)
			want = append([]string{u.ShortCode}, want...)
		}

		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
		defer cancel()
		var got []string
		err := db.EachUserURL(ctx, owner.ID, func(u *URL) error {
			got = append(got, u.ShortCode)
			_, err := db.ShortCodeTaken(ctx, u.ShortCode, 0)
			return err
		})
		if err != nil {
			t.Fatalf("EachUserURL: %v", err)
		}
		if strings.Join(got, " ") != strings.Join(want, " ") {
			t.Errorf("got %d links, want the user's %d, newest first", len(got), len(want))
		}

		all := map[string]bool{}
		if err := db.EachURL(ctx, func(u *URL) error { all[u.ShortCode] = true; return nil }); err != nil {
			t.Fatalf("EachURL: %v", err)
		}
		for _, code := range want {
			if !all[code] {
				t.Fatalf("EachURL left out %s", code)
			}
		}

		stop := errors.New("stop")
		calls := 0
		if err := db.EachURL(ctx, func(*URL) error { calls++; return stop }); !errors.Is(err, stop) || calls != 1 {
			t.Errorf("EachURL = %v after %d calls, want the callback's error after 1", err, calls)
		}
	})
}
