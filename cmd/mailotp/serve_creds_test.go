package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// newTestDaemon builds a daemon with no IMAP poller: a temp corpus, mailbox 01
// configured as test01@example.com, and the credential ledger when withCreds.
func newTestDaemon(t *testing.T, withCreds bool) *daemon {
	t.Helper()
	dir := t.TempDir()
	// alloc resolves the mailbox address from the shared secrets file.
	if err := os.WriteFile(filepath.Join(dir, "secrets.yaml"), []byte("ARTEX_MAIL_01_EMAIL: test01@example.com\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("BUGBOUNTY_SECRETS_DIR", dir)
	d := &daemon{
		store:    newTestStore(t),
		maxChars: defaultMaxChars,
		mboxes:   []mbConfig{{Slot: "01", Email: "test01@example.com"}},
		metrics:  newMetrics(),
	}
	if withCreds {
		c, err := OpenCredStore(filepath.Join(dir, "mailotp", "creds.db"))
		if err != nil {
			t.Fatalf("OpenCredStore: %v", err)
		}
		t.Cleanup(func() { c.Close() })
		d.creds = c
	} else {
		d.credsErr = "disabled in test"
	}
	return d
}

func mustOK(t *testing.T, r Response) Response {
	t.Helper()
	if !r.OK || r.Error != "" {
		t.Fatalf("want ok, got %+v", r)
	}
	return r
}

func TestAllocIssuesARecordedPassword(t *testing.T) {
	d := newTestDaemon(t, true)
	r := mustOK(t, d.dispatch(context.Background(), Request{Op: "alloc", Mailbox: "01", Target: "https://site.example", Agent: "task7", Note: "test account"}))
	if r.Password == "" || r.Warning != "" {
		t.Fatalf("alloc should issue a password with no warning, got password=%q warning=%q", r.Password, r.Warning)
	}
	if !strings.HasPrefix(r.Address, "test01+") {
		t.Fatalf("want a +tag address, got %q", r.Address)
	}
	rows, err := d.creds.Find(CredFilter{Address: r.Address})
	if err != nil || len(rows) != 1 {
		t.Fatalf("the issued password must already be in the ledger: rows=%d err=%v", len(rows), err)
	}
	got := rows[0]
	if got.Password != r.Password || got.Source != credMinted || got.Target != "https://site.example" || got.Agent != "task7" || got.Handle != r.Handle || got.Mailbox != "01" {
		t.Fatalf("ledger row does not match the allocation: %+v", got)
	}
}

func TestAllocWithoutLedgerIssuesNoPassword(t *testing.T) {
	d := newTestDaemon(t, false)
	r := mustOK(t, d.dispatch(context.Background(), Request{Op: "alloc", Mailbox: "01", Target: "https://site.example", Note: "test account"}))
	if r.Password != "" {
		t.Fatal("no password may be issued when it cannot be recorded")
	}
	if !strings.Contains(r.Warning, "no password issued") || !strings.Contains(r.Warning, "disabled in test") {
		t.Fatalf("the warning should say why, got %q", r.Warning)
	}
	if r.Handle == "" || r.Address == "" {
		t.Fatal("the allocation itself must still work without the ledger")
	}
	if resp := d.dispatch(context.Background(), Request{Op: "cred_get", Address: r.Address}); resp.Error == "" {
		t.Fatal("cred_get should fail when the ledger is unavailable")
	}
}

func TestCredSaveAndGet(t *testing.T) {
	d := newTestDaemon(t, true)
	ctx := context.Background()
	a := mustOK(t, d.dispatch(ctx, Request{Op: "alloc", Mailbox: "01", Target: "https://site.example", Note: "test account"}))

	// The site rejected the issued password; the agent records the one it used,
	// by handle (the daemon resolves the address).
	s := mustOK(t, d.dispatch(ctx, Request{Op: "cred_save", Handle: a.Handle, Target: "https://site.example", Username: "alice", Password: "Chosen-By-Site-9", Agent: "task7"}))
	if len(s.Credentials) != 1 || s.Credentials[0].Password != "" || s.Credentials[0].Address != a.Address || s.Credentials[0].Mailbox != "01" {
		t.Fatalf("cred_save should confirm the row without echoing the password: %+v", s.Credentials)
	}

	g := mustOK(t, d.dispatch(ctx, Request{Op: "cred_get", Address: a.Address}))
	if len(g.Credentials) != 2 {
		t.Fatalf("want the minted and the saved rows, got %d", len(g.Credentials))
	}
	if g.Credentials[0].Password != "Chosen-By-Site-9" || g.Credentials[0].Source != credSaved || g.Credentials[1].Password != a.Password {
		t.Fatalf("want the saved password first, then the minted one: %+v", g.Credentials)
	}
	if g = mustOK(t, d.dispatch(ctx, Request{Op: "cred_get", Target: "SITE.EXAMPLE"})); len(g.Credentials) != 2 {
		t.Fatalf("target filter is a case-insensitive substring, got %d rows", len(g.Credentials))
	}
	if g = mustOK(t, d.dispatch(ctx, Request{Op: "cred_get", Username: "Alice"})); len(g.Credentials) != 1 {
		t.Fatalf("username filter ignores case, got %d rows", len(g.Credentials))
	}
}

func TestCredSaveValidation(t *testing.T) {
	d := newTestDaemon(t, true)
	ctx := context.Background()
	bad := []Request{
		{Op: "cred_save", Address: "test01+aa@example.com", Password: "p"},                       // no target
		{Op: "cred_save", Address: "test01+aa@example.com", Target: "https://site.example"},      // no password
		{Op: "cred_save", Target: "https://site.example", Password: "p"},                         // no account
		{Op: "cred_save", Handle: "doesnotexist", Target: "https://site.example", Password: "p"}, // unknown handle
		{Op: "cred_get"}, // unfiltered read
	}
	for i, req := range bad {
		if r := d.dispatch(ctx, req); r.Error == "" {
			t.Errorf("case %d: want an error for %+v", i, req)
		}
	}
	// Agnostic use: an account made without a mailotp address, by username only.
	r := mustOK(t, d.dispatch(ctx, Request{Op: "cred_save", Username: "bob", Target: "https://forum.example", Password: "p"}))
	if r.Credentials[0].Mailbox != "" {
		t.Fatalf("a username-only account belongs to no mailbox: %+v", r.Credentials[0])
	}
}

// The reason the ledger is a separate file: release and prune must not lose a
// credential, even after the allocation row itself is gone.
func TestCredentialSurvivesReleaseAndPrune(t *testing.T) {
	d := newTestDaemon(t, true)
	ctx := context.Background()
	a := mustOK(t, d.dispatch(ctx, Request{Op: "alloc", Mailbox: "01", Target: "https://site.example", Note: "test account"}))
	mustOK(t, d.dispatch(ctx, Request{Op: "release", Handle: a.Handle}))
	// A negative bookkeeping TTL puts the cutoff in the future, so the released
	// allocation is pruned now instead of in 7 days.
	if err := d.store.Prune(time.Hour, -time.Hour); err != nil {
		t.Fatalf("Prune: %v", err)
	}
	if _, ok, _ := d.store.GetAllocation(a.Handle); ok {
		t.Fatal("precondition: the allocation should be pruned")
	}
	g := mustOK(t, d.dispatch(ctx, Request{Op: "cred_get", Address: a.Address}))
	if len(g.Credentials) != 1 || g.Credentials[0].Password != a.Password {
		t.Fatalf("the credential must survive release and prune, got %+v", g.Credentials)
	}
}

func TestReopenReadsOnlyNewMail(t *testing.T) {
	d := newTestDaemon(t, true)
	ctx := context.Background()
	addr := "test01+a1b2c3d4@example.com"
	old := time.Now().Add(-48 * time.Hour)
	insertIngestedAt(t, d.store, StoredMsg{Mailbox: "01", Folder: "INBOX", UID: 1, From: "no-reply@site.example", To: addr, Subject: "Confirm", Body: "sign-up code 111111", Date: old}, old)

	r := mustOK(t, d.dispatch(ctx, Request{Op: "reopen", Address: strings.ToUpper(addr)}))
	if r.Address != addr || r.Tag != "a1b2c3d4" || r.Handle == "" {
		t.Fatalf("reopen should return the canonical address, its tag and a handle: %+v", r)
	}
	f := mustOK(t, d.dispatch(ctx, Request{Op: "fetch", Handle: r.Handle}))
	if len(f.Messages) != 0 {
		t.Fatalf("a reopened handle must not return mail from before it was made, got %+v", f.Messages)
	}
	mustInsert(t, d.store, StoredMsg{Mailbox: "01", Folder: "INBOX", UID: 2, From: "no-reply@site.example", To: addr, Subject: "Login code", Body: "login code 222222", Date: time.Now()})
	f = mustOK(t, d.dispatch(ctx, Request{Op: "fetch", Handle: r.Handle}))
	if len(f.Messages) != 1 || !strings.Contains(f.Messages[0].Body, "222222") {
		t.Fatalf("the reopened handle should read the new login code, got %+v", f.Messages)
	}
}

func TestReopenBareAddressTakesTheLease(t *testing.T) {
	d := newTestDaemon(t, true)
	ctx := context.Background()
	r := mustOK(t, d.dispatch(ctx, Request{Op: "reopen", Address: "test01@example.com"}))
	if r.Tag != "" || r.Address != "test01@example.com" {
		t.Fatalf("bare address should reopen without a tag: %+v", r)
	}
	if x := d.dispatch(ctx, Request{Op: "alloc", Mailbox: "01", NoPlus: true, Target: "https://site.example", Note: "test account"}); x.Error == "" {
		t.Fatal("the reopen lease should block another --no-plus allocation")
	}
}

func TestReopenRejects(t *testing.T) {
	d := newTestDaemon(t, true)
	ctx := context.Background()
	for _, addr := range []string{"", "someone@other.example", "test01+%@example.com", "test01+a_b@example.com", "test01+a%25@example.com"} {
		if r := d.dispatch(ctx, Request{Op: "reopen", Address: addr}); r.Error == "" {
			t.Errorf("reopen %q: want an error, got %+v", addr, r)
		}
	}
}

// A fresh +tag allocation reads its message exactly as before the ingested
// floor was added: mail to a new tag is always stored after the alloc.
func TestFreshAllocStillReadsItsMessage(t *testing.T) {
	d := newTestDaemon(t, true)
	ctx := context.Background()
	a := mustOK(t, d.dispatch(ctx, Request{Op: "alloc", Mailbox: "01", Target: "https://site.example", Note: "test account"}))
	mustInsert(t, d.store, StoredMsg{Mailbox: "01", Folder: "INBOX", UID: 9, From: "no-reply@site.example", To: a.Address, Subject: "Verify", Body: "code 333333", Date: time.Now().Add(-time.Minute)})
	f := mustOK(t, d.dispatch(ctx, Request{Op: "fetch", Handle: a.Handle}))
	if len(f.Messages) != 1 {
		t.Fatalf("fresh alloc should read its own message, got %d (a sender clock behind ours must not matter)", len(f.Messages))
	}
}
