# Capacity, uploads, and retention

`MAX_STORAGE` is tracked in SQLite. Creating an upload intent reserves the
declared size before interim signs anything, so concurrent uploads cannot both
believe they fit. The reservation is converted into a committed file only after
the object is verified. The actual object size is checked with `HeadObject` at
completion and must match the declared size exactly; a mismatch is rejected and
the staging object is deleted.

File checksums are optional cached metadata, not part of quota accounting.
`FILE_HASHING_ENABLED=false` (the default) performs no server-side hashing and
shows no checksum section. Existing cached columns are kept but are not shown
until the flag is enabled.

When the flag is true and a live page has no cached pair for a file at most
8 MiB, interim attempts a server-side read for at most two seconds, computes
MD5 and SHA-256, and stores them in `files.md5` and `files.sha256`. Cached
hashes display immediately. Larger files never trigger a checksum read; their
page omits the checksum section. A slow or failed read also leaves both columns
empty and the page says hashes are unavailable instead of holding the page
open. A later view retries the bounded read only for eligible files.

Set `MAX_STORAGE=0` (or `MAX_STORAGE=unlimited`) to disable the global cap. The
per-file limit still applies and `/api/v1/status` reports
`accepting_uploads: true`. Public pages never show usage counts, reservations or
a storage panel; admins see those on `/admin`.

When a cap is set and committed storage plus reservations reaches `MAX_STORAGE`:

- `/api/v1/status` reports `accepting_uploads: false`;
- new upload intents return HTTP `507 storage_full`;
- the home page disables upload controls and shows
  **“Storage maxed out — please try again later.”**

`MAX_FILES` is a separate global cap on committed files plus active pending
intents (default 100000; set `0` to disable). It limits the metadata and
deep-sweep working set even when many tiny files would fit within
`MAX_STORAGE`.

Pending intents are also limited per owner: an admin-approved key ID gets its
own bucket, while anonymous and self-service (unapproved) hashes share an HMAC
of the client network. `MAX_PENDING_UPLOADS_PER_CLIENT` defaults to 2 and
`MAX_RESERVED_BYTES_PER_CLIENT` defaults to `MAX_FILE_SIZE`. Set either to `0`
to disable that check. Minting new self-service hashes therefore cannot
multiply the reservation cap, though a distributed attacker is still a
WAF/rate-limit concern.

`RETENTION` is read from the environment when the process starts. Each committed
file gets an expiry of `completed_at + RETENTION` unless its uploader's user
hash has an override; changing the instance value applies to new uploads, not
existing rows. Expired file pages return HTTP `410`, metadata/download endpoints
refuse them, and a worker claims the SQLite row, deletes the S3 object, then
removes the row. A failed object delete releases the claim so the next janitor
pass retries.

### Per-hash limits

Admin-created user hashes can carry a per-file maximum and a retention override.
Both are edited in `/admin` under **User hashes**:

- `max_file_size`: defaults to `MAX_FILE_SIZE`; `0` means unlimited for that
  hash. A per-hash grant can exceed the instance default, but the provider's
  single-PUT or multipart object limit and `MAX_STORAGE` still apply.
- `retention`: defaults to `RETENTION`; `0` means files uploaded with that hash
  never expire. Positive values are captured into `files.retention_seconds` when
  the upload commits, so later edits do not rewrite existing files.

Anonymous uploads use the current instance defaults. Self-service hashes and
admin-created hashes with blank limit fields inherit those defaults and follow
later instance changes; explicit admin values stay pinned. Legacy concrete rows
remain pinned until an admin clears their fields. The per-hash file-size limit
is checked when the upload intent is created and when it completes.

An unlimited-retention file is stored with a far-future expiry sentinel. It
still counts toward `MAX_STORAGE` and `MAX_FILES`, and the admin can delete it
manually. Sliding retention uses the per-file snapshot; a file from a hash with
`retention=0` is never extended or expired.

### Single-PUT staging hold

A presigned single-PUT URL is a bearer capability that S3 cannot revoke. After a
single-PUT upload completes or aborts, the staging key can still be recreated
until `UPLOAD_URL_TTL` expires. interim therefore keeps the reservation and
protects the staging key until that deadline, then the janitor deletes any
recreated object and releases the reservation. This keeps the bytes inside
`MAX_STORAGE` instead of letting them become invisible.

The practical effect is that a completed single-PUT file can briefly count
twice: once as the committed file and once as the held reservation. Uploads near
`MAX_STORAGE` may need to wait for the hold to expire. Lowering
`UPLOAD_URL_TTL` shortens the hold; multipart uploads do not need one because
abort/completion invalidates the multipart upload ID and its part URLs. The
staging hold is not a substitute for a bucket lifecycle rule.

This overlap is intentional. Dropping the held bytes while the signed staging
URL is still replayable would let a later PUT create storage outside
`MAX_STORAGE`; the reservation covers that worst case until the URL expires.

### Sliding retention from the last download

Set `RETENTION_EXTEND_ON_DOWNLOAD=true` to make retention relative to the last
download instead of upload time. Every successful `GET /f/{id}/download` or
`POST /api/v1/files/{id}/download` moves `expires_at` to `now + RETENTION`, or to
the uploader hash's per-file retention snapshot when one exists. There is no
separate download record; the new expiry is the last-download timestamp.
Existing files keep their current expiry until their next download.

Sliding retention is capped at `created_at + RETENTION_MAX_LIFETIME`. When
sliding is enabled and the variable is unset, the ceiling defaults to 30 days,
or `RETENTION` when that is larger. A positive value must be at least
`RETENTION`; set `0` to disable the ceiling. At the ceiling, a download link is
still issued for the file's remaining lifetime, but `expires_at` does not move
further. Existing expiry is never shortened: a file already past the ceiling
keeps its current deadline and cannot be extended. Explicit `retention=0`
(unlimited) files remain never-expiring and are not capped by this setting.

Downloads go directly from the browser to storage, so interim never sees the
bytes arrive. The extension is triggered when interim issues the signed link,
which means a link prefetch or an abandoned download extends the file just like
a completed one. Two consequences are worth planning for:

- A client can keep its own file alive by downloading it before each deadline,
  but only up to the creation-relative ceiling. `MAX_STORAGE` and `MAX_FILES`
  still cap the instance as a whole.
- The file page countdown reflects the expiry at render time. A download
  triggered from that page extends the stored deadline, but the already-rendered
  countdown does not change until the page is refreshed.

Presigned GETs and Worker download tokens are clamped to the file expiry when
issued. A capped file still yields a link, but only for its remaining lifetime;
already-issued links keep their short TTL and are not revoked by the ceiling.

The janitor still deletes the object once the refreshed deadline passes. It
claims the expired row before deleting the object, and the same claim blocks a
concurrent extension, so a download that races the janitor cannot leave a live
row pointing at missing bytes or lose a file that was just extended.

## Upload intents and the janitor

Every upload creates an `upload_intents` row with state `pending`. In single-PUT
mode the browser gets a presigned PUT URL for a staging key and a bearer upload
token valid until the intent expires; it can be replayed for completion or
abort.
Single-PUT completion performs `HeadObject` on the staging object, verifies the
size, and then uses server-side `CopyObject` to a separate live key under
`<S3_OBJECT_PREFIX>objects/<random>`. Metadata is replaced during the copy, the
reservation is consumed, and the file row is inserted with the live key in one
SQLite transaction. The staging key is deleted afterward on a best-effort basis;
the janitor removes leftovers.

A single PUT needs temporary space for both the staging object and the live copy;
keep that 2× requirement in mind when running close to `MAX_STORAGE`.

Completion runs under a 30-minute overall deadline detached from the client
request, but each provider `HeadObject`, `ListParts`, `CopyObject` or
`CompleteMultipartUpload` call is bounded to 45 seconds. If a call times out,
the response is retryable `502 storage_error`; the completion slot is freed,
the intent claim is released, and the pending intent keeps its upload token,
reservation and objects for a safe retry. The overall deadline still bounds a
series of slow calls.

For a single PUT, the presigned URL never names the live key, so a client cannot
overwrite a committed file even while the PUT URL is still valid. For multipart,
the random staging key becomes the live key, but completion invalidates the
multipart upload ID, so the part URL cannot write to it afterward. This keeps
`MAX_STORAGE` and the recorded file size meaningful after completion. If no live
object is committed, the janitor removes leftovers.

When `PUBLIC_UPLOADS_ENABLED=false`, creating the intent also requires an
admin-approved user hash. Pending upload status, part URLs/report and completion
re-check the owning hash's current state. Revoking the hash, unapproving it
while restricted, or deleting its row claims the intent, aborts/deletes staging,
closes it `failed`, refunds through the normal reservation hold and returns
`403 upload_not_allowed`; later calls see `410 upload_closed`. Abort still uses
only the upload token and works for revoked or terminal uploads. Committed files
remain available after later revocation.

### Multipart uploads

Set `MULTIPART_UPLOAD_ENABLED=true` to switch uploads above
`MULTIPART_THRESHOLD` (default 64 MiB) to S3 multipart. The default remains
single-PUT, so existing behavior is unchanged unless this is enabled.

- The server creates `CreateMultipartUpload` on the staging key and returns part
  metadata; the browser requests short-lived part URLs.
- Each part is PUT directly to storage, then its ETag and exact size are reported
  to interim. ETags are tracked in SQLite so completion and resume do not depend
  on browser memory.
- `MULTIPART_PART_SIZE` defaults to 16 MiB and must be at least 5 MiB. It is
  raised automatically when needed to stay under the 10,000-part limit. The
  expected size of every part is fixed by the server.
- With `MULTIPART_SIGN_PART_LENGTH=true`, the exact Content-Length is signed into
  each part URL. At completion, `ListParts` verifies provider-side sizes and
  ETags before assembly.
- With `MULTIPART_SIGN_PART_LENGTH=false`, URLs do not bound part bytes. Every
  fast janitor pass audits up to 100 pending multipart intents with
  `ListParts`; a provider-reported part with an invalid number, zero size, or
  size above its expected part size aborts the upload, marks the intent
  `failed`, and releases its reservation. Completion still checks exact
  sizes/ETags and returns `413 part_size_mismatch`. The audit is asynchronous:
  it cannot stop a provider from accepting an oversized part first, so use it
  only with a provider-enforced per-part cap.
- `MULTIPART_CONCURRENCY` controls browser part parallelism (default 3).
- After all parts are reported, `CompleteMultipartUpload` assembles the staging
  object. For multipart, that staging key becomes the live object; there is no
  second `CopyObject`, which avoids the 5 GB single-copy limit. The final
  `HeadObject` size check still runs before commit.
- A failed part is retried individually. The web UI also keeps resumable session
  metadata in `localStorage`; re-selecting the same file continues from the
  parts already recorded. The upload token is stored in that browser record, so
  treat it like the delete token.
- Aborting or expiring an intent calls `AbortMultipartUpload` and cleans the
  database parts. If the provider abort fails, the intent stays pending so the
  janitor can retry instead of losing the upload ID. Configure a bucket
  lifecycle rule for incomplete multipart uploads as a backstop.
- Files above 5 GB require multipart. The provider's own object limit still
  applies; sss3 defaults `STUPID_MAX_OBJECT_SIZE` to 5 GB.

Abandoned or failed uploads are cleaned by a janitor:

- fast pass every minute: expired pending intents, expired files, expired and
  idle sessions, expired reservations, terminal intent rows older than 24 hours;
- the fast pass also resumes deletion claims older than two minutes. User
  `DELETE` claims the row before touching storage, attempts the object delete
  with a 25-second request-derived timeout, then removes the row only if the
  claim is held. Admin bulk delete marks up to 200 selected rows in one DB
  statement and returns immediately; the janitor removes those objects after
  the claim grace. Missing or already-claimed ids simply are not queued;
- public metadata, file pages and download-link issuance return `404` for a
  claimed row, API/admin file lists hide it, and retention extension refuses
  while `deleting_at` is set. Object-delete or row-finalization failures retain
  the claim (including across restart) so the idempotent janitor retry cannot
  expose a live row with a missing object;
- deep orphan sweeps are opt-in, because a shared or misconfigured prefix must
  never be treated as owned. `SWEEP_ORPHANS=true` enables the every-30-minute
  runtime pass, and `SWEEP_ON_STARTUP=true` adds a startup pass (it also enables
  the runtime pass). Leave both off unless the bucket and prefix are dedicated
  to this database;
- only exact generated key shapes are candidates:
  `<S3_OBJECT_PREFIX>/objects/<22-character base64url token>` and
  `<S3_OBJECT_PREFIX>/uploads/<16-character base64url upload ID>`. Foreign keys,
  other path shapes and legacy/unrecognized keys are ignored and logged only as
  skipped counts. A shared prefix is never assumed owned merely because it is
  configured;
- both passes calculate the ratio from owned keys actually listed and matched to
  known DB object keys. They refuse when no listed owned object matches, or when
  known rows exist but their objects are absent and more than half of the listed
  owned keys are unknown;
- during runtime, unknown objects and multipart uploads get a 15-minute grace
  period to avoid racing a just-completed PUT or initiation;
- a pass deletes at most 100 objects and attempts at most 100 unknown multipart
  aborts. Reaching the cap is logged and the next pass continues;
- unknown multipart cleanup lists only `<prefix>/uploads/` and requires an
  exact 16-character generated key. An upload ID present in `upload_intents`
  protects only its recorded object key; mismatched keys and non-owned shapes
  are ignored;
- each deletion/abort is logged, and skipped foreign keys or capped passes log a
  summary count. There is no dry-run switch; keeping the opt-ins false disables
  deep sweeps without changing normal cleanup;
- browser cancellation calls the abort endpoint, which deletes the object and
  releases the reservation immediately;
- if completion reports an oversized or empty object, the object is deleted and
  the reservation released.

The upload token is separate from the file delete token. Both are stored only as
SHA-256 hashes. A completion retry for an already-committed intent returns the
existing file instead of duplicating it.

The single-PUT URL signs the declared `Content-Length`, so the provider rejects
a body of a different size. Completion still checks the staging object's exact
size (and `MAX_FILE_SIZE`) before copying. The uploader's PUT URL remains valid
until `UPLOAD_URL_TTL`, but it can only write the declared number of bytes to
the staging key, and that key is deleted after commit. Keep the TTL short and use
a bucket lifecycle rule if temporary staging cost exposure is a concern.

For extra safety, configure a bucket lifecycle rule for the configured prefix.
The application does not require it, but it limits cost if the server is offline
longer than its upload window.
