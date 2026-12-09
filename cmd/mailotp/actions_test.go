package main

import (
	"strings"
	"testing"
)

// The mails below are synthetic: made-up sites, codes and tokens.

func TestMsgKind(t *testing.T) {
	cases := map[string]string{
		"You have been invited to join Acme Org":    "invite",
		"Reset your password":                       "reset",
		"Your verification code":                    "code",
		"Confirm your email address":                "verify",
		"Welcome to Example":                        "verify",
		"New sign-in to your account":               "login",
		"Weekly digest":                             "alert",
		"Your invoice":                              "other",
		"Example: 482913 is your one-time passcode": "code",
	}
	for subj, want := range cases {
		if got := msgKind(subj); got != want {
			t.Errorf("msgKind(%q) = %q, want %q", subj, got, want)
		}
	}
}

func TestFindCode(t *testing.T) {
	cases := []struct{ subj, body, want string }{
		{"482913 is your Example code", "", "482913"},
		{"Your code", "Hello,\n\nYour verification code is: 731 044\n\nIt expires in 10 minutes.", "731044"},
		{"Sign in", "Use this code to sign in:\n\n   550126\n\nThanks", "550126"},
		{"Confirm your email", "Copyright 2026 Example Inc.\nClick the button to confirm.", ""},
		{"Your code", "Your one-time code: K7Q2ZP", "K7Q2ZP"},
		{"Welcome", "Order 2026 was shipped. No code here.", ""},
	}
	for _, c := range cases {
		if got := findCode(c.subj, c.body); got != c.want {
			t.Errorf("findCode(%q, %q) = %q, want %q", c.subj, c.body, got, c.want)
		}
	}
}

func TestFindLinks(t *testing.T) {
	body := `Reset your password

Links in this email:
https://cdn.example.com/images/logo.png
https://www.example.com/unsubscribe?u=1
https://twitter.com/example
https://example.awstrack.me/L0/https:%2F%2Fwww.example.com%2Fhome/1/abc
https://www.example.com/password/reset?token=SYNTHETICTOKEN123
https://www.example.com/help`
	got := findLinks(body)
	if len(got) == 0 || got[0] != "https://www.example.com/password/reset?token=SYNTHETICTOKEN123" {
		t.Fatalf("best link = %v, want the reset link first", got)
	}
	for _, l := range got {
		if strings.Contains(l, "logo.png") || strings.Contains(l, "unsubscribe") || strings.Contains(l, "twitter.com") || strings.HasSuffix(l, "/help") {
			t.Errorf("noise link kept: %s", l)
		}
	}
	if links := findLinks("Thanks for signing up. Nothing to click."); links == nil || len(links) != 0 {
		t.Errorf("no links: got %#v, want an empty, non-nil slice", links)
	}
}

func TestTargetsAndSenders(t *testing.T) {
	if got := targetHost("https://App.Example.com/signup?x=1"); got != "app.example.com" {
		t.Errorf("targetHost = %q", got)
	}
	if got := targetHost("example"); got != "example" {
		t.Errorf("targetHost(name) = %q", got)
	}
	if got := normalizeTarget("https://app.example.com/signup?x=1"); got != "https://app.example.com" {
		t.Errorf("normalizeTarget = %q", got)
	}
	if got := normalizeTarget("example.com"); got != "example.com" {
		t.Errorf("normalizeTarget(no scheme) = %q", got)
	}
	if got := siteDomain("mail.example.co.uk"); got != "example.co.uk" {
		t.Errorf("siteDomain = %q", got)
	}
	if !fromTarget("Example <no-reply@notify.example.com>", "https://dashboard.example.com") {
		t.Error("fromTarget: same site not recognised")
	}
	if fromTarget("Phish <no-reply@example-login.net>", "https://dashboard.example.com") {
		t.Error("fromTarget: another site taken for the account's site")
	}
}

func TestMsgNext(t *testing.T) {
	a := "test01+abcd1234@example.com"
	if n := msgNext("reset", "", "https://x.example.com/reset?t=1", a, "https://x.example.com"); !strings.Contains(n, "cred save --address "+a+" --target https://x.example.com --password-stdin") {
		t.Errorf("reset next does not say to record the new password: %s", n)
	}
	if n := msgNext("reset", "", "", a, ""); !strings.Contains(n, "cred save") {
		t.Errorf("a password notice must also point at cred save: %s", n)
	}
	if n := msgNext("invite", "", "https://x.example.com/invite/1", a, ""); !strings.Contains(n, "alloc a new address") {
		t.Errorf("invite next does not warn that an invitee is a new account: %s", n)
	}
	if n := msgNext("code", "123456", "", a, ""); n != "enter the code on the site" {
		t.Errorf("code next = %s", n)
	}
}

func TestSuggest(t *testing.T) {
	cases := map[string]string{"list": "cred list", "fecth": "fetch", "allco": "alloc", "otp": "fetch --address <a>", "xyzzy": ""}
	for in, want := range cases {
		if got := suggest(in, commands); got != want {
			t.Errorf("suggest(%q) = %q, want %q", in, got, want)
		}
	}
	if !wantsJSON([]string{"--address", "a", "--json"}) || wantsJSON([]string{"--jsonx"}) {
		t.Error("wantsJSON")
	}
}
