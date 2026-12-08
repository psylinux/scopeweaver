---
name: email-otp
description: Test accounts on targets, with the controlled ARTEX mailboxes (mailotp). Gives a sign-up address plus a password that is recorded for later, reads the verification email (code or link), records a password that changed, and looks up the password of an account created earlier. Use for every sign-up, every login to an account created before, every password change or reset, and any flow that emails a code or a link.
allowed-tools: Bash(mailotp:*)
---

# Test accounts and email codes (mailotp)

ARTEX owns two real, readable mailboxes for creating and operating its own accounts
on in-scope targets: mailbox `01` (psylinux.hackerone.test01@gmail.com) and mailbox
`02` (psylinux.hackerone.test02@gmail.com), two separate accounts for authenticated,
A/B and IDOR tests. `mailotp` gives each sign-up a unique address of one of them, a
password that is already recorded in the **credential ledger**, and a **handle** that
reads only the mail sent to that address. The ledger is what lets you, another agent
or the person who re-tests your finding log into the account again later.

You never connect to a mailbox yourself and never see its password: every `mailotp`
command is a local call to a background service.

## Rules (always)

1. **Create every account with `mailotp alloc`**, and sign up with exactly the
   address and password it prints. Never type any other email address (this
   environment cannot read its mail) and never make up a password when `alloc` gave
   you one.
2. **Always pass `--target https://<host>`** (scheme and host of the site, no path)
   to `alloc` and `cred save`, so the account can be found again by its site.
3. **The moment the working password is not the recorded one, record it** with
   `mailotp cred save`, before any other step: the site rejected the issued password
   or set its own, or you changed or reset it during a test.
4. **Never write a password** into a finding, evidence, report, note or message.
   Name the account by its address and site; whoever needs the password reads it
   from the ledger.
5. **Use a code or link only if it is yours**: read by your own handle, or addressed
   to your own `+tag` and sent by the service you just used. See "Before you use a
   code or link".
6. **Release each handle** when its email step is done. The account and its password
   stay in the ledger; a release never touches them.

## Which command, when

| You need to | Run |
|---|---|
| See whether your task already has an account on the site | `mailotp cred get --target <host>` |
| Create an account | `mailotp alloc --mailbox 01 --target https://<host>` |
| Create a second, independent account (A/B, IDOR) | `mailotp alloc --mailbox 02 --target https://<host>` |
| Read the verification email of a new account | `mailotp fetch --handle <handle> --wait 90` |
| Record a password that is not the issued one | `mailotp cred save --address <address> --target https://<host> --password '<password>' --note '<why>'` |
| Log into an account created earlier | `mailotp cred get --address <address>` (first row = current password) |
| Read a login code or reset email of an earlier account | `mailotp reopen --address <address>`, then trigger the email, then `mailotp fetch --handle <new handle> --wait 90` |
| Finish an email step | `mailotp release --handle <handle>` |

## 1. Create and verify an account

1. Check first whether your task already has an account on the site:

   ```
   mailotp cred get --target target.example
   ```
   Each row shows `source: minted by task24 at ...`: the task that made it. Reuse an
   account of your own task when the test allows it. Do not change the password of
   an account another task made: create your own. Exit code `2` (`no credential
   matched`) means there is none yet.

2. Reserve an address, naming the site:

   ```
   mailotp alloc --mailbox 01 --target https://target.example
   ```
   ```
   handle:  8142abc9cbe2dda1
   address: psylinux.hackerone.test01+95bb6638@gmail.com
   password: Kq7@hWm3pTzR8vYc
   ```
   If the site asks for a username apart from the email, choose it now and add
   `--username <name>` to the same command, so it is recorded with the password.

3. Fill the sign-up form with exactly that `address` and that `password`, and submit.

4. Read only your own reply, by its handle:

   ```
   mailotp fetch --handle 8142abc9cbe2dda1 --wait 90
   ```
   It waits up to `--wait` seconds for the email, then prints it:
   ```
   Mailbox: 01
   From:    no-reply@target.example
   To:      psylinux.hackerone.test01+95bb6638@gmail.com
   Date:    2026-11-24T02:37:46Z
   Subject: Verify your email

   Your verification code is 123456. Or confirm at
   https://target.example/verify?token=...
   ```
   Read the whole output: the code is sometimes only in the **subject**, or only in
   the HTML part, printed after a `--- HTML part (tags stripped) ---` marker (with the
   links collected under `Links in this email:`). Take the code or link yourself and
   use it.

5. Did the site refuse the password (length or character rules) and you used another
   one, or did it set one for you? Record the one that works, right away:

   ```
   mailotp cred save --address psylinux.hackerone.test01+95bb6638@gmail.com \
     --target https://target.example --password 'the-password-that-works' \
     --note "site requires 8-12 characters"
   ```

6. Free the handle: `mailotp release --handle 8142abc9cbe2dda1`.

When you report a finding that uses the account, name it as "account
psylinux.hackerone.test01+95bb6638@gmail.com on https://target.example". Never its
password.

## 2. Log into an account created earlier

This is the same for you in a later step, for another task and for the re-tester.

1. Get its password; the first row of an account is the one to use now, older rows
   are its history:

   ```
   mailotp cred get --address psylinux.hackerone.test01+95bb6638@gmail.com
   ```
   ```
   id:       12
   target:   https://target.example
   address:  psylinux.hackerone.test01+95bb6638@gmail.com
   password: Kq7@hWm3pTzR8vYc
   source:   minted by task24 at 2026-12-08T22:34:34Z
   ```
   You only know the site? `mailotp cred get --target target.example` (a substring:
   it also finds `https://app.target.example`).

2. Does the login send a code or link by email (two-factor, magic link, "new device")?
   Get a new handle for the same address **before** you trigger the email: a handle
   reads only mail that arrives after it was made, so the old sign-up code is never
   mistaken for the new one.

   ```
   mailotp reopen --address psylinux.hackerone.test01+95bb6638@gmail.com
   ```
   ```
   handle:  5d0e7f21a9b3c4e8
   address: psylinux.hackerone.test01+95bb6638@gmail.com
   ```
   Then trigger the email, read it with `mailotp fetch --handle 5d0e7f21a9b3c4e8
   --wait 90`, and release that handle when done.

## 3. Change or reset a password during a test

1. A reset sends an email: run `mailotp reopen --address <address>` first, then
   request the reset, then `mailotp fetch --handle <new handle> --wait 90`.
2. As soon as the new password is set, before anything else:

   ```
   mailotp cred save --address <address> --target https://<host> \
     --password '<new password>' --note "changed in the password-reset test"
   ```
   The ledger never overwrites: the new row becomes the current password and the old
   one stays as history. If you skip this step, nobody can log into the account
   again.

## Accounts with a username, or without a mailotp address

- A username apart from the email: `--username <name>` on `alloc`, or on `cred save`
  together with `--address`.
- An account that has no mailotp address at all (an invite, credentials the site
  issued, a username-only sign-up): record it with the username alone:

  ```
  mailotp cred save --username tester01 --target https://target.example \
    --password '<password>' --note "issued by the admin invite flow"
  ```
  and find it later with `mailotp cred get --username tester01`.

## If something goes wrong

- `alloc` prints `warning: no password issued: ...` (on stderr) and no `password:`
  line: the ledger is unavailable. Do not create accounts you will need again; if you
  must continue, choose a password yourself and say in your notes that its password
  is not recorded. Never write the password itself there.
- `cred get` exits `2` with `no credential matched`: search by `--target <host>` with
  the bare host, or by `--address`.
- `fetch` exits `2`: nothing arrived within `--wait`. Make sure the site really sent
  the email (and, for an earlier account, that you ran `reopen` **before**
  triggering it), then retry with a longer `--wait`.
- A site rejects `+` in the address: `mailotp alloc --mailbox 01 --no-plus --target
  https://<host>` leases the bare address and holds the whole mailbox until you
  `release`. Release it as soon as the email step is done.

## Searching the mailboxes

To look through mail already received (not tied to one handle):

```
mailotp query --mailbox 01 --from target.example --since 15m
mailotp query --subject verify --limit 5
```

`query` returns matches at once (newest first); `fetch` is the same search but
waits for a match to appear.

**A mailbox-wide read is not scoped to you.** `query` / `fetch --mailbox NN` (with no
`--handle`) return every message in that shared mailbox inside the window: other
agents' sign-ups, and real pre-existing mail. A code you find this way may belong to
someone else or to no test at all. Prefer `alloc` + `fetch --handle`, and whatever you
read, apply the check below before you use a code.

## Before you use a code or link

A code is yours only if you can tie it to an email you just triggered. Check, every
time:

- **Read by your own handle?** `fetch --handle` is scoped to your address and to mail
  that arrived after the handle was made, so its result is yours. This is the safe
  default.
- **Read by a mailbox-wide query/fetch?** Then confirm both: the `To:` (or
  `Delivered-To:`) header carries **your** `+tag`, **and** the `From:` / `Subject:`
  match the exact service you just used.

If the `To:` is the bare address or a tag that is not yours, or the sender is a
service you did not just use, the code is **not yours**: do not enter it anywhere,
log it as an observation (ambient mailbox noise, with the sender), and move on. These
mailboxes are real and shared, so unrelated codes arrive on their own. Finding a code
is not evidence that you triggered it.

## Options

- `--handle H`: read only the mail of an `alloc` or `reopen` handle.
- `--target <site>` (alloc, cred save): the site the account is on, as
  `https://<host>`. On `cred get` it is a case-insensitive substring.
- `--username <name>` (alloc, cred save, cred get): the account's username.
- `--note <text>` (alloc, cred save): why the password changed, the account's role
  (admin, viewer), and similar.
- `--mailbox NN`: `01` or `02`.
- `--ttl <dur>` (alloc, reopen, default 15m): how long the handle stays valid.
- `--from` / `--to` / `--subject` / `--body <substr>` (query, fetch): case-insensitive
  substring filters (`--to` matches the `To`/`Delivered-To`, e.g. a `+tag`).
- `--since <dur>`: only mail received within the window, e.g. `30m`.
- `--wait <sec>` (fetch, default 90): how long to wait for a match to arrive.
- `--limit <n>` / `--max-chars <n>`: cap the result count / body length.
- `--password-stdin` (cred save): read the password from stdin instead of
  `--password`.
- `--agent <id>`: override the identity recorded with your calls. You usually do not
  need it: calls are attributed to your task automatically.
- `--json`: machine-readable output.

Exit code `0` means success (a message or credential was printed); `2` means nothing
matched (or a missing flag); `1` is a configuration or service error.

## Notes

- Reads are **read-only** and re-readable: a message is never marked read or deleted.
- Every password issued, saved and read is logged by the service with the task that
  did it (never the password itself), so the operator can see which agent used which
  account.
- `mailotp mailboxes` lists the slots and how many messages are synced.
