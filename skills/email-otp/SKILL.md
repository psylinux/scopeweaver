---
name: email-otp
description: Test accounts on targets, with the controlled ARTEX mailboxes (mailotp). Gives a sign-up address plus a password that is recorded for later, reads that address's mail with the code and link already pulled out, records a password that changed and what each account is for (role, organisation), lists the accounts already on a site without passwords, and gives the password of the one you pick. Use for every sign-up, every login to an account created before, every password change or reset, every invite or role change, and any flow that emails a code or a link.
allowed-tools: Bash(mailotp:*)
---

# Test accounts and email codes (mailotp)

ARTEX owns two real, readable mailboxes for its own accounts on in-scope targets:
mailbox `01` (psylinux.hackerone.test01@gmail.com) and mailbox `02`
(psylinux.hackerone.test02@gmail.com). `mailotp` gives each account a unique address of
one of them and a password that is already recorded in the **credential ledger**, reads
that address's mail for you, and gives the password back later to you, to another
agent, or to whoever re-tests your finding.

Many agents use mailotp at the same time, on the same two mailboxes. Each one works
only with the addresses `alloc` gave it: a read is always for one address, and the
password of an account is changed only by the task that owns it.

`mailotp help` prints these steps; every command explains itself with `--help`.

## Rules (always)

1. **Create every account with `mailotp alloc`** and sign up with exactly the address
   and password it prints. Never type another email address, never make up a `+tag`,
   never make up a password.
2. **`--target https://<host>` and `--note '<role> of org <id>, <test>'`** on every
   `alloc`; it refuses to run without them. When the role changes (invited, promoted,
   removed), record it: `mailotp cred save --address <a> --target https://<host> --note '<new role>'`.
3. **Anyone you invite is a new account**: `alloc` it first (mailbox `02`), then invite
   that address. Never invite an address you made up.
4. **The moment the working password is not the recorded one, record it**, before any
   other step (the site rejected or set it, you changed or reset it).
5. **Never write a password** into a finding, evidence, report, note or message. Name
   each account by address and site with its role (attacker, victim, owner, member).
6. **Use a code or link only when the mail is yours**: read by your address, and
   `Sender is the account's site: yes` (`from_target: true` in JSON).

## Which command, when

| You need to | Run |
|---|---|
| The accounts on a site and what each is for | `mailotp cred list --target <site>` (no passwords); your own: `mailotp cred list` |
| Create an account | `mailotp alloc --mailbox 01 --target https://<host> --note '<role> of org <id>, <test>'` |
| A second, independent account (A/B, IDOR, an invitee) | the same with `--mailbox 02` |
| Read its mail (verification, login code, reset, invite) | `mailotp fetch --address <address> --wait 90` |
| Just the code, or just the link | `CODE=$(mailotp fetch --address <a> --wait 90 --code-only)`, `--link-only` |
| Record a password that changed | `printf '%s' '<new password>' \| mailotp cred save --address <a> --target https://<host> --password-stdin --note '<why>'` |
| Record a new role (same password) | `mailotp cred save --address <a> --target https://<host> --note '<new role>'` |
| Log into an account created earlier | `PW=$(mailotp cred get --address <a> --password-only)`, use `"$PW"`, then `unset PW` |

## 1. Create and verify an account

1. See what already exists: `mailotp cred list --target target.example`. Each account
   shows `made: by taskN`, its `note` (role), the mail kept for it by kind
   (`mail: 2 kept (reset 1, verify 1)`) and a `use:` line. A `reset` on an account you
   are about to log into means its password may have changed: try the ledger's
   password, and if the login fails, reset it and `cred save` the new one. Reuse one of
   your own task's accounts when the test allows; never change the password of another
   task's account, create your own.
2. Reserve an address:

   ```
   mailotp alloc --mailbox 01 --target https://target.example --note 'owner of a new org, IDOR A side'
   ```
   ```
   handle:  8142abc9cbe2dda1
   address: psylinux.hackerone.test01+95bb6638@gmail.com
   password: <printed here: already recorded, use it for the sign-up>
   next: sign up on https://target.example with this address and password, then read its mail: mailotp fetch --address psylinux.hackerone.test01+95bb6638@gmail.com --wait 90
   ```
   A username apart from the email: add `--username <name>` to the same command.
3. Sign up with exactly that address and password.
4. Read the mail. mailotp has already pulled out what it asks for:

   ```
   mailotp fetch --address psylinux.hackerone.test01+95bb6638@gmail.com --wait 90
   ```
   ```
   From:    no-reply@target.example
   To:      psylinux.hackerone.test01+95bb6638@gmail.com
   Subject: Verify your email
   Kind:    code
   Code:    123456
   Link:    https://target.example/verify?token=...
   Sender is the account's site: yes
   Next:    enter the code on the site
   ```
   Do what `Next` says. `Kind` is one of invite, reset, code, verify, login, alert,
   other. The body follows (shortened) for the rare mail where no code or link was
   found. `fetch --address` looks back 15 minutes (`--since 1h` for more), so a mail
   that arrived before you ran it is found too.
5. The site refused the password or set its own? Record the one that works at once:
   `printf '%s' '<password>' | mailotp cred save --address <a> --target https://target.example --password-stdin --note 'site requires 8-12 characters'`.
6. Done with mail for now: `mailotp release --handle 8142abc9cbe2dda1` (it also expires
   on its own; the account and its password stay).

When you report a finding that uses accounts, name each one with its role: "attacker:
psylinux.hackerone.test02+3c51d0aa@gmail.com (member of org 4f2a) on
https://target.example; victim: psylinux.hackerone.test01+95bb6638@gmail.com (owner of
org 4f2a)". Never a password.

## 2. Log into an account created earlier

The same for you later, for another task and for the re-tester.

1. Pick the account: from the finding (the addresses it names), or with `mailotp cred
   list --target <site>`. `--target` matches by host: `https://app.target.example/login`,
   `app.target.example` and `target` all find `https://app.target.example`.
2. Take its current password into a variable, never onto the screen:
   `PW=$(mailotp cred get --address <a> --password-only)`; log in with `"$PW"`, then
   `unset PW`.
3. The login emails a code or link (two-factor, magic link, new device)? Trigger it,
   then `mailotp fetch --address <a> --wait 90`. If another agent is reading the same
   address, fetch says so (`warning: another agent read this address's mail lately`):
   then compare the mail's `Date` with when you asked, and take the code you triggered.

## 3. Change or reset a password during a test

1. Request the reset on the site, then `mailotp fetch --address <a> --wait 90`: the mail
   comes as `Kind: reset` with the reset `Link`.
2. Set the new password, and before anything else record it:
   `printf '%s' '<new password>' | mailotp cred save --address <a> --target https://<host> --password-stdin --note 'changed in the reset test'`.
   The new row becomes the current password; the old one stays as history. Other
   agents log into the same accounts: a reset you do not record locks them all out.

## 4. Invite another account (roles, IDOR, tenant tests)

1. `mailotp alloc --mailbox 02 --target https://<host> --note 'member of org <id>, invited by <inviter address>'`.
2. Invite that address from the inviting account.
3. `mailotp fetch --address <invitee> --wait 90` gives `Kind: invite` and the invite
   `Link`; accept it (signing up with the invitee's address and password if the site
   asks).
4. Record the role it has now: `mailotp cred save --address <invitee> --target https://<host> --note '<role> of org <id>'`.

## Accounts with no mailotp address

Credentials the site issued, a username-only sign-up: record them with the username,
`printf '%s' '<password>' | mailotp cred save --username tester01 --target https://<host> --password-stdin --note '<why>'`,
and read them back with `mailotp cred get --username tester01 --target <host> --password-only`.

## Replies, errors and exit codes

- Every reply ends with `next: ...` (what to do now) or, on failure, `fix: ...` (the
  command that fixes it). Do what it says.
- `--json` prints exactly one JSON value on stdout: an array for `fetch`, `query`,
  `cred list` and `cred get` (`[]` when nothing matched), an object for `alloc`,
  `reopen` and `cred save`, and `{"ok": false, "op", "error", "fix"}` on failure. Each
  message has `kind`, `code`, `link`, `links`, `from_target` and `next`; `code` and
  `link` are `null` when the mail has none. `cred list` entries carry `mail_kinds`
  (count per kind) and `mail_log` (the newest 20: `at`, `from`, `kind`).
- Exit code `0`: done. `2`: nothing matched, or a missing flag. `1`: refused or a
  service error (read `fix`).
- `alloc` printed a warning and no password: the ledger is down. Do not create an
  account you will need again.
- `fetch` exits `2`: nothing arrived within `--wait`. Check the site really sent it,
  then fetch again; a mail older than `--since` (15m) is not shown.
- `fetch` answers `mailotp never issued <address>`: that address is not one of yours.
  Create the account with `alloc`.
- A site rejects `+` in addresses: `alloc --no-plus` leases the whole mailbox; read it
  with `fetch --handle <handle>` and release it as soon as the email step is done.

## What you cannot do, and why

- Read a whole mailbox (`query` or `fetch` without `--address` or `--handle`): it is
  refused and logged. The mailboxes are shared by every agent at once, so that read
  would hand you other tasks' codes and invites.
- `reopen --force`: only for recovering an account made before 2026-12-08, logged.

Every `alloc`, read, and password issued, saved, listed or read is logged with your
task (never the password itself), so the operator can see which agent used which
account.
