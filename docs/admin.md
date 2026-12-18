# Admin

`/admin` is gated by a DB-backed session created during first-run setup. Setup
requires the one-time `SETUP_TOKEN` (or `DATA_DIR/setup_token`). The admin can:

- see storage usage, the hard cap, active reservations, and every file;
- search by filename or ID and paginate;
- open files, delete one file, or select and bulk-delete (S3 object first);
- generate an approved user hash for someone and show it once;
- inspect user-hash prefixes, approval, usage, and last-used time;
- set a per-hash file-size limit and retention override;
- approve/unapprove uploads and revoke/restore authentication without exposing
  the raw hash.

Per-hash limits default to the instance `MAX_FILE_SIZE` and `RETENTION`. Set
either to `0` for unlimited: a hash with `max_file_size=0` may exceed the
instance file-size default (up to the provider limit), and a hash with
`retention=0` gets files that never expire. The retention value is captured when
each upload commits, so later edits apply to new files only. Hashes that predate
this feature inherit the instance defaults until edited.

Admin POSTs are CSRF-protected. Login has a per-IP request budget and a
failure-only per-IP cooldown: after 5 consecutive wrong passwords, delays start
at 30 seconds and double up to 15 minutes. A successful login clears that
streak; 24 hours without a failure clears it naturally. There is no global
hard lockout: a warning is logged when 30 failures occur within 15 minutes, but
it never blocks the real admin. Password minimum is 12 characters; passwords
are bcrypt hashes (cost 12).
Sessions have an absolute `ADMIN_SESSION_TTL` and an idle
`ADMIN_IDLE_TIMEOUT`. **Logout** ends the current session; **Sign out
everywhere** revokes every session for the admin. The **Admin password** form
changes the password after verifying the current one and revokes every session,
including the current browser. Password-change attempts have their own per-IP
request budget and a failure-only cooldown keyed by the admin session. There is
intentionally only one admin account.

Session activity is persisted at most once every 30 seconds, so idle expiry may
take effect up to 30 seconds early. User-hash last-used times are refreshed at
most once every 5 minutes. These timestamps are written through bounded
in-memory gates; the first observed activity is always persisted.

When `PUBLIC_UPLOADS_ENABLED=false`, only approved hashes can upload. Hashes
that existed before the switch are not grandfathered in, so approve them from
this page. A generated hash is approved automatically and shown only once.

See [Security model](security.md) for session and credential handling.
