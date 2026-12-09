// actions.go - what a message asks the reader to do, pulled out of it so an agent
// does not have to dig through the body: its kind (invite, reset, code, verify,
// login, alert, other), the one-time code, the action link, and whether the sender
// is the site the account is on. The body stays in the reply for the rare mail
// these rules miss.
package main

import (
	"net/url"
	"regexp"
	"strings"
)

// Kinds, matched against the subject in this order (the first hit wins).
var kindRules = []struct {
	kind string
	re   *regexp.Regexp
}{
	{"invite", regexp.MustCompile(`(?i)invit|join .* (team|org|workspace)|added you`)},
	{"reset", regexp.MustCompile(`(?i)reset|forgot|password`)},
	{"code", regexp.MustCompile(`(?i)\bcode\b|\botp\b|one[- ]time|passcode|\bpin\b|security code|verification code`)},
	{"verify", regexp.MustCompile(`(?i)verif|confirm|activat|welcome|complete your|finish (your|setting)`)},
	{"login", regexp.MustCompile(`(?i)sign[- ]?in|log[- ]?in|magic link|new device`)},
	{"alert", regexp.MustCompile(`(?i)alert|incident|notif|warning|security|digest|report|summary|newsletter`)},
}

var (
	// a code right after a word that announces it: "code: 123456", "Your code is 123 456"
	codeNearRe = regexp.MustCompile(`(?i)(?:code|otp|one[- ]time|passcode|pin|verification|security)\b[^0-9A-Za-z\n]{0,12}(?:is|:)?[^0-9A-Za-z\n]{0,12}((?:\d[ -]?){3,7}\d)\b`)
	// a code alone on its line
	codeLineRe = regexp.MustCompile(`(?m)^[ \t]*(\d{4,8}|\d{3}[ -]\d{3})[ \t]*$`)
	// a code in the subject: "123456 is your code", "Your code: 123456"
	codeSubjRe = regexp.MustCompile(`\b(\d{4,8})\b`)
	// an alphanumeric code after an announcing word: "code: K7Q2ZP"
	codeAlnumRe = regexp.MustCompile(`(?i)(?:code|otp|passcode)\b[^0-9A-Za-z\n]{0,12}(?:is|:)?[^0-9A-Za-z\n]{0,12}\b([A-Z0-9]{6,8})\b`)
	yearRe      = regexp.MustCompile(`^(19|20)\d\d$`)
	hasDigit    = regexp.MustCompile(`\d`)
	hasLetter   = regexp.MustCompile(`[A-Za-z]`)

	actionWordRe = regexp.MustCompile(`(?i)verif|confirm|activat|reset|passw|invit|accept|join|magic|login|log-in|signin|sign-in|sign_in|` +
		`token|auth|ticket|validat|onboard|setup|set-up|register|callback|otp|code=|key=`)
	assetRe = regexp.MustCompile(`(?i)\.(png|jpe?g|gif|svg|webp|css|js|ico|woff2?|ttf)(\?|#|$)|/(static|assets|images?|img|fonts?)/|` +
		`(^|\.)cdn\.|cloudfront\.net|googleusercontent|gravatar`)
	noiseRe = regexp.MustCompile(`(?i)unsubscribe|optout|opt-out|preferences|privacy|terms|legal|/help|support\.|/support|` +
		`facebook\.com|twitter\.com|x\.com/|linkedin\.com|instagram\.com|youtube\.com|tiktok\.com|apps\.apple\.com|play\.google\.com|mailto:`)
	trackerRe = regexp.MustCompile(`(?i)awstrack\.me|sendgrid\.net|mandrillapp|list-manage|mailchimp|hubspotlinks|hs-sites|` +
		`mailgun|sparkpost|click\.|clicks\.|links?\.|email\.|e\.|track\.|trk\.|r\.`)
)

// msgKind classifies a message by its subject.
func msgKind(subject string) string {
	for _, r := range kindRules {
		if r.re.MatchString(subject) {
			return r.kind
		}
	}
	return "other"
}

// findCode returns the one-time code a message carries, or "" when it has none.
// It looks at the subject first, then at a code announced in the body, then at a
// number alone on a line. Years are not codes.
func findCode(subject, body string) string {
	if msgKind(subject) == "code" || codeNearRe.MatchString(subject) {
		if m := codeNearRe.FindStringSubmatch(subject); m != nil {
			return compactCode(m[1])
		}
		for _, m := range codeSubjRe.FindAllStringSubmatch(subject, -1) {
			if !yearRe.MatchString(m[1]) {
				return m[1]
			}
		}
	}
	if m := codeNearRe.FindStringSubmatch(body); m != nil {
		if c := compactCode(m[1]); len(c) >= 4 && len(c) <= 8 && !yearRe.MatchString(c) {
			return c
		}
	}
	for _, m := range codeLineRe.FindAllStringSubmatch(body, -1) {
		if c := compactCode(m[1]); !yearRe.MatchString(c) {
			return c
		}
	}
	if m := codeAlnumRe.FindStringSubmatch(body); m != nil && hasDigit.MatchString(m[1]) && hasLetter.MatchString(m[1]) {
		return m[1]
	}
	return ""
}

func compactCode(s string) string {
	return strings.NewReplacer(" ", "", "-", "").Replace(s)
}

// findLinks returns the action links of a message, best first: links whose URL
// names an action (verify, reset, invite, login, token...), without images,
// unsubscribe and social links. A tracking redirect counts only when nothing
// better is there. At most five.
func findLinks(body string) []string {
	type cand struct {
		u     string
		score int
	}
	seen := map[string]bool{}
	var cs []cand
	for _, raw := range urlRe.FindAllString(body, -1) {
		u := strings.TrimRight(raw, ".,;:!?)]}'\"")
		if seen[u] {
			continue
		}
		seen[u] = true
		if assetRe.MatchString(u) || noiseRe.MatchString(u) {
			continue
		}
		pu, err := url.Parse(u)
		if err != nil || pu.Host == "" {
			continue
		}
		rest := pu.EscapedPath() + "?" + pu.RawQuery
		score := 0
		if actionWordRe.MatchString(rest) {
			score += 10
		}
		if trackerRe.MatchString(pu.Host) {
			score -= 3
			if score <= 0 {
				score = 1 // a bare tracking redirect: kept, but only as a last resort
			}
		}
		if score > 0 {
			cs = append(cs, cand{u, score})
		}
	}
	// stable: best score first, then the order the mail gave them
	for i := 1; i < len(cs); i++ {
		for j := i; j > 0 && cs[j].score > cs[j-1].score; j-- {
			cs[j], cs[j-1] = cs[j-1], cs[j]
		}
	}
	out := []string{}
	for _, c := range cs {
		if len(out) == 5 {
			break
		}
		out = append(out, c.u)
	}
	return out
}

// siteDomain is the registrable part of a host, close enough for "is this the
// site's own mail": the last two labels, or three under a two-letter country
// code with a generic second level (example.co.uk, example.com.br).
func siteDomain(host string) string {
	host = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(host), "."))
	if i := strings.LastIndex(host, "@"); i >= 0 {
		host = host[i+1:]
	}
	if i := strings.IndexAny(host, ":/>"); i >= 0 {
		host = host[:i]
	}
	labels := strings.Split(host, ".")
	n := 2
	if len(labels) >= 3 && len(labels[len(labels)-1]) == 2 {
		switch labels[len(labels)-2] {
		case "co", "com", "org", "net", "gov", "ac", "edu":
			n = 3
		}
	}
	if len(labels) <= n {
		return host
	}
	return strings.Join(labels[len(labels)-n:], ".")
}

// targetHost is the host of a target as the ledger keeps it (https://app.example.com),
// or of a query someone typed (https://app.example.com/login, app.example.com).
func targetHost(target string) string {
	t := strings.TrimSpace(strings.ToLower(target))
	if i := strings.Index(t, "://"); i >= 0 {
		t = t[i+3:]
	}
	if i := strings.IndexAny(t, "/?#"); i >= 0 {
		t = t[:i]
	}
	if i := strings.LastIndex(t, "@"); i >= 0 {
		t = t[i+1:]
	}
	return t
}

var senderDomainRe = regexp.MustCompile(`@([A-Za-z0-9.-]+)`)

// normalizeTarget keeps a site as scheme://host: an agent that types the page
// it signed up on (https://app.example.com/signup?x=1) records the site, so a
// later lookup by host finds it. A target with no scheme is kept as given.
func normalizeTarget(t string) string {
	t = strings.TrimSpace(t)
	i := strings.Index(t, "://")
	if i <= 0 {
		return t
	}
	host := targetHost(t)
	if host == "" {
		return t
	}
	return strings.ToLower(t[:i]) + "://" + host
}

// fromTarget says whether a sender (a From header) is the site of target.
func fromTarget(from, target string) bool {
	m := senderDomainRe.FindStringSubmatch(from)
	if m == nil || target == "" {
		return false
	}
	return siteDomain(m[1]) == siteDomain(targetHost(target))
}

// msgNext is the one step a message of this kind asks for, in CLI words.
// target is the account's site from the ledger, when known.
func msgNext(kind, code, link, address, target string) string {
	site := target
	if site == "" {
		site = "https://<host>"
	}
	record := "printf '%s' \"$NEWPW\" | mailotp cred save --address " + address + " --target " + site + " --password-stdin --note '<role>, reset'"
	switch {
	case kind == "reset" && link != "":
		return "open the link and set a new password, then record it at once (other agents use this account too): " + record
	case kind == "reset" && code != "":
		return "enter the code on the site's reset form and set a new password, then record it at once (other agents use this account too): " + record
	case kind == "reset":
		return "a password notice with no link or code: if this account's password changed, record the new one: " + record
	case kind == "invite" && link != "":
		return "this invite is for this address's account: open the link signed in as it (or sign up through it), then record the role: " +
			"mailotp cred save --address " + address + " --target " + site + " --note '<new role>'. To invite someone else, alloc a new address for them first"
	case code != "":
		return "enter the code on the site"
	case link != "":
		return "open the link"
	case kind == "alert":
		return "nothing to do: a notice from the site (no code, no action link)"
	}
	return "nothing to do in this mail (no code, no action link). If you are waiting for one, read again with --wait 90; the body is below"
}
