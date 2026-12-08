package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func newTestCredStore(t *testing.T) (*CredStore, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "mailotp", "creds.db")
	c, err := OpenCredStore(path)
	if err != nil {
		t.Fatalf("OpenCredStore: %v", err)
	}
	t.Cleanup(func() { c.Close() })
	return c, path
}

func TestCredStoreAppendOnlyNewestFirst(t *testing.T) {
	c, _ := newTestCredStore(t)
	addr := "test01+a1b2c3d4@example.com"
	if _, err := c.Add(Credential{Address: addr, Target: "https://app.site.example/signup", Password: "first-pass", Source: credMinted}); err != nil {
		t.Fatalf("Add minted: %v", err)
	}
	if _, err := c.Add(Credential{Address: addr, Target: "https://app.site.example/signup", Password: "second-pass", Source: credSaved, Note: "site forced a reset"}); err != nil {
		t.Fatalf("Add saved: %v", err)
	}
	if _, err := c.Add(Credential{Address: "test01+ffff0000@example.com", Target: "https://other.example", Password: "other", Source: credMinted}); err != nil {
		t.Fatalf("Add other: %v", err)
	}

	got, err := c.Find(CredFilter{Address: strings.ToUpper(addr)})
	if err != nil {
		t.Fatalf("Find by address: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("address match ignores case and keeps history: want 2 rows, got %d", len(got))
	}
	if got[0].Password != "second-pass" || got[0].Source != credSaved || got[1].Password != "first-pass" {
		t.Fatalf("want newest (saved) first, then the minted one, got %+v", got)
	}

	got, _ = c.Find(CredFilter{Target: "SITE.example"})
	if len(got) != 2 {
		t.Fatalf("target is a case-insensitive substring: want 2, got %d", len(got))
	}
	got, _ = c.Find(CredFilter{Target: "site.example", Limit: 1})
	if len(got) != 1 || got[0].Password != "second-pass" {
		t.Fatalf("limit 1 should return the newest row, got %+v", got)
	}
}

func TestCredStoreFindNeedsAFilter(t *testing.T) {
	c, _ := newTestCredStore(t)
	if _, err := c.Find(CredFilter{}); err == nil {
		t.Fatal("an unfiltered read must be refused")
	}
}

func TestCredStoreFindByUsername(t *testing.T) {
	c, _ := newTestCredStore(t)
	if _, err := c.Add(Credential{Username: "Alice_01", Target: "https://forum.example", Password: "pw", Source: credSaved}); err != nil {
		t.Fatalf("Add username-only: %v", err)
	}
	got, _ := c.Find(CredFilter{Username: "alice_01"})
	if len(got) != 1 || got[0].Address != "" {
		t.Fatalf("username-only account should be found by username, got %+v", got)
	}
}

func TestCredStoreRejectsIncompleteRows(t *testing.T) {
	c, _ := newTestCredStore(t)
	cases := []Credential{
		{Address: "a@example.com", Target: "t", Source: credSaved},                // no password
		{Address: "a@example.com", Target: "t", Password: "p", Source: "guessed"}, // bad source
		{Target: "t", Password: "p", Source: credSaved},                           // no address, no username
	}
	for i, cr := range cases {
		if _, err := c.Add(cr); err == nil {
			t.Errorf("case %d: want an error for %+v", i, cr)
		}
	}
}

func TestCredStoreFileModes(t *testing.T) {
	c, path := newTestCredStore(t)
	if _, err := c.Add(Credential{Address: "a@example.com", Target: "t", Password: "p", Source: credSaved}); err != nil {
		t.Fatalf("Add: %v", err)
	}
	st, err := os.Stat(filepath.Dir(path))
	if err != nil {
		t.Fatalf("stat dir: %v", err)
	}
	if st.Mode().Perm()&0o077 != 0 {
		t.Fatalf("ledger dir must not be group/other accessible, mode %v", st.Mode().Perm())
	}
	for _, p := range []string{path, path + "-wal", path + "-shm"} {
		st, err := os.Stat(p)
		if os.IsNotExist(err) && p != path {
			continue
		}
		if err != nil {
			t.Fatalf("stat %s: %v", p, err)
		}
		if st.Mode().Perm()&0o077 != 0 {
			t.Fatalf("%s must be 0600, mode %v", filepath.Base(p), st.Mode().Perm())
		}
	}
}

func TestCredStoreTightensAnExistingFile(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "mailotp")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "creds.db")
	if err := os.WriteFile(path, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	c, err := OpenCredStore(path)
	if err != nil {
		t.Fatalf("OpenCredStore: %v", err)
	}
	c.Close()
	st, _ := os.Stat(path)
	if st.Mode().Perm() != 0o600 {
		t.Fatalf("an existing ledger file should be tightened to 0600, got %v", st.Mode().Perm())
	}
}

// The ledger must not be created under a missing parent: in the container that
// means the secrets folder is not mounted, and a ledger written there would be
// lost on the next recreate.
func TestCredStoreRefusesMissingParent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "not-mounted", "mailotp", "creds.db")
	if c, err := OpenCredStore(path); err == nil {
		c.Close()
		t.Fatal("want an error when the parent of the ledger dir is missing")
	}
	if _, err := OpenCredStore(""); err == nil {
		t.Fatal("want an error for an empty path")
	}
}

func TestGeneratePassword(t *testing.T) {
	alphabet := pwUpper + pwLower + pwDigits + pwSymbols
	seen := map[string]bool{}
	for i := 0; i < 500; i++ {
		pw, err := generatePassword()
		if err != nil {
			t.Fatalf("generatePassword: %v", err)
		}
		if len(pw) != pwLength {
			t.Fatalf("want length %d, got %d (%q)", pwLength, len(pw), pw)
		}
		if !isPwLetter(pw[0]) {
			t.Fatalf("must start with a letter: %q", pw)
		}
		var up, low, dig, sym int
		for j := 0; j < len(pw); j++ {
			b := pw[j]
			switch {
			case strings.IndexByte(pwUpper, b) >= 0:
				up++
			case strings.IndexByte(pwLower, b) >= 0:
				low++
			case strings.IndexByte(pwDigits, b) >= 0:
				dig++
			case strings.IndexByte(pwSymbols, b) >= 0:
				sym++
			}
			if strings.IndexByte(alphabet, b) < 0 {
				t.Fatalf("character %q outside the alphabet in %q", b, pw)
			}
		}
		if up == 0 || low == 0 || dig == 0 || sym != 1 {
			t.Fatalf("want >=1 upper, lower, digit and exactly 1 symbol: %q (up=%d low=%d dig=%d sym=%d)", pw, up, low, dig, sym)
		}
		if seen[pw] {
			t.Fatalf("duplicate password after %d draws", i)
		}
		seen[pw] = true
	}
}

func TestSplitMailboxAddress(t *testing.T) {
	mboxes := []mbConfig{{Slot: "01", Email: "Test01@example.com"}, {Slot: "02", Email: "test02@example.com"}}
	cases := []struct {
		addr, slot, tag string
		ok              bool
	}{
		{"test01+a1b2c3d4@example.com", "01", "a1b2c3d4", true},
		{"TEST01+A1B2@EXAMPLE.COM", "01", "a1b2", true},
		{"test01@example.com", "01", "", true},
		{" test02+ff@example.com ", "02", "ff", true},
		{"test01+@example.com", "", "", false},
		{"test01+a1@other.example", "", "", false},
		{"test011+a1@example.com", "", "", false},
		{"someone@example.com", "", "", false},
		{"no-at-sign", "", "", false},
	}
	for _, c := range cases {
		mb, tag, ok := splitMailboxAddress(c.addr, mboxes)
		if ok != c.ok || mb.Slot != c.slot || tag != c.tag {
			t.Errorf("splitMailboxAddress(%q) = (%q, %q, %v), want (%q, %q, %v)", c.addr, mb.Slot, tag, ok, c.slot, c.tag, c.ok)
		}
	}
}

func TestValidTag(t *testing.T) {
	for _, tag := range []string{"a1b2c3d4", "95bb6638", "x"} {
		if !validTag(tag) {
			t.Errorf("validTag(%q) should be true", tag)
		}
	}
	for _, tag := range []string{"", "%", "a_b", "a%b", "a.b", "a-b", strings.Repeat("a", 65)} {
		if validTag(tag) {
			t.Errorf("validTag(%q) should be false", tag)
		}
	}
}
