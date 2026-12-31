package postgres

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib"
	"github.com/zyno-io/thinpost/internal/delivery"
)

// Automatic hard-bounce suppression (S5): the insert rule, its precedence over
// existing entries, and everything that must not trigger it.
func TestAutomaticHardBounceSuppressionPostgres(t *testing.T) {
	dsn := os.Getenv("THINPOST_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires disposable PostgreSQL")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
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
	schema := "autobounce_" + hex.EncodeToString(random[:])
	if _, err = root.ExecContext(ctx, "CREATE SCHEMA "+schema); err != nil {
		t.Fatal(err)
	}
	defer func() { _, _ = root.ExecContext(context.Background(), "DROP SCHEMA "+schema+" CASCADE") }()
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	q.Set("search_path", schema)
	u.RawQuery = q.Encode()
	owner, err := sql.Open("pgx", u.String())
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Close()
	if err = Migrate(ctx, owner); err != nil {
		t.Fatal(err)
	}
	const generation = "00000000000000000000000000000eee"
	const journalID = "0123456789abcdef0123456789abcdef"
	counter := 0
	id := func() string { counter++; return fmt.Sprintf("%032x", counter+5000) }
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := owner.ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	app, other := id(), id()
	exec(`UPDATE runtime_gate SET generation=$1,mode='open' WHERE singleton`, generation)
	exec(`INSERT INTO apps(id,name) VALUES ($1,'One'),($2,'Other')`, app, other)
	db, cleanup := restrictedRuntimeForTest(t, ctx, owner, u.String())
	defer cleanup()
	repo := &Repository{DB: db, Generation: generation}

	// send creates a message in appID with one in-flight, start-authorized
	// delivery to address (no recipient row when address is empty).
	type sent struct{ message, delivery, attempt string }
	send := func(appID, address string) sent {
		s := sent{id(), id(), id()}
		exec(`INSERT INTO messages(id,app_id,object_key,enhanced_protection,state) VALUES ($1,$2,$3,false,'prepared')`, s.message, appID, "source-"+s.message)
		exec(`INSERT INTO deliveries(id,message_id,recipient_index,final_object_key,state,current_attempt_id) VALUES ($1,$2,0,$3,'in_flight',$4)`, s.delivery, s.message, "signed-"+s.delivery, s.attempt)
		if address != "" {
			lower, domain, rev, _ := recipientKeys(address)
			exec(`INSERT INTO message_recipients(message_id,app_id,recipient_index,address,address_lower,domain_lower,domain_rev,kind) VALUES ($1,$2,0,$3,$4,$5,$6,'to')`, s.message, appID, address, lower, domain, rev)
		}
		exec(`INSERT INTO delivery_attempts(id,delivery_id,worker_id,epoch,start_authorized,start_descriptor_hash,start_session_id,start_journal_id) VALUES ($1,$2,'worker',1,true,decode(repeat('ab',32),'hex'),'0123456789abcdef0123456789abcdef',$3)`, s.attempt, s.delivery, journalID)
		return s
	}
	result := func(s sent, outcome string, code int, stage, enhanced string) delivery.Result {
		return delivery.Result{AttemptID: s.attempt, DeliveryID: s.delivery, WorkerID: "worker", JournalID: journalID, Epoch: 1, Outcome: outcome, SMTPCode: code, SMTPStage: stage, SMTPEnhanced: enhanced}
	}
	type entry struct{ reason, origin, source, address, id string }
	lookup := func(appID, lower string) (entry, bool) {
		var e entry
		var source sql.NullString
		err := owner.QueryRow(`SELECT reason,origin,source_message_id,address,id FROM suppressions WHERE app_id=$1 AND address_lower=$2`, appID, lower).Scan(&e.reason, &e.origin, &source, &e.address, &e.id)
		if err == sql.ErrNoRows {
			return e, false
		}
		if err != nil {
			t.Fatal(err)
		}
		e.source = source.String
		return e, true
	}
	// expiry returns the entry's remaining life, or ok false when it never expires.
	expiry := func(appID, lower string) (remaining time.Duration, ok bool) {
		t.Helper()
		var seconds sql.NullFloat64
		if err := owner.QueryRow(`SELECT extract(epoch FROM expires_at-clock_timestamp()) FROM suppressions WHERE app_id=$1 AND address_lower=$2`, appID, lower).Scan(&seconds); err != nil {
			t.Fatal(err)
		}
		return time.Duration(seconds.Float64 * float64(time.Second)), seconds.Valid
	}
	nearThirtyDays := func(d time.Duration) bool { return d > 30*24*time.Hour-time.Hour && d <= 30*24*time.Hour }
	var state string
	deliveryState := func(s sent) string {
		t.Helper()
		if err := owner.QueryRow(`SELECT state FROM deliveries WHERE id=$1`, s.delivery).Scan(&state); err != nil {
			t.Fatal(err)
		}
		return state
	}

	t.Run("RCPT 5.1.1, 5.1.3 and 5.1.10 suppress permanently", func(t *testing.T) {
		for i, enhanced := range []string{"5.1.1", "5.1.10", "5.1.3"} {
			address := fmt.Sprintf("Gone%d@Example.COM", i)
			s := send(app, address)
			committed, err := repo.CommitDeliveryResultIdentified(ctx, result(s, "rejected", 550, "RCPT", enhanced))
			if err != nil || committed.Replayed {
				t.Fatal(enhanced, committed, err)
			}
			got, ok := lookup(app, strings.ToLower(address))
			if !ok || got.reason != "hard_bounce" || got.origin != "recipient" || got.source != s.message || got.address != address {
				t.Fatalf("%s: %+v %v", enhanced, got, ok)
			}
			if deliveryState(s) != "failed" {
				t.Fatal("delivery state", state)
			}
			if _, expires := expiry(app, strings.ToLower(address)); expires {
				t.Fatal(enhanced, "entry expires")
			}
			var stage, recorded sql.NullString
			if err = owner.QueryRow(`SELECT smtp_stage,smtp_enhanced FROM delivery_attempts WHERE id=$1`, s.attempt).Scan(&stage, &recorded); err != nil || stage.String != "RCPT" || recorded.String != enhanced {
				t.Fatal("attempt columns", stage, recorded, err)
			}
			// The suppression is per app.
			if _, ok = lookup(other, strings.ToLower(address)); ok {
				t.Fatal("suppression leaked to another app")
			}
		}
	})

	t.Run("non triggers", func(t *testing.T) {
		for _, tc := range []struct {
			name     string
			outcome  string
			code     int
			stage    string
			enhanced string
			state    string
		}{
			{"MAIL stage", "rejected", 550, "MAIL", "5.1.1", "failed"},
			{"DATA stage", "rejected", 550, "DATA", "5.1.1", "failed"},
			{"no stage", "rejected", 550, "", "5.1.1", "failed"},
			{"bare 550 without text", "rejected", 550, "RCPT", "", "failed"},
			{"other enhanced code", "rejected", 550, "RCPT", "5.5.0", "failed"},
			{"5.1.0 generic", "rejected", 550, "RCPT", "5.1.0", "failed"},
			{"5.1.2 bad domain", "rejected", 550, "RCPT", "5.1.2", "failed"},
			{"5.1.4", "rejected", 550, "RCPT", "5.1.4", "failed"},
			{"5.1.7 sender", "rejected", 550, "RCPT", "5.1.7", "failed"},
			{"5.1.8 sender", "rejected", 550, "RCPT", "5.1.8", "failed"},
			{"5.1.11", "rejected", 550, "RCPT", "5.1.11", "failed"},
			{"5.2.2 mailbox full", "rejected", 552, "RCPT", "5.2.2", "failed"},
			{"5.4.1 without text", "rejected", 550, "RCPT", "5.4.1", "failed"},
			{"5.7.1 at RCPT", "rejected", 550, "RCPT", "5.7.1", "failed"},
			{"bare 551", "rejected", 551, "RCPT", "", "failed"},
			{"bare 553", "rejected", 553, "RCPT", "", "failed"},
			{"bare 554", "rejected", 554, "RCPT", "", "failed"},
			{"bare 550 at MAIL", "rejected", 550, "MAIL", "", "failed"},
			{"bare 550 at DATA", "rejected", 550, "DATA", "", "failed"},
			{"4xx with 5.1.1", "rejected", 450, "RCPT", "5.1.1", "queued"},
			{"route rejected", "route_rejected", 550, "RCPT", "5.1.1", "queued"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				address := fmt.Sprintf("nt%d@example.net", counter)
				s := send(app, address)
				if err := repo.CommitDeliveryResult(ctx, result(s, tc.outcome, tc.code, tc.stage, tc.enhanced)); err != nil {
					t.Fatal(err)
				}
				if got, ok := lookup(app, address); ok {
					t.Fatalf("suppressed: %+v", got)
				}
				if deliveryState(s) != tc.state {
					t.Fatal("state", state)
				}
			})
		}
		t.Run("accepted", func(t *testing.T) {
			s := send(app, "fine@example.net")
			if err := repo.CommitDeliveryResult(ctx, result(s, "accepted", 250, "RCPT", "5.1.1")); err != nil {
				t.Fatal(err)
			}
			if _, ok := lookup(app, "fine@example.net"); ok {
				t.Fatal("accepted delivery suppressed")
			}
			var stage sql.NullString
			if err := owner.QueryRow(`SELECT smtp_stage FROM delivery_attempts WHERE id=$1`, s.attempt).Scan(&stage); err != nil || stage.Valid {
				t.Fatal("stage recorded for a 2xx result", stage, err)
			}
		})
		t.Run("null_mx and domain_not_found", func(t *testing.T) {
			for _, outcome := range []string{delivery.OutcomeNullMX, delivery.OutcomeDomainNotFound} {
				s := send(app, outcome+"@example.net")
				r := result(s, outcome, 0, "RCPT", "5.1.1")
				r.JournalID = ""
				exec(`UPDATE delivery_attempts SET start_authorized=false,start_descriptor_hash=NULL,start_session_id=NULL,start_journal_id=NULL WHERE id=$1`, s.attempt)
				if err := repo.CommitDeliveryResult(ctx, r); err != nil {
					t.Fatal(err)
				}
				if _, ok := lookup(app, outcome+"@example.net"); ok {
					t.Fatal(outcome, "suppressed")
				}
			}
		})
		t.Run("message without recipient rows", func(t *testing.T) {
			s := send(app, "")
			if err := repo.CommitDeliveryResult(ctx, result(s, "rejected", 550, "RCPT", "5.1.1")); err != nil {
				t.Fatal(err)
			}
			if deliveryState(s) != "failed" {
				t.Fatal("state", state)
			}
		})
	})

	t.Run("expiring tier suppresses for 30 days", func(t *testing.T) {
		for i, tc := range []struct {
			enhanced, text string
		}{{"5.2.1", ""}, {"5.1.6", ""}, {"", "No such user here"}, {"5.2.1", "mailbox disabled"}, {"5.4.1", "Recipient address rejected: Access denied."}} {
			address := fmt.Sprintf("Soft%d@Example.COM", i)
			s := send(app, address)
			r := result(s, "rejected", 550, "RCPT", tc.enhanced)
			r.SMTPText = tc.text
			if err := repo.CommitDeliveryResult(ctx, r); err != nil {
				t.Fatal(tc, err)
			}
			got, ok := lookup(app, strings.ToLower(address))
			if !ok || got.reason != "hard_bounce" || got.origin != "recipient" || got.source != s.message {
				t.Fatalf("%+v: %+v %v", tc, got, ok)
			}
			if remaining, expires := expiry(app, strings.ToLower(address)); !expires || !nearThirtyDays(remaining) {
				t.Fatalf("%+v: expires in %v (%v)", tc, remaining, expires)
			}
		}
	})

	t.Run("bare 550 policy text does not suppress", func(t *testing.T) {
		for i, text := range []string{"Sender verify failed", "Relay not permitted", "Blocked by policy", "Listed in a blocklist", "5.7.1 spam", "Rate limited", "SPF check failed"} {
			address := fmt.Sprintf("policy%d@example.net", i)
			s := send(app, address)
			r := result(s, "rejected", 550, "RCPT", "")
			r.SMTPText = text
			if err := repo.CommitDeliveryResult(ctx, r); err != nil {
				t.Fatal(err)
			}
			if got, ok := lookup(app, address); ok {
				t.Fatalf("%q suppressed: %+v", text, got)
			}
		}
	})

	t.Run("reply text is stored after control-side cleanup", func(t *testing.T) {
		stored := func(s sent) (text sql.NullString) {
			t.Helper()
			if err := owner.QueryRow(`SELECT smtp_text FROM delivery_attempts WHERE id=$1`, s.attempt).Scan(&text); err != nil {
				t.Fatal(err)
			}
			return text
		}
		s := send(app, "text1@example.net")
		r := result(s, "rejected", 450, "RCPT", "")
		r.SMTPText = "a\tb  \u00e9\n5.7.1 c"
		if err := repo.CommitDeliveryResult(ctx, r); err != nil {
			t.Fatal(err)
		}
		if got := stored(s); got.String != "a b ? 5.7.1 c" {
			t.Fatalf("stored %+v", got)
		}
		// Text that cleans to nothing is dropped and never fails the result.
		s = send(app, "text2@example.net")
		r = result(s, "rejected", 450, "RCPT", "")
		r.SMTPText = " \t\x00 "
		if err := repo.CommitDeliveryResult(ctx, r); err != nil {
			t.Fatal(err)
		}
		if got := stored(s); got.Valid {
			t.Fatalf("stored %+v", got)
		}
		// An accepted result and a setup (code 0) result have no text.
		s = send(app, "text3@example.net")
		r = result(s, "accepted", 250, "", "")
		r.SMTPText = "2.0.0 queued"
		if err := repo.CommitDeliveryResult(ctx, r); err != nil {
			t.Fatal(err)
		}
		if got := stored(s); got.Valid {
			t.Fatalf("accepted attempt stored %+v", got)
		}
		s = send(app, "text4@example.net")
		r = result(s, "uncertain", 0, "", "")
		r.SMTPText = "never"
		if err := repo.CommitDeliveryResult(ctx, r); err != nil {
			t.Fatal(err)
		}
		if got := stored(s); got.Valid {
			t.Fatalf("code 0 attempt stored %+v", got)
		}
		// A replay without text keeps the original text and reports Replayed.
		s = send(app, "text5@example.net")
		r = result(s, "rejected", 450, "RCPT", "")
		r.SMTPText = "4.2.2 mailbox full"
		if err := repo.CommitDeliveryResult(ctx, r); err != nil {
			t.Fatal(err)
		}
		r.SMTPText = ""
		committed, err := repo.CommitDeliveryResultIdentified(ctx, r)
		if err != nil || !committed.Replayed {
			t.Fatal("replay", committed, err)
		}
		if got := stored(s); got.String != "4.2.2 mailbox full" {
			t.Fatalf("replay changed the text: %+v", got)
		}
		// A control-side oversize text is cleaned down to the limit.
		s = send(app, "text6@example.net")
		r = result(s, "rejected", 450, "RCPT", "")
		r.SMTPText = strings.Repeat("word ", 100)
		if err = repo.CommitDeliveryResult(ctx, r); err != nil {
			t.Fatal(err)
		}
		if got := stored(s); !got.Valid || len(got.String) > 256 || !strings.HasSuffix(got.String, "...") {
			t.Fatalf("stored %+v", got)
		}
	})

	t.Run("precedence over existing entries", func(t *testing.T) {
		for _, tc := range []struct {
			name, reason, origin   string
			wantReason, wantOrigin string
			upgraded               bool
		}{
			{"manual console is replaced", "manual", "console", "hard_bounce", "recipient", true},
			{"manual api is replaced", "manual", "api", "hard_bounce", "recipient", true},
			{"hard_bounce stays", "hard_bounce", "recipient", "hard_bounce", "recipient", false},
			{"spam_complaint wins", "spam_complaint", "recipient", "spam_complaint", "recipient", false},
			{"unsubscribe wins", "unsubscribe", "recipient", "unsubscribe", "recipient", false},
		} {
			t.Run(tc.name, func(t *testing.T) {
				address := fmt.Sprintf("p%d@example.org", counter)
				existing := id()
				exec(`INSERT INTO suppressions(id,app_id,address,address_lower,domain_lower,reason,origin) VALUES ($1,$2,$3,$3,'example.org',$4,$5)`, existing, app, address, tc.reason, tc.origin)
				s := send(app, strings.ToUpper(address))
				if err := repo.CommitDeliveryResult(ctx, result(s, "rejected", 550, "RCPT", "5.1.1")); err != nil {
					t.Fatal(err)
				}
				got, _ := lookup(app, address)
				var rowID string
				if err := owner.QueryRow(`SELECT id FROM suppressions WHERE app_id=$1 AND address_lower=$2`, app, address).Scan(&rowID); err != nil || rowID != existing {
					t.Fatal("row identity changed", rowID, err)
				}
				wantSource := ""
				if tc.upgraded {
					wantSource = s.message
				}
				if got.reason != tc.wantReason || got.origin != tc.wantOrigin || got.source != wantSource {
					t.Fatalf("%+v", got)
				}
				// Upgrading keeps the stored address as first written.
				if got.address != address {
					t.Fatal("address rewritten")
				}
			})
		}
	})

	t.Run("expiry precedence", func(t *testing.T) {
		const live = "now()+interval '5 days'"
		for _, tc := range []struct {
			name, reason, origin, expires string
			enhanced                      string
			wantReason                    string
			sameRow                       bool
			wantExpiry                    string // "none", "30d", "kept" or "60d"
		}{
			{"expiring leaves manual", "manual", "console", "", "5.2.1", "manual", true, "none"},
			{"expiring leaves a permanent bounce", "hard_bounce", "recipient", "", "5.2.1", "hard_bounce", true, "none"},
			{"expiring leaves spam_complaint", "spam_complaint", "recipient", "", "5.2.1", "spam_complaint", true, "none"},
			{"expiring leaves unsubscribe", "unsubscribe", "recipient", "", "5.2.1", "unsubscribe", true, "none"},
			{"expiring refreshes expiring", "hard_bounce", "recipient", live, "5.2.1", "hard_bounce", true, "30d"},
			{"expiring never shortens", "hard_bounce", "recipient", "now()+interval '60 days'", "5.2.1", "hard_bounce", true, "60d"},
			{"expired is replaced by expiring", "hard_bounce", "recipient", "now()-interval '1 day'", "5.2.1", "hard_bounce", false, "30d"},
			{"permanent replaces expiring", "hard_bounce", "recipient", live, "5.1.1", "hard_bounce", true, "none"},
			{"permanent replaces expired", "hard_bounce", "recipient", "now()-interval '1 day'", "5.1.1", "hard_bounce", false, "none"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				address := fmt.Sprintf("ex%d@example.org", counter)
				existing := id()
				expires := "NULL"
				if tc.expires != "" {
					expires = tc.expires
				}
				exec(`INSERT INTO suppressions(id,app_id,address,address_lower,domain_lower,reason,origin,created_at,expires_at) VALUES ($1,$2,$3,$3,'example.org',$4,$5,now()-interval '40 days',`+expires+`)`, existing, app, address, tc.reason, tc.origin)
				s := send(app, address)
				if err := repo.CommitDeliveryResult(ctx, result(s, "rejected", 550, "RCPT", tc.enhanced)); err != nil {
					t.Fatal(err)
				}
				got, _ := lookup(app, address)
				if got.reason != tc.wantReason || (got.id == existing) != tc.sameRow {
					t.Fatalf("%+v", got)
				}
				var createdRecently bool
				if err := owner.QueryRow(`SELECT created_at>now()-interval '1 day' FROM suppressions WHERE id=$1`, got.id).Scan(&createdRecently); err != nil || createdRecently == tc.sameRow {
					t.Fatal("created_at", createdRecently, err)
				}
				remaining, has := expiry(app, address)
				switch tc.wantExpiry {
				case "none":
					if has {
						t.Fatal("expires", remaining)
					}
				case "30d":
					if !has || !nearThirtyDays(remaining) {
						t.Fatal("expiry", remaining, has)
					}
				case "60d":
					if !has || remaining < 59*24*time.Hour || remaining > 60*24*time.Hour {
						t.Fatal("expiry shortened or moved", remaining, has)
					}
				}
			})
		}
	})

	t.Run("complaints and unsubscribes replace an expiring bounce", func(t *testing.T) {
		for _, tc := range []struct{ name, reason, expires string }{
			{"unsubscribe over expiring", "unsubscribe", "now()+interval '5 days'"},
			{"complaint over expiring", "spam_complaint", "now()+interval '5 days'"},
			{"unsubscribe over expired", "unsubscribe", "now()-interval '1 day'"},
			{"complaint over expired", "spam_complaint", "now()-interval '1 day'"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				address := fmt.Sprintf("fb%d@example.org", counter)
				existing := id()
				exec(`INSERT INTO suppressions(id,app_id,address,address_lower,domain_lower,reason,origin,created_at,expires_at) VALUES ($1,$2,$3,$3,'example.org','hard_bounce','recipient',now()-interval '40 days',`+tc.expires+`)`, existing, app, address)
				s := send(app, address)
				tx, err := owner.BeginTx(ctx, nil)
				if err != nil {
					t.Fatal(err)
				}
				if err = upsertRecipientSuppression(ctx, tx, s.delivery, tc.reason); err != nil {
					t.Fatal(err)
				}
				if err = tx.Commit(); err != nil {
					t.Fatal(err)
				}
				got, _ := lookup(app, address)
				if got.reason != tc.reason || got.source != s.message {
					t.Fatalf("%+v", got)
				}
				if _, has := expiry(app, address); has {
					t.Fatal("a complaint or unsubscribe expires")
				}
			})
		}
	})

	t.Run("expired entries count as absent", func(t *testing.T) {
		address := "expired@example.org"
		exec(`INSERT INTO suppressions(id,app_id,address,address_lower,domain_lower,reason,origin,created_at,expires_at) VALUES ($1,$2,$3,$3,'example.org','hard_bounce','recipient',now()-interval '40 days',now()-interval '10 days')`, id(), app, address)
		lease, err := repo.AcquireControllerLease(ctx, "worker3", "controller", time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		m, d := id(), id()
		exec(`INSERT INTO messages(id,app_id,object_key,enhanced_protection,state) VALUES ($1,$2,$3,false,'prepared')`, m, app, "source-"+m)
		exec(`INSERT INTO deliveries(id,message_id,recipient_index,final_object_key,retry_after) VALUES ($1,$2,0,$3,now()-interval '1 hour')`, d, m, "signed-"+d)
		exec(`INSERT INTO message_recipients(message_id,app_id,recipient_index,address,address_lower,domain_lower,domain_rev,kind) VALUES ($1,$2,0,$3,$3,'example.org','gro.elpmaxe.','to')`, m, app, address)
		claim, err := repo.ClaimDelivery(ctx, lease, id(), claimCaps())
		if err != nil || claim.DeliveryID != d {
			t.Fatal("an expired entry blocked a claim", claim, err)
		}
		// The same row, still active, does block.
		exec(`UPDATE suppressions SET expires_at=now()+interval '1 day' WHERE app_id=$1 AND address_lower=$2`, app, address)
		exec(`UPDATE delivery_attempts SET state='completed',outcome='uncertain',smtp_code=0,finished_at=now() WHERE delivery_id=$1`, d)
		exec(`UPDATE deliveries SET state='queued',current_attempt_id=NULL,retry_after=now()-interval '1 hour' WHERE id=$1`, d)
		if _, err = repo.ClaimDelivery(ctx, lease, id(), claimCaps()); !errors.Is(err, delivery.ErrNoWork) {
			t.Fatal("an active expiring entry did not block the claim", err)
		}
		var dState string
		var suppressed int
		if err = owner.QueryRow(`SELECT d.state,(SELECT count(*) FROM delivery_attempts a WHERE a.delivery_id=d.id AND a.outcome='suppressed') FROM deliveries d WHERE d.id=$1`, d).Scan(&dState, &suppressed); err != nil || dState != "failed" || suppressed != 1 {
			t.Fatal("suppressed delivery", dState, suppressed, err)
		}
	})

	t.Run("replay does not re-add a removed entry", func(t *testing.T) {
		s := send(app, "replay@example.com")
		r := result(s, "rejected", 550, "RCPT", "5.1.1")
		if err := repo.CommitDeliveryResult(ctx, r); err != nil {
			t.Fatal(err)
		}
		exec(`DELETE FROM suppressions WHERE app_id=$1 AND address_lower='replay@example.com'`, app)
		committed, err := repo.CommitDeliveryResultIdentified(ctx, r)
		if err != nil || !committed.Replayed {
			t.Fatal("replay", committed, err)
		}
		if _, ok := lookup(app, "replay@example.com"); ok {
			t.Fatal("replay re-added a removed suppression")
		}
	})

	t.Run("claim then enforces the new entry", func(t *testing.T) {
		lease, err := repo.AcquireControllerLease(ctx, "worker2", "controller", time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		m, d := id(), id()
		exec(`INSERT INTO messages(id,app_id,object_key,enhanced_protection,state) VALUES ($1,$2,$3,false,'prepared')`, m, app, "source-"+m)
		exec(`INSERT INTO deliveries(id,message_id,recipient_index,final_object_key,retry_after) VALUES ($1,$2,0,$3,now()-interval '1 hour')`, d, m, "signed-"+d)
		exec(`INSERT INTO message_recipients(message_id,app_id,recipient_index,address,address_lower,domain_lower,domain_rev,kind) VALUES ($1,$2,0,'gone0@example.com','gone0@example.com','example.com','com.example.','to')`, m, app)
		if _, err = repo.ClaimDelivery(ctx, lease, id(), claimCaps()); err == nil {
			t.Fatal("a delivery to an automatically suppressed recipient was claimed")
		}
		if got := func() string {
			var outcome string
			_ = owner.QueryRow(`SELECT outcome FROM delivery_attempts WHERE delivery_id=$1`, d).Scan(&outcome)
			return outcome
		}(); got != "suppressed" {
			t.Fatal("outcome", got)
		}
	})

	t.Run("runtime role may update only the precedence columns", func(t *testing.T) {
		if _, err := db.ExecContext(ctx, `UPDATE suppressions SET reason='manual',origin='console',source_message_id=NULL,expires_at=NULL WHERE false`); err != nil {
			t.Fatal("precedence columns", err)
		}
		for _, column := range []string{"address='x@example.com'", "address_lower='x@example.com'", "domain_lower='x.example'", "app_id='x'", "created_at=now()"} {
			if _, err := db.ExecContext(ctx, `UPDATE suppressions SET `+column+` WHERE false`); err == nil {
				t.Fatal("runtime role may update", column)
			}
		}
	})
}
