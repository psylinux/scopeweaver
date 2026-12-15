// creds.go - the credential ledger behind alloc, cred save, cred get and reopen.
//
// An account an agent creates on a target with a mailotp address can only be
// used again later (a Level 2 re-test, a second session, a reproduction for a
// report) if its password is kept. The ledger keeps it. It is a SQLite file of
// its own, not a table in the message corpus, for two reasons:
//
//   - the corpus is pruned (messages after --retain-days, allocations 7 days
//     after they were made), and a credential has to outlive both;
//   - the corpus sits on the ARTEX data volume, which other containers mount to
//     reach the socket, while a credential belongs with the other secrets in
//     ~/.config/bugbounty (mode 600, outside the archived tree).
//
// Rows are append-only. A password the target forced, a password changed during
// an exploration or a corrected username is a new row, so the history of an
// account is kept; reads return the newest row first.
package main

import (
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"math/big"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// Credential sources.
const (
	credMinted = "minted" // issued by alloc together with the address
	credSaved  = "saved"  // recorded by the caller with cred save
	credNoted  = "noted"  // cred save with only a note: the newest password again, with the note
)

// CredStore is the append-only credential ledger.
type CredStore struct {
	db *sql.DB
}

// Credential is one ledger row.
type Credential struct {
	ID        int64
	Address   string
	Mailbox   string
	Target    string
	Username  string
	Password  string
	Source    string
	Handle    string
	Agent     string
	Note      string
	CreatedAt time.Time
}

// CredFilter selects ledger rows. Address and Username match exactly, ignoring
// case; Target matches as a case-insensitive substring, so "example.com" finds
// "https://app.example.com/signup"; Tag matches the +tag of an address; Maker
// matches accounts any of whose rows one agent wrote. At least one of them is
// required, so a caller cannot dump the whole ledger in one read.
type CredFilter struct {
	Address  string
	Target   string // the site, matched by host: scheme and path are dropped
	Username string
	Tag      string // the +tag of an address, without the plus
	Maker    string // an agent label: accounts any of whose rows it wrote
	Limit    int
	// Mine, with Agent, keeps the accounts Agent made or recorded a row for
	// (every row of those accounts, so the newest and the note stay right).
	Mine  bool
	Agent string
}

// errNoFilter is a lookup with nothing to look up by.
var errNoFilter = errors.New("give an address, a target or a username")

const credSchema = `
CREATE TABLE IF NOT EXISTS credentials (
  id          INTEGER PRIMARY KEY AUTOINCREMENT,
  address     TEXT NOT NULL DEFAULT '',
  mailbox     TEXT NOT NULL DEFAULT '',
  target      TEXT NOT NULL DEFAULT '',
  username    TEXT NOT NULL DEFAULT '',
  password    TEXT NOT NULL,
  source      TEXT NOT NULL,
  handle      TEXT NOT NULL DEFAULT '',
  agent       TEXT NOT NULL DEFAULT '',
  note        TEXT NOT NULL DEFAULT '',
  created_at  INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_credentials_address ON credentials(address COLLATE NOCASE);
CREATE INDEX IF NOT EXISTS idx_credentials_username ON credentials(username COLLATE NOCASE);
`

// OpenCredStore opens (creating if needed) the ledger at path.
//
// Only the last directory of path is created (0700). If its parent is missing,
// for example because the secrets folder is not mounted into the container,
// opening fails instead of writing the ledger somewhere a container recreate
// would silently discard. The file is created 0600 before SQLite opens it:
// SQLite gives its journal, WAL and shared-memory files the mode of the
// database file, so they stay 0600 as well.
func OpenCredStore(path string) (*CredStore, error) {
	if strings.TrimSpace(path) == "" {
		return nil, errors.New("no credential ledger path")
	}
	dir := filepath.Dir(path)
	if err := os.Mkdir(dir, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
		return nil, fmt.Errorf("credential ledger dir: %w", err)
	}
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, fmt.Errorf("credential ledger file: %w", err)
	}
	f.Close()
	if err := os.Chmod(path, 0o600); err != nil {
		return nil, fmt.Errorf("credential ledger mode: %w", err)
	}
	// _txlock=immediate: a transaction takes the write lock at BEGIN, so two
	// agents writing at once wait for each other (busy_timeout) instead of one
	// failing when its read turns into a write.
	dsn := "file:" + path + "?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_txlock=immediate"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	if _, err := db.Exec(credSchema); err != nil {
		db.Close()
		return nil, fmt.Errorf("apply credential schema: %w", err)
	}
	return &CredStore{db: db}, nil
}

// Close closes the underlying database.
func (c *CredStore) Close() error { return c.db.Close() }

// Add appends one row and returns its id. CreatedAt defaults to now.
func (c *CredStore) Add(cr Credential) (int64, error) {
	if cr.Password == "" {
		return 0, errors.New("a password is required")
	}
	if cr.Source != credMinted && cr.Source != credSaved && cr.Source != credNoted {
		return 0, fmt.Errorf("bad credential source %q", cr.Source)
	}
	if cr.Address == "" && cr.Username == "" {
		return 0, errors.New("an address or a username is required")
	}
	if cr.CreatedAt.IsZero() {
		cr.CreatedAt = time.Now()
	}
	res, err := c.db.Exec(
		`INSERT INTO credentials (address, mailbox, target, username, password, source, handle, agent, note, created_at)
		 VALUES (?,?,?,?,?,?,?,?,?,?)`,
		cr.Address, cr.Mailbox, cr.Target, cr.Username, cr.Password, cr.Source, cr.Handle, cr.Agent, cr.Note,
		cr.CreatedAt.Unix(),
	)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

// whereFor turns a filter into a WHERE clause and its arguments. At least one of
// address, target, username, tag or maker is required.
func (f CredFilter) whereFor() (string, []any, error) {
	var where []string
	var args []any
	if f.Address != "" {
		where = append(where, "address = ? COLLATE NOCASE")
		args = append(args, f.Address)
	}
	if f.Username != "" {
		where = append(where, "username = ? COLLATE NOCASE")
		args = append(args, f.Username)
	}
	if t := targetHost(f.Target); t != "" {
		// By host: https://api.example.com/login and api.example.com both find
		// an account recorded on https://api.example.com; example alone finds
		// every site with that in its name.
		where = append(where, "instr(lower(target), ?) > 0")
		args = append(args, t)
	}
	if f.Tag != "" {
		// The +tag of the address, without the plus: "+ab12cd34@".
		where = append(where, "instr(lower(address), ?) > 0")
		args = append(args, "+"+strings.ToLower(f.Tag)+"@")
	}
	if f.Maker != "" {
		// Any row of the account written by that agent: who created it, or who
		// recorded a password or a note later.
		where = append(where, accountKeyExpr+" IN (SELECT "+accountKeyExpr+" FROM credentials WHERE agent = ? COLLATE NOCASE)")
		args = append(args, f.Maker)
	}
	if f.Mine && f.Agent != "" {
		where = append(where, accountKeyExpr+" IN (SELECT "+accountKeyExpr+" FROM credentials WHERE agent = ? COLLATE NOCASE)")
		args = append(args, f.Agent)
	}
	if len(where) == 0 {
		return "", nil, errNoFilter
	}
	return strings.Join(where, " AND "), args, nil
}

// accountKeyExpr is one account in SQL: its address (or, with none, its
// username) and its site, case ignored, as Accounts groups them.
const accountKeyExpr = "(lower(CASE WHEN address <> '' THEN address ELSE username END) || char(0) || lower(target))"

// AddNote appends a note to the newest row matching f: the same password, target
// and username, source noted. Reading that row and appending is one
// transaction (the store's transactions take the write lock at BEGIN), so a
// password another agent saves at the same moment is never shadowed by a note
// that copied the old one. found is false when nothing matched.
func (c *CredStore) AddNote(f CredFilter, cr Credential) (Credential, bool, error) {
	where, args, err := f.whereFor()
	if err != nil {
		return Credential{}, false, err
	}
	tx, err := c.db.Begin()
	if err != nil {
		return Credential{}, false, err
	}
	defer tx.Rollback()
	var prev Credential
	err = tx.QueryRow(`SELECT target, username, password FROM credentials WHERE `+where+
		` ORDER BY created_at DESC, id DESC LIMIT 1`, args...).Scan(&prev.Target, &prev.Username, &prev.Password)
	if err == sql.ErrNoRows {
		return Credential{}, false, nil
	}
	if err != nil {
		return Credential{}, false, err
	}
	cr.Password = prev.Password
	cr.Target = prev.Target
	if cr.Username == "" {
		cr.Username = prev.Username
	}
	cr.Source = credNoted
	if cr.CreatedAt.IsZero() {
		cr.CreatedAt = time.Now()
	}
	res, err := tx.Exec(
		`INSERT INTO credentials (address, mailbox, target, username, password, source, handle, agent, note, created_at)
		 VALUES (?,?,?,?,?,?,?,?,?,?)`,
		cr.Address, cr.Mailbox, cr.Target, cr.Username, cr.Password, cr.Source, cr.Handle, cr.Agent, cr.Note,
		cr.CreatedAt.Unix(),
	)
	if err != nil {
		return Credential{}, false, err
	}
	if cr.ID, err = res.LastInsertId(); err != nil {
		return Credential{}, false, err
	}
	if err := tx.Commit(); err != nil {
		return Credential{}, false, err
	}
	return cr, true, nil
}

// Find returns the rows matching f, newest first.
func (c *CredStore) Find(f CredFilter) ([]Credential, error) {
	where, args, err := f.whereFor()
	if err != nil {
		return nil, err
	}
	limit := f.Limit
	if limit <= 0 {
		limit = 20
	}
	if limit > 200 {
		limit = 200
	}
	q := `SELECT id, address, mailbox, target, username, password, source, handle, agent, note, created_at
	      FROM credentials WHERE ` + where + ` ORDER BY created_at DESC, id DESC LIMIT ?`
	args = append(args, limit)
	rows, err := c.db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Credential
	for rows.Next() {
		var cr Credential
		var created int64
		if err := rows.Scan(&cr.ID, &cr.Address, &cr.Mailbox, &cr.Target, &cr.Username, &cr.Password,
			&cr.Source, &cr.Handle, &cr.Agent, &cr.Note, &created); err != nil {
			return nil, err
		}
		cr.CreatedAt = time.Unix(created, 0)
		out = append(out, cr)
	}
	return out, rows.Err()
}

// Account is the ledger's view of one account: the rows of one address (or,
// with no address, one username) on one target. Latest is the newest row with
// its password cleared; Note is the newest non-empty note.
type Account struct {
	Latest    Credential
	Rows      int
	FirstAt   time.Time
	Note      string
	CreatedBy string // the agent of the account's first row: who made it
}

// accountScanCap bounds how many rows one listing reads.
const accountScanCap = 5000

// Accounts groups the rows matching f into accounts, the account with the
// newest row first, at most f.Limit accounts (default 50, at most 200). It never
// reads the password column.
func (c *CredStore) Accounts(f CredFilter) ([]Account, error) {
	where, args, err := f.whereFor()
	if err != nil {
		return nil, err
	}
	limit := f.Limit
	if limit <= 0 {
		limit = 50
	}
	if limit > 200 {
		limit = 200
	}
	q := `SELECT id, address, mailbox, target, username, source, agent, note, created_at
	      FROM credentials WHERE ` + where + ` ORDER BY created_at DESC, id DESC LIMIT ?`
	args = append(args, accountScanCap)
	rows, err := c.db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Account
	index := map[string]int{}
	for rows.Next() {
		var cr Credential
		var created int64
		if err := rows.Scan(&cr.ID, &cr.Address, &cr.Mailbox, &cr.Target, &cr.Username,
			&cr.Source, &cr.Agent, &cr.Note, &created); err != nil {
			return nil, err
		}
		cr.CreatedAt = time.Unix(created, 0)
		who := strings.ToLower(cr.Address)
		if who == "" {
			who = "user:" + strings.ToLower(cr.Username)
		}
		key := who + "\x00" + strings.ToLower(cr.Target)
		i, seen := index[key]
		if !seen {
			if len(out) >= limit {
				continue
			}
			index[key] = len(out)
			out = append(out, Account{Latest: cr, Note: cr.Note})
			i = len(out) - 1
		}
		a := &out[i]
		a.Rows++
		a.FirstAt = cr.CreatedAt
		a.CreatedBy = cr.Agent // rows come newest first, so the last one seen is the oldest
		if a.Note == "" {
			a.Note = cr.Note
		}
	}
	return out, rows.Err()
}

// credView is a ledger row as handed to a client.
func credView(c Credential) CredView {
	return CredView{
		ID: c.ID, Address: c.Address, Mailbox: c.Mailbox, Target: c.Target, Username: c.Username,
		Password: c.Password, Source: c.Source, Agent: c.Agent, Note: c.Note,
		CreatedAt: c.CreatedAt.UTC().Format(time.RFC3339),
	}
}

// Password alphabet. It leaves out characters that are easy to misread when a
// person types the password again during a re-test (0/O, 1/l/I). The one
// symbol is "@" or "!", which nearly every "needs a special character" rule
// accepts and which need no quoting in a JSON string, a form field or a shell
// argument.
const (
	pwUpper   = "ABCDEFGHJKLMNPQRSTUVWXYZ"
	pwLower   = "abcdefghijkmnopqrstuvwxyz"
	pwDigits  = "23456789"
	pwSymbols = "@!"
	pwLength  = 16
)

// generatePassword returns a pwLength-character password from crypto/rand with
// at least one upper case letter, one lower case letter and one digit, exactly
// one symbol, and a letter first. It never falls back to a weaker source.
func generatePassword() (string, error) {
	out := make([]byte, 0, pwLength)
	for _, set := range []string{pwUpper, pwLower, pwDigits, pwSymbols} {
		ch, err := randChar(set)
		if err != nil {
			return "", err
		}
		out = append(out, ch)
	}
	alnum := pwUpper + pwLower + pwDigits
	for len(out) < pwLength {
		ch, err := randChar(alnum)
		if err != nil {
			return "", err
		}
		out = append(out, ch)
	}
	for i := len(out) - 1; i > 0; i-- {
		j, err := randIndex(i + 1)
		if err != nil {
			return "", err
		}
		out[i], out[j] = out[j], out[i]
	}
	if !isPwLetter(out[0]) {
		for i := 1; i < len(out); i++ {
			if isPwLetter(out[i]) {
				out[0], out[i] = out[i], out[0]
				break
			}
		}
	}
	return string(out), nil
}

func randIndex(n int) (int, error) {
	v, err := rand.Int(rand.Reader, big.NewInt(int64(n)))
	if err != nil {
		return 0, fmt.Errorf("random source: %w", err)
	}
	return int(v.Int64()), nil
}

func randChar(set string) (byte, error) {
	i, err := randIndex(len(set))
	if err != nil {
		return 0, err
	}
	return set[i], nil
}

func isPwLetter(b byte) bool {
	return strings.IndexByte(pwUpper, b) >= 0 || strings.IndexByte(pwLower, b) >= 0
}

// splitMailboxAddress maps an address to the configured mailbox it belongs to:
// the bare mailbox address (tag "") or that address with a +tag. Case is
// ignored and the returned tag is lower case. ok is false for any other address.
func splitMailboxAddress(addr string, mboxes []mbConfig) (mb mbConfig, tag string, ok bool) {
	addr = strings.ToLower(strings.TrimSpace(addr))
	at := strings.LastIndexByte(addr, '@')
	if at <= 0 {
		return mbConfig{}, "", false
	}
	local, domain := addr[:at], addr[at+1:]
	for _, m := range mboxes {
		base := strings.ToLower(m.Email)
		bat := strings.LastIndexByte(base, '@')
		if bat <= 0 || base[bat+1:] != domain {
			continue
		}
		bl := base[:bat]
		if local == bl {
			return m, "", true
		}
		if strings.HasPrefix(local, bl+"+") && len(local) > len(bl)+1 {
			return m, local[len(bl)+1:], true
		}
	}
	return mbConfig{}, "", false
}

// reopenTagRe is what reopen accepts as a +tag. alloc issues hex tags, so letters and
// digits cover every real one; anything else (notably % and _, which are LIKE
// wildcards in the corpus query) could widen a handle's read beyond its address.
var reopenTagRe = regexp.MustCompile(`^[a-z0-9]{1,64}$`)

func validTag(tag string) bool { return reopenTagRe.MatchString(tag) }
