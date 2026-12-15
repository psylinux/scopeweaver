// Command mailotp gives an ARTEX agent the sign-up emails of a controlled
// mailbox pool without ever touching Gmail itself.
//
// A long-running daemon (`mailotp serve`) holds one IMAP connection per mailbox,
// syncs INBOX and Spam into a local SQLite corpus as mail arrives, and serves it
// over a unix socket. Every other subcommand is a thin client of that daemon:
//
//	mailotp serve                 run the sync daemon (one per host)
//	mailotp mailboxes             list the mailboxes and their sync state
//	mailotp help                  the whole job in six steps (agents and people)
//	mailotp fetch   --address A   read an account's mail, waiting for it to arrive
//	mailotp query   --address A   the same, answering at once
//	mailotp alloc   --mailbox NN  reserve a unique +tag address for one sign-up,
//	                              with a password already recorded in the ledger
//	mailotp release --handle H    free an allocation (and any mailbox lease)
//	mailotp reopen  --address A   a new handle for an address used before
//	mailotp cred save|get|list    record or read back an account's credentials, list accounts
//
// The credential ledger is what makes an account reusable after the sign-up:
// alloc records the password it issues before printing it, cred save records
// one the site set or that changed, cred get reads them back, and reopen lets
// the account receive a login code or reset email again weeks later. It is a
// separate SQLite file next to the shared secrets (see creds.go), never pruned.
//
// A read is scoped to one address: --address A (mail to that issued address
// within --since, 15 minutes by default) or --handle H (mail after the handle
// was made). Many agents share each mailbox at once, so a read of a whole
// mailbox is for the operator only (--operator, logged). Each message comes
// with its kind, its one-time code and its action link already pulled out
// (actions.go), and every reply says the next step; --json prints one JSON
// value (see client_out.go).
//
// Credentials (ARTEX_MAIL_<NN>_EMAIL / _API_TOKEN and the shared
// ARTEX_MAIL_IMAP_URL) are read by the daemon from the shared secrets file, so a
// mailbox password never appears on a command line or in an agent's context.
//
// Exit codes: 0 success; 2 nothing matched within --wait or bad usage; 1 a
// configuration, connection or daemon error.
package main

import (
	"fmt"
	"os"
)

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(2)
	}
	switch os.Args[1] {
	case "serve":
		os.Exit(cmdServe(os.Args[2:]))
	case "mailboxes":
		os.Exit(cmdMailboxes(os.Args[2:]))
	case "query":
		os.Exit(cmdQuery(os.Args[2:]))
	case "fetch":
		os.Exit(cmdFetch(os.Args[2:]))
	case "alloc":
		os.Exit(cmdAlloc(os.Args[2:]))
	case "release":
		os.Exit(cmdRelease(os.Args[2:]))
	case "reopen":
		os.Exit(cmdReopen(os.Args[2:]))
	case "cred":
		os.Exit(cmdCred(os.Args[2:]))
	case "finding":
		os.Exit(cmdFinding(os.Args[2:]))
	case "help", "guide":
		os.Stdout.WriteString(guide)
		os.Exit(0)
	case "-h", "--help", "-help":
		os.Stdout.WriteString(guide)
		usage()
		os.Exit(0)
	default:
		os.Exit(unknownCommand("", os.Args[1], commands))
	}
}

func usage() {
	fmt.Fprint(os.Stderr, `Usage (each command explains itself with --help; the steps: mailotp help):
  mailotp alloc     --mailbox NN --target https://<host> --note '<role> of org <id>, <test>' [--username U] [--no-plus] [--json]
  mailotp fetch     --address A [--since 15m] [--wait 90] [--code-only | --link-only] [--json]
  mailotp fetch     --handle H [--wait 90] [--json]
  mailotp query     --address A [--since 15m] [--json]
  mailotp release   --handle H
  mailotp reopen    --address A [--force] [--json]
  mailotp cred list [--target SITE | --address A | --username U] [--json]   (no filter: your own accounts; no passwords)
  mailotp cred get  --address A --password-only                           (or --json for the rows)
  mailotp cred save --target SITE --address A (--password-stdin | --note N)
  mailotp finding   <ARTEX finding id> [--json]                            the test accounts a re-test should use (no passwords)
  mailotp mailboxes [--json]
  mailotp serve     [--socket PATH] [--db PATH] [--cred-db PATH] [--poll 15s] [--folders INBOX,Spam]
Operator only, logged: mailotp query|fetch --operator [--mailbox NN] [--from s] [--subject s] [--since 1h]
`)
}
