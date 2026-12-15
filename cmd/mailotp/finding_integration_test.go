// finding_integration_test.go - the defect the tag and maker filters fix,
// measured end to end: a ledger larger than cred_list's cap, with the account a
// finding names among the oldest, must still answer use_named. It needs a
// Postgres for the ARTEX tables and is skipped without ARTEX_PG_DSN.
package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"
)

// ledgerOverCap fills the ledger with n accounts, the account carrying tag
// first and oldest, all of them made by agent, and returns its address.
func ledgerOverCap(t *testing.T, d *daemon, n int, tag, agent string) string {
	t.Helper()
	base := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	first := ""
	for i := range n {
		addr := fmt.Sprintf("test01+%08x@example.com", i)
		if i == 0 {
			addr = "test01+" + tag + "@example.com"
			first = addr
		}
		if _, err := d.creds.Add(Credential{Address: addr, Target: fmt.Sprintf("https://site%03d.example", i),
			Password: "test-only", Source: credMinted, Agent: agent,
			CreatedAt: base.Add(time.Duration(i) * time.Minute)}); err != nil {
			t.Fatalf("add %s: %v", addr, err)
		}
	}
	return first
}

// prepareArtex creates the two tables cmdFinding reads and one finding that
// names tag, dropping them first so a rerun starts clean.
func prepareArtex(t *testing.T, db *sql.DB, id, taskID int64, text string) {
	t.Helper()
	ctx := context.Background()
	stmts := []string{
		`DROP TABLE IF EXISTS findings`,
		`DROP TABLE IF EXISTS tasks`,
		`CREATE TABLE tasks (id BIGINT PRIMARY KEY, name TEXT)`,
		`CREATE TABLE findings (id BIGINT PRIMARY KEY, task_id BIGINT, status TEXT, name TEXT,
		   summary TEXT, evidence JSONB, report TEXT, created_at TIMESTAMPTZ)`,
	}
	for _, s := range stmts {
		if _, err := db.ExecContext(ctx, s); err != nil {
			t.Fatalf("schema: %v\n%s", err, s)
		}
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO tasks (id, name) VALUES ($1,$2)`, taskID, "integration"); err != nil {
		t.Fatalf("task: %v", err)
	}
	if _, err := db.ExecContext(ctx,
		`INSERT INTO findings (id, task_id, status, name, summary, evidence, report, created_at)
		 VALUES ($1,$2,$3,$4,$5,'{}'::jsonb,$6,$7)`,
		id, taskID, "confirmed", "an old account still in the ledger", text, "", time.Now().UTC()); err != nil {
		t.Fatalf("finding: %v", err)
	}
}

func TestFindingFindsOldNamedAccountBeyondCap(t *testing.T) {
	dsn := strings.TrimSpace(os.Getenv("ARTEX_PG_DSN"))
	if dsn == "" {
		t.Skip("ARTEX_PG_DSN not set: this test needs a Postgres for the ARTEX tables")
	}
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatalf("open postgres: %v", err)
	}
	defer db.Close()
	if err := db.Ping(); err != nil {
		t.Fatalf("postgres: %v", err)
	}

	const (
		taskID = int64(28)
		findID = int64(9001)
		tag    = "abcdef01"
	)
	d := newTestDaemon(t, true)
	named := ledgerOverCap(t, d, 300, tag, "task28")
	prepareArtex(t, db, findID, taskID, "the sign-up used +"+tag+" and no other account")
	sock := serveTestDaemon(t, d)

	// The defect: the ledger is larger than the cap, and the account the
	// finding names is older than the cap, so a whole-ledger read loses it.
	if rows, err := d.creds.Accounts(CredFilter{Target: ".", Limit: 1000}); err != nil {
		t.Fatalf("whole-ledger read: %v", err)
	} else {
		if len(rows) != 200 {
			t.Fatalf("the cap must still hold at 200 accounts, got %d", len(rows))
		}
		for _, a := range rows {
			if strings.EqualFold(a.Latest.Address, named) {
				t.Fatalf("the named account %s must be outside the capped listing for this test to mean anything", named)
			}
		}
	}

	var code int
	out := captureStdout(t, func() {
		code = cmdFinding([]string{fmt.Sprint(findID), "--json", "--socket", sock, "--agent", "task28"})
	})
	if code != 0 {
		t.Fatalf("finding exited %d: %s", code, out)
	}
	var got findingOut
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("decode: %v\n%s", err, out)
	}
	if got.Verdict != "use_named" {
		t.Fatalf("verdict must be use_named for an account that is in the ledger, got %q\n%s", got.Verdict, out)
	}
	if len(got.Use) != 1 || !strings.EqualFold(got.Use[0], named) {
		t.Fatalf("use must hold the named account %s, got %v", named, got.Use)
	}
	if len(got.Reset) != 0 {
		t.Fatalf("nothing may be sent to a reset, got %v", got.Reset)
	}
	if len(got.Named) != 1 || !got.Named[0].InLedger {
		t.Fatalf("the named account must be in the ledger, got %+v", got.Named)
	}
}
