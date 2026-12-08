package postgres

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/zyno-io/thinpost/internal/smtpreply"
)

// TestMigration054 applies migrations through 53 over an existing attempt and
// suppression, then migrates: both stay as they were (NULL smtp_text and
// expires_at), and each CHECK mirrors its Go validation exactly.
func TestMigration054(t *testing.T) {
	dsn := os.Getenv("THINPOST_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires disposable PostgreSQL")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	root, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	var random [8]byte
	if _, err = rand.Read(random[:]); err != nil {
		t.Fatal(err)
	}
	schema := "migration54_" + hex.EncodeToString(random[:])
	if _, err = root.ExecContext(ctx, "CREATE SCHEMA "+schema); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = root.ExecContext(context.Background(), "DROP SCHEMA "+schema+" CASCADE") })
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	query := u.Query()
	query.Set("search_path", schema)
	u.RawQuery = query.Encode()
	db, err := sql.Open("pgx", u.String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if migrations[53].version != 54 {
		t.Fatal("this test targets migration 54")
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = tx.ExecContext(ctx, `CREATE TABLE thinpost_schema_migrations(version integer PRIMARY KEY, checksum text NOT NULL, applied_at timestamptz NOT NULL DEFAULT now())`); err != nil {
		t.Fatal(err)
	}
	for _, item := range migrations[:53] {
		body, checksum, err := migrationBody(item)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = tx.ExecContext(ctx, string(body)); err != nil {
			t.Fatal(err)
		}
		if _, err = tx.ExecContext(ctx, `INSERT INTO thinpost_schema_migrations(version,checksum) VALUES ($1,$2)`, item.version, checksum); err != nil {
			t.Fatal(err)
		}
	}
	app, message, deliveryID := strings.Repeat("a", 32), strings.Repeat("b", 32), strings.Repeat("c", 32)
	for _, statement := range []string{
		`INSERT INTO apps(id,name) VALUES ('` + app + `','App')`,
		`INSERT INTO messages(id,app_id,object_key,enhanced_protection,state) VALUES ('` + message + `','` + app + `','source/m054',false,'prepared')`,
		`INSERT INTO deliveries(id,message_id,recipient_index,final_object_key,state) VALUES ('` + deliveryID + `','` + message + `',0,'final/m054','failed')`,
		`INSERT INTO delivery_attempts(id,delivery_id,worker_id,epoch,state,outcome,smtp_code,finished_at) VALUES ('` + strings.Repeat("d", 32) + `','` + deliveryID + `','worker',1,'completed','rejected',550,now())`,
		`INSERT INTO suppressions(id,app_id,address,address_lower,domain_lower,reason,origin) VALUES ('` + strings.Repeat("e", 32) + `','` + app + `','Old@Example.com','old@example.com','example.com','hard_bounce','recipient')`,
	} {
		if _, err = tx.ExecContext(ctx, statement); err != nil {
			t.Fatal(statement, err)
		}
	}
	if err = tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if err = Migrate(ctx, db); err != nil {
		t.Fatal(err)
	}
	var nulls int
	if err = db.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM delivery_attempts WHERE smtp_text IS NULL)+(SELECT count(*) FROM suppressions WHERE expires_at IS NULL)`).Scan(&nulls); err != nil || nulls != 2 {
		t.Fatal("existing rows keep NULL smtp_text and expires_at", nulls, err)
	}
	// The attempt CHECK accepts exactly what smtpreply.Valid accepts, with a
	// 4xx/5xx code.
	attempt := func(code any, text any) error {
		_, err := db.ExecContext(ctx, `UPDATE delivery_attempts SET smtp_code=$1,smtp_text=$2`, code, text)
		return err
	}
	for _, text := range []string{"a", "5.1.1 <user@example.com> no such user", "a b", strings.Repeat("a", 256), strings.Repeat("a", 257), "", " a", "a ", "a  b", "a\tb", "a\nb", "caf\u00e9", "a\x7fb", "b+<token>", "@", "..."} {
		want := smtpreply.Valid(text)
		if err = attempt(550, text); (err == nil) != want {
			t.Errorf("code 550 text %q: accepted=%v, Valid=%v", text, err == nil, want)
		}
		for _, code := range []any{250, 0, 399, 600, nil} {
			if err = attempt(code, text); err == nil {
				t.Errorf("code %v with text %q accepted", code, text)
			}
		}
	}
	if err = attempt(250, nil); err != nil {
		t.Fatal("an accepted attempt has no text", err)
	}
	if err = attempt(400, "x"); err != nil {
		t.Fatal(err)
	}
	if err = attempt(599, "x"); err != nil {
		t.Fatal(err)
	}
	// expires_at belongs to automatic hard bounces and lies after created_at.
	expire := func(reason, origin, expires string) error {
		_, err := db.ExecContext(ctx, `UPDATE suppressions SET reason=$1,origin=$2,expires_at=`+expires, reason, origin)
		return err
	}
	if err = expire("hard_bounce", "recipient", "now()+interval '30 days'"); err != nil {
		t.Fatal("an expiring hard bounce", err)
	}
	for _, tc := range []struct{ reason, origin, expires string }{
		{"manual", "console", "now()+interval '30 days'"},
		{"hard_bounce", "console", "now()+interval '30 days'"},
		{"spam_complaint", "recipient", "now()+interval '30 days'"},
		{"unsubscribe", "recipient", "now()+interval '30 days'"},
		{"hard_bounce", "recipient", "created_at"},
		{"hard_bounce", "recipient", "created_at-interval '1 day'"},
	} {
		if err = expire(tc.reason, tc.origin, tc.expires); err == nil {
			t.Errorf("%+v accepted", tc)
		}
	}
	if err = expire("manual", "console", "NULL"); err != nil {
		t.Fatal("a permanent entry has no expiry", err)
	}
	version, err := SchemaVersion(ctx, db)
	if err != nil || version != len(migrations) {
		t.Fatal("schema version", version, err)
	}
}
