// finding.go - `mailotp finding <ARTEX finding id>`: the test accounts a Level 2
// re-test should use, and the verdict on which ones. It reads the finding from
// the ARTEX Postgres (ARTEX_PG_DSN, read only) and the ledger through the
// daemon (cred_list, one query per named tag and one per maker), and never
// prints a password: each account comes with the command that reads its password
// into a variable.
//
// The verdicts and the shape of the answer follow the Python tool this replaces
// (mailotp_accounts.py finding): use_named, use_named_reset_missing,
// reset_needed, choose_by_note, no_account.
package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib"
)

const (
	findingSchema  = "mailotp-accounts/3"
	findingLedger  = "2026-12-08 23:09 UTC"
	findingPW      = "PW=$(mailotp cred get --address <address> --password-only)"
	findingTextSQL = "coalesce(name,'')||E'\\n'||coalesce(summary,'')||E'\\n'||coalesce(evidence::text,'')||E'\\n'||coalesce(report,'')"
)

// kindOrder is the order fetch matches mail kinds, used in the mail summary.
var kindOrder = []string{"invite", "reset", "code", "verify", "login", "alert", "other"}

var (
	// findingFullRe finds an issued address by its tag; the whole address is kept.
	findingFullRe = regexp.MustCompile(`(?i)psylinux\.hackerone\.test0[12]\+([0-9a-f]{8})@gmail\.com`)
	// findingShortRe finds a bare +tag; the byte before it is checked by hand
	// because Go's regexp has no lookbehind.
	findingShortRe = regexp.MustCompile(`(?i)\+([0-9a-f]{8})\b`)
	findingTagRe   = regexp.MustCompile(`\+([0-9a-z]+)@`)
	findingTaskRe  = regexp.MustCompile(`^task([0-9]+)$`)
	findingBoxRe   = regexp.MustCompile(`\.test0([12])\+`)
)

const findingUsage = `mailotp finding: the test accounts a Level 2 re-test of an ARTEX finding should use.

  mailotp finding <ARTEX finding id>              the accounts it names, then the ones its task made
  mailotp finding <id> --json                     one JSON object (schema mailotp-accounts/3)
  mailotp finding <id> --agent <label> --limit N  the daemon label and the ledger listing cap

The finding comes from the ARTEX Postgres (ARTEX_PG_DSN, read only) and the accounts from the
ledger through the daemon. No password is printed: each account comes with the command that
reads its password into $PW.`

// findingSource is the `source` object of the JSON answer.
type findingSource struct {
	Kind      string `json:"kind"`
	ID        int64  `json:"id"`
	TaskID    int64  `json:"task_id"`
	Program   string `json:"program"`
	Status    string `json:"status"`
	CreatedAt string `json:"created_at"`
	Title     string `json:"title"`
	Maker     string `json:"maker"`
}

type findingLatest struct {
	ID     int64   `json:"id"`
	Source string  `json:"source"`
	Agent  *string `json:"agent"`
	At     string  `json:"at"`
}

type findingMailDetail struct {
	Count   int            `json:"count"`
	Kinds   map[string]int `json:"kinds"`
	Senders []string       `json:"senders"`
	Newest  *string        `json:"newest"`
}

type findingStale struct {
	ResetMailsAfter     int    `json:"reset_mails_after"`
	ResetCountIsMinimum bool   `json:"reset_count_is_minimum"`
	NewestReset         string `json:"newest_reset"`
	PasswordRecordedAt  string `json:"password_recorded_at"`
	Exact               bool   `json:"exact"`
	Text                string `json:"text"`
}

type findingRecovery struct {
	Why   string   `json:"why"`
	Steps []string `json:"steps"`
}

// findingEntry is one account of the answer. Every field is emitted, null where
// the Python tool emits null, so the two shapes stay interchangeable.
type findingEntry struct {
	Address            string             `json:"address"`
	Tag                *string            `json:"tag"`
	Mailbox            string             `json:"mailbox"`
	Username           string             `json:"username"`
	Target             string             `json:"target"`
	InLedger           bool               `json:"in_ledger"`
	MadeBy             string             `json:"made_by"`
	MadeByDesc         string             `json:"made_by_desc"`
	MadeAt             string             `json:"made_at"`
	MadeBeforeSource   *bool              `json:"made_before_source"`
	Rows               int                `json:"rows"`
	Latest             *findingLatest     `json:"latest"`
	Note               string             `json:"note"`
	NoteIsAuto         bool               `json:"note_is_auto"`
	Mail               *string            `json:"mail"`
	MailDetail         *findingMailDetail `json:"mail_detail"`
	NamedIn            []string           `json:"named_in"`
	PasswordCommand    *string            `json:"password_command"`
	LoginSteps         []string           `json:"login_steps"`
	PasswordMayBeStale *findingStale      `json:"password_may_be_stale"`
	Recovery           *findingRecovery   `json:"recovery"`
}

type findingOut struct {
	Schema      string          `json:"schema"`
	Source      findingSource   `json:"source"`
	Verdict     string          `json:"verdict"`
	VerdictText string          `json:"verdict_text"`
	Use         []string        `json:"use"`
	Reset       []string        `json:"reset"`
	Candidates  []string        `json:"candidates"`
	Named       []*findingEntry `json:"named"`
	Others      []*findingEntry `json:"others"`
}

// findingVerdicts is the text of each verdict, word for word from the Python tool.
var findingVerdicts = map[string]string{
	"use_named": "Use the account(s) in `use`, the ones the text names; log into each with its login_steps.",
	"use_named_reset_missing": "Use the account(s) in `use`. The ones in `reset` are named but not in the ledger: " +
		"recover them with their recovery steps.",
	"reset_needed": "The text names only accounts that are not in the ledger: recover them with their recovery steps " +
		"(password reset), or create new ones with mailotp alloc.",
	"choose_by_note": "The text names no account. The accounts in `candidates` were made by the same maker before it: " +
		"pick by note and time, and say in the re-test which one and why.",
	"no_account": "The text names no account and its maker made none before it, so it used no ledger account. " +
		"If the re-test needs one, create it with mailotp alloc.",
}

// artexFinding is one row of the findings table, as the finding command reads it.
type artexFinding struct {
	ID        int64
	TaskID    int64
	Status    string
	Name      string
	CreatedAt time.Time
	Text      string
}

// findingTag is one +tag a text names, with the full address when it carried one.
type findingTag struct {
	tag  string
	full string // "" when only the bare tag was written
}

// mailRow is one kept message of an account: its time, sender domain and kind.
type mailRow struct {
	at   time.Time
	unix float64
	from string
	kind string
}

func cmdFinding(args []string) int {
	asJSON := wantsJSON(args)
	fs := flag.NewFlagSet("finding", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	agent := fs.String("agent", resolveAgent(""), "who you are, for the daemon log (defaults to $MAILOTP_AGENT / $ARTEX_TASK_ID / the task dir)")
	socket := fs.String("socket", defaultSocketPath(), "daemon socket path")
	limit := fs.Int("limit", 1000, "maximum accounts per ledger listing")
	fs.Bool("json", false, "print one JSON object (schema mailotp-accounts/3)")
	fs.Usage = func() {
		fmt.Fprintln(os.Stderr, findingUsage)
		fmt.Fprintln(os.Stderr, "\nFlags:")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return fail("finding", asJSON, 2, err.Error(), "mailotp finding --help")
	}
	if fs.NArg() == 0 {
		fs.Usage()
		return 2
	}
	idText := fs.Arg(0)
	if fs.NArg() > 1 {
		// Flags after the id: the flag package stops at the first non-flag word,
		// so the rest is parsed on its own.
		if err := fs.Parse(fs.Args()[1:]); err != nil {
			if errors.Is(err, flag.ErrHelp) {
				return 0
			}
			return fail("finding", asJSON, 2, err.Error(), "mailotp finding --help")
		}
		if fs.NArg() > 0 {
			return fail("finding", asJSON, 2, "unexpected argument "+strconv.Quote(fs.Arg(0)), "mailotp finding --help")
		}
	}
	id, err := strconv.ParseInt(idText, 10, 64)
	if err != nil {
		fs.Usage()
		return fail("finding", asJSON, 2, "the finding id must be a number, not "+strconv.Quote(idText), "mailotp finding <ARTEX finding id>")
	}

	dsn := strings.TrimSpace(os.Getenv("ARTEX_PG_DSN"))
	if dsn == "" {
		return fail("finding", asJSON, 1,
			"ARTEX_PG_DSN is empty: the finding comes from the ARTEX Postgres, and the variable is set in the ARTEX container "+
				"(scopeweaver-local-scopeweaver-1), for example postgres://artex:<password>@postgres:5432/artex?sslmode=disable",
			"run this where ARTEX_PG_DSN is set, or export it first")
	}

	db, err := sql.Open("pgx", dsn)
	if err != nil {
		return fail("finding", asJSON, 1, "ARTEX Postgres: "+err.Error(), "")
	}
	defer db.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return fail("finding", asJSON, 1, "ARTEX Postgres: "+err.Error(), "check ARTEX_PG_DSN and that the ARTEX Postgres is up")
	}
	defer tx.Rollback()

	tasks, err := loadArtexTasks(ctx, tx)
	if err != nil {
		return fail("finding", asJSON, 1, "ARTEX Postgres: "+err.Error(), "")
	}
	f, ok, err := loadArtexFinding(ctx, tx, id)
	if err != nil {
		return fail("finding", asJSON, 1, "ARTEX Postgres: "+err.Error(), "")
	}
	if !ok {
		return fail("finding", asJSON, 2, fmt.Sprintf("no ARTEX finding %d", id), "")
	}
	all, err := loadArtexFindings(ctx, tx)
	if err != nil {
		return fail("finding", asJSON, 1, "ARTEX Postgres: "+err.Error(), "")
	}

	title := strings.TrimSpace(f.Name)
	program, known := tasks[f.TaskID]
	if !known {
		program = "?"
	}
	maker := fmt.Sprintf("task%d", f.TaskID)
	source := findingSource{
		Kind: "artex_finding", ID: f.ID, TaskID: f.TaskID, Program: program, Status: f.Status,
		CreatedAt: f.CreatedAt.Format("2006-01-02T15:04:05.999999999-07:00"), Title: title, Maker: maker,
	}
	header := fmt.Sprintf("ARTEX finding %d, task %d (%s), status %s, created %s",
		f.ID, f.TaskID, program, f.Status, f.CreatedAt.Format("2006-01-02 15:04"))
	if title != "" {
		header += ": " + truncateRunes(title, 100)
	}
	// An ARTEX task covers one program, so every account its label made is a candidate.
	return accountsOf(source, header, f.Text, func(m string) bool { return m == maker },
		asJSON, *socket, *agent, *limit, tasks, all, f.CreatedAt)
}

// accountsOf answers for one source text: the accounts it names, then the ones
// the same maker made, and the verdict over both.
func accountsOf(source findingSource, header, text string, madeBy func(string) bool,
	asJSON bool, socket, agent string, limit int, tasks map[int64]string, findings []artexFinding, sourceAt time.Time) int {

	idx := namedInIndex(findings)
	namedTags := tagsIn(text)

	// One query per named tag. The daemon matches the +tag of the address, so
	// only the accounts the text names are read, whatever the ledger's size;
	// asking for the whole ledger would be cut at its cap and lose old accounts.
	byTag := map[string]*AccountView{}
	for _, nt := range namedTags {
		accts, err := ledgerForTag(socket, agent, nt.tag, limit)
		if err != nil {
			return fail("finding", asJSON, 1, err.Error(), daemonDownFix)
		}
		if err := checkMailKinds(accts); err != nil {
			return fail("finding", asJSON, 1, err.Error(), "")
		}
		// Accounts come newest first and the last one with the tag wins, as the
		// Python tool's by_tag dict did (a comprehension over the same order).
		for i := range accts {
			a := &accts[i]
			if a.Address == "" || tagOf(a.Address) != nt.tag {
				continue
			}
			byTag[nt.tag] = a
		}
	}
	namedAddrs := map[string]bool{}
	named := make([]*findingEntry, 0, len(namedTags))
	for _, nt := range namedTags {
		a := byTag[nt.tag]
		if a != nil {
			namedAddrs[strings.ToLower(a.Address)] = true
			named = append(named, entry(*a, idx, tasks, sourceAt))
			continue
		}
		addr := nt.full
		if addr == "" {
			addr = "+" + nt.tag
		}
		named = append(named, missingEntry(addr, nt.tag, idx))
	}

	// The maker's accounts: the daemon answers for any row the agent wrote, and
	// the filter below keeps the Python tool's rule (the account's first row,
	// its created_by), so an account another agent made is never a candidate.
	var made []AccountView
	if source.Maker != "" {
		var err error
		made, err = ledgerForMaker(socket, agent, source.Maker, limit)
		if err != nil {
			return fail("finding", asJSON, 1, err.Error(), daemonDownFix)
		}
		if err := checkMailKinds(made); err != nil {
			return fail("finding", asJSON, 1, err.Error(), "")
		}
	}
	others := make([]*findingEntry, 0, len(made))
	for i := range made {
		a := made[i]
		if a.Address != "" && namedAddrs[strings.ToLower(a.Address)] {
			continue
		}
		if !madeBy(maker(a)) {
			continue
		}
		others = append(others, entry(a, idx, tasks, sourceAt))
	}
	// Candidates (made before the source) first, each group newest first.
	sort.SliceStable(others, func(i, j int) bool { return others[i].MadeAt > others[j].MadeAt })
	before := make([]*findingEntry, 0, len(others))
	after := make([]*findingEntry, 0, len(others))
	for _, e := range others {
		if e.MadeBeforeSource != nil && !*e.MadeBeforeSource {
			after = append(after, e)
		} else {
			before = append(before, e)
		}
	}
	others = append(before, after...)

	title := "Accounts the same maker made on any site of the program: pick by note and time"
	if len(named) > 0 {
		title = "Other accounts the same maker made on any site of the program: only if the text needs one"
	}
	return emitFinding(source, header, named, others, asJSON, title)
}

// ledgerForTag asks the daemon for the accounts whose address carries one tag.
// cred_list matches the +tag of the address, so the answer is only what the
// caller names, never the whole ledger.
func ledgerForTag(socket, agent, tag string, limit int) ([]AccountView, error) {
	return ledgerQuery(socket, Request{Op: "cred_list", Tag: tag, Limit: limit, Agent: agent})
}

// ledgerForMaker asks the daemon for the accounts one agent wrote a row for.
func ledgerForMaker(socket, agent, maker string, limit int) ([]AccountView, error) {
	return ledgerQuery(socket, Request{Op: "cred_list", Maker: maker, Limit: limit, Agent: agent})
}

// ledgerQuery sends one cred_list request and returns the accounts it holds.
func ledgerQuery(socket string, req Request) ([]AccountView, error) {
	resp, err := roundtrip(socket, req)
	if err != nil {
		return nil, err
	}
	if resp.Error != "" {
		return nil, errors.New(resp.Error)
	}
	return resp.Accounts, nil
}

// checkMailKinds refuses an answer from a daemon too old to report mail kinds:
// an empty list and a list never sent would otherwise look the same.
func checkMailKinds(accts []AccountView) error {
	for _, a := range accts {
		if a.Mail > 0 && a.MailKinds == nil {
			return errors.New("the mailotp daemon does not report mail kinds (older than 0.1.0-authfix.16): " +
				"deploy it first, or use the previous version of this tool")
		}
	}
	return nil
}

// tagsIn returns the +tags a text names, in order of first appearance, with the
// full address when the text carried one.
func tagsIn(text string) []findingTag {
	seen := map[string]bool{}
	out := make([]findingTag, 0, 4)
	for _, m := range findingFullRe.FindAllStringSubmatch(text, -1) {
		tag := strings.ToLower(m[1])
		if seen[tag] {
			continue
		}
		seen[tag] = true
		out = append(out, findingTag{tag: tag, full: strings.ToLower(m[0])})
	}
	for _, loc := range findingShortRe.FindAllStringSubmatchIndex(text, -1) {
		if loc[0] > 0 && isWordByte(text[loc[0]-1]) {
			continue
		}
		if loc[0] > 0 && text[loc[0]-1] == '.' {
			continue
		}
		tag := strings.ToLower(text[loc[2]:loc[3]])
		if seen[tag] {
			continue
		}
		seen[tag] = true
		out = append(out, findingTag{tag: tag})
	}
	return out
}

func isWordByte(c byte) bool {
	return c == '_' || (c >= '0' && c <= '9') || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
}

// tagOf is the +tag of an address, lowercased, or "" when it has none.
func tagOf(address string) string {
	m := findingTagRe.FindStringSubmatch(address)
	if m == nil {
		return ""
	}
	return strings.ToLower(m[1])
}

// hostOf strips a scheme and a path from a target and lowercases it.
func hostOf(target string) string {
	s := target
	if strings.HasPrefix(s, "http://") {
		s = s[7:]
	} else if strings.HasPrefix(s, "https://") {
		s = s[8:]
	}
	if i := strings.Index(s, "/"); i >= 0 {
		s = s[:i]
	}
	return strings.ToLower(s)
}

// maker is the agent of the first ledger row: who made the account.
func maker(a AccountView) string {
	if a.CreatedBy != "" {
		return a.CreatedBy
	}
	return a.LatestAgent
}

func describeAgent(agent string, tasks map[int64]string) string {
	if m := findingTaskRe.FindStringSubmatch(agent); m != nil {
		name, ok := tasks[atoi64(m[1])]
		if !ok {
			name = "?"
		}
		return fmt.Sprintf("ARTEX task %s (%s)", m[1], name)
	}
	if agent == "" {
		return "unknown"
	}
	return agent
}

func namedInIndex(findings []artexFinding) map[string][]string {
	idx := map[string][]string{}
	for _, f := range findings {
		for _, t := range tagsIn(f.Text) {
			idx[t.tag] = append(idx[t.tag], fmt.Sprintf("ARTEX %d", f.ID))
		}
	}
	return idx
}

func namedInFor(tag string, idx map[string][]string) []string {
	if tag == "" {
		return []string{}
	}
	set := map[string]bool{}
	for _, s := range idx[tag] {
		set[s] = true
	}
	out := make([]string, 0, len(set))
	for s := range set {
		out = append(out, s)
	}
	sort.Strings(out)
	return out
}

// parseTS reads a timestamp from the ledger (2026-12-08T23:29:06Z) or from
// Postgres (2026-12-09T01:57:12.3+00:00).
func parseTS(s string) (time.Time, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return time.Time{}, false
	}
	s = strings.Replace(s, " ", "T", 1)
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		return time.Time{}, false
	}
	return t, true
}

// mailRows is an account's kept mail as rows, newest first, from cred list's
// mail_log (the daemon classifies each message; no subject leaves it).
func mailRows(a AccountView) []mailRow {
	rows := make([]mailRow, 0, len(a.MailLog))
	for _, m := range a.MailLog {
		from := m.From
		if from == "" {
			from = "?"
		}
		kind := m.Kind
		if kind == "" {
			kind = "other"
		}
		row := mailRow{from: from, kind: kind}
		if t, ok := parseTS(m.At); ok {
			row.at = t
			row.unix = float64(t.UnixNano()) / 1e9
		}
		rows = append(rows, row)
	}
	return rows
}

// mailSummary is one line: count, each kind with its count and senders, newest.
// Counts are the daemon's (every kept message); senders come from the newest 20.
func mailSummary(a AccountView, rows []mailRow) *string {
	total := a.Mail
	if total == 0 {
		return nil
	}
	senders := map[string]map[string]bool{}
	for _, r := range rows {
		if senders[r.kind] == nil {
			senders[r.kind] = map[string]bool{}
		}
		senders[r.kind][r.from] = true
	}
	order := make([]string, 0, len(a.MailKinds))
	for _, k := range kindOrder {
		if _, ok := a.MailKinds[k]; ok {
			order = append(order, k)
		}
	}
	rest := make([]string, 0, len(a.MailKinds))
	for k := range a.MailKinds {
		if !containsString(kindOrder, k) {
			rest = append(rest, k)
		}
	}
	sort.Strings(rest)
	order = append(order, rest...)
	parts := make([]string, 0, len(order))
	for _, k := range order {
		p := fmt.Sprintf("%s x%d", k, a.MailKinds[k])
		if set := senders[k]; len(set) > 0 {
			p += " from " + strings.Join(sortedSet(set), ", ")
		}
		parts = append(parts, p)
	}
	s := fmt.Sprintf("%d kept (%s)", total, strings.Join(parts, "; "))
	if newest, ok := parseTS(a.LastMailAt); ok {
		s += ", newest " + newest.Format("2006-01-02T15:04") + "Z"
	}
	return &s
}

func mailDetail(a AccountView, rows []mailRow) *findingMailDetail {
	kinds := make(map[string]int, len(a.MailKinds))
	for k, v := range a.MailKinds {
		kinds[k] = v
	}
	set := map[string]bool{}
	for _, r := range rows {
		set[r.from] = true
	}
	d := &findingMailDetail{Count: a.Mail, Kinds: kinds, Senders: sortedSet(set)}
	if newest, ok := parseTS(a.LastMailAt); ok {
		s := newest.Format("2006-01-02T15:04:05") + "Z"
		d.Newest = &s
	}
	return d
}

// stalePassword is reset mail that came after the account's last recorded
// password: the password may have changed without a cred save.
func stalePassword(a AccountView, rows []mailRow) *findingStale {
	resets := make([]float64, 0, 2)
	for _, r := range rows {
		if r.kind == "reset" {
			resets = append(resets, r.unix)
		}
	}
	if len(resets) == 0 {
		return nil
	}
	var pwAt time.Time
	var exact bool
	if a.LatestSource == "minted" || a.LatestSource == "saved" {
		pwAt, _ = parseTS(a.LatestAt)
		exact = true
	} else { // the newest row is a note: with 2 rows the password is the first row's; with more, unknown
		pwAt, _ = parseTS(a.FirstAt)
		exact = a.Rows <= 2
	}
	if pwAt.IsZero() {
		return nil
	}
	threshold := float64(pwAt.Unix()) + 60
	after := make([]float64, 0, len(resets))
	for _, t := range resets {
		if t > threshold {
			after = append(after, t)
		}
	}
	if len(after) == 0 {
		return nil
	}
	sort.Float64s(after)
	// The daemon lists the newest 20 only: if the list is cut and its oldest
	// entry is still after the password, older reset mail may be missing.
	cut := false
	if a.Mail > len(rows) && len(rows) > 0 {
		min := rows[0].unix
		for _, r := range rows {
			if r.unix < min {
				min = r.unix
			}
		}
		cut = min > float64(pwAt.Unix())
	}
	fmtTS := func(t float64) string { return time.Unix(int64(t), 0).UTC().Format("2006-01-02T15:04") + "Z" }
	recorded := pwAt.Format("2006-01-02T15:04") + "Z"
	when := "last recorded password"
	if !exact {
		when = "account was made"
	}
	lead := ""
	if cut {
		lead = "at least "
	}
	return &findingStale{
		ResetMailsAfter:     len(after),
		ResetCountIsMinimum: cut,
		NewestReset:         fmtTS(after[len(after)-1]),
		PasswordRecordedAt:  recorded,
		Exact:               exact,
		Text: fmt.Sprintf("%s%d reset mail(s) after the %s (%s), newest %s: the password may have changed "+
			"without a cred save. If the login fails, recover it with a reset (TEST-ACCOUNTS.md) and record it.",
			lead, len(after), when, recorded, fmtTS(after[len(after)-1])),
	}
}

func pwCommand(address, username, target string) string {
	if address != "" {
		return strings.Replace(findingPW, "<address>", address, 1)
	}
	h := hostOf(target)
	if h == "" {
		h = "<host>"
	}
	return strings.Replace(findingPW, "--address <address>", "--username "+username+" --target "+h, 1)
}

// loginSteps is the whole login of a re-test, in order, never showing the password.
func loginSteps(address, username, target string) []string {
	site := target
	if site == "" {
		site = "https://<host>"
	}
	who := address
	if who == "" {
		who = "username " + username
	}
	steps := []string{
		pwCommand(address, username, target),
		fmt.Sprintf("log in on %s as %s with \"$PW\" (the program's rate, User-Agent and headers apply)", site, who),
	}
	if address != "" {
		steps = append(steps, fmt.Sprintf("if the login sends a code or link: trigger it, then CODE=$(mailotp fetch --address %s "+
			"--wait 90 --code-only) (or --link-only; without either, the mail with kind, code, link and next)", address))
	}
	addr := address
	if addr == "" {
		addr = "<a>"
	}
	steps = append(steps,
		fmt.Sprintf("if the re-test changes the password: printf '%%s' \"$NEWPW\" | mailotp cred save --address %s "+
			"--target %s --password-stdin --note '<role>, changed in the re-test'", addr, site),
		"unset PW CODE NEWPW",
	)
	return steps
}

func resetSteps(address string) *findingRecovery {
	return &findingRecovery{
		Why: "not in the ledger: made before " + findingLedger + ", or by hand, so no password is recorded",
		Steps: []string{
			fmt.Sprintf("mailotp reopen --force --address %s   (logged; only needed when mailotp has no record of the "+
				"address: try the next step first)", address),
			fmt.Sprintf("trigger the site's password reset for %s", address),
			fmt.Sprintf("LINK=$(mailotp fetch --address %s --wait 90 --link-only)   (the reset link; --code-only for a code)", address),
			fmt.Sprintf("set a new password, then record it at once: printf '%%s' \"$NEWPW\" | mailotp cred save "+
				"--address %s --target https://<host> --password-stdin --note '<role>, reset in the re-test'", address),
			"unset LINK NEWPW",
		},
	}
}

// entry turns one ledger account into an answer entry.
func entry(a AccountView, idx map[string][]string, tasks map[int64]string, sourceAt time.Time) *findingEntry {
	addr := a.Address
	tag := tagOf(addr)
	rows := mailRows(a)
	var madeBefore *bool
	if made, ok := parseTS(a.FirstAt); ok && !sourceAt.IsZero() {
		b := !made.After(sourceAt)
		madeBefore = &b
	}
	note := a.Note
	return &findingEntry{
		Address:          addr,
		Tag:              nilIfEmpty(tag),
		Mailbox:          a.Mailbox,
		Username:         a.Username,
		Target:           a.Target,
		InLedger:         true,
		MadeBy:           maker(a),
		MadeByDesc:       describeAgent(maker(a), tasks),
		MadeAt:           a.FirstAt,
		MadeBeforeSource: madeBefore,
		Rows:             a.Rows,
		Latest: &findingLatest{
			ID: a.LatestID, Source: a.LatestSource, Agent: nilIfEmpty(a.LatestAgent), At: a.LatestAt,
		},
		Note:               note,
		NoteIsAuto:         strings.HasPrefix(note, "auto "),
		Mail:               mailSummary(a, rows),
		MailDetail:         mailDetail(a, rows),
		NamedIn:            namedInFor(tag, idx),
		PasswordCommand:    new(pwCommand(addr, a.Username, a.Target)),
		LoginSteps:         loginSteps(addr, a.Username, a.Target),
		PasswordMayBeStale: stalePassword(a, rows),
		Recovery:           nil,
	}
}

// missingEntry is an address the text names that the ledger does not hold.
func missingEntry(address, tag string, idx map[string][]string) *findingEntry {
	m := findingBoxRe.FindStringSubmatch(address)
	known := strings.Contains(address, "@")
	addr := ""
	if known {
		addr = address
	}
	mailbox := ""
	if m != nil {
		mailbox = "0" + m[1]
	}
	recAddr := addr
	if !known {
		recAddr = "psylinux.hackerone.test0<1 or 2>+" + tag + "@gmail.com"
	}
	return &findingEntry{
		Address:    addr,
		Tag:        nilIfEmpty(tag),
		Mailbox:    mailbox,
		InLedger:   false,
		NamedIn:    namedInFor(tag, idx),
		Recovery:   resetSteps(recAddr),
		LoginSteps: nil,
		MailDetail: nil,
		Mail:       nil,
	}
}

// decide picks the verdict and the three address lists.
func decide(named, others []*findingEntry) (string, []string, []string, []string) {
	use := []string{}
	reset := []string{}
	cands := []string{}
	for _, e := range named {
		if e.InLedger {
			use = append(use, firstNonEmpty(e.Address, e.Username))
		}
	}
	for _, e := range named {
		if e.InLedger {
			continue
		}
		if e.Address != "" {
			reset = append(reset, e.Address)
		} else if e.Tag != nil {
			reset = append(reset, "+"+*e.Tag)
		}
	}
	for _, e := range others {
		if e.MadeBeforeSource == nil || *e.MadeBeforeSource {
			cands = append(cands, firstNonEmpty(e.Address, e.Username))
		}
	}
	if len(named) > 0 {
		v := "use_named"
		if len(reset) > 0 {
			if len(use) > 0 {
				v = "use_named_reset_missing"
			} else {
				v = "reset_needed"
			}
		}
		return v, use, reset, []string{}
	}
	if len(cands) > 0 {
		return "choose_by_note", []string{}, []string{}, cands
	}
	return "no_account", []string{}, []string{}, cands
}

func printEntries(title string, entries []*findingEntry) {
	fmt.Printf("\n%s (%d)\n", title, len(entries))
	for i, e := range entries {
		who := e.Address
		if who == "" {
			if e.Username != "" {
				who = "username " + e.Username
			} else {
				tag := ""
				if e.Tag != nil {
					tag = *e.Tag
				}
				who = "+" + tag + " (mailbox unknown)"
			}
		}
		target := e.Target
		if target == "" {
			target = "?"
		}
		fmt.Printf("  %d. %s on %s\n", i+1, who, target)
		if !e.InLedger {
			fmt.Println("     password: NOT in the ledger (made before " + findingLedger + ", or by hand). Recover it with the site's")
			fmt.Println("     password reset:")
			if e.Recovery != nil {
				for _, st := range e.Recovery.Steps {
					fmt.Println("       - " + st)
				}
			}
			if len(e.NamedIn) > 0 {
				fmt.Println("     named in: " + strings.Join(e.NamedIn, ", "))
			}
			continue
		}
		l := e.Latest
		agent := "?"
		if l.Agent != nil {
			agent = *l.Agent
		}
		fmt.Printf("     made:  by %s at %s; %d ledger row(s), latest id %d, %s by %s at %s\n",
			e.MadeByDesc, e.MadeAt, e.Rows, l.ID, l.Source, agent, l.At)
		if e.MadeBeforeSource != nil && !*e.MadeBeforeSource {
			fmt.Println("     made AFTER this finding or report: it is not the account it used")
		}
		note := e.Note
		if note == "" {
			note = "(none: role unknown; read the finding text)"
		}
		fmt.Printf("     note:  %s\n", note)
		mail := "none kept (mail is kept 7 days; on a fresh account, a site that sends sign-up mail did not)"
		if e.Mail != nil {
			mail = *e.Mail
		}
		fmt.Printf("     mail:  %s\n", mail)
		named := "no finding"
		if len(e.NamedIn) > 0 {
			named = strings.Join(e.NamedIn, ", ")
		}
		fmt.Printf("     named in: %s\n", named)
		fmt.Printf("     login: %s\n", e.LoginSteps[0])
		if e.PasswordMayBeStale != nil {
			fmt.Printf("     WARNING: %s\n", e.PasswordMayBeStale.Text)
		}
	}
}

func findingFooter() {
	fmt.Println("\nPasswords are not listed. The whole login of one account (--json: its login_steps):")
	for _, st := range loginSteps("<address>", "", "https://<host>") {
		fmt.Println("  - " + st)
	}
}

func emitFinding(source findingSource, header string, named, others []*findingEntry, asJSON bool, othersTitle string) int {
	v, use, reset, cands := decide(named, others)
	if asJSON {
		out := findingOut{
			Schema: findingSchema, Source: source, Verdict: v, VerdictText: findingVerdicts[v],
			Use: use, Reset: reset, Candidates: cands,
			Named: nonNilEntries(named), Others: nonNilEntries(others),
		}
		enc := json.NewEncoder(os.Stdout)
		enc.SetEscapeHTML(false)
		enc.SetIndent("", " ")
		if err := enc.Encode(out); err != nil {
			return fail("finding", true, 1, "encode json: "+err.Error(), "")
		}
		return 0
	}
	fmt.Println(header)
	fmt.Printf("\nVerdict: %s. %s\n", v, findingVerdicts[v])
	if len(use) > 0 {
		fmt.Println("  use: " + strings.Join(use, ", "))
	}
	if len(reset) > 0 {
		fmt.Println("  reset: " + strings.Join(reset, ", "))
	}
	if len(named) > 0 {
		printEntries("Accounts the text names: use these", named)
	}
	if len(others) > 0 {
		printEntries(othersTitle, others)
	}
	findingFooter()
	return 0
}

func loadArtexTasks(ctx context.Context, tx *sql.Tx) (map[int64]string, error) {
	rows, err := tx.QueryContext(ctx, "SELECT id, name FROM tasks")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]string{}
	for rows.Next() {
		var id int64
		var name sql.NullString
		if err := rows.Scan(&id, &name); err != nil {
			return nil, err
		}
		if name.Valid {
			out[id] = name.String
		} else {
			out[id] = "None"
		}
	}
	return out, rows.Err()
}

func loadArtexFinding(ctx context.Context, tx *sql.Tx, id int64) (artexFinding, bool, error) {
	var f artexFinding
	row := tx.QueryRowContext(ctx,
		"SELECT id, task_id, status, coalesce(name,''), created_at, "+findingTextSQL+" FROM findings WHERE id = $1", id)
	err := row.Scan(&f.ID, &f.TaskID, &f.Status, &f.Name, &f.CreatedAt, &f.Text)
	if errors.Is(err, sql.ErrNoRows) {
		return f, false, nil
	}
	if err != nil {
		return f, false, err
	}
	return f, true, nil
}

func loadArtexFindings(ctx context.Context, tx *sql.Tx) ([]artexFinding, error) {
	rows, err := tx.QueryContext(ctx,
		"SELECT id, task_id, coalesce(name,''), "+findingTextSQL+" FROM findings ORDER BY id")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]artexFinding, 0, 64)
	for rows.Next() {
		var f artexFinding
		if err := rows.Scan(&f.ID, &f.TaskID, &f.Name, &f.Text); err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

func nilIfEmpty(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func containsString(list []string, v string) bool {
	for _, s := range list {
		if s == v {
			return true
		}
	}
	return false
}

func sortedSet(set map[string]bool) []string {
	out := make([]string, 0, len(set))
	for s := range set {
		out = append(out, s)
	}
	sort.Strings(out)
	return out
}

func nonNilEntries(entries []*findingEntry) []*findingEntry {
	if entries == nil {
		return []*findingEntry{}
	}
	return entries
}

func truncateRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n])
}

func atoi64(s string) int64 {
	v, _ := strconv.ParseInt(s, 10, 64)
	return v
}
