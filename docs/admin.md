# Admin

`/admin` is gated by a DB-backed session created during first-run setup. Setup
requires the one-time `SETUP_TOKEN` (or `DATA_DIR/setup_token`). The admin can:

- see storage usage, the hard cap, active reservations, and every file;
- search by filename or ID and paginate;
- open files, delete one file, or select up to 200 for bulk deletion; deletion
  claims the row before storage cleanup, and bulk delete queues claims for the
  janitor without making storage calls in the request;
- generate an approved user hash for someone and show it once;
- inspect user-hash prefixes, approval, usage, and last-used time;
- set a per-hash file-size limit and retention override;
- approve/unapprove uploads and revoke/restore authentication without exposing
  the raw hash.

If the requested file page no longer exists, the dashboard shows the last
available page for the current search.

Per-hash limits inherit the current instance `MAX_FILE_SIZE` and `RETENTION` by
default. New self-service hashes and admin-created hashes with blank limit
fields store that inheritance marker, so later instance changes apply to their
new uploads. Typing a limit in the admin form pins an explicit per-hash override
that does not follow instance changes; clear the field to return to
inheritance. Set either to `0` for unlimited: a hash with `max_file_size=0` may
exceed the instance file-size default (up to the provider limit), and a hash
with `retention=0` gets files that never expire. The retention value is captured
when each upload commits, so later hash or instance changes apply to new files
only. Existing hashes with stored concrete limits, including older self-service
hashes, remain pinned to those values until an admin clears their limit fields.

The editable file-size field shows the exact byte count when a shorter label
would round it. Saving a retention change leaves that byte count intact.

The **User hashes** table is paginated at 50 hashes per page. Self-service hash
creation is also bounded by `MAX_UNAPPROVED_KEYS` (default `1000`; `0` disables
the cap). Admin-created hashes are approved and do not count toward it. At the
cap, `POST /api/v1/keys` returns `503 key_capacity_reached`; approving an
unapproved hash frees a slot. Unapproving an approved hash puts it back in the
unapproved count, and admin actions are never blocked by the cap.

Revoking a hash blocks new authenticated API requests and makes pending upload
status, part URL/report and completion requests fail, close and refund the
intent. Unapproving has the same effect on pending uploads only while public
uploads are disabled. Abort still works with only the upload token. Files
already committed remain available.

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
