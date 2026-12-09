# email-otp: what every task must tell its agents about test accounts

Agents follow what their prompt tells them, and the `email-otp` skill is only read
when an agent decides to load it (and only by agents the skill is made visible to, in
Settings > Agents). So the rules for test accounts have to be in the task itself, in
one of two places:

- **A new task**: seed the canonical goal text below into its goal at creation. The
  goal is per task (there is no template) and the planner and main agent read it as
  `{{.Goal}}`.
- **An existing task**: its goal cannot be edited through the API, so add the two
  constraints below with `POST /api/tasks/<id>/constraints`. Constraints are injected
  into the planner **and worker** system prompts every round, at the highest
  priority, so they reach the agent that actually runs `mailotp`.

## Canonical goal text (new tasks)

```
Test accounts and email codes: use only mailotp (details in the email-otp skill).
1. Before creating an account, see the accounts already on the site and what each is
for (no passwords shown): `mailotp cred list --target <host>`.
2. Create an account with `mailotp alloc --mailbox 01 --target https://<host> --note
'<role> of org <id>, <test>'` (use `--mailbox 02` for a second, independent account for
A/B and IDOR tests). Sign up with exactly the printed address and password. Never type
an email address mailotp did not issue (this environment cannot read its mail), never
make up a +tag and never make up a password.
3. Read the verification email with `mailotp fetch --handle <handle> --wait 90`. Read
the whole email, including the "--- HTML part ---" section and the subject. Use a code
or link only if you read it by your own handle (or it is addressed to your own +tag)
AND the sender is the service you just used; anything else is ambient mailbox noise,
log it and ignore it. Then `mailotp release --handle <handle>`.
4. If the password that works is not the printed one (the site rejected it or set its
own, or you changed or reset it), record it at once, before any other step:
`mailotp cred save --address <address> --target https://<host> --password '<password>'
--note '<why>'`. When an account's role changes (invited, promoted, removed), record
the new role: `mailotp cred save --address <address> --target https://<host> --note
'<new role>'` (no password).
5. To log in again later: pick the account with `mailotp cred list --target <host>`,
then `mailotp cred get --address <address> --limit 1` gives its current password. If
that login or a password reset sends an email, run `mailotp reopen --address <address>`
BEFORE triggering it, then read it with `mailotp fetch --handle <new handle> --wait
90`, then release that handle. reopen refuses an address mailotp did not issue.
6. Never write a password into a finding, evidence, report or note: name every account
the finding used by its address and site, with its role in the test (attacker,
victim, owner, member). Mailbox 01 is psylinux.hackerone.test01@gmail.com and 02 is
psylinux.hackerone.test02@gmail.com. Only create and access accounts you own.
```

## Constraints (existing tasks)

Add both to each task, as `{"kind": "...", "text": "..."}`:

`allow`:

```
Test accounts (mailotp): create every account with `mailotp alloc --mailbox 01 --target https://<host> --note '<role> of org <id>, <test>'` (`--mailbox 02` for a second, independent account) and sign up with exactly the printed address and password. If the password that works is not the printed one (the site rejected it or set its own, or you changed or reset it), record it at once with `mailotp cred save --address <address> --target https://<host> --password '<password>' --note '<why>'`; when an account's role changes, `mailotp cred save --address <address> --target https://<host> --note '<new role>'` (no password). To log into an account created earlier, pick it with `mailotp cred list --target <host>` (notes, no passwords), then `mailotp cred get --address <address> --limit 1`; if that login or a reset sends an email, run `mailotp reopen --address <address>` before triggering it and read it with `mailotp fetch --handle <new handle> --wait 90`. In every finding, name each account it used by address and site, with its role (attacker, victim). Details: the email-otp skill.
```

`deny`:

```
Writing an account's password into a finding, evidence, report, note or message (name the account by its address and site instead); signing up with, inviting or reopening an email address mailotp did not issue (never make up a +tag); making up a password when `mailotp alloc` printed one; `mailotp reopen --force` for anything but an account made before 2026-12-08.
```

## History

- **2026-12-09, a target and a note on every account**: a running task kept creating
  accounts with no note after the role notes were introduced, so `alloc` now refuses to
  run without `--target` and `--note` (the goal and constraints already ask for both),
  and `cred list` shows who made each account (`made: by taskN`). Change record:
  `programs/_ops/artex/2026-12-09-mailotp-note-required/` in the bug bounty tree.
- **2026-12-09, accounts that can be found again**: on one site (Mux) a task had made
  eight accounts, six with no note, three that never received mail, and two more
  addresses were reopened or allocated with no ledger row. `cred list` (accounts
  without passwords, with their newest note and mail), `cred save --note` with no
  password, and a `reopen` that refuses addresses mailotp never issued were added;
  the goal and both constraints now ask for a note with the role on every account
  and for the role of each address in every finding. Change record:
  `programs/_ops/artex/2026-12-09-mailotp-accounts/` in the bug bounty tree.
- **2026-12-08, the credential ledger**: `alloc` issues a recorded password, and
  `cred save`, `cred get` and `reopen` were added. Agents used to invent a password
  at sign-up and keep it nowhere, so an account could not be logged into again for a
  re-test or a reproduction. The goal text was rewritten as numbered steps, and the
  two constraints were written for the tasks that already existed. Change record:
  `programs/_ops/artex/2026-12-08-mailotp-credentials/` in the bug bounty tree.
- **2026-11-25, TICKET-011**: the previous seed said "run `mailotp fetch --mailbox
  01` (or `--mailbox 02`)". A mailbox-wide read returns every message in that shared
  mailbox inside the window, other agents' sign-ups and pre-existing mail included,
  so an agent can read a code that is not its own. On 2026-11-25 task 13 read a stray
  `verificationemail.com` code (953408) it never triggered and correctly held; across
  the fleet the mailbox-wide read was the dominant pattern (activity: `query
  --mailbox` 77, `alloc` 24, `fetch --handle` 52) and no goal mentioned
  `alloc`/`--handle` at all. Tasks 13-22 of the old instance were updated in place.
