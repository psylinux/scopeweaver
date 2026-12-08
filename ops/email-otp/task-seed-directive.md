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
1. Before creating an account, check whether your task already has one on the site:
`mailotp cred get --target <host>`.
2. Create an account with `mailotp alloc --mailbox 01 --target https://<host>` (use
`--mailbox 02` for a second, independent account for A/B and IDOR tests). Sign up with
exactly the printed address and password. Never type an email address mailotp did not
issue (this environment cannot read its mail) and never make up a password.
3. Read the verification email with `mailotp fetch --handle <handle> --wait 90`. Read
the whole email, including the "--- HTML part ---" section and the subject. Use a code
or link only if you read it by your own handle (or it is addressed to your own +tag)
AND the sender is the service you just used; anything else is ambient mailbox noise,
log it and ignore it. Then `mailotp release --handle <handle>`.
4. If the password that works is not the printed one (the site rejected it or set its
own, or you changed or reset it), record it at once, before any other step:
`mailotp cred save --address <address> --target https://<host> --password '<password>'
--note '<why>'`.
5. To log in again later: `mailotp cred get --address <address>` gives the current
password (first row). If that login or a password reset sends an email, run
`mailotp reopen --address <address>` BEFORE triggering it, then read it with
`mailotp fetch --handle <new handle> --wait 90`, then release that handle.
6. Never write a password into a finding, evidence, report or note: name the account
by its address and site. Mailbox 01 is psylinux.hackerone.test01@gmail.com and 02 is
psylinux.hackerone.test02@gmail.com. Only create and access accounts you own.
```

## Constraints (existing tasks)

Add both to each task, as `{"kind": "...", "text": "..."}`:

`allow`:

```
Test accounts (mailotp): create every account with `mailotp alloc --mailbox 01 --target https://<host>` (`--mailbox 02` for a second, independent account) and sign up with exactly the printed address and password. If the password that works is not the printed one (the site rejected it or set its own, or you changed or reset it), record it at once with `mailotp cred save --address <address> --target https://<host> --password '<password>' --note '<why>'`. To log into an account created earlier, `mailotp cred get --address <address>` gives its current password (first row); if that login or a reset sends an email, run `mailotp reopen --address <address>` before triggering it and read it with `mailotp fetch --handle <new handle> --wait 90`. Details: the email-otp skill.
```

`deny`:

```
Writing an account's password into a finding, evidence, report, note or message (name the account by its address and site instead); signing up with an email address mailotp did not issue; making up a password when `mailotp alloc` printed one.
```

## History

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
