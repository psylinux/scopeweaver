// finding_test.go - the parts of `mailotp finding` that need no Postgres: tag
// extraction, the verdict, the mail summary, an account entry, the login steps,
// the index of who names an account, the two ledger filters and the client side
// maker rule (the last two over a stub daemon on a unix socket).
package main

import (
	"bufio"
	"encoding/json"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestTagsIn(t *testing.T) {
	text := "first psylinux.hackerone.test01+abcd1234@gmail.com then +abcd1234 again and +beef5678."
	got := tagsIn(text)
	if len(got) != 2 {
		t.Fatalf("want 2 tags, got %d: %+v", len(got), got)
	}
	if got[0].tag != "abcd1234" || got[0].full != "psylinux.hackerone.test01+abcd1234@gmail.com" {
		t.Fatalf("first tag should carry the full address, got %+v", got[0])
	}
	if got[1].tag != "beef5678" || got[1].full != "" {
		t.Fatalf("second tag is bare, got %+v", got[1])
	}
}

// A +tag glued to a word or a dotted name is not a tag the text names.
func TestTagsInSkipsWordAndDotPrefix(t *testing.T) {
	if got := tagsIn("x+abcd1234 and a.+beef5678 and +cafe0001"); len(got) != 1 || got[0].tag != "cafe0001" {
		t.Fatalf("only a free-standing +tag counts, got %+v", got)
	}
}

// Full addresses are collected before bare tags, so an address upgrades a tag
// named earlier as a bare +tag (the Python tool's order).
func TestTagsInDedupsByTagKeepingOrder(t *testing.T) {
	got := tagsIn("+abcd1234 then psylinux.hackerone.test02+abcd1234@gmail.com then +beef5678")
	if len(got) != 2 || got[0].tag != "abcd1234" || got[0].full != "psylinux.hackerone.test02+abcd1234@gmail.com" || got[1].tag != "beef5678" {
		t.Fatalf("the address wins over the bare tag and is not repeated, got %+v", got)
	}
}

func TestTagOf(t *testing.T) {
	if tagOf("psylinux.hackerone.test01+abcd1234@gmail.com") != "abcd1234" {
		t.Fatal("tag should be the +tag, lowercased")
	}
	// Like the Python tool, the +tag is matched in lowercase: an uppercase tag
	// is not one it recognises.
	if tagOf("psylinux.hackerone.test01+ABCD1234@gmail.com") != "" {
		t.Fatal("an uppercase +tag is not matched")
	}
	if tagOf("plain@example.com") != "" {
		t.Fatal("an address with no +tag has no tag")
	}
}

func TestDecide(t *testing.T) {
	inLedger := func(addr string) *findingEntry { return &findingEntry{Address: addr, InLedger: true} }
	missing := func(addr, tag string) *findingEntry {
		return &findingEntry{Address: addr, Tag: new(tag), InLedger: false}
	}
	before := new(true)
	after := new(false)

	cases := []struct {
		name   string
		named  []*findingEntry
		others []*findingEntry
		want   string
		use    int
		reset  int
		cands  int
	}{
		{"all named in ledger", []*findingEntry{inLedger("a@x")}, nil, "use_named", 1, 0, 0},
		{"named mixed", []*findingEntry{inLedger("a@x"), missing("b@x", "beef5678")}, nil, "use_named_reset_missing", 1, 1, 0},
		{"named all missing", []*findingEntry{missing("b@x", "beef5678")}, nil, "reset_needed", 0, 1, 0},
		{"none named, candidate before", nil, []*findingEntry{{Address: "c@x", MadeBeforeSource: before}}, "choose_by_note", 0, 0, 1},
		{"none named, only after", nil, []*findingEntry{{Address: "c@x", MadeBeforeSource: after}}, "no_account", 0, 0, 0},
	}
	for _, c := range cases {
		v, use, reset, cands := decide(c.named, c.others)
		if v != c.want || len(use) != c.use || len(reset) != c.reset || len(cands) != c.cands {
			t.Fatalf("%s: got %s use=%d reset=%d cands=%d, want %s %d/%d/%d",
				c.name, v, len(use), len(reset), len(cands), c.want, c.use, c.reset, c.cands)
		}
	}
}

// A named address that is not in the ledger becomes a bare +tag in `reset`.
func TestDecideBareTagInReset(t *testing.T) {
	_, _, reset, _ := decide([]*findingEntry{{Tag: new("beef5678"), InLedger: false}}, nil)
	if len(reset) != 1 || reset[0] != "+beef5678" {
		t.Fatalf("a tag-only missing account resets by +tag, got %v", reset)
	}
}

func TestMailSummary(t *testing.T) {
	a := AccountView{
		Mail:       3,
		MailKinds:  map[string]int{"reset": 2, "code": 1},
		LastMailAt: "2026-12-09T01:57:12Z",
		MailLog: []MailRef{
			{At: "2026-12-09T01:57:12Z", From: "site.example", Kind: "reset"},
			{At: "2026-12-08T10:00:00Z", From: "site.example", Kind: "code"},
		},
	}
	got := mailSummary(a, mailRows(a))
	if got == nil {
		t.Fatal("want a summary")
	}
	want := "3 kept (reset x2 from site.example; code x1 from site.example), newest 2026-12-09T01:57Z"
	if *got != want {
		t.Fatalf("got %q, want %q", *got, want)
	}
	if mailSummary(AccountView{Mail: 0}, nil) != nil {
		t.Fatal("no mail means no summary")
	}
}

func TestEntry(t *testing.T) {
	created := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	a := AccountView{
		Address: "psylinux.hackerone.test01+abcd1234@gmail.com", Target: "https://site.example", Mailbox: "01",
		Rows: 1, LatestID: 7, LatestSource: "minted", LatestAt: "2026-12-09T11:00:00Z",
		FirstAt: "2026-12-09T11:00:00Z", CreatedBy: "task5", Note: "role of org 1",
	}
	tasks := map[int64]string{5: "acme"}
	e := entry(a, map[string][]string{"abcd1234": {"ARTEX 42"}}, tasks, created)
	if !e.InLedger || e.Tag == nil || *e.Tag != "abcd1234" {
		t.Fatalf("tag/ledger wrong: %+v", e)
	}
	if e.MadeBeforeSource == nil || !*e.MadeBeforeSource {
		t.Fatal("made before the source should be true")
	}
	if e.MadeByDesc != "ARTEX task 5 (acme)" {
		t.Fatalf("made_by_desc: %q", e.MadeByDesc)
	}
	if len(e.NamedIn) != 1 || e.NamedIn[0] != "ARTEX 42" {
		t.Fatalf("named_in: %v", e.NamedIn)
	}
	if e.PasswordCommand == nil || !strings.Contains(*e.PasswordCommand, "cred get --address") {
		t.Fatalf("password command: %v", e.PasswordCommand)
	}
	if len(e.LoginSteps) < 2 || !strings.Contains(e.LoginSteps[1], "log in on https://site.example") {
		t.Fatalf("login steps: %v", e.LoginSteps)
	}
}

func TestMissingEntry(t *testing.T) {
	e := missingEntry("psylinux.hackerone.test02+beef5678@gmail.com", "beef5678", map[string][]string{"beef5678": {"ARTEX 9"}})
	if e.InLedger {
		t.Fatal("missing entry is not in the ledger")
	}
	if e.Mailbox != "02" {
		t.Fatalf("mailbox: %q", e.Mailbox)
	}
	if e.Recovery == nil || len(e.Recovery.Steps) == 0 {
		t.Fatal("a missing entry carries recovery steps")
	}
	if e.PasswordCommand != nil || e.LoginSteps != nil {
		t.Fatal("a missing entry has no password command and no login steps")
	}
	if len(e.NamedIn) != 1 || e.NamedIn[0] != "ARTEX 9" {
		t.Fatalf("named_in: %v", e.NamedIn)
	}
}

func TestLoginSteps(t *testing.T) {
	steps := loginSteps("a@x", "", "https://site.example")
	if !strings.Contains(steps[0], "cred get --address a@x --password-only") {
		t.Fatalf("first step takes the password: %q", steps[0])
	}
	joined := strings.Join(steps, "\n")
	if strings.Contains(joined, "PW=$(mailotp cred get --address a@x --password-only)\n") == false {
		t.Fatal("the password command must be part of the steps")
	}
	if !strings.Contains(joined, "mailotp cred save --address a@x") || !strings.HasSuffix(joined, "unset PW CODE NEWPW") {
		t.Fatalf("save and unset steps missing:\n%s", joined)
	}
	// No address: the login names the username and the site's host.
	bare := loginSteps("", "bob", "https://site.example")
	if !strings.Contains(bare[0], "--username bob --target site.example") {
		t.Fatalf("username form: %q", bare[0])
	}
	if strings.Contains(strings.Join(bare, "\n"), "fetch --address") {
		t.Fatal("no address means no fetch step")
	}
}

func TestStalePassword(t *testing.T) {
	// Password recorded at 11:00 (newest row is the password): a reset at 12:00
	// comes after it and is flagged; a reset before it is not.
	a := AccountView{
		Mail: 2, LatestSource: "saved", LatestAt: "2026-12-09T11:00:00Z", FirstAt: "2026-12-09T10:00:00Z", Rows: 2,
		MailLog: []MailRef{
			{At: "2026-12-09T12:00:00Z", From: "s", Kind: "reset"},
			{At: "2026-12-09T09:00:00Z", From: "s", Kind: "code"},
		},
	}
	got := stalePassword(a, mailRows(a))
	if got == nil || got.ResetMailsAfter != 1 || !got.Exact || got.NewestReset != "2026-12-09T12:00Z" {
		t.Fatalf("stale: %+v", got)
	}
	// A reset before the password is not stale.
	before := AccountView{
		Mail: 1, LatestSource: "minted", LatestAt: "2026-12-09T11:00:00Z", FirstAt: "2026-12-09T11:00:00Z", Rows: 1,
		MailLog: []MailRef{{At: "2026-12-09T10:00:00Z", From: "s", Kind: "reset"}},
	}
	if stalePassword(before, mailRows(before)) != nil {
		t.Fatal("a reset before the password is not stale")
	}
	// No reset mail at all: nothing to warn about.
	if stalePassword(AccountView{Mail: 1, MailLog: []MailRef{{At: "2026-12-09T12:00:00Z", Kind: "code"}}}, nil) != nil {
		t.Fatal("no reset mail means no warning")
	}
}

func TestNamedInIndex(t *testing.T) {
	idx := namedInIndex([]artexFinding{
		{ID: 1, Text: "used psylinux.hackerone.test01+abcd1234@gmail.com"},
		{ID: 2, Text: "also +abcd1234 and +beef5678"},
	})
	if len(idx["abcd1234"]) != 2 || len(idx["beef5678"]) != 1 {
		t.Fatalf("index: %+v", idx)
	}
	got := namedInFor("abcd1234", idx)
	if len(got) != 2 || got[0] != "ARTEX 1" || got[1] != "ARTEX 2" {
		t.Fatalf("named_in sorted and deduped: %v", got)
	}
	if len(namedInFor("", idx)) != 0 {
		t.Fatal("an empty tag names nothing")
	}
}

// The JSON answer decodes back to the documented shape: schema, verdict and the
// account fields, nulls kept where an account is not in the ledger.
func TestFindingJSONShape(t *testing.T) {
	created := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	source := findingSource{Kind: "artex_finding", ID: 42, TaskID: 5, Program: "acme", Status: "confirmed",
		CreatedAt: created.Format(time.RFC3339), Title: "t", Maker: "task5"}
	a := AccountView{Address: "psylinux.hackerone.test01+abcd1234@gmail.com", Target: "https://site.example",
		Rows: 1, LatestID: 7, LatestSource: "minted", LatestAt: "2026-12-09T11:00:00Z",
		FirstAt: "2026-12-09T11:00:00Z", CreatedBy: "task5"}
	named := []*findingEntry{entry(a, map[string][]string{"abcd1234": {"ARTEX 42"}}, map[int64]string{5: "acme"}, created)}
	missing := missingEntry("psylinux.hackerone.test02+beef5678@gmail.com", "beef5678", nil)
	out := findingOut{Schema: findingSchema, Source: source, Verdict: "use_named_reset_missing",
		VerdictText: findingVerdicts["use_named_reset_missing"],
		Use:         []string{a.Address}, Reset: []string{missing.Address},
		Candidates: []string{}, Named: []*findingEntry{named[0], missing}, Others: []*findingEntry{}}
	raw, err := json.Marshal(out)
	if err != nil {
		t.Fatal(err)
	}
	var back map[string]any
	if err := json.Unmarshal(raw, &back); err != nil {
		t.Fatal(err)
	}
	if back["schema"] != "mailotp-accounts/3" || back["verdict"] != "use_named_reset_missing" {
		t.Fatalf("top level: %v", back)
	}
	accts := back["named"].([]any)
	first := accts[0].(map[string]any)
	for _, k := range []string{"address", "tag", "mailbox", "username", "target", "in_ledger", "made_by",
		"made_by_desc", "made_at", "made_before_source", "rows", "latest", "note", "note_is_auto", "mail",
		"mail_detail", "named_in", "password_command", "login_steps", "password_may_be_stale", "recovery"} {
		if _, ok := first[k]; !ok {
			t.Fatalf("account field %q missing: %v", k, first)
		}
	}
	second := accts[1].(map[string]any)
	if second["in_ledger"] != false || second["login_steps"] != nil || second["password_command"] != nil {
		t.Fatalf("missing account shape: %v", second)
	}
	if second["recovery"] == nil {
		t.Fatal("a missing account carries recovery")
	}
}

// whereFor turns the new tag filter into the +tag match: the plus and the at
// sign are part of the clause, so "+ab12cd34" never matches a longer tag.
func TestWhereForTag(t *testing.T) {
	where, args, err := CredFilter{Tag: "AB12CD34"}.whereFor()
	if err != nil {
		t.Fatalf("tag alone is a filter: %v", err)
	}
	if where != "instr(lower(address), ?) > 0" {
		t.Fatalf("clause: %q", where)
	}
	if len(args) != 1 || args[0] != "+ab12cd34@" {
		t.Fatalf("argument must be the lowercased +tag@, got %v", args)
	}
}

// whereFor turns the maker filter into the account-key subquery, the same one
// Mine uses, so it matches any row of the account.
func TestWhereForMaker(t *testing.T) {
	where, args, err := CredFilter{Maker: "task28"}.whereFor()
	if err != nil {
		t.Fatalf("maker alone is a filter: %v", err)
	}
	want := accountKeyExpr + " IN (SELECT " + accountKeyExpr + " FROM credentials WHERE agent = ? COLLATE NOCASE)"
	if where != want {
		t.Fatalf("clause: %q, want %q", where, want)
	}
	if len(args) != 1 || args[0] != "task28" {
		t.Fatalf("argument must be the agent label, got %v", args)
	}
}

// captureStdout runs fn and returns what it wrote to os.Stdout.
func captureStdout(t *testing.T, fn func()) string {
	t.Helper()
	old := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = w
	done := make(chan string, 1)
	go func() {
		var b strings.Builder
		io.Copy(&b, r)
		done <- b.String()
	}()
	defer func() { os.Stdout = old }()
	fn()
	w.Close()
	return <-done
}

// startStubDaemon serves one reply per connection on a unix socket, from reply,
// so a test can hand the client an answer the real daemon would not send.
func startStubDaemon(t *testing.T, reply func(Request) Response) string {
	t.Helper()
	sock := filepath.Join(t.TempDir(), "stub.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				line, err := bufio.NewReader(c).ReadBytes('\n')
				if err != nil && len(line) == 0 {
					return
				}
				var req Request
				if err := json.Unmarshal(line, &req); err != nil {
					writeResponse(c, Response{Error: err.Error()})
					return
				}
				writeResponse(c, reply(req))
			}(conn)
		}
	}()
	return sock
}

// An account the server hands back is still not a candidate when another agent
// made it: the daemon matches any row the agent wrote, the Python rule is the
// account's first row, so the client drops it.
func TestAccountsOfDropsAccountOfAnotherMaker(t *testing.T) {
	base := "2026-12-10T10:00:00Z"
	named := AccountView{Address: "test01+aaaaaaaa@example.com", Target: "https://a.example", Rows: 1,
		LatestID: 1, LatestSource: credMinted, LatestAt: base, FirstAt: base, CreatedBy: "task28"}
	mine := AccountView{Address: "test01+cccccccc@example.com", Target: "https://c.example", Rows: 1,
		LatestID: 2, LatestSource: credMinted, LatestAt: base, FirstAt: base, CreatedBy: "task28"}
	foreign := AccountView{Address: "test01+bbbbbbbb@example.com", Target: "https://b.example", Rows: 2,
		LatestID: 3, LatestSource: credSaved, LatestAgent: "task28", LatestAt: base, FirstAt: base, CreatedBy: "task99"}
	sock := startStubDaemon(t, func(req Request) Response {
		if req.Tag == "aaaaaaaa" {
			return Response{OK: true, Accounts: []AccountView{named}}
		}
		// The maker query: this stub ignores the filter and returns everything,
		// the answer a daemon that matched any row would send.
		return Response{OK: true, Accounts: []AccountView{foreign, mine}}
	})
	source := findingSource{Kind: "artex_finding", ID: 1, TaskID: 28, Program: "p", Maker: "task28"}
	var code int
	out := captureStdout(t, func() {
		code = accountsOf(source, "header", "the sign-up used +aaaaaaaa for the account", func(m string) bool { return m == "task28" },
			true, sock, "task28", 100, nil, nil, time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC))
	})
	if code != 0 {
		t.Fatalf("accountsOf failed: %s", out)
	}
	var got findingOut
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("decode: %v\n%s", err, out)
	}
	if len(got.Named) != 1 || got.Named[0].Address != named.Address {
		t.Fatalf("the named account must be the one the tag found: %+v", got.Named)
	}
	if len(got.Others) != 1 || got.Others[0].Address != mine.Address {
		t.Fatalf("others must hold only the account this maker made: %+v", got.Others)
	}
	for _, e := range got.Others {
		if e.Address == foreign.Address {
			t.Fatalf("an account another agent made was offered as a candidate: %+v", e)
		}
	}
}
