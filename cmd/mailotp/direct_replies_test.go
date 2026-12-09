package main

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
)

// The mails below are synthetic: made-up sites, codes and tokens.

func allocFor(t *testing.T, d *daemon, agent string) Response {
	t.Helper()
	r := d.opAlloc(Request{Op: "alloc", Mailbox: "01", Target: "https://app.example.com/signup", Note: "owner of org 1, test", Agent: agent})
	if r.Error != "" {
		t.Fatalf("alloc: %s", r.Error)
	}
	return r
}

func TestReadNeedsAddressUnlessOperator(t *testing.T) {
	d := newTestDaemon(t, true)
	mustInsert(t, d.store, StoredMsg{Mailbox: "01", Folder: "INBOX", UID: 1, To: "test01+zzzz9999@example.com", Subject: "Your code", Body: "code: 111222", Date: time.Now()})
	r := d.opQuery(Request{Op: "query", Mailbox: "01"})
	if r.OK || r.Fix == "" || !strings.Contains(r.Fix, "--address") {
		t.Fatalf("mailbox-wide read by an agent: got ok=%v error=%q fix=%q, want a refusal with a fix", r.OK, r.Error, r.Fix)
	}
	r = d.opQuery(Request{Op: "query", Mailbox: "01", Operator: true})
	if !r.OK || len(r.Messages) != 1 {
		t.Fatalf("operator read: ok=%v n=%d err=%s", r.OK, len(r.Messages), r.Error)
	}
}

func TestFetchByAddress(t *testing.T) {
	d := newTestDaemon(t, true)
	a := allocFor(t, d, "task1")
	other := allocFor(t, d, "task2")
	if a.Address == other.Address {
		t.Fatal("two allocs got the same address")
	}
	now := time.Now()
	mustInsert(t, d.store, StoredMsg{Mailbox: "01", Folder: "INBOX", UID: 1, From: "Example <no-reply@mail.example.com>", To: a.Address,
		Subject: "Reset your password", Date: now, Body: "Links in this email:\nhttps://app.example.com/password/reset?token=SYNTH1"})
	mustInsert(t, d.store, StoredMsg{Mailbox: "01", Folder: "INBOX", UID: 2, From: "no-reply@mail.example.com", To: other.Address,
		Subject: "Your code", Date: now, Body: "Your code is 999888"})
	// a longer tag that starts with a's tag must not be read as a's mail
	mustInsert(t, d.store, StoredMsg{Mailbox: "01", Folder: "INBOX", UID: 3, From: "no-reply@mail.example.com",
		To: strings.Replace(a.Address, "@", "x@", 1), Subject: "Your code", Date: now, Body: "Your code is 777666"})
	// an old mail to a, outside the default 15 minute window
	mustInsert(t, d.store, StoredMsg{Mailbox: "01", Folder: "INBOX", UID: 4, From: "no-reply@mail.example.com", To: a.Address,
		Subject: "Welcome", Date: now.Add(-2 * time.Hour), Body: "Welcome aboard"})
	if _, err := d.store.db.Exec(`UPDATE messages SET ingested_at=? WHERE uid=4`, now.Add(-2*time.Hour).Unix()); err != nil {
		t.Fatal(err)
	}

	r := d.opFetch(context.Background(), Request{Op: "fetch", Address: a.Address, Agent: "task1"})
	if !r.OK || len(r.Messages) != 1 {
		t.Fatalf("fetch --address: ok=%v n=%d err=%s", r.OK, len(r.Messages), r.Error)
	}
	m := r.Messages[0]
	if m.Kind != "reset" || m.Link == nil || !strings.Contains(*m.Link, "token=SYNTH1") || m.Code != nil {
		t.Fatalf("reset mail fields: kind=%s link=%v code=%v", m.Kind, m.Link, m.Code)
	}
	if m.FromSite == nil || !*m.FromSite {
		t.Fatalf("from_target: %v, want true (mail.example.com sends for app.example.com)", m.FromSite)
	}
	if !strings.Contains(r.Next, "cred save --address "+a.Address+" --target https://app.example.com") {
		t.Fatalf("next does not say to record the new password on the recorded site: %s", r.Next)
	}

	r = d.opFetch(context.Background(), Request{Op: "fetch", Address: a.Address, SinceSec: 3 * 3600, Agent: "task1"})
	if len(r.Messages) != 2 {
		t.Fatalf("--since 3h: got %d messages, want 2", len(r.Messages))
	}

	r = d.opFetch(context.Background(), Request{Op: "fetch", Address: "test01+deadbeef@example.com", Agent: "task1"})
	if r.OK || !strings.Contains(r.Error, "never issued") || !strings.Contains(r.Fix, "alloc") {
		t.Fatalf("never-issued address: ok=%v error=%q fix=%q", r.OK, r.Error, r.Fix)
	}
	r = d.opFetch(context.Background(), Request{Op: "fetch", Address: "test01@example.com", Agent: "task1"})
	if r.OK || !strings.Contains(r.Fix, "reopen") {
		t.Fatalf("bare mailbox address: ok=%v error=%q fix=%q", r.OK, r.Error, r.Fix)
	}
	r = d.opQuery(Request{Op: "query", Address: a.Address, Handle: a.Handle})
	if r.OK {
		t.Fatal("handle and address together were accepted")
	}
}

func TestSharedReadWarning(t *testing.T) {
	d := newTestDaemon(t, true)
	a := allocFor(t, d, "task1")
	if r := d.opQuery(Request{Op: "query", Address: a.Address, Agent: "task1"}); r.Warning != "" {
		t.Fatalf("first read warned: %s", r.Warning)
	}
	if r := d.opQuery(Request{Op: "query", Address: a.Address, Agent: "task1"}); r.Warning != "" {
		t.Fatalf("same agent again warned: %s", r.Warning)
	}
	r := d.opQuery(Request{Op: "query", Handle: a.Handle, Agent: "level2"})
	if !strings.Contains(r.Warning, "task1") {
		t.Fatalf("a second agent on the same address got no warning: %q", r.Warning)
	}
}

func TestEmptyReadHasNext(t *testing.T) {
	d := newTestDaemon(t, true)
	a := allocFor(t, d, "task1")
	r := d.opQuery(Request{Op: "query", Address: a.Address})
	if !r.OK || len(r.Messages) != 0 || r.Next == "" {
		t.Fatalf("empty read: ok=%v n=%d next=%q", r.OK, len(r.Messages), r.Next)
	}
}

func TestConcurrentAllocsAreDistinct(t *testing.T) {
	d := newTestDaemon(t, true)
	const n = 40
	var wg sync.WaitGroup
	addrs := make([]string, n)
	errs := make([]string, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			r := d.opAlloc(Request{Op: "alloc", Mailbox: "01", Target: "https://app.example.com", Note: fmt.Sprintf("member %d of org 1, test", i), Agent: fmt.Sprintf("task%d", i)})
			addrs[i], errs[i] = r.Address, r.Error+r.Warning
		}(i)
	}
	wg.Wait()
	seen := map[string]bool{}
	for i := range addrs {
		if errs[i] != "" {
			t.Fatalf("alloc %d under concurrency: %s", i, errs[i])
		}
		if seen[addrs[i]] {
			t.Fatalf("address %s handed out twice", addrs[i])
		}
		seen[addrs[i]] = true
	}
	r := d.opCredList(Request{Op: "cred_list", Target: "app.example.com", Limit: 200})
	if len(r.Accounts) != n {
		t.Fatalf("ledger has %d accounts after %d concurrent allocs", len(r.Accounts), n)
	}
}

func TestNoteNeverShadowsAConcurrentPassword(t *testing.T) {
	d := newTestDaemon(t, true)
	a := allocFor(t, d, "task1")
	var wg sync.WaitGroup
	for i := 0; i < 30; i++ {
		wg.Add(2)
		go func(i int) {
			defer wg.Done()
			r := d.opCredSave(Request{Op: "cred_save", Address: a.Address, Target: "https://app.example.com", Password: fmt.Sprintf("Synthetic-pw-%02d!", i), Note: "reset", Agent: "task2"})
			if r.Error != "" {
				t.Errorf("save: %s", r.Error)
			}
		}(i)
		go func(i int) {
			defer wg.Done()
			r := d.opCredSave(Request{Op: "cred_save", Address: a.Address, Target: "https://app.example.com", Note: fmt.Sprintf("role %d", i), Agent: "task3"})
			if r.Error != "" {
				t.Errorf("note: %s", r.Error)
			}
		}(i)
	}
	wg.Wait()
	rows, err := d.creds.Find(CredFilter{Address: a.Address, Limit: 200})
	if err != nil {
		t.Fatal(err)
	}
	// rows are newest first; each noted row must carry the password of the row
	// recorded just before it.
	for i := 0; i < len(rows)-1; i++ {
		if rows[i].Source == credNoted && rows[i].Password != rows[i+1].Password {
			t.Fatalf("noted row %d copied a password that was not the newest when it was written", rows[i].ID)
		}
	}
	if len(rows) != 61 {
		t.Fatalf("got %d rows, want 61 (1 minted, 30 saved, 30 noted)", len(rows))
	}
}

func TestConcurrentLeasesOneWinner(t *testing.T) {
	d := newTestDaemon(t, true)
	const n = 12
	var wg sync.WaitGroup
	var mu sync.Mutex
	won, refused := 0, 0
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			r := d.opAlloc(Request{Op: "alloc", Mailbox: "01", NoPlus: true, Target: "https://app.example.com", Note: "owner, test", Agent: fmt.Sprintf("task%d", i)})
			mu.Lock()
			defer mu.Unlock()
			switch {
			case r.OK:
				won++
			case strings.Contains(r.Error, "already leased"):
				refused++
			default:
				t.Errorf("lease under concurrency failed with %q, want a win or 'already leased'", r.Error)
			}
		}(i)
	}
	wg.Wait()
	if won != 1 || refused != n-1 {
		t.Fatalf("won=%d refused=%d, want exactly one lease", won, refused)
	}
}

func TestCredLookupByHostAndMine(t *testing.T) {
	d := newTestDaemon(t, true)
	mine := allocFor(t, d, "task1")
	allocFor(t, d, "task2")
	// another agent notes task1's account: it is still task1's, with the new note
	if r := d.opCredSave(Request{Op: "cred_save", Address: mine.Address, Target: "https://app.example.com", Note: "admin of org 1", Agent: "ops-autonote"}); r.Error != "" {
		t.Fatal(r.Error)
	}
	r := d.opCredList(Request{Op: "cred_list", Target: "https://app.example.com/settings?tab=1"})
	if len(r.Accounts) != 2 {
		t.Fatalf("lookup by a URL with a path: %d accounts, want 2", len(r.Accounts))
	}
	r = d.opCredList(Request{Op: "cred_list", Mine: true, Agent: "task1"})
	if len(r.Accounts) != 1 || r.Accounts[0].Address != mine.Address || r.Accounts[0].Note != "admin of org 1" || r.Accounts[0].CreatedBy != "task1" {
		t.Fatalf("own accounts: %+v", r.Accounts)
	}
	r = d.opCredList(Request{Op: "cred_list", Mine: true})
	if r.OK || r.Fix == "" {
		t.Fatalf("own accounts with no agent label: ok=%v fix=%q", r.OK, r.Fix)
	}
	r = d.opCredGet(Request{Op: "cred_get", Address: "test01@example.com"})
	if !r.OK || len(r.Credentials) != 0 || !strings.Contains(r.Next, "+tag") {
		t.Fatalf("bare mailbox address in cred get: ok=%v next=%q", r.OK, r.Next)
	}
	g := d.opCredGet(Request{Op: "cred_get", Address: mine.Address, Limit: 1})
	if len(g.Credentials) != 1 || g.Credentials[0].Target != "https://app.example.com" {
		t.Fatalf("alloc did not record the site as scheme://host: %+v", g.Credentials)
	}
}
