// client_out.go - how every client subcommand answers: --help on each of them,
// one JSON value on stdout with --json (an array for lists, [] when nothing
// matched; {"ok": false, "op", "error", "fix"} on failure), and in text mode
// the result on stdout with the next step and any fix on stderr. Exit codes:
// 0 done, 2 nothing matched or bad usage, 1 a refusal or an error.
package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"strings"
)

// failOut is the JSON a failed command prints on stdout with --json.
type failOut struct {
	OK    bool   `json:"ok"`
	Op    string `json:"op"`
	Error string `json:"error"`
	Fix   string `json:"fix,omitempty"`
}

// okOut is the JSON of a command whose reply is only a confirmation (release).
type okOut struct {
	OK   bool   `json:"ok"`
	Op   string `json:"op"`
	Next string `json:"next,omitempty"`
}

// daemonDownFix is the fix for a daemon that does not answer.
const daemonDownFix = "the mailotp daemon is not answering (restarting?): retry in a minute; if it persists, tell the operator"

// fail reports a failure: always on stderr, and with --json also as one JSON
// object on stdout, so a caller parsing stdout never gets nothing or garbage.
func fail(op string, asJSON bool, code int, msg, fix string) int {
	name := "mailotp"
	if op != "" {
		name += " " + op
	}
	fmt.Fprintf(os.Stderr, "%s: %s\n", name, msg)
	if fix != "" {
		fmt.Fprintf(os.Stderr, "fix: %s\n", fix)
	}
	if asJSON {
		printJSON(failOut{OK: false, Op: op, Error: msg, Fix: fix})
	}
	return code
}

// printJSON prints one JSON value and a newline on stdout. HTML escaping is
// off: a fix like `--target https://<host>` stays readable as written.
func printJSON(v any) {
	enc := json.NewEncoder(os.Stdout)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		enc.Encode(failOut{Op: "encode", Error: err.Error()})
	}
}

// printNext prints the next step on stderr in text mode.
func printNext(next string) {
	if next != "" {
		fmt.Fprintf(os.Stderr, "next: %s\n", next)
	}
}

// wantsJSON tells, before the flags are parsed, whether the caller asked for
// JSON, so a usage error is reported as JSON too.
func wantsJSON(args []string) bool {
	for _, a := range args {
		switch a {
		case "--json", "-json", "--json=true", "-json=true":
			return true
		}
	}
	return false
}

// parseFlags parses a subcommand's flags with its help text. It returns
// ok=false and the exit code when the command must stop: 0 after --help,
// 2 after a usage error (reported as JSON too when asJSON).
func parseFlags(fs *flag.FlagSet, args []string, about string, asJSON bool) (bool, int) {
	fs.SetOutput(os.Stderr)
	fs.Usage = func() {
		fmt.Fprintf(os.Stderr, "%s\n\nFlags:\n", strings.TrimSpace(about))
		fs.PrintDefaults()
	}
	if asJSON {
		fs.SetOutput(discard{}) // the usage error goes out as JSON below, not as a flag dump
	}
	err := fs.Parse(args)
	if err == nil {
		if fs.NArg() > 0 {
			return false, fail(fs.Name(), asJSON, 2, "unexpected argument "+fmt.Sprintf("%q", fs.Arg(0)), "mailotp "+fs.Name()+" --help")
		}
		return true, 0
	}
	if errors.Is(err, flag.ErrHelp) {
		if asJSON {
			fs.SetOutput(os.Stderr)
			fs.Usage()
		}
		return false, 0
	}
	return false, fail(fs.Name(), asJSON, 2, err.Error(), "mailotp "+fs.Name()+" --help")
}

type discard struct{}

func (discard) Write(p []byte) (int, error) { return len(p), nil }

// commands are the subcommands, for suggestions.
var commands = []string{"alloc", "fetch", "query", "release", "reopen", "cred list", "cred get", "cred save", "finding", "mailboxes", "help", "serve"}

// commandAliases maps words agents type for a mailotp step to the command.
var commandAliases = map[string]string{
	"list": "cred list", "ls": "cred list", "accounts": "cred list", "account": "cred list", "creds": "cred list",
	"get": "cred get", "password": "cred get", "pass": "cred get", "pw": "cred get",
	"save": "cred save", "record": "cred save", "note": "cred save",
	"read": "fetch --address <a>", "mail": "fetch --address <a>", "otp": "fetch --address <a>", "code": "fetch --address <a>",
	"wait": "fetch --address <a>", "inbox": "fetch --address <a>", "search": "fetch --address <a>", "link": "fetch --address <a>",
	"create": "alloc", "new": "alloc", "signup": "alloc", "register": "alloc", "allocate": "alloc", "address": "alloc",
	"free": "release", "close": "release", "done": "release",
	"guide": "help", "usage": "help",
}

// suggest names the command meant by an unknown word: an alias, or the
// nearest command by edit distance.
func suggest(word string, among []string) string {
	w := strings.ToLower(strings.TrimLeft(word, "-"))
	if s, ok := commandAliases[w]; ok {
		return s
	}
	best, bestD := "", 3
	for _, c := range among {
		last := c[strings.LastIndexByte(c, ' ')+1:]
		if d := editDistance(w, last); d < bestD {
			best, bestD = c, d
		}
	}
	return best
}

func editDistance(a, b string) int {
	prev := make([]int, len(b)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(a); i++ {
		cur := make([]int, len(b)+1)
		cur[0] = i
		for j := 1; j <= len(b); j++ {
			cost := 1
			if a[i-1] == b[j-1] {
				cost = 0
			}
			cur[j] = min(prev[j]+1, cur[j-1]+1, prev[j-1]+cost)
		}
		prev = cur
	}
	return prev[len(b)]
}

// unknownCommand reports an unknown subcommand with the one meant.
func unknownCommand(prefix, word string, among []string) int {
	msg := fmt.Sprintf("unknown command %q", word)
	fix := "mailotp help"
	if s := suggest(word, among); s != "" {
		fix = "mailotp " + s + "   (all steps: mailotp help)"
	}
	return fail(prefix, wantsJSON(os.Args), 2, msg, fix)
}

// guide is `mailotp help`: the whole job in a few steps, for agents and people.
const guide = `mailotp: test accounts on target sites, their mail, and their passwords.
Many agents use it at the same time, so each one works only with the addresses it was given.

1. Make an account   mailotp alloc --mailbox 01 --target https://<host> --note '<role> of org <id>, <test>'
                     prints an address and a password, already recorded. Sign up with both.
2. Read its mail     mailotp fetch --address <address> --wait 90
                     each mail comes with kind, code and link pulled out, and the next step.
                     Just the code or link:  CODE=$(mailotp fetch --address <a> --wait 90 --code-only)
3. Password changed  printf '%s' "$NEWPW" | mailotp cred save --address <a> --target https://<host> --password-stdin --note '<why>'
   Role changed      mailotp cred save --address <a> --target https://<host> --note '<new role>'
4. Find accounts     mailotp cred list                      the accounts you made
                     mailotp finding <ARTEX finding id>        the accounts a re-test of a finding should use (no passwords)
                     mailotp cred list --target <site name> every account on a site (no passwords)
5. Use a password    PW=$(mailotp cred get --address <a> --password-only)   then use "$PW", then unset PW
6. Invite someone    the invitee is a new account: alloc it first (mailbox 02), then invite that address.
   Done with mail    mailotp release --handle <h>          (alloc's handle; it also expires by itself)

Rules
- Sign up only with an address alloc gave you. Never invent a +tag: its mail cannot be read and its password is not kept.
- Never write a password into a finding, report, note or chat. Name the account by address, site and role.
- Reading a whole mailbox (query or fetch without --address or --handle) is for the operator only: --operator, logged.

Every command takes --help, --agent <label> (who you are; ARTEX tasks are detected) and --json:
one JSON value on stdout ([] when nothing matched; {"ok": false, "error", "fix"} on failure).
Exit codes: 0 done, 2 nothing matched or bad usage, 1 refused or error.
`
