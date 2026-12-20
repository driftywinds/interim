# Web UI and browser history

The home page creates an upload intent, PUTs the selected file directly to S3
with XHR for progress, then calls the completion endpoint. Canceling aborts the
intent. Upload URLs are short-lived, so a slow upload can fail before completion;
the UI reports that and tells the user to try again.

The home page does not show storage usage, reservations or file counts. It shows
the retention rule, upload availability and a capacity warning when full.
The warning clears when space returns. Status checks leave other errors visible.

The picker describes the file limit. Screen readers identify each progress bar,
Retry and Cancel by filename.

For mixed selections, the uploader identifies every empty or oversized file
and queues the remaining files.

When multipart uploads are enabled and a file exceeds the configured threshold,
the browser uploads parts concurrently, retries failed parts independently, and
reports each ETag to interim. Failed tasks show a Retry button that queries the
server for completed parts and continues; it does not recreate the upload.
Interrupted multipart sessions are stored in `localStorage` under
`interim.multipart.v1` along with the upload token. Select the same file again
to resume from the recorded parts; the interrupted-upload list also offers
Discard, which aborts the server-side multipart upload. Session API URLs are
accepted only when they are same-origin HTTP(S) URLs without embedded
credentials; malformed, cross-origin or credential-bearing session records are
discarded. The upload token is a bearer credential, so treat browser storage
like the delete token.

Completed uploads are stored in `localStorage` under `interim.uploads.v1`,
including the per-file delete token. Only that browser can see the list.
File links and Open/Copy targets in that list are rebuilt from the file ID as
`/f/<encoded-id>`; stored `pageURL` values are ignored and removed on read.
Clearing site data loses the local delete ability, but the file still expires
after the configured `RETENTION` period (or, when
`RETENTION_EXTEND_ON_DOWNLOAD=true`, after `RETENTION` from the last download)
and the admin can delete it.

When `PUBLIC_UPLOADS_ENABLED=false`, the home page asks for an admin-issued
user hash. It validates the hash with `GET /api/v1/keys/me`, requires
`approved: true`, and stores it in `localStorage` under
`interim.uploadHash.v1`. Future upload intents send it as a bearer token.
The file picker hint and size checks use the approved hash's per-file limit,
including unlimited access. Forgetting it restores the instance default.
Invalid, revoked, or unapproved hashes clear the saved value and reopen the
prompt. If validation fails because of a connection problem, rate limit, or
server error, uploads remain locked and the saved hash stays in this browser.
Reload to try again. While the browser checks a saved hash, uploads stay
locked. The “Forget” button removes the saved hash and discards any pending
verification result. The hash is never put in a URL or log line.
Anyone with access to that browser profile can read the
stored value, so treat it like a password.

The download page never receives or displays the delete token. Its download
button links to a server endpoint that creates a fresh download link and
redirects to it. Direct object URLs do not exist in the HTML.

The file page and public metadata endpoint share a 120 requests/minute per-IP
limit. A visitor who hits it receives a 429 page asking them to try again
shortly. Download-link requests use a separate shared 120 requests/10 minutes
per-IP budget.

File checksums are disabled by default (`FILE_HASHING_ENABLED=false`): the page
shows no checksum section and makes no storage read for hashing. When enabled,
each live file page shows cached MD5 and SHA-256 checksums when both exist. For
an uncached file of at most 8 MiB, the first page view attempts a checksum read
for at most two seconds and caches both values if it finishes. Larger files are
never read for checksums. If the read fails or times out, the download button
still appears and the page says hashes are unavailable. A later refresh retries
only the eligible bounded read.

The expiry tip uses the file's stored retention rule, including the per-file
snapshot. It reads, for example, “Tip This file is removed automatically 10 days
after the last download.” Files that never expire omit the tip.

Each file page shows a page-view counter and a link-request counter. A view is
counted only when a live page is loaded as a browser navigation (the browser
sends `Sec-Fetch-Mode: navigate` and `Sec-Fetch-Dest: document`); crawler,
unfurl and prefetch GETs do not increment it. A link request is counted whenever
the server issues a download link, whether from the page or the API. It is the
last point interim can observe before direct storage fetch, so it does not mean
the bytes were downloaded. The admin table labels these **Page views** and
**Link requests**. Public file metadata returns `views` and `link_requests`;
`downloads` is a deprecated alias of `link_requests`. Counts are per request, so
refreshes and repeat link requests each add one.

File pages carry `X-Robots-Tag: noindex, nofollow` and the matching robots meta
tag, and `robots.txt` disallows `/f/`; file links are not meant to be indexed.

The UI is deliberately minimal: system sans-serif, no webfonts, no logo image,
native controls, automatic light/dark mode, and monospace filenames.

See [Admin](admin.md) for generating and approving user hashes, and
[API](api.md) for the same flow from scripts.

## Upload queue

Canceling while the browser checks an interrupted upload removes the saved
session. A late status response cannot restart the transfer.

If a multipart upload finished but the browser missed the response, select
the same file to recover its link and delete control. The browser requests
the result again without resending any parts.

Cancel stops queued and active transfers. Files already being verified or
finalized continue to completion and are excluded from the cancellation count.

Deleting a file from browser history also removes its queue link and marks
the row as deleted. If deletion fails, the link stays available.
