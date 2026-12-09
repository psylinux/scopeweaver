package main

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// reopen refuses a +tag address mailotp never issued, and creates nothing.
func TestReopenRefusesAnAddressNeverIssued(t *testing.T) {
	d := newTestDaemon(t, true)
	addr := "test01+deadbeef@example.com"
	r := d.dispatch(context.Background(), Request{Op: "reopen", Address: addr, Agent: "task3"})
	if r.Error == "" || !strings.Contains(r.Error, "never issued") {
		t.Fatalf("want a refusal that says the address was never issued, got %+v", r)
	}
	act, err := d.store.AddressActivity(addr)
	if err != nil || act.Allocations != 0 {
		t.Fatalf("a refused reopen must not create an allocation: %+v err=%v", act, err)
	}
}

// --force takes an address with no record, and says no password is recorded.
func TestReopenForceTakesAnUnknownAddress(t *testing.T) {
	d := newTestDaemon(t, true)
	r := mustOK(t, d.dispatch(context.Background(), Request{Op: "reopen", Address: "test01+deadbeef@example.com", Force: true}))
	if r.Handle == "" || !strings.Contains(r.Warning, "no password is recorded") {
		t.Fatalf("a forced reopen should work and warn that no password is recorded: %+v", r)
	}
}

// An address alloc issued reopens with no warning: its password is recorded.
func TestReopenAllowsAnIssuedAddress(t *testing.T) {
	d := newTestDaemon(t, true)
	ctx := context.Background()
	a := mustOK(t, d.dispatch(ctx, Request{Op: "alloc", Mailbox: "01", Target: "https://site.example", Note: "test account"}))
	mustOK(t, d.dispatch(ctx, Request{Op: "release", Handle: a.Handle}))
	r := mustOK(t, d.dispatch(ctx, Request{Op: "reopen", Address: a.Address}))
	if r.Address != a.Address || r.Warning != "" {
		t.Fatalf("reopen of an issued address: want the same address and no warning, got %+v", r)
	}
}

// Without the ledger, an earlier allocation still counts as a record.
func TestReopenWithoutLedgerUsesTheAllocation(t *testing.T) {
	d := newTestDaemon(t, false)
	ctx := context.Background()
	a := mustOK(t, d.dispatch(ctx, Request{Op: "alloc", Mailbox: "01", Target: "https://site.example", Note: "test account"}))
	r := mustOK(t, d.dispatch(ctx, Request{Op: "reopen", Address: a.Address}))
	if !strings.Contains(r.Warning, "no password is recorded") {
		t.Fatalf("with no ledger row the reopen should warn, got %+v", r)
	}
}

// Mail that reached an address is a record too: an account made before the
// ledger can be reopened while its mail is kept, with a warning.
func TestReopenAllowsAnAddressKnownByMail(t *testing.T) {
	d := newTestDaemon(t, true)
	addr := "test01+c0ffee12@example.com"
	mustInsert(t, d.store, StoredMsg{Mailbox: "01", Folder: "INBOX", UID: 3, From: "Site <no-reply@site.example>", To: addr, Subject: "Welcome", Body: "hi", Date: time.Now().Add(-time.Hour)})
	r := mustOK(t, d.dispatch(context.Background(), Request{Op: "reopen", Address: addr}))
	if !strings.Contains(r.Warning, "no password is recorded") {
		t.Fatalf("want a warning that no password is recorded, got %+v", r)
	}
}

// A note alone records the newest password again with the note, and the reply
// carries no password.
func TestCredSaveNoteOnly(t *testing.T) {
	d := newTestDaemon(t, true)
	ctx := context.Background()
	a := mustOK(t, d.dispatch(ctx, Request{Op: "alloc", Mailbox: "01", Target: "https://app.site.example", Username: "alice", Note: "test account"}))
	s := mustOK(t, d.dispatch(ctx, Request{Op: "cred_save", Address: a.Address, Target: "site.example", Note: "owner of org 42", Agent: "task3"}))
	if len(s.Credentials) != 1 || s.Credentials[0].Password != "" || s.Credentials[0].Source != credNoted {
		t.Fatalf("a note-only save should confirm a 'noted' row without the password: %+v", s.Credentials)
	}
	rows, err := d.creds.Find(CredFilter{Address: a.Address})
	if err != nil || len(rows) != 2 {
		t.Fatalf("want 2 rows, got %d (err %v)", len(rows), err)
	}
	n := rows[0]
	if n.Source != credNoted || n.Password != a.Password || n.Note != "owner of org 42" || n.Target != "https://app.site.example" || n.Username != "alice" {
		t.Fatalf("the noted row must repeat the password, target and username with the note: %+v", n)
	}
}

func TestCredSaveNoteOnlyNeedsARecord(t *testing.T) {
	d := newTestDaemon(t, true)
	r := d.dispatch(context.Background(), Request{Op: "cred_save", Address: "test01+deadbeef@example.com", Target: "https://site.example", Note: "member"})
	if r.Error == "" || !strings.Contains(r.Error, "nothing is recorded") {
		t.Fatalf("a note for an account with no row must fail, got %+v", r)
	}
	if r := d.dispatch(context.Background(), Request{Op: "cred_save", Address: "test01+deadbeef@example.com", Target: "https://site.example"}); r.Error == "" {
		t.Fatal("no password and no note must fail")
	}
}

// cred_list gives one entry per account, newest first, with the newest note,
// the row count and the mail kept for the address, and never a password.
func TestCredListGroupsAccountsWithoutPasswords(t *testing.T) {
	d := newTestDaemon(t, true)
	ctx := context.Background()
	owner := mustOK(t, d.dispatch(ctx, Request{Op: "alloc", Mailbox: "01", Target: "https://site.example", Note: "owner of org 42", Agent: "task3"}))
	member := mustOK(t, d.dispatch(ctx, Request{Op: "alloc", Mailbox: "01", Target: "https://site.example", Agent: "task3", Note: "member of org 42"}))
	other := mustOK(t, d.dispatch(ctx, Request{Op: "alloc", Mailbox: "01", Target: "https://elsewhere.example", Note: "test account"}))
	time.Sleep(1100 * time.Millisecond) // created_at has one-second resolution
	mustOK(t, d.dispatch(ctx, Request{Op: "cred_save", Address: owner.Address, Target: "https://site.example", Password: "Changed-Pass-7", Note: ""}))
	mustInsert(t, d.store, StoredMsg{Mailbox: "01", Folder: "INBOX", UID: 7, From: "Site <no-reply@site.example>", To: member.Address, Subject: "Invited", Body: "join org 42", Date: time.Now()})

	l := mustOK(t, d.dispatch(ctx, Request{Op: "cred_list", Target: "site.example", Agent: "level2"}))
	if len(l.Accounts) != 2 {
		t.Fatalf("want 2 accounts on site.example, got %+v", l.Accounts)
	}
	first, second := l.Accounts[0], l.Accounts[1]
	if first.Address != owner.Address || first.Rows != 2 || first.LatestSource != credSaved || first.Note != "owner of org 42" || first.CreatedBy != "task3" {
		t.Fatalf("the owner (newest row) comes first, with 2 rows, its earlier note and its maker: %+v", first)
	}
	if second.Address != member.Address || second.Rows != 1 || second.Mail != 1 || second.LastMailFrom != "site.example" || second.Note != "member of org 42" || second.CreatedBy != "task3" {
		t.Fatalf("the member shows its mail, its note and its maker: %+v", second)
	}
	raw, _ := json.Marshal(l)
	for _, pw := range []string{owner.Password, member.Password, other.Password, "Changed-Pass-7"} {
		if strings.Contains(string(raw), pw) {
			t.Fatal("cred_list must never carry a password")
		}
	}
	if r := d.dispatch(ctx, Request{Op: "cred_list"}); r.Error == "" {
		t.Fatal("cred_list with no filter must fail")
	}
}

func TestCredStoreAccountsLimitAndUsernames(t *testing.T) {
	c, _ := newTestCredStore(t)
	base := time.Now().Add(-time.Hour)
	for i, who := range []string{"a@x.example", "b@x.example", "c@x.example"} {
		if _, err := c.Add(Credential{Address: who, Target: "https://x.example", Password: "Pw-" + who, Source: credMinted, CreatedAt: base.Add(time.Duration(i) * time.Minute)}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := c.Add(Credential{Username: "bob", Target: "https://x.example", Password: "Pw-bob", Source: credSaved, CreatedAt: base.Add(10 * time.Minute)}); err != nil {
		t.Fatal(err)
	}
	accts, err := c.Accounts(CredFilter{Target: "x.example", Limit: 2})
	if err != nil {
		t.Fatal(err)
	}
	if len(accts) != 2 || accts[0].Latest.Username != "bob" || accts[1].Latest.Address != "c@x.example" {
		t.Fatalf("want the 2 newest accounts (bob, then c), got %+v", accts)
	}
	if accts[0].Latest.Password != "" {
		t.Fatal("Accounts must not read the password")
	}
}

func TestAddressActivityMatchesLiterally(t *testing.T) {
	s := newTestStore(t)
	mustInsert(t, s, StoredMsg{Mailbox: "01", Folder: "INBOX", UID: 1, From: "x@site.example", To: "test01+ab@example.com", Subject: "s", Body: "b", Date: time.Now()})
	act, err := s.AddressActivity("test01+a_@example.com")
	if err != nil || act.Mail != 0 {
		t.Fatalf("_ must not act as a wildcard: %+v err=%v", act, err)
	}
	act, err = s.AddressActivity("TEST01+AB@example.com")
	if err != nil || act.Mail != 1 || act.LastFrom != "site.example" {
		t.Fatalf("want the one message, case-insensitively: %+v err=%v", act, err)
	}
}

func TestSenderDomain(t *testing.T) {
	for in, want := range map[string]string{
		"Mux <no-reply@Mux.com>": "mux.com",
		"a@b.example":            "b.example",
		"":                       "",
		"no address":             "",
	} {
		if got := senderDomain(in); got != want {
			t.Errorf("senderDomain(%q) = %q, want %q", in, got, want)
		}
	}
}

// alloc refuses to issue an account that could not be found again: no site, or no
// note saying what it is for. Nothing is allocated or recorded, and the CLI stops
// before it reaches the daemon.
func TestAllocNeedsTargetAndNote(t *testing.T) {
	d := newTestDaemon(t, true)
	ctx := context.Background()
	for _, r := range []Request{
		{Op: "alloc", Mailbox: "01", Note: "owner of org 42"},
		{Op: "alloc", Mailbox: "01", Target: "https://site.example"},
		{Op: "alloc", Mailbox: "01", Target: "https://site.example", Note: "   "},
		{Op: "alloc", Mailbox: "01", NoPlus: true, Target: "  ", Note: "owner"},
	} {
		x := d.dispatch(ctx, r)
		if x.Error != allocNeedsTargetAndNote || x.Handle != "" || x.Password != "" {
			t.Fatalf("alloc %+v should be refused with the target-and-note message, got %+v", r, x)
		}
	}
	if l := d.dispatch(ctx, Request{Op: "cred_list", Target: "://"}); len(l.Accounts) != 0 {
		t.Fatalf("a refused alloc must record nothing, got %+v", l.Accounts)
	}
	ok := mustOK(t, d.dispatch(ctx, Request{Op: "alloc", Mailbox: "01", NoPlus: true, Target: "https://site.example", Note: "owner"}))
	if ok.Handle == "" {
		t.Fatal("a refused --no-plus alloc must not keep the mailbox lease")
	}
	if code := cmdAlloc([]string{"--mailbox", "01", "--target", "https://site.example", "--socket", "/nonexistent/mailotp.sock"}); code != 2 {
		t.Fatalf("the CLI should stop with exit 2 before the round trip, got %d", code)
	}
}
