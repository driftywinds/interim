# Web UI and browser history

The home page creates an upload intent, PUTs the selected file directly to S3
with XHR for progress, then calls the completion endpoint. Canceling aborts the
intent. Upload URLs are short-lived, so a slow upload can fail before completion;
the UI reports that and tells the user to try again.

The home page does not show storage usage, reservations or file counts. It shows
the retention rule, upload availability and a capacity warning when full.

When multipart uploads are enabled and a file exceeds the configured threshold,
the browser uploads parts concurrently, retries failed parts independently, and
reports each ETag to interim. Failed tasks show a Retry button that queries the
server for completed parts and continues; it does not recreate the upload.
Interrupted multipart sessions are stored in `localStorage` under
`interim.multipart.v1` along with the upload token. Select the same file again
to resume from the recorded parts; the interrupted-upload list also offers
Discard, which aborts the server-side multipart upload. Session API URLs are
accepted only when they are same-origin with the UI; malformed or cross-origin
session records are discarded. The upload token is a bearer credential, so treat
browser storage like the delete token.

Completed uploads are stored in `localStorage` under `interim.uploads.v1`,
including the per-file delete token. Only that browser can see the list.
Clearing site data loses the local delete ability, but the file still expires
after the configured `RETENTION` period (or, when
`RETENTION_EXTEND_ON_DOWNLOAD=true`, after `RETENTION` from the last download)
and the admin can delete it.

When `PUBLIC_UPLOADS_ENABLED=false`, the home page asks for an admin-issued
user hash. It validates the hash with `GET /api/v1/keys/me`, requires
`approved: true`, and stores it in `localStorage` under
`interim.uploadHash.v1`. Future upload intents send it as a bearer token.
Invalid, revoked, or unapproved hashes clear the saved value and reopen the
prompt. The “Forget” button removes it from the browser. The hash is never put
in a URL or log line. Anyone with access to that browser profile can read the
stored value, so treat it like a password.

The download page never receives or displays the delete token. Its download
button links to a server endpoint that creates a fresh download link and
redirects to it. Direct object URLs do not exist in the HTML.

The file page and public metadata endpoint share a 120 requests/minute per-IP
limit. A visitor who hits it receives a 429 page asking them to try again
shortly. Download-link requests use a separate shared 120 requests/10 minutes
per-IP budget.

Each live file page shows the file's MD5 and SHA-256 checksums. They are
computed from the stored object on the first live page view that needs them and
cached in SQLite. Files that predate checksums are filled in the same way. If
the stored object cannot be read, the page still offers the download and says
the hashes are temporarily unavailable; a later refresh retries.

The expiry tip uses the file's stored retention rule, including the per-file
snapshot. It reads, for example, “Tip This file is removed automatically 10 days
after the last download.” Files that never expire omit the tip.

Each file page shows a view counter and a download counter. A view is counted
when the page is opened for a live (non-expired) file. A download is counted
when the server issues a download link, which is the last point the app can
observe before the browser fetches the file directly. Both counters also appear
in the admin file table and in the public file metadata response. Counts are
per-request, so refreshes and repeat downloads each add one.

The UI is deliberately minimal: system sans-serif, no webfonts, no logo image,
native controls, automatic light/dark mode, and monospace filenames.

See [Admin](admin.md) for generating and approving user hashes, and
[API](api.md) for the same flow from scripts.
