// client_cmds.go - the agent-facing subcommands. Each builds one Request and
// round-trips it to the `mailotp serve` daemon over the unix socket, then prints
// the reply. None of them opens IMAP, with one deliberate exception: `fetch`
// falls back to a direct single-shot read (scanOnce) when the daemon is not
// running, so an agent is never left without a way to read a code during a
// rollout.
package main

import (
	"bufio"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/emersion/go-imap"
)

// filterFlags are the search flags shared by query and fetch.
type filterFlags struct {
	mailbox, from, to, subject, body, handle, agent *string
	since                                           *time.Duration
	limit, maxChars                                 *int
}

func addFilterFlags(fs *flag.FlagSet) *filterFlags {
	return &filterFlags{
		mailbox:  fs.String("mailbox", "", "mailbox slot, e.g. 01"),
		from:     fs.String("from", "", "only messages whose sender contains this substring"),
		to:       fs.String("to", "", "only messages whose To/Delivered-To contains this substring (e.g. +tag)"),
		subject:  fs.String("subject", "", "only messages whose subject contains this substring"),
		body:     fs.String("body", "", "only messages whose body contains this substring"),
		handle:   fs.String("handle", "", "read only the message for this allocation handle"),
		agent:    fs.String("agent", "", "caller identity for metrics attribution (defaults to $MAILOTP_AGENT / $ARTEX_TASK_ID)"),
		since:    fs.Duration("since", 0, "only messages received within this window, e.g. 15m"),
		limit:    fs.Int("limit", 10, "maximum messages to return"),
		maxChars: fs.Int("max-chars", defaultMaxChars, "truncate each body to this many characters"),
	}
}

func (ff *filterFlags) toRequest(op string) Request {
	req := Request{
		Op:       op,
		Mailbox:  *ff.mailbox,
		From:     *ff.from,
		To:       *ff.to,
		Subject:  *ff.subject,
		Body:     *ff.body,
		Handle:   *ff.handle,
		Agent:    resolveAgent(*ff.agent),
		Limit:    *ff.limit,
		MaxChars: *ff.maxChars,
	}
	if *ff.since > 0 {
		req.SinceSec = int(ff.since.Seconds())
	}
	return req
}

// resolveAgent determines the caller identity for metrics attribution without
// the agent having to pass --agent: an explicit flag wins, then the environment,
// then the task id in the working directory. ARTEX runs an agent's shell
// commands for a sign-up under /app/data/tasks/<id>/..., so a read made from
// there (the common case for fetch/query) is attributed to that task on its own.
// When none of these apply the label is empty and the daemon records "unknown".
func resolveAgent(flagVal string) string {
	if flagVal != "" {
		return flagVal
	}
	if v := os.Getenv("MAILOTP_AGENT"); v != "" {
		return v
	}
	if v := os.Getenv("ARTEX_TASK_ID"); v != "" {
		return v
	}
	if id := taskIDFromCwd(); id != "" {
		return "task" + id
	}
	return ""
}

// taskDirRe pulls the numeric task id out of a working directory like
// /app/data/tasks/16/i8464.
var taskDirRe = regexp.MustCompile(`(?:^|/)tasks/([0-9]+)(?:/|$)`)

func taskIDFromCwd() string {
	wd, err := os.Getwd()
	if err != nil {
		return ""
	}
	if m := taskDirRe.FindStringSubmatch(wd); m != nil {
		return m[1]
	}
	return ""
}

func cmdQuery(args []string) int {
	fs := flag.NewFlagSet("query", flag.ContinueOnError)
	ff := addFilterFlags(fs)
	socket := fs.String("socket", defaultSocketPath(), "daemon socket path")
	asJSON := fs.Bool("json", false, "print the result as JSON")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	resp, err := roundtrip(*socket, ff.toRequest("query"))
	if err != nil {
		fmt.Fprintf(os.Stderr, "mailotp query: %v\n", err)
		return 1
	}
	if resp.Error != "" {
		fmt.Fprintf(os.Stderr, "mailotp query: %s\n", resp.Error)
		return 1
	}
	printMessages(resp.Messages, *asJSON)
	return 0
}

func cmdFetch(args []string) int {
	fs := flag.NewFlagSet("fetch", flag.ContinueOnError)
	ff := addFilterFlags(fs)
	socket := fs.String("socket", defaultSocketPath(), "daemon socket path")
	wait := fs.Int("wait", 90, "seconds to wait for a matching message to arrive")
	asJSON := fs.Bool("json", false, "print the result as JSON")
	direct := fs.Bool("direct", false, "bypass the daemon and read IMAP directly (single shot)")
	grace := fs.Int("grace", 30, "direct mode: also accept a message received this many seconds before now")
	poll := fs.Int("poll", 5, "direct mode: seconds between IMAP polls")
	if err := fs.Parse(args); err != nil {
		return 2
	}

	if *direct {
		return cmdFetchDirect(*ff.mailbox, *ff.from, *ff.subject, *ff.to, *wait, *grace, *poll, *ff.maxChars, *asJSON)
	}

	req := ff.toRequest("fetch")
	req.WaitSec = *wait
	resp, err := roundtrip(*socket, req)
	if err != nil {
		fmt.Fprintf(os.Stderr, "mailotp fetch: daemon not reachable (%v); falling back to a direct IMAP read\n", err)
		return cmdFetchDirect(*ff.mailbox, *ff.from, *ff.subject, *ff.to, *wait, *grace, *poll, *ff.maxChars, *asJSON)
	}
	if resp.Error != "" {
		fmt.Fprintf(os.Stderr, "mailotp fetch: %s\n", resp.Error)
		return 1
	}
	if len(resp.Messages) == 0 {
		fmt.Fprintf(os.Stderr, "mailotp fetch: no message matched within %ds\n", *wait)
		return 2
	}
	printMessages(resp.Messages, *asJSON)
	return 0
}

func cmdAlloc(args []string) int {
	fs := flag.NewFlagSet("alloc", flag.ContinueOnError)
	mailbox := fs.String("mailbox", "", "mailbox slot to allocate from, e.g. 01 (required)")
	ttl := fs.Duration("ttl", 15*time.Minute, "how long the allocation (and any lease) stays valid")
	noPlus := fs.Bool("no-plus", false, "lease the whole mailbox instead of a +tag (for sites that reject +)")
	target := fs.String("target", "", "the site you are signing up on, https://<host> (required)")
	username := fs.String("username", "", "the username you will use, when the site has one apart from the address")
	note := fs.String("note", "", "what the account is for: '<role> of org <id>, <test>' (required)")
	agent := fs.String("agent", "", "caller identity (defaults to $MAILOTP_AGENT / $ARTEX_TASK_ID / the task dir)")
	socket := fs.String("socket", defaultSocketPath(), "daemon socket path")
	asJSON := fs.Bool("json", false, "print the result as JSON")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	slot := normalizeSlot(*mailbox)
	if slot == "" {
		fmt.Fprintln(os.Stderr, "mailotp alloc: --mailbox NN is required")
		return 2
	}
	if strings.TrimSpace(*target) == "" || strings.TrimSpace(*note) == "" {
		fmt.Fprintln(os.Stderr, "mailotp alloc: "+allocNeedsTargetAndNote)
		return 2
	}
	req := Request{Op: "alloc", Mailbox: slot, NoPlus: *noPlus, Target: *target, Username: *username, Note: *note, Agent: resolveAgent(*agent)}
	if *ttl > 0 {
		req.TTLSec = int(ttl.Seconds())
	}
	resp, err := roundtrip(*socket, req)
	if err != nil {
		fmt.Fprintf(os.Stderr, "mailotp alloc: %v\n", err)
		return 1
	}
	if resp.Error != "" {
		fmt.Fprintf(os.Stderr, "mailotp alloc: %s\n", resp.Error)
		return 1
	}
	printAllocation("alloc", resp, *asJSON)
	if !*asJSON {
		fmt.Fprintf(os.Stderr, "sign up with the address above, then: mailotp fetch --handle %s --wait 90\n", resp.Handle)
		if resp.Password != "" {
			fmt.Fprintf(os.Stderr, "use the password above, it is already recorded. If the site rejects it or sets another, record the one you used:\n  mailotp cred save --address %s --target <site> --password-stdin\n", resp.Address)
			fmt.Fprintf(os.Stderr, "when the account's role changes, record it: mailotp cred save --address %s --target <site> --note '<new role>'\n", resp.Address)
		}
	}
	return 0
}

// allocOut is the JSON shape of an alloc or reopen reply. handle, address and
// tag keep the keys alloc --json always printed.
type allocOut struct {
	Handle   string `json:"handle"`
	Address  string `json:"address"`
	Tag      string `json:"tag"`
	Password string `json:"password,omitempty"`
	Warning  string `json:"warning,omitempty"`
}

// printAllocation prints an alloc or reopen reply. The handle and address lines
// keep their original format, so a caller parsing them is unaffected; the
// password, when issued, is one more line.
func printAllocation(cmd string, resp Response, asJSON bool) {
	if asJSON {
		b, _ := json.Marshal(allocOut{Handle: resp.Handle, Address: resp.Address, Tag: resp.Tag, Password: resp.Password, Warning: resp.Warning})
		fmt.Println(string(b))
		return
	}
	fmt.Printf("handle:  %s\naddress: %s\n", resp.Handle, resp.Address)
	if resp.Password != "" {
		fmt.Printf("password: %s\n", resp.Password)
	}
	if resp.Warning != "" {
		fmt.Fprintf(os.Stderr, "mailotp %s: warning: %s\n", cmd, resp.Warning)
	}
}

func cmdReopen(args []string) int {
	fs := flag.NewFlagSet("reopen", flag.ContinueOnError)
	address := fs.String("address", "", "an address alloc issued before (required); one mailotp has no record of is refused")
	ttl := fs.Duration("ttl", 15*time.Minute, "how long the new handle (and any lease) stays valid")
	force := fs.Bool("force", false, "reopen an address mailotp has no record of: only for an account made before the credential ledger (logged)")
	agent := fs.String("agent", "", "caller identity (defaults to $MAILOTP_AGENT / $ARTEX_TASK_ID / the task dir)")
	socket := fs.String("socket", defaultSocketPath(), "daemon socket path")
	asJSON := fs.Bool("json", false, "print the result as JSON")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if strings.TrimSpace(*address) == "" {
		fmt.Fprintln(os.Stderr, "mailotp reopen: --address A is required")
		return 2
	}
	req := Request{Op: "reopen", Address: *address, Force: *force, Agent: resolveAgent(*agent)}
	if *ttl > 0 {
		req.TTLSec = int(ttl.Seconds())
	}
	resp, err := roundtrip(*socket, req)
	if err != nil {
		fmt.Fprintf(os.Stderr, "mailotp reopen: %v\n", err)
		return 1
	}
	if resp.Error != "" {
		fmt.Fprintf(os.Stderr, "mailotp reopen: %s\n", resp.Error)
		return 1
	}
	printAllocation("reopen", resp, *asJSON)
	if !*asJSON {
		fmt.Fprintf(os.Stderr, "trigger the email on the site, then: mailotp fetch --handle %s --wait 90\n", resp.Handle)
		if resp.Warning == "" {
			fmt.Fprintf(os.Stderr, "the recorded password: mailotp cred get --address %s --limit 1\n", resp.Address)
		} else {
			fmt.Fprintf(os.Stderr, "after a password reset, record the new one: mailotp cred save --address %s --target <site> --password-stdin --note '<role>, reset'\n", resp.Address)
		}
	}
	return 0
}

// cmdCred dispatches `mailotp cred save`, `cred get` and `cred list`.
func cmdCred(args []string) int {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "mailotp cred: save, get or list")
		return 2
	}
	switch args[0] {
	case "save":
		return cmdCredSave(args[1:])
	case "get":
		return cmdCredGet(args[1:])
	case "list":
		return cmdCredList(args[1:])
	default:
		fmt.Fprintf(os.Stderr, "mailotp cred: unknown subcommand %q (save, get or list)\n", args[0])
		return 2
	}
}

func cmdCredSave(args []string) int {
	fs := flag.NewFlagSet("cred save", flag.ContinueOnError)
	address := fs.String("address", "", "the address the account was created with")
	handle := fs.String("handle", "", "the alloc handle, instead of --address (only while the handle exists)")
	target := fs.String("target", "", "the site the account is on (required)")
	username := fs.String("username", "", "the username, when the site has one apart from the address")
	password := fs.String("password", "", "the password (prefer --password-stdin: a flag value shows in process lists)")
	fromStdin := fs.Bool("password-stdin", false, "read the password from the first line of stdin")
	note := fs.String("note", "", "free-text note: the account's role and organisation, or why the password changed. A note with no password annotates the recorded one")
	agent := fs.String("agent", "", "caller identity (defaults to $MAILOTP_AGENT / $ARTEX_TASK_ID / the task dir)")
	socket := fs.String("socket", defaultSocketPath(), "daemon socket path")
	asJSON := fs.Bool("json", false, "print the result as JSON")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if strings.TrimSpace(*target) == "" {
		fmt.Fprintln(os.Stderr, "mailotp cred save: --target is required")
		return 2
	}
	noteOnly := *password == "" && !*fromStdin && strings.TrimSpace(*note) != ""
	if *address == "" && *handle == "" && *username == "" {
		fmt.Fprintln(os.Stderr, "mailotp cred save: give --address, --handle or --username")
		return 2
	}
	pw := *password
	if *fromStdin {
		if pw != "" {
			fmt.Fprintln(os.Stderr, "mailotp cred save: give --password or --password-stdin, not both")
			return 2
		}
		line, err := bufio.NewReader(os.Stdin).ReadString('\n')
		if err != nil && err != io.EOF {
			fmt.Fprintf(os.Stderr, "mailotp cred save: read stdin: %v\n", err)
			return 1
		}
		pw = strings.TrimRight(line, "\r\n")
	}
	if pw == "" && !noteOnly {
		fmt.Fprintln(os.Stderr, "mailotp cred save: a password is required (--password-stdin or --password), or a --note alone to annotate the recorded one")
		return 2
	}
	req := Request{
		Op: "cred_save", Address: *address, Handle: *handle, Target: *target, Username: *username,
		Password: pw, Note: *note, Agent: resolveAgent(*agent),
	}
	resp, err := roundtrip(*socket, req)
	if err != nil {
		fmt.Fprintf(os.Stderr, "mailotp cred save: %v\n", err)
		return 1
	}
	if resp.Error != "" {
		fmt.Fprintf(os.Stderr, "mailotp cred save: %s\n", resp.Error)
		return 1
	}
	if len(resp.Credentials) == 0 {
		fmt.Fprintln(os.Stderr, "mailotp cred save: the daemon confirmed nothing")
		return 1
	}
	v := resp.Credentials[0]
	if *asJSON {
		b, _ := json.Marshal(v)
		fmt.Println(string(b))
		return 0
	}
	who := v.Address
	if who == "" {
		who = v.Username
	}
	if v.Source == credNoted {
		fmt.Printf("noted credential %d for %s on %s (same password, new note)\n", v.ID, who, v.Target)
		return 0
	}
	fmt.Printf("saved credential %d for %s on %s\n", v.ID, who, v.Target)
	return 0
}

func cmdCredList(args []string) int {
	fs := flag.NewFlagSet("cred list", flag.ContinueOnError)
	address := fs.String("address", "", "one address")
	target := fs.String("target", "", "the site, matched as a substring (mux.com finds https://api.mux.com)")
	username := fs.String("username", "", "the username")
	limit := fs.Int("limit", 50, "maximum accounts to list, newest first")
	agent := fs.String("agent", "", "caller identity (defaults to $MAILOTP_AGENT / $ARTEX_TASK_ID / the task dir)")
	socket := fs.String("socket", defaultSocketPath(), "daemon socket path")
	asJSON := fs.Bool("json", false, "print the result as JSON")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *address == "" && *target == "" && *username == "" {
		fmt.Fprintln(os.Stderr, "mailotp cred list: give --target, --address or --username")
		return 2
	}
	req := Request{Op: "cred_list", Address: *address, Target: *target, Username: *username, Limit: *limit, Agent: resolveAgent(*agent)}
	resp, err := roundtrip(*socket, req)
	if err != nil {
		fmt.Fprintf(os.Stderr, "mailotp cred list: %v\n", err)
		return 1
	}
	if resp.Error != "" {
		fmt.Fprintf(os.Stderr, "mailotp cred list: %s\n", resp.Error)
		return 1
	}
	if len(resp.Accounts) == 0 {
		fmt.Fprintln(os.Stderr, "mailotp cred list: no account matched")
		return 2
	}
	printAccounts(resp.Accounts, *asJSON)
	return 0
}

// printAccounts prints a cred list reply: one block per account, newest first,
// with no password in it.
func printAccounts(accts []AccountView, asJSON bool) {
	if asJSON {
		b, _ := json.Marshal(accts)
		fmt.Println(string(b))
		return
	}
	for i, a := range accts {
		if i > 0 {
			fmt.Println()
		}
		who := a.Address
		if who == "" {
			who = "username " + a.Username
		} else if a.Username != "" {
			who += " (username " + a.Username + ")"
		}
		fmt.Printf("%s on %s\n", who, a.Target)
		if a.CreatedBy != "" {
			fmt.Printf("  made:   by %s at %s\n", a.CreatedBy, a.FirstAt)
		}
		by := ""
		if a.LatestAgent != "" {
			by = " by " + a.LatestAgent
		}
		fmt.Printf("  latest: id %d, %s%s at %s (%d row(s) since %s)\n", a.LatestID, a.LatestSource, by, a.LatestAt, a.Rows, a.FirstAt)
		note := a.Note
		if note == "" {
			note = "(none: role unknown)"
		}
		fmt.Printf("  note:   %s\n", note)
		if a.Mail > 0 {
			fmt.Printf("  mail:   %d kept, newest %s from %s\n", a.Mail, a.LastMailAt, a.LastMailFrom)
		} else if a.Address != "" {
			fmt.Println("  mail:   none kept (mail is pruned after a few days; none at all for a new account means the sign-up may not have happened)")
		}
	}
	fmt.Fprintln(os.Stderr, "\npasswords are not listed. Take the one you need: mailotp cred get --address <address> --limit 1")
}

func cmdCredGet(args []string) int {
	fs := flag.NewFlagSet("cred get", flag.ContinueOnError)
	address := fs.String("address", "", "the address the account was created with")
	target := fs.String("target", "", "the site, matched as a substring (example.com finds https://app.example.com)")
	username := fs.String("username", "", "the username")
	limit := fs.Int("limit", 20, "maximum rows to return, newest first")
	agent := fs.String("agent", "", "caller identity (defaults to $MAILOTP_AGENT / $ARTEX_TASK_ID / the task dir)")
	socket := fs.String("socket", defaultSocketPath(), "daemon socket path")
	asJSON := fs.Bool("json", false, "print the result as JSON")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *address == "" && *target == "" && *username == "" {
		fmt.Fprintln(os.Stderr, "mailotp cred get: give --address, --target or --username")
		return 2
	}
	req := Request{Op: "cred_get", Address: *address, Target: *target, Username: *username, Limit: *limit, Agent: resolveAgent(*agent)}
	resp, err := roundtrip(*socket, req)
	if err != nil {
		fmt.Fprintf(os.Stderr, "mailotp cred get: %v\n", err)
		return 1
	}
	if resp.Error != "" {
		fmt.Fprintf(os.Stderr, "mailotp cred get: %s\n", resp.Error)
		return 1
	}
	if len(resp.Credentials) == 0 {
		fmt.Fprintln(os.Stderr, "mailotp cred get: no credential matched")
		return 2
	}
	printCredentials(resp.Credentials, *asJSON)
	return 0
}

// printCredentials prints ledger rows, newest first. The first row for an
// account is the password to use now; older rows are its history.
func printCredentials(rows []CredView, asJSON bool) {
	if asJSON {
		b, _ := json.Marshal(rows)
		fmt.Println(string(b))
		return
	}
	for i, r := range rows {
		if i > 0 {
			fmt.Println()
		}
		fmt.Printf("id:       %d\ntarget:   %s\n", r.ID, r.Target)
		if r.Address != "" {
			fmt.Printf("address:  %s\n", r.Address)
		}
		if r.Username != "" {
			fmt.Printf("username: %s\n", r.Username)
		}
		fmt.Printf("password: %s\n", r.Password)
		by := ""
		if r.Agent != "" {
			by = " by " + r.Agent
		}
		fmt.Printf("source:   %s%s at %s\n", r.Source, by, r.CreatedAt)
		if r.Note != "" {
			fmt.Printf("note:     %s\n", r.Note)
		}
	}
}

func cmdRelease(args []string) int {
	fs := flag.NewFlagSet("release", flag.ContinueOnError)
	handle := fs.String("handle", "", "allocation handle to release (required)")
	socket := fs.String("socket", defaultSocketPath(), "daemon socket path")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *handle == "" {
		fmt.Fprintln(os.Stderr, "mailotp release: --handle H is required")
		return 2
	}
	resp, err := roundtrip(*socket, Request{Op: "release", Handle: *handle})
	if err != nil {
		fmt.Fprintf(os.Stderr, "mailotp release: %v\n", err)
		return 1
	}
	if resp.Error != "" {
		fmt.Fprintf(os.Stderr, "mailotp release: %s\n", resp.Error)
		return 1
	}
	fmt.Println("released")
	return 0
}

func cmdMailboxes(args []string) int {
	fs := flag.NewFlagSet("mailboxes", flag.ContinueOnError)
	socket := fs.String("socket", defaultSocketPath(), "daemon socket path")
	asJSON := fs.Bool("json", false, "print the result as JSON")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	resp, err := roundtrip(*socket, Request{Op: "mailboxes"})
	if err != nil {
		// Daemon down: fall back to listing what is configured.
		mbs := configuredMailboxes()
		if len(mbs) == 0 {
			fmt.Fprintln(os.Stderr, "mailotp mailboxes: none configured (ARTEX_MAIL_<NN>_EMAIL in secrets.yaml)")
			return 2
		}
		for _, mb := range mbs {
			state := "ready"
			if mb.Pass == "" {
				state = "no app password"
			}
			fmt.Printf("%s  %s  (%s, daemon down)\n", mb.Slot, mb.Email, state)
		}
		return 0
	}
	if resp.Error != "" {
		fmt.Fprintf(os.Stderr, "mailotp mailboxes: %s\n", resp.Error)
		return 1
	}
	if *asJSON {
		b, _ := json.Marshal(resp.Mailboxes)
		fmt.Println(string(b))
		return 0
	}
	for _, v := range resp.Mailboxes {
		last := ""
		if v.LastDate != "" {
			last = ", last " + v.LastDate
		}
		fmt.Printf("%s  %s  (%d msgs synced%s)\n", v.Mailbox, v.Address, v.Count, last)
	}
	return 0
}

// cmdFetchDirect is the single-shot direct IMAP read used by `fetch --direct`
// and as the daemon-down fallback. It is the only client path that opens IMAP.
func cmdFetchDirect(mailbox, fromF, subjF, toF string, wait, grace, poll, maxChars int, asJSON bool) int {
	slot := normalizeSlot(mailbox)
	if slot == "" {
		fmt.Fprintln(os.Stderr, "mailotp fetch --direct: --mailbox NN is required")
		return 2
	}
	email, pass := mailboxCreds(slot)
	if email == "" || pass == "" {
		fmt.Fprintf(os.Stderr, "mailotp fetch: mailbox %s is not configured\n", slot)
		return 1
	}
	initCharset()
	c, err := imapDialLogin(email, pass)
	if err != nil {
		fmt.Fprintf(os.Stderr, "mailotp fetch: %v\n", err)
		return 1
	}
	defer c.Logout()

	section := &imap.BodySectionName{}
	start := time.Now()
	deadline := start.Add(time.Duration(wait) * time.Second)
	floor := start.Add(-time.Duration(grace) * time.Second)
	seen := map[uint32]bool{}
	for {
		m, err := scanOnce(c, section, seen, floor, fromF, subjF, toF, maxChars)
		if err != nil {
			fmt.Fprintf(os.Stderr, "mailotp fetch: %v\n", err)
			return 1
		}
		if m != nil {
			printDirect(slot, m, asJSON)
			return 0
		}
		if !time.Now().Before(deadline) {
			break
		}
		time.Sleep(time.Duration(poll) * time.Second)
	}
	fmt.Fprintf(os.Stderr, "mailotp fetch: no message for mailbox %s within %ds\n", slot, wait)
	return 2
}

func printMessages(msgs []MsgView, asJSON bool) {
	if asJSON {
		b, _ := json.Marshal(msgs)
		fmt.Println(string(b))
		return
	}
	for i, m := range msgs {
		if i > 0 {
			fmt.Println("\n----------------------------------------")
		}
		fmt.Printf("Mailbox: %s\nFolder:  %s\nFrom:    %s\nTo:      %s\nDate:    %s\nSubject: %s\n\n%s\n",
			m.Mailbox, m.Folder, m.From, m.To, m.Date, m.Subject, m.Body)
		if m.Truncated {
			fmt.Fprintln(os.Stderr, "[body truncated; raise --max-chars to see more]")
		}
	}
}

func printDirect(slot string, m *mailMsg, asJSON bool) {
	if asJSON {
		b, _ := json.Marshal(map[string]any{
			"mailbox": slot, "from": m.from, "to": m.to, "date": m.date.Format(time.RFC3339),
			"subject": m.subject, "body": m.body, "truncated": m.truncated,
		})
		fmt.Println(string(b))
		return
	}
	fmt.Printf("Mailbox: %s\nFrom:    %s\nTo:      %s\nDate:    %s\nSubject: %s\n\n%s\n",
		slot, m.from, m.to, m.date.Format(time.RFC3339), m.subject, m.body)
	if m.truncated {
		fmt.Fprintln(os.Stderr, "[body truncated; raise --max-chars to see more]")
	}
}
