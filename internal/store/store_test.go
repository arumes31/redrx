package store

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestIsUniqueViolationOnDuplicateShortCode pins the driver-specific error
// shape that the API's 409 response depends on. If a driver upgrade changes it,
// duplicate custom codes would start returning 500 instead, and only this test
// would notice.
func TestIsUniqueViolationOnDuplicateShortCode(t *testing.T) {
	ctx := context.Background()
	db := openLegacyFixture(t)

	if err := db.CreateURL(ctx, &URL{ShortCode: "DUPE01", LongURL: "https://a.example.com/"}); err != nil {
		t.Fatalf("first insert: %v", err)
	}

	err := db.CreateURL(ctx, &URL{ShortCode: "DUPE01", LongURL: "https://b.example.com/"})
	if err == nil {
		t.Fatal("second insert with the same short code succeeded; the unique index is missing")
	}
	if !IsUniqueViolation(err) {
		t.Errorf("IsUniqueViolation(%v) = false, want true", err)
	}
}

func TestIsUniqueViolationIgnoresOtherErrors(t *testing.T) {
	if IsUniqueViolation(nil) {
		t.Error("nil reported as a unique violation")
	}
	if IsUniqueViolation(errors.New("connection refused")) {
		t.Error("an unrelated error reported as a unique violation")
	}

	ctx := context.Background()
	db := openLegacyFixture(t)
	// A foreign-key failure is a constraint error, but not a unique one.
	err := db.RecordClick(ctx, &Click{URLID: 999999, Country: "France"})
	if err != nil && IsUniqueViolation(err) {
		t.Errorf("foreign-key failure %v reported as a unique violation", err)
	}
}

// TestNaiveUTCRelabelsRatherThanConverts guards the assumption that a driver
// handing back a zoned timestamp has labelled a stored naive-UTC value with the
// local zone. Converting the instant would shift every reading by the offset.
func TestNaiveUTCRelabelsRatherThanConverts(t *testing.T) {
	berlin := time.FixedZone("CEST", 2*60*60)
	got := naiveUTC(time.Date(2026, 5, 4, 12, 30, 45, 123456000, berlin))

	want := time.Date(2026, 5, 4, 12, 30, 45, 123456000, time.UTC)
	if !got.Equal(want) {
		t.Errorf("naiveUTC = %v, want %v (wall clock preserved, zone relabelled)", got, want)
	}
	if got.Location() != time.UTC {
		t.Errorf("naiveUTC returned location %v, want UTC", got.Location())
	}

	// Values already in UTC, or in a zero-offset zone, must pass through.
	utc := time.Date(2026, 5, 4, 12, 30, 45, 0, time.UTC)
	if !naiveUTC(utc).Equal(utc) {
		t.Error("a UTC value was altered")
	}
	zeroOffset := time.Date(2026, 5, 4, 12, 30, 45, 0, time.FixedZone("GMT", 0))
	if !naiveUTC(zeroOffset).Equal(utc) {
		t.Error("a zero-offset value was altered")
	}
}

// TestURLByShortCodeRejectsNulByte guards against a NUL in the path segment
// reaching the query. Postgres rejects NUL in text, turning a plain miss into a
// query error and a 500; SQLite would match nothing. Both must read as
// not-found, since a stored code can never contain one.
func TestURLByShortCodeRejectsNulByte(t *testing.T) {
	ctx := context.Background()
	db := openLegacyFixture(t)

	for _, code := range []string{"\x00", "AB\x00CD", "ABC123\x00"} {
		_, err := db.URLByShortCode(ctx, code)
		if !errors.Is(err, ErrNotFound) {
			t.Errorf("URLByShortCode(%q) = %v, want ErrNotFound", code, err)
		}
	}
}

func TestUnsupportedDatabaseURLErrorHidesPassword(t *testing.T) {
	_, _, _, err := parseURL("mysql://redrx:hunter2@db/redrx")
	if err == nil {
		t.Fatal("an unsupported scheme was accepted")
	}
	if strings.Contains(err.Error(), "hunter2") {
		t.Errorf("error repeats the password: %v", err)
	}
}

// TestSQLiteSettingsSurviveReconnect guards the per-connection settings. The
// driver discards a connection whose query was interrupted, which a visitor
// disconnecting mid-request is enough to cause, and the pool then opens a new
// one: that connection must enforce foreign keys and wait for locks as well.
func TestSQLiteSettingsSurviveReconnect(t *testing.T) {
	db := openLegacyFixture(t)

	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	// Never finishes on its own, so only the interrupt can end it.
	var n int64
	if err := db.QueryRow(ctx,
		"WITH RECURSIVE c(x) AS (SELECT 1 UNION ALL SELECT x + 1 FROM c) SELECT COUNT(*) FROM c").Scan(&n); err == nil {
		t.Fatal("the endless query returned a result")
	}

	for pragma, want := range map[string]string{
		"foreign_keys": "1",
		"busy_timeout": "5000",
		"journal_mode": "wal",
	} {
		var got string
		if err := db.QueryRow(t.Context(), "PRAGMA "+pragma).Scan(&got); err != nil {
			t.Fatalf("read %s: %v", pragma, err)
		}
		if got != want {
			t.Errorf("%s = %s after a reconnect, want %s", pragma, got, want)
		}
	}
}

func TestSQLiteSettingsWinOverTheURL(t *testing.T) {
	path := filepath.ToSlash(filepath.Join(t.TempDir(), "redrx.db"))
	db, err := Open(t.Context(), "sqlite:///"+path+"?_fk=0&_foreign_keys=0&_timeout=0&_busy_timeout=0")
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer db.Close()
	for pragma, want := range map[string]string{"foreign_keys": "1", "busy_timeout": "5000", "journal_mode": "wal"} {
		var got string
		if err := db.QueryRow(t.Context(), "PRAGMA "+pragma).Scan(&got); err != nil {
			t.Fatalf("read %s: %v", pragma, err)
		}
		if got != want {
			t.Errorf("%s = %s, want %s", pragma, got, want)
		}
	}
}
