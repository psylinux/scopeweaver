// cred_filters_test.go - the two additive cred_list filters end to end: the
// real daemon on a unix socket, the real client command, one ledger.
package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"
)

// serveTestDaemon starts d on a socket in a temp dir and returns the path once
// the socket answers.
func serveTestDaemon(t *testing.T, d *daemon) string {
	t.Helper()
	d.socketPath = filepath.Join(t.TempDir(), "mailotp.sock")
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go d.serveSocket(ctx)
	for range 200 {
		if _, err := os.Stat(d.socketPath); err == nil {
			return d.socketPath
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("the daemon socket %s never appeared", d.socketPath)
	return ""
}

func TestCredListTagAndMakerOverSocket(t *testing.T) {
	d := newTestDaemon(t, true)
	base := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	add := func(addr, target, agent, source string, at time.Time) {
		t.Helper()
		if _, err := d.creds.Add(Credential{Address: addr, Target: target, Password: "test-only",
			Source: source, Agent: agent, CreatedAt: at}); err != nil {
			t.Fatalf("add %s: %v", addr, err)
		}
	}
	add("test01+abcd1234@example.com", "https://a.example", "task28", credMinted, base)
	add("test01+beef5678@example.com", "https://b.example", "task99", credMinted, base.Add(time.Minute))
	// A row another agent wrote later: the maker filter must find it, the
	// client's created_by rule must not treat it as task28's own account.
	add("test01+beef5678@example.com", "https://b.example", "task28", credSaved, base.Add(2*time.Minute))
	add("test01+cafe0001@example.com", "https://c.example", "task28", credMinted, base.Add(3*time.Minute))
	sock := serveTestDaemon(t, d)

	list := func(args ...string) []AccountView {
		t.Helper()
		var code int
		out := captureStdout(t, func() {
			code = cmdCredList(append(args, "--json", "--socket", sock))
		})
		if code != 0 {
			t.Fatalf("cred list %v exited %d: %s", args, code, out)
		}
		var accts []AccountView
		if err := json.Unmarshal([]byte(out), &accts); err != nil {
			t.Fatalf("decode %v: %v\n%s", args, err, out)
		}
		return accts
	}
	addrs := func(accts []AccountView) []string {
		out := make([]string, 0, len(accts))
		for _, a := range accts {
			out = append(out, a.Address)
		}
		sort.Strings(out)
		return out
	}

	if got := addrs(list("--tag", "abcd1234")); len(got) != 1 || got[0] != "test01+abcd1234@example.com" {
		t.Fatalf("--tag must find exactly its account, got %v", got)
	}
	want := []string{"test01+abcd1234@example.com", "test01+beef5678@example.com", "test01+cafe0001@example.com"}
	if got := addrs(list("--maker", "task28")); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("--maker task28 must find the accounts it made or wrote a row for: got %v want %v", got, want)
	}
	// The human output, for the record: the two filters against the fake daemon.
	for _, args := range [][]string{{"--tag", "abcd1234"}, {"--maker", "task28"}} {
		text := captureStdout(t, func() {
			if code := cmdCredList(append(args, "--socket", sock)); code != 0 {
				t.Fatalf("cred list %v exited %d", args, code)
			}
		})
		t.Logf("mailotp cred list %s:\n%s", strings.Join(args, " "), text)
	}

	// An unknown tag matches nothing: the client says so with exit code 2, as
	// it does for any empty cred list.
	var code int
	out := captureStdout(t, func() {
		code = cmdCredList([]string{"--tag", "ffffffff", "--json", "--socket", sock})
	})
	if code != 2 {
		t.Fatalf("an unknown tag must exit 2, got %d: %s", code, out)
	}
	var none []AccountView
	if err := json.Unmarshal([]byte(out), &none); err != nil || len(none) != 0 {
		t.Fatalf("an unknown tag must answer an empty array, got %q (%v)", out, err)
	}
}


