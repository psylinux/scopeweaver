package main

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// AddressActivity classifies every kept message with the kinds fetch reports
// and lists the newest first.
func TestAddressActivityKindsAndLog(t *testing.T) {
	s := newTestStore(t)
	now := time.Now().Truncate(time.Second)
	addr := "test01+ab@example.com"
	for i, m := range []struct {
		subject string
		age     time.Duration
	}{
		{"Reset your password", 2 * time.Hour},
		{"Welcome to Site", time.Hour},
		{"Your code is 123456", 0},
	} {
		mustInsert(t, s, StoredMsg{Mailbox: "01", Folder: "INBOX", UID: uint32(i + 1), From: "Site <no-reply@site.example>",
			To: addr, Subject: m.subject, Body: "b", Date: now.Add(-m.age)})
	}
	mustInsert(t, s, StoredMsg{Mailbox: "01", Folder: "INBOX", UID: 9, From: "x@other.example", To: "test01+cd@example.com",
		Subject: "Reset your password", Body: "b", Date: now})

	act, err := s.AddressActivity(addr)
	if err != nil {
		t.Fatal(err)
	}
	if act.Mail != 3 || act.Kinds["reset"] != 1 || act.Kinds["verify"] != 1 || act.Kinds["code"] != 1 || len(act.Kinds) != 3 {
		t.Fatalf("want 3 messages, one reset, one verify, one code: mail=%d kinds=%v", act.Mail, act.Kinds)
	}
	var got []string
	for _, e := range act.Recent {
		got = append(got, e.Kind)
		if e.From != "site.example" {
			t.Fatalf("each entry carries the sender domain only, got %q", e.From)
		}
	}
	if strings.Join(got, ",") != "code,verify,reset" {
		t.Fatalf("want the newest first (code, verify, reset), got %v", got)
	}
	if !act.LastMailAt.Equal(now) || act.LastFrom != "site.example" {
		t.Fatalf("the newest message sets LastMailAt and LastFrom: %+v", act)
	}
}

// The list stops at mailLogCap; the count and the kinds still cover every message.
func TestAddressActivityLogCap(t *testing.T) {
	s := newTestStore(t)
	addr := "test01@example.com"
	n := mailLogCap + 5
	base := time.Now().Add(-time.Duration(n) * time.Minute)
	for i := 0; i < n; i++ {
		mustInsert(t, s, StoredMsg{Mailbox: "01", Folder: "INBOX", UID: uint32(i + 1), From: "a@site.example", To: addr,
			Subject: "Weekly digest", Body: "b", Date: base.Add(time.Duration(i) * time.Minute)})
	}
	act, err := s.AddressActivity(addr)
	if err != nil {
		t.Fatal(err)
	}
	if act.Mail != n || act.Kinds["alert"] != n || len(act.Recent) != mailLogCap {
		t.Fatalf("want mail=%d, alert=%d and a list of %d, got mail=%d kinds=%v list=%d", n, n, mailLogCap, act.Mail, act.Kinds, len(act.Recent))
	}
	if !act.Recent[0].At.After(act.Recent[len(act.Recent)-1].At) {
		t.Fatal("the list must be newest first")
	}
}

// cred list hands out the kinds and the per-message list, never a subject:
// a subject can carry the login code.
func TestCredListCarriesMailKindsWithoutSubjects(t *testing.T) {
	d := newTestDaemon(t, true)
	ctx := context.Background()
	a := mustOK(t, d.dispatch(ctx, Request{Op: "alloc", Mailbox: "01", Target: "https://site.example", Note: "admin of org 1, kinds test"}))
	mustInsert(t, d.store, StoredMsg{Mailbox: "01", Folder: "INBOX", UID: 77, From: "Site <no-reply@site.example>", To: a.Address,
		Subject: "482913 is your verification code", Body: "Your code is 482913", Date: time.Now()})

	r := mustOK(t, d.opCredList(Request{Op: "cred_list", Address: a.Address}))
	if len(r.Accounts) != 1 {
		t.Fatalf("want the one account, got %+v", r.Accounts)
	}
	v := r.Accounts[0]
	if v.Mail != 1 || v.MailKinds["code"] != 1 || len(v.MailLog) != 1 || v.MailLog[0].Kind != "code" ||
		v.MailLog[0].From != "site.example" || v.MailLog[0].At == "" {
		t.Fatalf("want one code message with its domain and time: %+v", v)
	}
	raw, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "482913") || strings.Contains(string(raw), "verification code") {
		t.Fatalf("cred list must not carry the subject or the code: %s", raw)
	}
}

// An account with no kept mail has neither field in its JSON.
func TestCredListOmitsMailFieldsWithoutMail(t *testing.T) {
	d := newTestDaemon(t, true)
	a := mustOK(t, d.dispatch(context.Background(), Request{Op: "alloc", Mailbox: "01", Target: "https://site.example", Note: "fresh account"}))
	r := mustOK(t, d.opCredList(Request{Op: "cred_list", Address: a.Address}))
	raw, _ := json.Marshal(r.Accounts)
	if strings.Contains(string(raw), "mail_kinds") || strings.Contains(string(raw), "mail_log") {
		t.Fatalf("no mail, no mail_kinds and no mail_log: %s", raw)
	}
}

func TestKindSummary(t *testing.T) {
	if got := kindSummary(map[string]int{"verify": 2, "other": 1, "reset": 1}); got != "reset 1, verify 2, other 1" {
		t.Fatalf("want the fetch order, got %q", got)
	}
	if got := kindSummary(nil); got != "kinds not reported" {
		t.Fatalf("got %q", got)
	}
}
