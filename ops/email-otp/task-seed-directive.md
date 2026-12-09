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
Test accounts and email codes: use only mailotp (`mailotp help`, and the email-otp skill).
Many agents use it at the same time: work only with the addresses alloc gave you.
1. See the accounts already on the site (no passwords): `mailotp cred list --target <site>`.
2. Create an account: `mailotp alloc --mailbox 01 --target https://<host> --note '<role>
of org <id>, <test>'` (`--mailbox 02` for a second, independent account, and for anyone
you invite: alloc the invitee first, then invite that address). Sign up with exactly the
printed address and password. Never type an email address mailotp did not issue, never
make up a +tag or a password.
3. Read its mail: `mailotp fetch --address <address> --wait 90`. Each mail comes with
Kind, Code and Link already pulled out and a Next line: do what Next says, and use a
code or link only when "Sender is the account's site: yes". Just the code:
`CODE=$(mailotp fetch --address <a> --wait 90 --code-only)`.
4. If the password that works is not the printed one (the site rejected or set it, you
changed or reset it), record it at once: `printf '%s' '<password>' | mailotp cred save
--address <a> --target https://<host> --password-stdin --note '<why>'`. A role change:
`mailotp cred save --address <a> --target https://<host> --note '<new role>'`.
5. Log in again later: `PW=$(mailotp cred get --address <a> --password-only)`, use
"$PW", then `unset PW`. A login code or reset mail: trigger it, then `mailotp fetch
--address <a> --wait 90`.
6. Never write a password into a finding, evidence, report or note: name every account
the finding used by address and site, with its role (attacker, victim, owner, member).
Mailbox 01 is psylinux.hackerone.test01@gmail.com and 02 is
psylinux.hackerone.test02@gmail.com. Only create and access accounts you own.
```

## Constraints (existing tasks)

Add both to each task, as `{"kind": "...", "text": "..."}`:

`allow`:

```
Test accounts (mailotp, used by many agents at once: work only with your own addresses): create every account with `mailotp alloc --mailbox 01 --target https://<host> --note '<role> of org <id>, <test>'` (`--mailbox 02` for a second account and for anyone you invite: alloc the invitee first) and sign up with exactly the printed address and password. Read its mail with `mailotp fetch --address <address> --wait 90`: Kind, Code and Link come already pulled out, do what its Next line says, and use a code or link only when the sender is the account's site. If the password that works is not the printed one, record it at once: `printf '%s' '<password>' | mailotp cred save --address <a> --target https://<host> --password-stdin --note '<why>'`; a role change: `mailotp cred save --address <a> --target https://<host> --note '<new role>'`. Log in again later with `PW=$(mailotp cred get --address <a> --password-only)` (pick the account with `mailotp cred list --target <site>`). Every reply ends with next or fix: follow it. In every finding, name each account by address and site, with its role. Details: `mailotp help` and the email-otp skill.
```

`deny`:

```
Writing an account's password into a finding, evidence, report, note or message (name the account by its address and site instead); signing up with, inviting or reading the mail of an email address mailotp did not issue (never make up a +tag); making up a password when `mailotp alloc` printed one; reading a whole mailbox (`query` or `fetch` without `--address`), which hands you other agents' mail; changing the password of an account another task made; `mailotp reopen --force` for anything but an account made before 2026-12-08.
```

## History

- **2026-12-09, mail by kind in `cred list` (authfix.16, instructions authfix.17)**:
  `cred list` (and the relay's `mailotp_cred_list`) now carries each account's kept
  mail counted by kind (`mail_kinds`, the kinds `fetch` reports) and the newest 20
  (`mail_log`: time, sender domain, kind; never a subject), so the host re-test tool no
  longer reads the mail store. The skill, the relay and RedAmon's catalog say that a
  `reset` on an account about to be used means its password may have changed. The
  constraints are unchanged. Change records: `programs/_ops/artex/2026-12-09-mailotp-mail-kinds/`
  and `programs/_ops/artex/2026-12-09-mailotp-kinds-instructions/` in the bug bounty tree.
- **2026-12-09, direct replies for many agents at once (authfix.15)**: an audit of
  every mailotp call by ARTEX, RedAmon and omp found a third of the reads piped into a
  parser to dig a code out of the body, 52 mailbox-wide reads (other tasks' mail
  included), lookups that missed an account by a path or the bare address, empty JSON
  answers, invented tags for invitees and resets never recorded. Now `fetch --address`
  reads one issued address (looking back 15 minutes), each mail comes with kind, code,
  link, sender check and next step, every reply says next or fix, `--json` always
  prints one value, `cred get --password-only` feeds a variable, `--target` matches by
  host, `cred list` alone lists your own accounts, and a mailbox-wide read is refused
  to agents (operator only, logged). The goal and both constraints were rewritten
  around these. Change record: `programs/_ops/artex/2026-12-09-mailotp-direct-replies/`
  in the bug bounty tree.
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
