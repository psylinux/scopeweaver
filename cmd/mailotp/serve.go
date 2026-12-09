// serve.go - the `mailotp serve` daemon. It runs one IMAP poller per configured
// mailbox (persistent connection, read-only, INBOX + Spam) that syncs arriving
// mail into the SQLite corpus, and a unix-socket server that answers agent
// queries from that corpus. It is the only component that talks to Gmail.
package main

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/emersion/go-imap/client"
)

type daemon struct {
	store      *Store
	socketPath string
	poll       time.Duration
	folders    []string
	backfill   uint32
	maxChars   int
	mboxes     []mbConfig
	metrics    *metrics
	creds      *CredStore // credential ledger; nil when unavailable
	credsErr   string     // why the ledger is unavailable, reported to callers
}

func cmdServe(args []string) int {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	socketPath := fs.String("socket", defaultSocketPath(), "unix socket to listen on")
	dbPath := fs.String("db", defaultDBPath(), "SQLite corpus path")
	poll := fs.Duration("poll", 15*time.Second, "interval between IMAP polls per mailbox")
	foldersCSV := fs.String("folders", "INBOX,Spam", "comma-separated folders to sync")
	backfill := fs.Int("backfill", 50, "messages to ingest on first sync of a folder")
	maxChars := fs.Int("max-chars", defaultMaxChars, "cap stored body length")
	pruneDays := fs.Int("retain-days", 7, "prune messages older than this many days")
	metricsAddr := fs.String("metrics-addr", ":9469", "address for the Prometheus /metrics endpoint (empty disables)")
	credDB := fs.String("cred-db", defaultCredDBPath(), "credential ledger path (empty disables it)")
	if err := fs.Parse(args); err != nil {
		return 2
	}

	mboxes := configuredMailboxes()
	if len(mboxes) == 0 {
		fmt.Fprintln(os.Stderr, "mailotp serve: no mailboxes configured (ARTEX_MAIL_<NN>_EMAIL in secrets.yaml)")
		return 1
	}
	for _, mb := range mboxes {
		if mb.Pass == "" {
			fmt.Fprintf(os.Stderr, "mailotp serve: mailbox %s has no app password (ARTEX_MAIL_%s_API_TOKEN)\n", mb.Slot, mb.Slot)
			return 1
		}
	}

	if err := os.MkdirAll(filepath.Dir(*dbPath), 0o700); err != nil {
		fmt.Fprintf(os.Stderr, "mailotp serve: data dir: %v\n", err)
		return 1
	}
	store, err := OpenStore(*dbPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "mailotp serve: open store: %v\n", err)
		return 1
	}
	defer store.Close()

	// The ledger is best-effort at startup: without it the daemon still serves
	// mail, alloc issues no password (and says why), and cred_save/cred_get
	// report the reason. A missing ledger must not take sign-up codes down.
	var creds *CredStore
	credsErr := ""
	if *credDB == "" {
		credsErr = "disabled (--cred-db is empty)"
	} else if c, err := OpenCredStore(*credDB); err != nil {
		credsErr = err.Error()
	} else {
		creds = c
		defer creds.Close()
	}

	initCharset()
	d := &daemon{
		store:      store,
		socketPath: *socketPath,
		poll:       *poll,
		folders:    splitCSV(*foldersCSV),
		backfill:   uint32(*backfill),
		maxChars:   *maxChars,
		mboxes:     mboxes,
		metrics:    newMetrics(),
		creds:      creds,
		credsErr:   credsErr,
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	log.SetPrefix("mailotp serve: ")
	log.SetFlags(log.LstdFlags | log.LUTC)
	slots := make([]string, len(mboxes))
	for i, mb := range mboxes {
		slots[i] = mb.Slot
	}
	log.Printf("starting: mailboxes=%s folders=%s poll=%s socket=%s db=%s", strings.Join(slots, ","), strings.Join(d.folders, ","), d.poll, d.socketPath, *dbPath)
	if d.creds != nil {
		log.Printf("credential ledger: %s", *credDB)
	} else {
		log.Printf("credential ledger UNAVAILABLE: %s (alloc issues no password; cred_save and cred_get fail)", credsErr)
	}

	for _, mb := range mboxes {
		go d.runPoller(ctx, mb)
	}
	go d.runPruner(ctx, time.Duration(*pruneDays)*24*time.Hour)
	go d.runGaugeRefresh(ctx)
	if *metricsAddr != "" {
		d.startMetricsServer(ctx, *metricsAddr)
	}

	if err := d.serveSocket(ctx); err != nil {
		log.Printf("socket server stopped: %v", err)
		return 1
	}
	log.Printf("shutdown")
	return 0
}

// runPoller keeps one mailbox synced, reconnecting with capped backoff whenever
// the connection or a poll fails.
func (d *daemon) runPoller(ctx context.Context, mb mbConfig) {
	backoff := time.Second
	for ctx.Err() == nil {
		d.metrics.reconnects.WithLabelValues(mb.Slot).Inc()
		c, err := imapDialLogin(mb.Email, mb.Pass)
		if err != nil {
			d.metrics.pollerUp.WithLabelValues(mb.Slot).Set(0)
			d.metrics.pollErrors.WithLabelValues(mb.Slot).Inc()
			log.Printf("poller %s connect: %v", mb.Slot, err)
			if !sleepCtx(ctx, backoff) {
				return
			}
			backoff = nextBackoff(backoff)
			continue
		}
		d.metrics.pollerUp.WithLabelValues(mb.Slot).Set(1)
		backoff = time.Second
		err = d.pollLoop(ctx, c, mb)
		c.Logout()
		d.metrics.pollerUp.WithLabelValues(mb.Slot).Set(0)
		if err != nil && ctx.Err() == nil {
			d.metrics.pollErrors.WithLabelValues(mb.Slot).Inc()
			log.Printf("poller %s: %v (reconnecting)", mb.Slot, err)
			if !sleepCtx(ctx, backoff) {
				return
			}
			backoff = nextBackoff(backoff)
		}
	}
}

func (d *daemon) pollLoop(ctx context.Context, c *client.Client, mb mbConfig) error {
	for ctx.Err() == nil {
		for _, folder := range d.folders {
			n, err := d.syncFolder(c, mb, folder)
			if err != nil {
				return err
			}
			if n > 0 {
				log.Printf("poller %s/%s: ingested %d", mb.Slot, folder, n)
			}
		}
		if !sleepCtx(ctx, d.poll) {
			return nil
		}
	}
	return nil
}

func (d *daemon) syncFolder(c *client.Client, mb mbConfig, folder string) (int, error) {
	uvStored, lastUID, _, err := d.store.GetSyncState(mb.Slot, folder)
	if err != nil {
		return 0, fmt.Errorf("sync state: %w", err)
	}
	msgs, uv, newLast, err := fetchFolder(c, mb.Slot, folder, lastUID, uvStored, d.backfill, d.maxChars)
	if err != nil {
		return 0, err
	}
	ingested := 0
	for _, m := range msgs {
		ins, err := d.store.Insert(m)
		if err != nil {
			return ingested, fmt.Errorf("insert: %w", err)
		}
		if ins {
			ingested++
		}
	}
	if err := d.store.SetSyncState(mb.Slot, folder, uv, newLast); err != nil {
		return ingested, fmt.Errorf("set sync state: %w", err)
	}
	if ingested > 0 {
		d.metrics.ingested.WithLabelValues(mb.Slot, folder).Add(float64(ingested))
	}
	d.metrics.lastSync.WithLabelValues(mb.Slot, folder).Set(float64(time.Now().Unix()))
	return ingested, nil
}

// runGaugeRefresh periodically refreshes the gauges that are cheaper to read
// from the store than to track inline: corpus size, open allocations and held
// leases per mailbox.
func (d *daemon) runGaugeRefresh(ctx context.Context) {
	t := time.NewTicker(15 * time.Second)
	defer t.Stop()
	for {
		if stats, err := d.store.Stats(); err == nil {
			for _, mb := range d.mboxes {
				d.metrics.stored.WithLabelValues(mb.Slot).Set(float64(stats[mb.Slot].Count))
			}
		}
		if open, err := d.store.CountOpenAllocations(); err == nil {
			for _, mb := range d.mboxes {
				d.metrics.allocOpen.WithLabelValues(mb.Slot).Set(float64(open[mb.Slot]))
			}
		}
		if held, err := d.store.CountHeldLeases(); err == nil {
			for _, mb := range d.mboxes {
				d.metrics.leasesHeld.WithLabelValues(mb.Slot).Set(float64(held[mb.Slot]))
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// startMetricsServer serves the Prometheus endpoint on addr until ctx is done.
// It is the operator monitoring plane; agents never use it.
func (d *daemon) startMetricsServer(ctx context.Context, addr string) {
	mux := http.NewServeMux()
	mux.Handle("/metrics", d.metrics.handler())
	srv := &http.Server{Addr: addr, Handler: mux}
	go func() {
		<-ctx.Done()
		srv.Close()
	}()
	go func() {
		log.Printf("metrics on %s/metrics", addr)
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Printf("metrics server: %v", err)
		}
	}()
}

func (d *daemon) runPruner(ctx context.Context, ttl time.Duration) {
	t := time.NewTicker(time.Hour)
	defer t.Stop()
	for {
		if err := d.store.Prune(ttl, 7*24*time.Hour); err != nil {
			log.Printf("prune: %v", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// serveSocket listens on the unix socket and dispatches each connection. It
// returns when ctx is cancelled.
func (d *daemon) serveSocket(ctx context.Context) error {
	if err := os.MkdirAll(filepath.Dir(d.socketPath), 0o700); err != nil {
		return fmt.Errorf("socket dir: %w", err)
	}
	_ = os.Remove(d.socketPath) // clear a stale socket from a prior run
	ln, err := net.Listen("unix", d.socketPath)
	if err != nil {
		return fmt.Errorf("listen %s: %w", d.socketPath, err)
	}
	_ = os.Chmod(d.socketPath, 0o660)
	go func() {
		<-ctx.Done()
		ln.Close()
		_ = os.Remove(d.socketPath)
	}()
	for {
		conn, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			log.Printf("accept: %v", err)
			continue
		}
		go d.handleConn(ctx, conn)
	}
}

func (d *daemon) handleConn(ctx context.Context, conn net.Conn) {
	defer conn.Close()
	// The request line must arrive promptly; the response (for fetch) may take
	// up to the requested wait, so the deadline is extended per op below.
	conn.SetReadDeadline(time.Now().Add(10 * time.Second))
	line, err := bufio.NewReader(conn).ReadBytes('\n')
	if err != nil && len(line) == 0 {
		return
	}
	var req Request
	if err := json.Unmarshal(line, &req); err != nil {
		writeResponse(conn, Response{Error: "bad request: " + err.Error()})
		return
	}
	conn.SetDeadline(time.Now().Add(time.Duration(req.WaitSec+40) * time.Second))
	writeResponse(conn, d.dispatch(ctx, req))
}

func (d *daemon) dispatch(ctx context.Context, req Request) Response {
	switch req.Op {
	case "ping":
		return Response{OK: true}
	case "mailboxes":
		return d.opMailboxes()
	case "query":
		return d.opQuery(req)
	case "fetch":
		return d.opFetch(ctx, req)
	case "alloc":
		return d.opAlloc(req)
	case "release":
		return d.opRelease(req)
	case "reopen":
		return d.opReopen(req)
	case "cred_save":
		return d.opCredSave(req)
	case "cred_get":
		return d.opCredGet(req)
	case "cred_list":
		return d.opCredList(req)
	default:
		return Response{Error: "unknown op " + req.Op}
	}
}

// filterFor builds a store Filter from a request, resolving --handle to the
// allocation's tag (or, for a whole-mailbox lease, to its mailbox).
func (d *daemon) filterFor(req Request) (Filter, error) {
	f := Filter{
		Mailbox: normalizeSlotOrEmpty(req.Mailbox),
		From:    req.From,
		To:      req.To,
		Subject: req.Subject,
		Body:    req.Body,
		Limit:   req.Limit,
	}
	if req.SinceSec > 0 {
		f.SinceTime = time.Now().Add(-time.Duration(req.SinceSec) * time.Second)
	}
	if req.Handle != "" {
		a, ok, err := d.store.GetAllocation(req.Handle)
		if err != nil {
			return f, err
		}
		if !ok {
			return f, fmt.Errorf("unknown handle %q", req.Handle)
		}
		f.Mailbox = a.Mailbox
		if a.Tag != "" {
			f.Tag = "+" + a.Tag
		}
		// A handle reads only mail stored after its allocation was made. For a
		// fresh +tag nothing older can exist, so this changes nothing there. It
		// keeps a reopened address, or a --no-plus lease of the bare address,
		// from handing over mail that arrived before the caller asked for it
		// (an old sign-up code instead of the login code just requested).
		f.IngestedSince = a.CreatedAt
	}
	return f, nil
}

func (d *daemon) opQuery(req Request) Response {
	f, err := d.filterFor(req)
	if err != nil {
		return Response{Error: err.Error()}
	}
	msgs, err := d.store.Query(f)
	if err != nil {
		return Response{Error: err.Error()}
	}
	d.recordRead("query", req.Agent, len(msgs))
	return Response{OK: true, Messages: d.toViews(msgs, req.MaxChars)}
}

func (d *daemon) opFetch(ctx context.Context, req Request) Response {
	f, err := d.filterFor(req)
	if err != nil {
		return Response{Error: err.Error()}
	}
	wait := time.Duration(req.WaitSec) * time.Second
	start := time.Now()
	deadline := start.Add(wait)
	d.metrics.fetchInflight.Inc()
	defer d.metrics.fetchInflight.Dec()
	for {
		msgs, err := d.store.Query(f)
		if err != nil {
			return Response{Error: err.Error()}
		}
		if len(msgs) > 0 || wait <= 0 || time.Now().After(deadline) {
			d.metrics.fetchWait.Observe(time.Since(start).Seconds())
			d.recordRead("fetch", req.Agent, len(msgs))
			return Response{OK: true, Messages: d.toViews(msgs, req.MaxChars)}
		}
		if !sleepCtx(ctx, 2*time.Second) {
			d.metrics.fetchWait.Observe(time.Since(start).Seconds())
			d.recordRead("fetch", req.Agent, len(msgs))
			return Response{OK: true, Messages: d.toViews(msgs, req.MaxChars)}
		}
	}
}

// recordRead attributes a query/fetch to its agent: a hit or miss, and the count
// of messages handed over.
func (d *daemon) recordRead(op, agent string, n int) {
	a := agentLabel(agent)
	result := "miss"
	if n > 0 {
		result = "hit"
	}
	d.metrics.reads.WithLabelValues(op, a, result).Inc()
	if n > 0 {
		d.metrics.returned.WithLabelValues(op, a).Add(float64(n))
	}
}

// allocNeedsTargetAndNote is the refusal of an alloc without a site or a note: an account
// without them cannot be found again with cred list, so its password is as good as lost.
const allocNeedsTargetAndNote = "alloc needs a target (the site, https://<host>) and a note (what the account is for: " +
	"'<role> of org <id>, <test>'), so the account and its password can be found again. " +
	"CLI: mailotp alloc --mailbox 01 --target https://<host> --note '<role> of org <id>, <test>'"

func (d *daemon) opAlloc(req Request) Response {
	slot := normalizeSlotOrEmpty(req.Mailbox)
	if slot == "" {
		return Response{Error: "alloc requires --mailbox NN"}
	}
	addr := mailboxAddress(slot)
	if addr == "" {
		return Response{Error: "mailbox " + slot + " is not configured"}
	}
	if strings.TrimSpace(req.Target) == "" || strings.TrimSpace(req.Note) == "" {
		log.Printf("alloc REFUSED agent=%s mailbox=%s: target=%q note=%q", agentLabel(req.Agent), slot, strings.TrimSpace(req.Target), strings.TrimSpace(req.Note))
		return Response{Error: allocNeedsTargetAndNote}
	}
	handle := randToken(8)
	ttl := allocTTL(req.TTLSec)
	a := Allocation{Handle: handle, Mailbox: slot, State: "open", CreatedAt: time.Now(), TTL: ttl, NoPlus: req.NoPlus}
	if req.NoPlus {
		ok, err := d.store.AcquireLease(slot, handle, ttl)
		if err != nil {
			return Response{Error: "lease: " + err.Error()}
		}
		if !ok {
			return Response{Error: "mailbox " + slot + " is already leased to another agent"}
		}
		a.Address = addr
	} else {
		a.Tag = randToken(4)
		a.Address = plusTag(addr, a.Tag)
	}
	if err := d.store.CreateAllocation(a); err != nil {
		return Response{Error: "create allocation: " + err.Error()}
	}
	resp := Response{OK: true, Handle: handle, Address: a.Address, Tag: a.Tag}
	resp.Password, resp.Warning = d.mintCredential(a, req)
	issued := "issued"
	if resp.Password == "" {
		issued = "NONE"
	}
	log.Printf("alloc agent=%s mailbox=%s handle=%s address=%s target=%q password=%s", agentLabel(req.Agent), slot, handle, a.Address, strings.TrimSpace(req.Target), issued)
	return resp
}

// mintCredential issues the password for a new allocation and records it in
// the ledger before handing it out, so every password alloc gives an agent is
// already kept. When the ledger is unavailable no password is issued and the
// warning says so: a password nobody recorded is the problem the ledger solves.
func (d *daemon) mintCredential(a Allocation, req Request) (password, warning string) {
	if d.creds == nil {
		log.Printf("cred mint FAILED agent=%s address=%s: ledger unavailable: %s", agentLabel(req.Agent), a.Address, d.credsErr)
		return "", "no password issued: credential ledger unavailable (" + d.credsErr + "); a password you choose will not be recorded"
	}
	pw, err := generatePassword()
	if err != nil {
		log.Printf("cred mint FAILED agent=%s address=%s: %v", agentLabel(req.Agent), a.Address, err)
		return "", "no password issued: " + err.Error()
	}
	id, err := d.creds.Add(Credential{
		Address:  a.Address,
		Mailbox:  a.Mailbox,
		Target:   strings.TrimSpace(req.Target),
		Username: strings.TrimSpace(req.Username),
		Password: pw,
		Source:   credMinted,
		Handle:   a.Handle,
		Agent:    req.Agent,
		Note:     strings.TrimSpace(req.Note),
	})
	if err != nil {
		log.Printf("cred mint FAILED agent=%s address=%s: record credential: %v", agentLabel(req.Agent), a.Address, err)
		return "", "no password issued: record credential: " + err.Error()
	}
	log.Printf("cred minted id=%d agent=%s address=%s target=%q", id, agentLabel(req.Agent), a.Address, strings.TrimSpace(req.Target))
	return pw, ""
}

func (d *daemon) opRelease(req Request) Response {
	if req.Handle == "" {
		return Response{Error: "release requires --handle H"}
	}
	if err := d.store.ReleaseAllocation(req.Handle); err != nil {
		return Response{Error: err.Error()}
	}
	return Response{OK: true}
}

// opReopen gives a new handle for an address on a configured mailbox, so an
// account created with it can receive mail again (a login code, a password
// reset) after the original handle was released or pruned. Like any handle, it
// reads only mail stored after it was made. The bare mailbox address takes a
// whole-mailbox lease, exactly as alloc --no-plus does.
func (d *daemon) opReopen(req Request) Response {
	addr := strings.TrimSpace(req.Address)
	if addr == "" {
		return Response{Error: "reopen requires --address A"}
	}
	mb, tag, ok := splitMailboxAddress(addr, d.mboxes)
	if !ok {
		return Response{Error: "address " + addr + " is not on a configured mailbox"}
	}
	if tag != "" && !validTag(tag) {
		return Response{Error: "bad +tag in " + addr + ": only letters and digits are accepted"}
	}
	// A +tag address is reopened only when mailotp has a record of it: a ledger
	// row, an earlier allocation or mail that reached it. Otherwise the address
	// was never issued (an agent made it up), and a handle on it would let an
	// account exist that the ledger knows nothing about. Force overrides this
	// for an account made before the ledger, whose mail has been pruned.
	basis, warning := "mailbox", ""
	if tag != "" {
		addr := plusTag(mb.Email, tag)
		var err error
		basis, err = d.addressBasis(addr)
		if err != nil {
			return Response{Error: "check address: " + err.Error()}
		}
		if basis == "" {
			if !req.Force {
				log.Printf("reopen REFUSED agent=%s address=%s: never issued, no ledger row, no allocation, no mail", agentLabel(req.Agent), addr)
				return Response{Error: "mailotp has no record of " + addr + " (no ledger row, no allocation, no mail): it was never issued. " +
					"For a new account use alloc. To recover an account made before the ledger, reopen --force (logged)"}
			}
			basis = "FORCED"
		}
		if basis != "ledger" {
			warning = "no password is recorded for " + addr + ": once you know the one the account uses (after a reset, say), record it with cred save"
		}
	}
	handle := randToken(8)
	ttl := allocTTL(req.TTLSec)
	a := Allocation{Handle: handle, Mailbox: mb.Slot, Tag: tag, State: "open", CreatedAt: time.Now(), TTL: ttl}
	if tag == "" {
		ok, err := d.store.AcquireLease(mb.Slot, handle, ttl)
		if err != nil {
			return Response{Error: "lease: " + err.Error()}
		}
		if !ok {
			return Response{Error: "mailbox " + mb.Slot + " is already leased to another agent"}
		}
		a.NoPlus = true
		a.Address = mb.Email
	} else {
		a.Address = plusTag(mb.Email, tag)
	}
	if err := d.store.CreateAllocation(a); err != nil {
		return Response{Error: "create allocation: " + err.Error()}
	}
	log.Printf("reopen agent=%s handle=%s address=%s basis=%s", agentLabel(req.Agent), handle, a.Address, basis)
	return Response{OK: true, Handle: handle, Address: a.Address, Tag: a.Tag, Warning: warning}
}

// addressBasis says why mailotp knows addr: "ledger" (a credential row),
// "allocation" (an earlier alloc or reopen still in the corpus) or "mail" (a
// stored message reached it). It returns "" when there is no record at all.
func (d *daemon) addressBasis(addr string) (string, error) {
	if d.creds != nil {
		rows, err := d.creds.Find(CredFilter{Address: addr, Limit: 1})
		if err != nil {
			return "", err
		}
		if len(rows) > 0 {
			return "ledger", nil
		}
	}
	act, err := d.store.AddressActivity(addr)
	if err != nil {
		return "", err
	}
	switch {
	case act.Allocations > 0:
		return "allocation", nil
	case act.Mail > 0:
		return "mail", nil
	}
	return "", nil
}

// opCredSave appends a credential the caller used: a password the target set or
// rejected the issued one for, a changed password, or an account made with no
// mailotp address at all (any address or a bare username is accepted, so other
// tools can use the ledger too). The reply omits the password the caller sent.
func (d *daemon) opCredSave(req Request) Response {
	if d.creds == nil {
		return Response{Error: "credential ledger unavailable: " + d.credsErr}
	}
	target := strings.TrimSpace(req.Target)
	if target == "" {
		return Response{Error: "cred_save requires a target (the site the account is on)"}
	}
	note := strings.TrimSpace(req.Note)
	if req.Password == "" && note == "" {
		return Response{Error: "cred_save requires a password, or a note alone to annotate the recorded one"}
	}
	addr := strings.TrimSpace(req.Address)
	handle := strings.TrimSpace(req.Handle)
	if addr == "" && handle != "" {
		a, ok, err := d.store.GetAllocation(handle)
		if err != nil {
			return Response{Error: err.Error()}
		}
		if !ok {
			return Response{Error: fmt.Sprintf("unknown handle %q (give the address instead)", handle)}
		}
		addr = a.Address
	}
	user := strings.TrimSpace(req.Username)
	if addr == "" && user == "" {
		return Response{Error: "cred_save requires an address, a handle or a username"}
	}
	cr := Credential{
		Address:   addr,
		Target:    target,
		Username:  user,
		Password:  req.Password,
		Source:    credSaved,
		Handle:    handle,
		Agent:     req.Agent,
		Note:      note,
		CreatedAt: time.Now(),
	}
	if req.Password == "" {
		// A note alone annotates the account: its newest password is recorded
		// again with the note, so the caller never has to send the password.
		prev, err := d.creds.Find(CredFilter{Address: addr, Username: user, Target: target, Limit: 1})
		if err != nil {
			return Response{Error: err.Error()}
		}
		if len(prev) == 0 {
			who := addr
			if who == "" {
				who = user
			}
			return Response{Error: fmt.Sprintf("nothing is recorded for %s on %s to annotate: give the password with --password-stdin", who, target)}
		}
		cr.Password = prev[0].Password
		cr.Source = credNoted
		cr.Target = prev[0].Target
		if cr.Username == "" {
			cr.Username = prev[0].Username
		}
	}
	if mb, _, ok := splitMailboxAddress(addr, d.mboxes); ok {
		cr.Mailbox = mb.Slot
	}
	id, err := d.creds.Add(cr)
	if err != nil {
		return Response{Error: "save credential: " + err.Error()}
	}
	cr.ID = id
	log.Printf("cred %s id=%d agent=%s address=%s username=%q target=%q", cr.Source, id, agentLabel(req.Agent), addr, cr.Username, cr.Target)
	v := credView(cr)
	v.Password = ""
	return Response{OK: true, Credentials: []CredView{v}}
}

// opCredGet reads ledger rows back, newest first. Every read is logged (who,
// which filter, how many rows; never the password), so the operator can see
// which agent took which credential.
func (d *daemon) opCredGet(req Request) Response {
	if d.creds == nil {
		return Response{Error: "credential ledger unavailable: " + d.credsErr}
	}
	f := CredFilter{
		Address:  strings.TrimSpace(req.Address),
		Target:   strings.TrimSpace(req.Target),
		Username: strings.TrimSpace(req.Username),
		Limit:    req.Limit,
	}
	rows, err := d.creds.Find(f)
	if err != nil {
		return Response{Error: err.Error()}
	}
	log.Printf("cred read agent=%s address=%q target=%q username=%q rows=%d", agentLabel(req.Agent), f.Address, f.Target, f.Username, len(rows))
	views := make([]CredView, 0, len(rows))
	for _, r := range rows {
		views = append(views, credView(r))
	}
	return Response{OK: true, Credentials: views}
}

// opCredList lists the accounts matching a filter, one per address (or
// username) and target, without any password: which accounts exist, who made
// them, what they are for (the newest note) and whether the site ever wrote to
// them. A caller then takes the one password it needs with cred_get.
func (d *daemon) opCredList(req Request) Response {
	if d.creds == nil {
		return Response{Error: "credential ledger unavailable: " + d.credsErr}
	}
	f := CredFilter{
		Address:  strings.TrimSpace(req.Address),
		Target:   strings.TrimSpace(req.Target),
		Username: strings.TrimSpace(req.Username),
		Limit:    req.Limit,
	}
	accts, err := d.creds.Accounts(f)
	if err != nil {
		return Response{Error: err.Error()}
	}
	views := make([]AccountView, 0, len(accts))
	for _, a := range accts {
		l := a.Latest
		v := AccountView{
			Address: l.Address, Username: l.Username, Target: l.Target, Mailbox: l.Mailbox,
			Rows: a.Rows, LatestID: l.ID, LatestSource: l.Source, LatestAgent: l.Agent, CreatedBy: a.CreatedBy,
			LatestAt: l.CreatedAt.UTC().Format(time.RFC3339), FirstAt: a.FirstAt.UTC().Format(time.RFC3339),
			Note: a.Note,
		}
		if l.Address != "" {
			act, err := d.store.AddressActivity(l.Address)
			if err != nil {
				return Response{Error: err.Error()}
			}
			v.Mail = act.Mail
			if !act.LastMailAt.IsZero() {
				v.LastMailAt = act.LastMailAt.UTC().Format(time.RFC3339)
			}
			v.LastMailFrom = act.LastFrom
		}
		views = append(views, v)
	}
	log.Printf("cred list agent=%s address=%q target=%q username=%q accounts=%d", agentLabel(req.Agent), f.Address, f.Target, f.Username, len(views))
	return Response{OK: true, Accounts: views}
}

func (d *daemon) opMailboxes() Response {
	stats, err := d.store.Stats()
	if err != nil {
		return Response{Error: err.Error()}
	}
	var views []MailboxView
	for _, mb := range d.mboxes {
		v := MailboxView{Mailbox: mb.Slot, Address: mb.Email, State: "syncing"}
		if st, ok := stats[mb.Slot]; ok {
			v.Count = st.Count
			if !st.LastDate.IsZero() {
				v.LastDate = st.LastDate.Format(time.RFC3339)
			}
		}
		views = append(views, v)
	}
	return Response{OK: true, Mailboxes: views}
}

func (d *daemon) toViews(msgs []StoredMsg, maxChars int) []MsgView {
	if maxChars <= 0 {
		maxChars = d.maxChars
	}
	out := make([]MsgView, 0, len(msgs))
	for _, m := range msgs {
		body, trunc := capStr(m.Body, maxChars)
		out = append(out, MsgView{
			Mailbox: m.Mailbox, Folder: m.Folder, From: m.From, To: m.To,
			Subject: m.Subject, Date: m.Date.Format(time.RFC3339), Body: body, Truncated: trunc,
		})
	}
	return out
}

// --- small helpers ---

// allocTTL is the lifetime of an allocation or lease: the requested seconds, or
// 15 minutes when none were given.
func allocTTL(sec int) time.Duration {
	if sec <= 0 {
		return 15 * time.Minute
	}
	return time.Duration(sec) * time.Second
}

func plusTag(addr, tag string) string {
	at := strings.IndexByte(addr, '@')
	if at < 0 {
		return addr
	}
	return addr[:at] + "+" + tag + addr[at:]
}

func randToken(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return fmt.Sprintf("%d", time.Now().UnixNano())
	}
	return hex.EncodeToString(b)
}

func normalizeSlotOrEmpty(s string) string {
	if strings.TrimSpace(s) == "" {
		return ""
	}
	return normalizeSlot(s)
}

func splitCSV(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func nextBackoff(d time.Duration) time.Duration {
	d *= 2
	if d > 60*time.Second {
		d = 60 * time.Second
	}
	return d
}

// sleepCtx sleeps for d or until ctx is cancelled. It returns false if the
// context was cancelled (caller should stop).
func sleepCtx(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}
