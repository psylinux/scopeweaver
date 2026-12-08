---
name: email-otp
description: Read a sign-up email (one-time code or confirmation link) from a controlled ARTEX mailbox, using the mailotp helper. Use during account creation and any flow that emails a code or verification link.
allowed-tools: Bash(mailotp:*)
---

# Email OTP / confirmation link

ARTEX owns a small pool of real, readable mailboxes for creating and operating its
own accounts on in-scope targets. Use them for authenticated testing, A/B
comparisons, IDOR and other tests that need two distinct accounts, and any flow
that requires an email address or verification.

A background service (`mailotp serve`) continuously syncs those mailboxes into a
local store. You never connect to a mailbox yourself: every `mailotp` command below
is a fast local read against that store. The helper prints each email's `From`,
`Date`, `To`, `Subject` and full decoded body, and does not try to find the code
for you: read the printed email and take the one-time code or verification link
yourself. The code is sometimes in the **subject**, and some emails carry it only
in their HTML part, so the helper prints both the plain text and, under a
`--- HTML part (tags stripped) ---` marker, the readable HTML text (with any `href`
links collected under `Links in this email:`). **Read the whole output.** The
service loads the mailbox password itself, so you never see or handle it.

Only ever read mailboxes you own through this helper, and only create accounts you
own on the target.

## Sign up and read your own code (the normal flow)

These mailboxes are shared by many agents at once, so you must read **your** email,
not someone else's. `mailotp alloc` gives you a unique address for one sign-up and
a handle that reads exactly its reply:

1. Reserve an address on a mailbox, naming the site you sign up on:

   ```
   mailotp alloc --mailbox 01 --target https://target.example
   ```
   ```
   handle:  8142abc9cbe2dda1
   address: psylinux.hackerone.test01+95bb6638@gmail.com
   password: Kq7@hWm3pTzR8vYc
   ```

2. Enter that `address` and that `password` in the target's sign-up form and
   submit. The password is already recorded in the credential ledger (see
   "Passwords" below); do not invent another one.

3. Wait for and read only your message, by its handle:

   ```
   mailotp fetch --handle 8142abc9cbe2dda1 --wait 90
   ```
   It blocks up to `--wait` seconds for your email to arrive, then prints it:
   ```
   Mailbox: 01
   From:    no-reply@target.example
   To:      psylinux.hackerone.test01+95bb6638@gmail.com
   Date:    2026-11-24T02:37:46Z
   Subject: Verify your email

   Your verification code is 123456. Or confirm at
   https://target.example/verify?token=...
   ```

4. Read the code or link out of it and use it (type the code, or open the link).

5. When done, free the reservation: `mailotp release --handle 8142abc9cbe2dda1`.

Gmail delivers `...test01+<tag>@gmail.com` to the same inbox and keeps the `+tag`
in the `To` header, so the handle reads your message even while other agents use
the same mailbox. If a site **rejects `+`** in an address, lease the whole mailbox
instead: `mailotp alloc --mailbox 01 --no-plus` returns the bare address and holds
the mailbox for you until you `release`.

Use mailbox `01` for one account and `02` for a second, independent account (the
two sides of an A/B or IDOR test). `mailotp mailboxes` lists the slots and how many
messages are synced.

## Passwords: the credential ledger

Every account you create must be usable again later: by you in a later step, by
another agent, and by the person who re-tests your finding by hand. That only
works if its password is kept, so `mailotp` keeps it in a credential ledger that
is never pruned (a `release` does not touch it).

- **Use the password `alloc` printed.** It was recorded before it was printed.
- **The password you used differs?** The site rejected the issued one (length or
  character rules), set its own, or you changed it during the test. Record the one
  that works now:

  ```
  mailotp cred save --address psylinux.hackerone.test01+95bb6638@gmail.com \
    --target https://target.example --password 'the-password-you-used' \
    --note "site requires 8-12 chars"
  ```
  Add `--username U` when the site has a username apart from the address. An
  account made without a mailotp address is recorded with `--username` alone.
  Rows are never overwritten: a new row is the account's current password, and
  older rows stay as its history.

- **Log in again later:**

  ```
  mailotp cred get --address psylinux.hackerone.test01+95bb6638@gmail.com
  mailotp cred get --target target.example
  ```
  The first row of an account is the password to use now.

- **The login (or a password reset) emails a code?** The original handle is
  released or gone. Get a new one for the same address **before** you trigger the
  email, then read it:

  ```
  mailotp reopen --address psylinux.hackerone.test01+95bb6638@gmail.com
  mailotp fetch --handle <new handle> --wait 90
  ```

- **Never put a password in a finding, evidence, a report or a note.** Name the
  account by its address; anyone who needs the password reads it from the
  ledger.

If `alloc` prints `warning: no password issued`, the ledger is unavailable: choose
a password yourself, and say in your notes that it is not recorded.

## Searching the mailboxes

To look through mail already received (not tied to one alloc), search the local
store directly:

```
mailotp query --mailbox 01 --from target.example --since 15m
mailotp query --subject verify --limit 5
```

`query` returns matches at once (newest first); `fetch` is the same search but
waits for a match to appear.

**A mailbox-wide read is not scoped to you.** `query` / `fetch --mailbox NN` (with no
`--handle`) return every message in that shared mailbox inside the window: other
agents' sign-ups, and real pre-existing mail the mailbox already carried. A code you
find this way may belong to someone else or to no test at all. Prefer `alloc` +
`fetch --handle`, and whatever you read, apply the provenance check below before you
use a code.

## Options

- `--handle H`: read only the message for an `alloc` or `reopen` handle (the
  normal way). A handle reads only mail stored after it was made.
- `--target <site>` / `--username <u>` (alloc, cred): the site the account is on
  and its username, recorded with the password.
- `--mailbox NN`: a slot, e.g. `01` or `02`.
- `--from` / `--to` / `--subject` / `--body <substr>`: case-insensitive substring
  filters (`--to` matches the `To`/`Delivered-To`, e.g. a `+tag`).
- `--since <dur>`: only mail received within the window, e.g. `30m`.
- `--wait <sec>` (fetch, default 90): how long to wait for a match to arrive.
- `--limit <n>` / `--max-chars <n>`: cap the result count / body length.
- `--agent <id>`: override the identity labelled on your reads for metrics. You
  usually do not need it: a read is attributed to your task automatically (from the
  task directory you run in), so the operator already sees which agent read which
  mail.
- `--json`: machine-readable output.

Exit code `0` means a message was printed; `2` means nothing matched within
`--wait` (make sure you actually triggered the send, then retry with a longer
`--wait`); `1` is a configuration or service error.

## Before you use a code or link

A code is yours only if you can tie it to a sign-up you just performed. Check, every
time:

- **Read by your own handle?** `fetch --handle` is scoped to your `alloc` address, so
  its result is yours. This is the safe default; prefer it.
- **Read by a mailbox-wide query/fetch?** Then confirm both: the `To:` (or
  `Delivered-To:`) header carries **your** `+tag` from `alloc`, **and** the `From:` /
  `Subject:` match the exact service you just submitted your address to.

If the `To:` is the bare address or a tag that is not yours, or the sender is a
service you did not just sign up for, the code is **not yours**: do not enter it
anywhere, log it as an observation (note it as ambient mailbox noise, with the
sender), and move on. These mailboxes are real and shared, so unrelated confirmation
codes will arrive on their own. Finding a code is not evidence that you triggered it.

## Notes

- Reads are **read-only** and re-readable: a message is never marked read or
  deleted, so you can fetch the same email again as many times as you need.
- `mailotp fetch --mailbox 01 --wait 60` still works for a quick "newest on this
  mailbox" read, and falls back to a direct IMAP read if the service is down. But
  for a sign-up, prefer `alloc` + `fetch --handle`, so you never read another
  agent's code.
