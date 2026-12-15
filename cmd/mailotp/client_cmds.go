// client_cmds.go - the agent-facing subcommands. Each builds one Request and
// round-trips it to the `mailotp serve` daemon over the unix socket, then prints
// the reply (see client_out.go for the shape every reply takes). None of them
// opens IMAP, with one deliberate exception: `fetch` falls back to a direct
// single-shot read (scanOnce) when the daemon is not running, so an agent is
// never left without a way to read a code during a rollout.
package main

import (
	"bufio"
	"flag"
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/emersion/go-imap"
)

// replyMaxChars is how much of each body a read prints by default: the code
// and links are pulled out of the whole stored body first, so the body is
// only there for the rare mail they miss.
const replyMaxChars = 2000

// filterFlags are the search flags shared by query and fetch.
type filterFlags struct {
	address, mailbox, from, to, subject, body, handle, agent *string
	operator                                                 *bool
	since                                                    *time.Duration
	limit, maxChars                                          *int
}

func addFilterFlags(fs *flag.FlagSet) *filterFlags {
	return &filterFlags{
		address:  fs.String("address", "", "read the mail of this address (one alloc gave you), received within --since"),
		handle:   fs.String("handle", "", "read the mail of this alloc/reopen handle, received after the handle was made"),
		since:    fs.Duration("since", 0, "with --address: how far back to look (default 15m); otherwise only messages dated within it"),
		mailbox:  fs.String("mailbox", "", "operator only (with --operator): a whole mailbox slot, e.g. 01"),
		operator: fs.Bool("operator", false, "operator only: read without --address or --handle (other agents' mail too; logged)"),
		from:     fs.String("from", "", "only messages whose sender contains this"),
		to:       fs.String("to", "", "only messages whose To/Delivered-To contains this"),
		subject:  fs.String("subject", "", "only messages whose subject contains this"),
		body:     fs.String("body", "", "only messages whose body contains this"),
		agent:    fs.String("agent", "", "who you are, for the logs (defaults to $MAILOTP_AGENT / $ARTEX_TASK_ID / the task dir)"),
		limit:    fs.Int("limit", 10, "maximum messages to return, newest first"),
		maxChars: fs.Int("max-chars", replyMaxChars, "print at most this much of each body (code and links come from the whole body)"),
	}
}

func (ff *filterFlags) toRequest(op string) Request {
	req := Request{
		Op:       op,
		Address:  strings.TrimSpace(*ff.address),
		Mailbox:  *ff.mailbox,
		From:     *ff.from,
		To:       *ff.to,
		Subject:  *ff.subject,
		Body:     *ff.body,
		Handle:   strings.TrimSpace(*ff.handle),
		Operator: *ff.operator,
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

const fetchAbout = `mailotp fetch: read the mail of your account, waiting for it to arrive.

  mailotp fetch --address <address> --wait 90           mail to that address from the last 15 minutes (--since)
  mailotp fetch --handle <handle> --wait 90             mail that arrived after alloc/reopen made the handle
  CODE=$(mailotp fetch --address <a> --wait 90 --code-only)   just the newest code (--link-only: the link)

Each message comes with kind (invite, reset, code, verify, login, alert, other), code, link,
whether it came from the account's site, and next: what to do with it. Newest first.
Exit 2 when nothing arrived within --wait. Reading a whole mailbox needs --operator (logged).`

const queryAbout = `mailotp query: like fetch, but answers at once (no --wait).

  mailotp query --address <address> [--since 1h]
  mailotp query --operator --mailbox 01 --from <site> --since 1h    operator only, logged`

// readCmd is query and fetch: the same read, fetch waiting for a message.
func readCmd(op string, args []string) int {
	asJSON := wantsJSON(args)
	fs := flag.NewFlagSet(op, flag.ContinueOnError)
	ff := addFilterFlags(fs)
	socket := fs.String("socket", defaultSocketPath(), "daemon socket path")
	fs.Bool("json", false, "print one JSON array of messages ([] when none)")
	codeOnly := fs.Bool("code-only", false, "print only the newest message's code (exit 2 if none)")
	linkOnly := fs.Bool("link-only", false, "print only the newest message's action link (exit 2 if none)")
	wait, direct, grace, poll := new(int), new(bool), new(int), new(int)
	about := queryAbout
	if op == "fetch" {
		about = fetchAbout
		fs.IntVar(wait, "wait", 90, "seconds to wait for a matching message to arrive")
		fs.BoolVar(direct, "direct", false, "bypass the daemon and read IMAP directly (single shot)")
		fs.IntVar(grace, "grace", 30, "direct mode without --address: also accept a message received this many seconds before now")
		fs.IntVar(poll, "poll", 5, "direct mode: seconds between IMAP polls")
	}
	if ok, code := parseFlags(fs, args, about, asJSON); !ok {
		return code
	}
	req := ff.toRequest(op)
	req.WaitSec = *wait
	// A read with no address and no handle goes to the daemon anyway: it
	// refuses it and logs the attempt, so the operator sees which agent still
	// reads whole mailboxes.
	if *direct {
		return readDirect(op, req, *grace, *poll, asJSON)
	}
	resp, err := roundtrip(*socket, req)
	if err != nil {
		if op == "fetch" && (req.Address != "" || req.Operator) {
			fmt.Fprintf(os.Stderr, "mailotp fetch: daemon not reachable (%v); falling back to a direct IMAP read\n", err)
			return readDirect(op, req, *grace, *poll, asJSON)
		}
		return fail(op, asJSON, 1, err.Error(), daemonDownFix)
	}
	if resp.Error != "" {
		return fail(op, asJSON, 1, resp.Error, resp.Fix)
	}
	if resp.Warning != "" {
		fmt.Fprintf(os.Stderr, "mailotp %s: warning: %s\n", op, resp.Warning)
	}
	if *codeOnly || *linkOnly {
		return printOne(op, resp, *codeOnly)
	}
	if len(resp.Messages) == 0 {
		printMessages(nil, asJSON)
		msg := "no message matched"
		if op == "fetch" {
			msg = fmt.Sprintf("no message matched within %ds", req.WaitSec)
		}
		fmt.Fprintf(os.Stderr, "mailotp %s: %s\n", op, msg)
		printNext(resp.Next)
		return 2
	}
	printMessages(resp.Messages, asJSON)
	if !asJSON {
		printNext(resp.Next)
	}
	return 0
}

// printOne prints the newest message's code or link alone, for X=$(...).
func printOne(op string, resp Response, code bool) int {
	what := "link"
	if code {
		what = "code"
	}
	for _, m := range resp.Messages {
		if code && m.Code != nil {
			fmt.Println(*m.Code)
			return 0
		}
		if !code && m.Link != nil {
			fmt.Println(*m.Link)
			return 0
		}
	}
	msg := fmt.Sprintf("no %s in %d message(s)", what, len(resp.Messages))
	fmt.Fprintf(os.Stderr, "mailotp %s: %s\n", op, msg)
	if len(resp.Messages) > 0 {
		printNext("read the mail without --" + what + "-only to see what it asks for")
	} else {
		printNext(resp.Next)
	}
	return 2
}

func cmdQuery(args []string) int { return readCmd("query", args) }
func cmdFetch(args []string) int { return readCmd("fetch", args) }

const allocAbout = `mailotp alloc: a new address and password for one account on one site.

  mailotp alloc --mailbox 01 --target https://<host> --note '<role> of org <id>, <test>'

Prints handle, address and password; the password is recorded before it is printed. Sign up with
both, then read the mail: mailotp fetch --address <address> --wait 90. Anyone you invite is a new
account too: alloc it first (mailbox 02). --target and --note are required: without them the
account and its password cannot be found again.`

func cmdAlloc(args []string) int {
	asJSON := wantsJSON(args)
	fs := flag.NewFlagSet("alloc", flag.ContinueOnError)
	mailbox := fs.String("mailbox", "", "mailbox slot to allocate from, e.g. 01 (required)")
	ttl := fs.Duration("ttl", 15*time.Minute, "how long the handle (and any lease) stays valid; the address and password stay forever")
	noPlus := fs.Bool("no-plus", false, "lease the whole mailbox instead of a +tag (for sites that reject +)")
	target := fs.String("target", "", "the site you are signing up on, https://<host> (required)")
	username := fs.String("username", "", "the username you will use, when the site has one apart from the address")
	note := fs.String("note", "", "what the account is for: '<role> of org <id>, <test>' (required)")
	agent := fs.String("agent", "", "who you are, for the logs (defaults to $MAILOTP_AGENT / $ARTEX_TASK_ID / the task dir)")
	socket := fs.String("socket", defaultSocketPath(), "daemon socket path")
	fs.Bool("json", false, "print one JSON object: handle, address, tag, password, next")
	if ok, code := parseFlags(fs, args, allocAbout, asJSON); !ok {
		return code
	}
	slot := normalizeSlot(*mailbox)
	if slot == "" {
		return fail("alloc", asJSON, 2, "--mailbox NN is required", allocFix)
	}
	if strings.TrimSpace(*target) == "" || strings.TrimSpace(*note) == "" {
		return fail("alloc", asJSON, 2, allocNeedsTargetAndNote, allocFix)
	}
	req := Request{Op: "alloc", Mailbox: slot, NoPlus: *noPlus, Target: *target, Username: *username, Note: *note, Agent: resolveAgent(*agent)}
	if *ttl > 0 {
		req.TTLSec = int(ttl.Seconds())
	}
	resp, err := roundtrip(*socket, req)
	if err != nil {
		return fail("alloc", asJSON, 1, err.Error(), daemonDownFix)
	}
	if resp.Error != "" {
		return fail("alloc", asJSON, 1, resp.Error, resp.Fix)
	}
	printAllocation("alloc", resp, asJSON)
	if !asJSON && resp.Password != "" {
		fmt.Fprintf(os.Stderr, "the password above is recorded. If the site rejects it or sets another, record the one you used:\n"+
			"  printf '%%s' \"$PW\" | mailotp cred save --address %s --target %s --password-stdin\n", resp.Address, normalizeTarget(*target))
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
	Next     string `json:"next,omitempty"`
}

// printAllocation prints an alloc or reopen reply. The handle and address lines
// keep their original format, so a caller parsing them is unaffected; the
// password, when issued, is one more line.
func printAllocation(cmd string, resp Response, asJSON bool) {
	if asJSON {
		printJSON(allocOut{Handle: resp.Handle, Address: resp.Address, Tag: resp.Tag, Password: resp.Password, Warning: resp.Warning, Next: resp.Next})
		return
	}
	fmt.Printf("handle:  %s\naddress: %s\n", resp.Handle, resp.Address)
	if resp.Password != "" {
		fmt.Printf("password: %s\n", resp.Password)
	}
	if resp.Warning != "" {
		fmt.Fprintf(os.Stderr, "mailotp %s: warning: %s\n", cmd, resp.Warning)
	}
	printNext(resp.Next)
}

const reopenAbout = `mailotp reopen: a new handle for an address used before, to receive a login code or a reset mail.

  mailotp reopen --address <address>      then: mailotp fetch --handle <h> --wait 90

Usually fetch --address <address> --since 15m is simpler: it needs no handle.
reopen refuses an address mailotp never issued; --force (logged) is for an account made before the ledger.`

func cmdReopen(args []string) int {
	asJSON := wantsJSON(args)
	fs := flag.NewFlagSet("reopen", flag.ContinueOnError)
	address := fs.String("address", "", "an address alloc issued before (required); one mailotp has no record of is refused")
	ttl := fs.Duration("ttl", 15*time.Minute, "how long the new handle (and any lease) stays valid")
	force := fs.Bool("force", false, "reopen an address mailotp has no record of: only for an account made before the credential ledger (logged)")
	agent := fs.String("agent", "", "who you are, for the logs (defaults to $MAILOTP_AGENT / $ARTEX_TASK_ID / the task dir)")
	socket := fs.String("socket", defaultSocketPath(), "daemon socket path")
	fs.Bool("json", false, "print one JSON object: handle, address, tag, warning, next")
	if ok, code := parseFlags(fs, args, reopenAbout, asJSON); !ok {
		return code
	}
	if strings.TrimSpace(*address) == "" {
		return fail("reopen", asJSON, 2, "--address A is required", "mailotp cred list (your accounts and their addresses)")
	}
	req := Request{Op: "reopen", Address: *address, Force: *force, Agent: resolveAgent(*agent)}
	if *ttl > 0 {
		req.TTLSec = int(ttl.Seconds())
	}
	resp, err := roundtrip(*socket, req)
	if err != nil {
		return fail("reopen", asJSON, 1, err.Error(), daemonDownFix)
	}
	if resp.Error != "" {
		return fail("reopen", asJSON, 1, resp.Error, resp.Fix)
	}
	printAllocation("reopen", resp, asJSON)
	return 0
}

// cmdCred dispatches `mailotp cred save`, `cred get` and `cred list`.
func cmdCred(args []string) int {
	subs := []string{"cred list", "cred get", "cred save"}
	if len(args) == 0 {
		return fail("cred", wantsJSON(args), 2, "cred needs list, get or save", "mailotp cred list   (then: mailotp cred get --address <a> --password-only)")
	}
	switch args[0] {
	case "save":
		return cmdCredSave(args[1:])
	case "get":
		return cmdCredGet(args[1:])
	case "list", "ls":
		return cmdCredList(args[1:])
	case "-h", "--help", "-help", "help":
		os.Stderr.WriteString(credListAbout + "\n\n" + credGetAbout + "\n\n" + credSaveAbout + "\n")
		return 0
	default:
		return unknownCommand("cred", args[0], subs)
	}
}

const credSaveAbout = `mailotp cred save: record a password that changed, or a new role, for an account.

  printf '%s' "$NEWPW" | mailotp cred save --address <a> --target https://<host> --password-stdin --note '<why>'
  mailotp cred save --address <a> --target https://<host> --note '<new role>'      (same password, new note)

Do it at once after a reset or a role change: other agents use the same accounts.`

func cmdCredSave(args []string) int {
	asJSON := wantsJSON(args)
	fs := flag.NewFlagSet("cred save", flag.ContinueOnError)
	address := fs.String("address", "", "the address the account was created with")
	handle := fs.String("handle", "", "the alloc handle, instead of --address (only while the handle exists)")
	target := fs.String("target", "", "the site the account is on, https://<host> (required)")
	username := fs.String("username", "", "the username, when the site has one apart from the address")
	password := fs.String("password", "", "the password (prefer --password-stdin: a flag value shows in process lists)")
	fromStdin := fs.Bool("password-stdin", false, "read the password from the first line of stdin")
	note := fs.String("note", "", "the account's role and organisation, or why the password changed. A note with no password annotates the recorded one")
	agent := fs.String("agent", "", "who you are, for the logs (defaults to $MAILOTP_AGENT / $ARTEX_TASK_ID / the task dir)")
	socket := fs.String("socket", defaultSocketPath(), "daemon socket path")
	fs.Bool("json", false, "print one JSON object: the recorded row, without its password")
	if ok, code := parseFlags(fs, args, credSaveAbout, asJSON); !ok {
		return code
	}
	if strings.TrimSpace(*target) == "" {
		return fail("cred save", asJSON, 2, "--target is required", "add --target https://<host>")
	}
	noteOnly := *password == "" && !*fromStdin && strings.TrimSpace(*note) != ""
	if *address == "" && *handle == "" && *username == "" {
		return fail("cred save", asJSON, 2, "give --address, --handle or --username", "mailotp cred list (your accounts and their addresses)")
	}
	pw := *password
	if *fromStdin {
		if pw != "" {
			return fail("cred save", asJSON, 2, "give --password or --password-stdin, not both", "")
		}
		line, err := bufio.NewReader(os.Stdin).ReadString('\n')
		if err != nil && err != io.EOF {
			return fail("cred save", asJSON, 1, "read stdin: "+err.Error(), "")
		}
		pw = strings.TrimRight(line, "\r\n")
	}
	if pw == "" && !noteOnly {
		return fail("cred save", asJSON, 2, "a password is required (--password-stdin or --password), or a --note alone to annotate the recorded one",
			"printf '%s' \"$NEWPW\" | mailotp cred save --address <a> --target https://<host> --password-stdin --note '<why>'")
	}
	req := Request{
		Op: "cred_save", Address: *address, Handle: *handle, Target: *target, Username: *username,
		Password: pw, Note: *note, Agent: resolveAgent(*agent),
	}
	resp, err := roundtrip(*socket, req)
	if err != nil {
		return fail("cred save", asJSON, 1, err.Error(), daemonDownFix)
	}
	if resp.Error != "" {
		return fail("cred save", asJSON, 1, resp.Error, resp.Fix)
	}
	if len(resp.Credentials) == 0 {
		return fail("cred save", asJSON, 1, "the daemon confirmed nothing", daemonDownFix)
	}
	v := resp.Credentials[0]
	v.Next = resp.Next
	if asJSON {
		printJSON(v)
		return 0
	}
	who := v.Address
	if who == "" {
		who = v.Username
	}
	if v.Source == credNoted {
		fmt.Printf("noted credential %d for %s on %s (same password, new note)\n", v.ID, who, v.Target)
	} else {
		fmt.Printf("saved credential %d for %s on %s\n", v.ID, who, v.Target)
	}
	printNext(resp.Next)
	return 0
}

const credListAbout = `mailotp cred list: the accounts, without passwords.

  mailotp cred list                          the accounts you made (by your agent label)
  mailotp cred list --target <site name>     every account on a site: mux finds https://dashboard.mux.com
  mailotp cred list --address <a>            one account
  mailotp cred list --tag <tag>              the account whose address carries +tag (without the plus)
  mailotp cred list --maker <agent>          the accounts that agent made or wrote a row for

Each comes with who made it, its role note and the mail kept for it by kind (the kinds fetch
reports: invite, reset, code, verify, login, alert, other). Then take one password:
PW=$(mailotp cred get --address <a> --password-only)`

func cmdCredList(args []string) int {
	asJSON := wantsJSON(args)
	fs := flag.NewFlagSet("cred list", flag.ContinueOnError)
	address := fs.String("address", "", "one address")
	target := fs.String("target", "", "the site, by host or part of it (https://api.mux.com/x, api.mux.com and mux all find https://api.mux.com)")
	username := fs.String("username", "", "the username")
	tag := fs.String("tag", "", "the +tag of an address, without the plus (+ab12cd34)")
	maker := fs.String("maker", "", "an agent label: accounts that agent made or wrote a row for")
	limit := fs.Int("limit", 50, "maximum accounts to list, newest first")
	agent := fs.String("agent", "", "who you are, for the logs and for 'your' accounts (defaults to $MAILOTP_AGENT / $ARTEX_TASK_ID / the task dir)")
	socket := fs.String("socket", defaultSocketPath(), "daemon socket path")
	fs.Bool("json", false, "print one JSON array of accounts ([] when none)")
	if ok, code := parseFlags(fs, args, credListAbout, asJSON); !ok {
		return code
	}
	req := Request{Op: "cred_list", Address: *address, Target: *target, Username: *username,
		Tag: *tag, Maker: *maker, Limit: *limit, Agent: resolveAgent(*agent)}
	req.Mine = *address == "" && *target == "" && *username == "" && *tag == "" && *maker == ""
	resp, err := roundtrip(*socket, req)
	if err != nil {
		return fail("cred list", asJSON, 1, err.Error(), daemonDownFix)
	}
	if resp.Error != "" {
		return fail("cred list", asJSON, 1, resp.Error, resp.Fix)
	}
	if len(resp.Accounts) == 0 {
		if asJSON {
			printJSON([]AccountView{})
		}
		fmt.Fprintln(os.Stderr, "mailotp cred list: no account matched")
		printNext(resp.Next)
		return 2
	}
	printAccounts(resp.Accounts, asJSON)
	return 0
}

// accountNext is how to take one account's password.
func accountNext(a AccountView) string {
	if a.Address != "" {
		return "PW=$(mailotp cred get --address " + a.Address + " --password-only)"
	}
	return "PW=$(mailotp cred get --username " + a.Username + " --target " + a.Target + " --password-only)"
}

// printAccounts prints a cred list reply: one block per account, newest first,
// with no password in it.
func printAccounts(accts []AccountView, asJSON bool) {
	for i := range accts {
		accts[i].Next = accountNext(accts[i])
	}
	if asJSON {
		printJSON(accts)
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
			fmt.Printf("  mail:   %d kept (%s), newest %s from %s\n", a.Mail, kindSummary(a.MailKinds), a.LastMailAt, a.LastMailFrom)
		} else if a.Address != "" {
			fmt.Println("  mail:   none kept (mail is pruned after a few days; none at all for a new account means the sign-up may not have happened)")
		}
		fmt.Printf("  use:    %s\n", a.Next)
	}
	fmt.Fprintln(os.Stderr, "\npasswords are not listed: take the one you need with the 'use' line of its account")
}

const credGetAbout = `mailotp cred get: the password of an account.

  PW=$(mailotp cred get --address <a> --password-only)     the current password alone, for a variable
  mailotp cred get --address <a> --limit 1 --json           the current row (password, site, note)

The first row of an account is its current password; older rows are its history.
Never write a password into a finding, report, note or chat.`

func cmdCredGet(args []string) int {
	asJSON := wantsJSON(args)
	fs := flag.NewFlagSet("cred get", flag.ContinueOnError)
	address := fs.String("address", "", "the address the account was created with")
	target := fs.String("target", "", "the site, by host or part of it")
	username := fs.String("username", "", "the username")
	limit := fs.Int("limit", 20, "maximum rows to return, newest first")
	pwOnly := fs.Bool("password-only", false, "print only the current password of one account (needs --address, or --username)")
	agent := fs.String("agent", "", "who you are, for the logs (defaults to $MAILOTP_AGENT / $ARTEX_TASK_ID / the task dir)")
	socket := fs.String("socket", defaultSocketPath(), "daemon socket path")
	fs.Bool("json", false, "print one JSON array of rows ([] when none)")
	if ok, code := parseFlags(fs, args, credGetAbout, asJSON); !ok {
		return code
	}
	if *address == "" && *target == "" && *username == "" {
		return fail("cred get", asJSON, 2, "give --address, --target or --username",
			"mailotp cred list (find the account), then mailotp cred get --address <a> --password-only")
	}
	if *pwOnly && *address == "" && *username == "" {
		return fail("cred get", asJSON, 2, "--password-only needs one account: --address (or --username)", "mailotp cred list --target "+*target)
	}
	req := Request{Op: "cred_get", Address: *address, Target: *target, Username: *username, Limit: *limit, Agent: resolveAgent(*agent)}
	if *pwOnly {
		req.Limit = 1
	}
	resp, err := roundtrip(*socket, req)
	if err != nil {
		return fail("cred get", asJSON && !*pwOnly, 1, err.Error(), daemonDownFix)
	}
	if resp.Error != "" {
		return fail("cred get", asJSON && !*pwOnly, 1, resp.Error, resp.Fix)
	}
	if len(resp.Credentials) == 0 {
		if asJSON && !*pwOnly {
			printJSON([]CredView{})
		}
		fmt.Fprintln(os.Stderr, "mailotp cred get: no credential matched")
		printNext(resp.Next)
		return 2
	}
	if *pwOnly {
		fmt.Println(resp.Credentials[0].Password)
		return 0
	}
	printCredentials(resp.Credentials, asJSON)
	return 0
}

// printCredentials prints ledger rows, newest first. The first row for an
// account is the password to use now; older rows are its history.
func printCredentials(rows []CredView, asJSON bool) {
	seen := map[string]bool{}
	for i, r := range rows {
		key := strings.ToLower(r.Address + "\x00" + r.Username + "\x00" + r.Target)
		if seen[key] {
			rows[i].Next = "an older password of this account (history): use the account's first row"
		} else {
			seen[key] = true
			rows[i].Next = "the current password of this account"
		}
	}
	if asJSON {
		printJSON(rows)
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
		fmt.Printf("this is:  %s\n", r.Next)
	}
}

const releaseAbout = `mailotp release: free a handle once you are done reading its mail (handles also expire by themselves).

  mailotp release --handle <h>

The address, its account and its password stay; fetch --address still reads its mail.`

func cmdRelease(args []string) int {
	asJSON := wantsJSON(args)
	fs := flag.NewFlagSet("release", flag.ContinueOnError)
	handle := fs.String("handle", "", "allocation handle to release (required)")
	socket := fs.String("socket", defaultSocketPath(), "daemon socket path")
	fs.Bool("json", false, "print one JSON object")
	if ok, code := parseFlags(fs, args, releaseAbout, asJSON); !ok {
		return code
	}
	if *handle == "" {
		return fail("release", asJSON, 2, "--handle H is required", "")
	}
	resp, err := roundtrip(*socket, Request{Op: "release", Handle: *handle})
	if err != nil {
		return fail("release", asJSON, 1, err.Error(), daemonDownFix)
	}
	if resp.Error != "" {
		return fail("release", asJSON, 1, resp.Error, resp.Fix)
	}
	if asJSON {
		printJSON(okOut{OK: true, Op: "release"})
		return 0
	}
	fmt.Println("released")
	return 0
}

const mailboxesAbout = `mailotp mailboxes: the mailboxes and their sync state. Use 01 for the accounts you test with,
02 for the accounts you invite.`

func cmdMailboxes(args []string) int {
	asJSON := wantsJSON(args)
	fs := flag.NewFlagSet("mailboxes", flag.ContinueOnError)
	socket := fs.String("socket", defaultSocketPath(), "daemon socket path")
	fs.Bool("json", false, "print one JSON array")
	if ok, code := parseFlags(fs, args, mailboxesAbout, asJSON); !ok {
		return code
	}
	resp, err := roundtrip(*socket, Request{Op: "mailboxes"})
	if err != nil {
		// Daemon down: fall back to listing what is configured.
		mbs := configuredMailboxes()
		if len(mbs) == 0 {
			return fail("mailboxes", asJSON, 2, "none configured (ARTEX_MAIL_<NN>_EMAIL in secrets.yaml)", "")
		}
		views := make([]MailboxView, 0, len(mbs))
		for _, mb := range mbs {
			state := "daemon down"
			if mb.Pass == "" {
				state = "no app password"
			}
			views = append(views, MailboxView{Mailbox: mb.Slot, Address: mb.Email, State: state})
		}
		resp = Response{OK: true, Mailboxes: views}
	}
	if resp.Error != "" {
		return fail("mailboxes", asJSON, 1, resp.Error, resp.Fix)
	}
	if asJSON {
		if resp.Mailboxes == nil {
			resp.Mailboxes = []MailboxView{}
		}
		printJSON(resp.Mailboxes)
		return 0
	}
	for _, v := range resp.Mailboxes {
		last := ""
		if v.LastDate != "" {
			last = ", last " + v.LastDate
		}
		fmt.Printf("%s  %s  (%s, %d msgs synced%s)\n", v.Mailbox, v.Address, v.State, v.Count, last)
	}
	return 0
}

// readDirect is the single-shot direct IMAP read used by `fetch --direct` and
// as the daemon-down fallback. It is the only client path that opens IMAP. It
// reads one issued address (by its To) or, for the operator, a mailbox.
func readDirect(op string, req Request, grace, poll int, asJSON bool) int {
	slot := normalizeSlot(req.Mailbox)
	toF := req.To
	if req.Address != "" {
		mb, tag, ok := splitMailboxAddress(req.Address, configuredMailboxes())
		if !ok || tag == "" || !validTag(tag) {
			return fail(op, asJSON, 2, "direct read: "+req.Address+" is not a +tag address of a configured mailbox", "mailotp cred list (your accounts and their addresses)")
		}
		slot, toF = mb.Slot, plusTag(mb.Email, tag)
		grace = int(defaultAddressWindow.Seconds())
		if req.SinceSec > 0 {
			grace = req.SinceSec
		}
	} else if !req.Operator {
		return fail(op, asJSON, 2, readNeedsAddress.msg, readNeedsAddress.fix)
	}
	if slot == "" {
		return fail(op, asJSON, 2, "direct read: --mailbox NN is required (or --address)", "")
	}
	email, pass := mailboxCreds(slot)
	if email == "" || pass == "" {
		return fail(op, asJSON, 1, "mailbox "+slot+" is not configured", "")
	}
	initCharset()
	c, err := imapDialLogin(email, pass)
	if err != nil {
		return fail(op, asJSON, 1, err.Error(), daemonDownFix)
	}
	defer c.Logout()

	section := &imap.BodySectionName{}
	start := time.Now()
	deadline := start.Add(time.Duration(req.WaitSec) * time.Second)
	floor := start.Add(-time.Duration(grace) * time.Second)
	seen := map[uint32]bool{}
	for {
		m, err := scanOnce(c, section, seen, floor, req.From, req.Subject, toF, defaultMaxChars)
		if err != nil {
			return fail(op, asJSON, 1, err.Error(), "")
		}
		if m != nil {
			v := directView(slot, m, req.Address, req.MaxChars)
			printMessages([]MsgView{v}, asJSON)
			if !asJSON {
				printNext(v.Next)
			}
			return 0
		}
		if !time.Now().Before(deadline) {
			break
		}
		time.Sleep(time.Duration(poll) * time.Second)
	}
	printMessages(nil, asJSON)
	fmt.Fprintf(os.Stderr, "mailotp %s: no message for mailbox %s within %ds\n", op, slot, req.WaitSec)
	return 2
}

// directView turns a directly read message into the same shape the daemon
// returns (the site is unknown here: no ledger lookup).
func directView(slot string, m *mailMsg, address string, maxChars int) MsgView {
	if maxChars <= 0 {
		maxChars = replyMaxChars
	}
	body, trunc := capStr(m.body, maxChars)
	v := MsgView{Mailbox: slot, Folder: "INBOX", From: m.from, To: m.to, Subject: m.subject,
		Date: m.date.UTC().Format(time.RFC3339), Body: body, Truncated: trunc || m.truncated}
	v.Kind = msgKind(m.subject)
	code := findCode(m.subject, m.body)
	v.Links = findLinks(m.body)
	link := ""
	if len(v.Links) > 0 {
		link = v.Links[0]
		v.Link = &link
	}
	if code != "" {
		v.Code = &code
		if v.Kind == "other" || v.Kind == "verify" || v.Kind == "login" {
			v.Kind = "code"
		}
	}
	if address == "" {
		address = m.to
	}
	v.Next = msgNext(v.Kind, code, link, address, "")
	return v
}

func printMessages(msgs []MsgView, asJSON bool) {
	if asJSON {
		if msgs == nil {
			msgs = []MsgView{}
		}
		for i := range msgs {
			if msgs[i].Links == nil {
				msgs[i].Links = []string{}
			}
		}
		printJSON(msgs)
		return
	}
	for i, m := range msgs {
		if i > 0 {
			fmt.Println("\n----------------------------------------")
		}
		fmt.Printf("Mailbox: %s\nFolder:  %s\nFrom:    %s\nTo:      %s\nDate:    %s\nSubject: %s\nKind:    %s\n",
			m.Mailbox, m.Folder, m.From, m.To, m.Date, m.Subject, m.Kind)
		if m.Code != nil {
			fmt.Printf("Code:    %s\n", *m.Code)
		}
		if m.Link != nil {
			fmt.Printf("Link:    %s\n", *m.Link)
		}
		for _, l := range m.Links[min(1, len(m.Links)):] {
			fmt.Printf("Other:   %s\n", l)
		}
		if m.FromSite != nil {
			yes := "no: check the sender before you trust this mail"
			if *m.FromSite {
				yes = "yes"
			}
			fmt.Printf("Sender is the account's site: %s\n", yes)
		}
		fmt.Printf("Next:    %s\n\n%s\n", m.Next, m.Body)
		if m.Truncated {
			fmt.Fprintln(os.Stderr, "[body cut; the code and links above come from the whole body. --max-chars shows more]")
		}
	}
}

// kindSummary shows kept mail by kind, in the order fetch matches kinds, for
// example "reset 1, verify 2".
func kindSummary(kinds map[string]int) string {
	order := make([]string, 0, len(kindRules)+1)
	for _, r := range kindRules {
		order = append(order, r.kind)
	}
	order = append(order, "other")
	var parts []string
	for _, k := range order {
		if n := kinds[k]; n > 0 {
			parts = append(parts, fmt.Sprintf("%s %d", k, n))
		}
	}
	if len(parts) == 0 {
		return "kinds not reported"
	}
	return strings.Join(parts, ", ")
}
