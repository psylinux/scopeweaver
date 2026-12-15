// proto.go - the local wire protocol between the thin `mailotp` client and the
// `mailotp serve` daemon. One newline-delimited JSON request, one reply, over a
// unix socket on the data volume. This is deliberately not HTTP and not exposed
// on any network: agents on the same host read the synced corpus through it, and
// only the daemon ever opens IMAP.
package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Request is a single client call. Op selects the operation; the rest are the
// optional arguments each op reads.
type Request struct {
	Op string `json:"op"` // query | fetch | alloc | release | reopen | cred_save | cred_get | cred_list | mailboxes | ping
	// Address is, for fetch and query, the issued address whose mail to read
	// (only mail to that +tag, received within SinceSec, 15 minutes by default).
	Mailbox  string `json:"mailbox,omitempty"`
	From     string `json:"from,omitempty"`
	To       string `json:"to,omitempty"`
	Subject  string `json:"subject,omitempty"`
	Body     string `json:"body,omitempty"`
	Handle   string `json:"handle,omitempty"`
	Agent    string `json:"agent,omitempty"` // caller identity for read attribution (e.g. task id)
	SinceSec int    `json:"since_sec,omitempty"`
	Limit    int    `json:"limit,omitempty"`
	WaitSec  int    `json:"wait_sec,omitempty"`
	TTLSec   int    `json:"ttl_sec,omitempty"`
	NoPlus   bool   `json:"no_plus,omitempty"`
	MaxChars int    `json:"max_chars,omitempty"`
	Address  string `json:"address,omitempty"`  // fetch, query, reopen, cred_save, cred_get, cred_list
	Target   string `json:"target,omitempty"`   // alloc, cred_save, cred_get: the site the account is on
	Username string `json:"username,omitempty"` // alloc, cred_save, cred_get
	Password string `json:"password,omitempty"` // cred_save
	Note     string `json:"note,omitempty"`     // alloc, cred_save
	Tag      string `json:"tag,omitempty"`      // cred_list: the +tag of an address, without the plus
	Maker    string `json:"maker,omitempty"`    // cred_list: an agent label: accounts any of whose rows it wrote
	// Force lets reopen take an address mailotp has no record of (no ledger
	// row, no allocation, no mail): an account made before the ledger existed.
	// Every forced reopen is logged.
	Force bool `json:"force,omitempty"`
	// Mine makes cred_list list the caller's own accounts (those its Agent made)
	// when no address, target or username is given.
	Mine bool `json:"mine,omitempty"`
	// Operator allows a read with no handle and no address (a whole mailbox,
	// other tasks' mail included). Agents read their own address instead; every
	// operator read is logged.
	Operator bool `json:"operator,omitempty"`
}

// AccountView is one account in a cred_list reply: the newest ledger row of an
// address (or username) on a target, without its password, plus what the
// corpus holds for the address. Mail counts only what the corpus still keeps
// (messages are pruned after --retain-days), so 0 is not proof the account
// does not exist.
type AccountView struct {
	Address      string `json:"address,omitempty"`
	Username     string `json:"username,omitempty"`
	Target       string `json:"target"`
	Mailbox      string `json:"mailbox,omitempty"`
	Rows         int    `json:"rows"`
	LatestID     int64  `json:"latest_id"`
	LatestSource string `json:"latest_source"`
	LatestAgent  string `json:"latest_agent,omitempty"`
	LatestAt     string `json:"latest_at"`
	FirstAt      string `json:"first_at"`
	CreatedBy    string `json:"created_by,omitempty"` // the agent of the first row: who made the account
	Note         string `json:"note,omitempty"`       // the newest non-empty note of the account
	Mail         int    `json:"mail"`
	LastMailAt   string `json:"last_mail_at,omitempty"`
	LastMailFrom string `json:"last_mail_from,omitempty"` // sender domain only
	// MailKinds counts every kept message by kind (the kinds fetch reports:
	// invite, reset, code, verify, login, alert, other). MailLog lists the
	// newest ones, newest first, at most 20: when, sender domain, kind. Neither
	// carries a subject or a body, which can hold a code or a link.
	MailKinds map[string]int `json:"mail_kinds,omitempty"`
	MailLog   []MailRef      `json:"mail_log,omitempty"`
	Next      string         `json:"next,omitempty"` // filled in by the client: how to take the password
}

// MailRef is one kept message of an account, as cred list shows it.
type MailRef struct {
	At   string `json:"at,omitempty"`   // RFC 3339, UTC
	From string `json:"from,omitempty"` // sender domain only
	Kind string `json:"kind"`
}

// CredView is one credential ledger row as handed to the client.
type CredView struct {
	ID        int64  `json:"id"`
	Address   string `json:"address,omitempty"`
	Mailbox   string `json:"mailbox,omitempty"`
	Target    string `json:"target,omitempty"`
	Username  string `json:"username,omitempty"`
	Password  string `json:"password,omitempty"`
	Source    string `json:"source"`
	Agent     string `json:"agent,omitempty"`
	Note      string `json:"note,omitempty"`
	CreatedAt string `json:"created_at"`
	Next      string `json:"next,omitempty"` // filled in by the client
}

// MsgView is a message as handed to the client (body capped at MaxChars), with
// what it asks for already pulled out: kind, code, link (see actions.go).
type MsgView struct {
	Mailbox   string   `json:"mailbox"`
	Folder    string   `json:"folder"`
	From      string   `json:"from"`
	To        string   `json:"to"`
	Subject   string   `json:"subject"`
	Date      string   `json:"date"`
	Kind      string   `json:"kind"`                  // invite, reset, code, verify, login, alert, other
	Code      *string  `json:"code"`                  // the one-time code, null when the mail has none
	Link      *string  `json:"link"`                  // the action link, null when the mail has none
	Links     []string `json:"links"`                 // every action link, best first (at most five)
	FromSite  *bool    `json:"from_target,omitempty"` // the sender is the account's site; absent when the site is unknown
	Next      string   `json:"next"`                  // what to do with this mail
	Body      string   `json:"body"`
	Truncated bool     `json:"truncated,omitempty"`
}

// MailboxView is one mailbox's state in a `mailboxes` reply.
type MailboxView struct {
	Mailbox  string `json:"mailbox"`
	Address  string `json:"address"`
	State    string `json:"state"`
	Count    int    `json:"count"`
	LastDate string `json:"last_date,omitempty"`
}

// Response is the daemon's single reply to a Request.
type Response struct {
	OK        bool          `json:"ok"`
	Error     string        `json:"error,omitempty"`
	Messages  []MsgView     `json:"messages,omitempty"`
	Mailboxes []MailboxView `json:"mailboxes,omitempty"`
	Handle    string        `json:"handle,omitempty"`
	Address   string        `json:"address,omitempty"`
	Tag       string        `json:"tag,omitempty"`
	// Password is the one alloc issued, already recorded in the credential
	// ledger. Empty when the ledger is unavailable; Warning then says why.
	Password    string     `json:"password,omitempty"`
	Warning     string     `json:"warning,omitempty"`
	Credentials []CredView `json:"credentials,omitempty"`
	// Accounts is the cred_list reply. It never carries a password.
	Accounts []AccountView `json:"accounts,omitempty"`
	// Fix is, with Error, the command that fixes it (CLI words).
	Fix string `json:"fix,omitempty"`
	// Next is, on success, what to do now (CLI words): for a read, the next step
	// of its newest message, or how to get one when nothing matched.
	Next string `json:"next,omitempty"`
}

// defaultSocketPath is where the client looks for the daemon and where the
// daemon listens, overridable with MAILOTP_SOCKET.
func defaultSocketPath() string {
	if p := os.Getenv("MAILOTP_SOCKET"); p != "" {
		return p
	}
	return filepath.Join(defaultDataDir(), "mailotp.sock")
}

// defaultDBPath is the SQLite corpus location, overridable with MAILOTP_DB.
func defaultDBPath() string {
	if p := os.Getenv("MAILOTP_DB"); p != "" {
		return p
	}
	return filepath.Join(defaultDataDir(), "store.db")
}

// defaultCredDBPath is the credential ledger location, overridable with
// MAILOTP_CRED_DB. It sits with the shared secrets (BUGBOUNTY_SECRETS_DIR, else
// ~/.config/bugbounty) rather than on the data volume: what it holds is a
// secret, and it has to outlive the pruned corpus. In the scopeweaver container
// that folder is the host's ~/.config/bugbounty, bind-mounted.
func defaultCredDBPath() string {
	if p := os.Getenv("MAILOTP_CRED_DB"); p != "" {
		return p
	}
	dir := strings.TrimSpace(os.Getenv("BUGBOUNTY_SECRETS_DIR"))
	if dir == "" {
		home, err := os.UserHomeDir()
		if err != nil || home == "" {
			return ""
		}
		dir = filepath.Join(home, ".config", "bugbounty")
	}
	return filepath.Join(dir, "mailotp", "creds.db")
}

// defaultDataDir is the daemon's working directory, overridable with
// MAILOTP_DATA_DIR. In the scopeweaver container this resolves under the data
// volume so the corpus survives a recreate.
func defaultDataDir() string {
	if d := os.Getenv("MAILOTP_DATA_DIR"); d != "" {
		return d
	}
	return "/app/data/mailotp"
}

// roundtrip dials the daemon, sends one request, and returns its reply. The read
// deadline is sized to outlast a fetch --wait so a long block is not cut short.
func roundtrip(socketPath string, req Request) (Response, error) {
	conn, err := net.DialTimeout("unix", socketPath, 3*time.Second)
	if err != nil {
		return Response{}, fmt.Errorf("mailotp serve not reachable at %s: %w", socketPath, err)
	}
	defer conn.Close()

	readWindow := 30 * time.Second
	if req.WaitSec > 0 {
		readWindow = time.Duration(req.WaitSec+30) * time.Second
	}
	conn.SetDeadline(time.Now().Add(readWindow))

	enc, _ := json.Marshal(req)
	if _, err := conn.Write(append(enc, '\n')); err != nil {
		return Response{}, fmt.Errorf("write request: %w", err)
	}
	line, err := bufio.NewReader(conn).ReadBytes('\n')
	if err != nil && len(line) == 0 {
		return Response{}, fmt.Errorf("read reply: %w", err)
	}
	var resp Response
	if err := json.Unmarshal(line, &resp); err != nil {
		return Response{}, fmt.Errorf("decode reply: %w", err)
	}
	return resp, nil
}

// writeResponse marshals one reply and terminates it with a newline.
func writeResponse(conn net.Conn, resp Response) error {
	enc, err := json.Marshal(resp)
	if err != nil {
		enc, _ = json.Marshal(Response{Error: "encode reply: " + err.Error()})
	}
	_, err = conn.Write(append(enc, '\n'))
	return err
}
