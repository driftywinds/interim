# API

Start at `/api` for the rendered documentation or `/api/openapi.json` for the
OpenAPI 3.1 document. Examples use `PUBLIC_BASE_URL`.

By default, upload intents are public. Set `PUBLIC_UPLOADS_ENABLED=false` to
require an admin-approved user hash. In that mode `POST /api/v1/keys` is
disabled, and every existing or self-created hash stays unapproved until an
admin approves it in `/admin`. Anonymous uploads return
`401 uploads_restricted`; a valid but unapproved hash returns
`403 upload_not_allowed`. Pending upload status, part URLs/report and completion
also re-check the owning hash's current state. A disabled hash, an unapproved
hash while uploads are restricted, or a missing hash row closes and fails the
pending intent (abort provider multipart, delete staging, refund through the
normal hold) and returns `403 upload_not_allowed`; later upload calls see
`410 upload_closed`. Abort authenticates only with the upload token and still
returns `204` for revoked or terminal uploads. Already committed files remain
available after later hash revocation.
Public user-hash creation is globally capped by `MAX_UNAPPROVED_KEYS` (default
`1000`; `0` disables it). At the cap, `POST /api/v1/keys` returns
`503 key_capacity_reached`; admin-created approved hashes do not consume the
cap, and approving an unapproved hash frees a slot.

```sh
# Create a user hash (shown once; public mode only)
curl -X POST https://files.example.com/api/v1/keys \
  -H 'Content-Type: application/json' \
  -d '{"name":"cli"}'

# Create an upload intent
curl -X POST https://files.example.com/api/v1/uploads \
  -H 'Authorization: Bearer interim_...' \
  -H 'Content-Type: application/json' \
  -d '{"name":"sample.bin","size":12345,"content_type":"application/octet-stream"}'

# PUT the file bytes directly to the signed URL from that response
curl -X PUT 'SIGNED_S3_URL' \
  -H 'Content-Type: application/octet-stream' \
  -H 'Content-Disposition: attachment; filename=sample.bin' \
  --data-binary @sample.bin

# Verify and commit it
curl -X POST 'COMPLETE_URL' \
  -H 'X-Upload-Token: UPLOAD_TOKEN'

# Get a download URL (expires after DOWNLOAD_URL_TTL)
curl -X POST https://files.example.com/api/v1/files/FILE_ID/download

# Delete with the owning user hash
curl -X DELETE https://files.example.com/api/v1/files/FILE_ID \
  -H 'Authorization: Bearer interim_...'
```

Upload intents return a per-file `delete_token` (shown once); use
`X-Delete-Token: <token>` with `DELETE /api/v1/files/{id}` to remove anonymous
files. Raw user hashes, upload tokens, and delete tokens are stored only as
SHA-256 hashes. The single-PUT URL signs the intent's declared `Content-Length`,
and completion requires the stored object to have exactly that size.

`DELETE /api/v1/files/{id}` first marks the row as deleting, then removes the
object and row. While claimed, file metadata, page and download-link endpoints
return `404`; a `204` response means both object and row are gone. If storage
deletion fails, the endpoint returns `502 storage_error`, the row stays hidden
and claimed, and the janitor retries it.

### Multipart mode

If `MULTIPART_UPLOAD_ENABLED=true` and the file exceeds
`MULTIPART_THRESHOLD`, the create response has `mode: "multipart"` and no
single `url`. It includes `part_size`, `part_count`, `parts_url`, and
`status_url`.

1. `POST parts_url` with `X-Upload-Token` and
   `{"part_numbers":[1,2,3]}`. The response contains short-lived part URLs.
2. PUT each part body to its URL. Read the response `ETag`.
3. `PUT parts_url/{n}` with `{"etag":"...","size":123}` and
   `X-Upload-Token`. `size` must be exact: non-final parts equal `part_size`,
   and the final part equals the remaining bytes. When
   `MULTIPART_SIGN_PART_LENGTH=true`, the part URL signs that Content-Length, so
   send a fixed-length body, not chunked transfer encoding.
4. Repeat until `GET status_url` reports all parts in `completed_parts`.
5. Call `complete_url` with `X-Upload-Token`.

All parts from 1 through `part_count` must be reported before completion; parts
can be uploaded and reported concurrently. The server verifies provider-side
part sizes/ETags, assembles the multipart object, and uses the staging key as the
live object (no second copy). The final `HeadObject` size check still runs. A
provider-side size or ETag mismatch returns `413 part_size_mismatch`. A failed
part can be retried independently; `GET status_url` lets a client resume after
reload.
When part-length signing is disabled, the janitor may fail an intent
asynchronously after it observes an oversized provider part; later upload calls
return `410 upload_closed`. The audit is detection, not a provider-side hard cap.

## Endpoints

| Method | Path | Auth | Purpose |
| --- | --- | --- | --- |
| `POST` | `/api/v1/keys` | no | Create user hash. Disabled when public uploads are off. |
| `GET` | `/api/v1/keys/me` | bearer | Key prefix, approval, usage, and per-hash limits. |
| `POST` | `/api/v1/uploads` | optional; approved when restricted | Reserve quota and create single-PUT or multipart upload state. |
| `GET` | `/api/v1/uploads/{id}` | upload token | Multipart status and completed part numbers. |
| `POST` | `/api/v1/uploads/{id}/parts` | upload token | Request up to 100 presigned part URLs. |
| `PUT` | `/api/v1/uploads/{id}/parts/{n}` | upload token | Record a part ETag and size. |
| `POST` | `/api/v1/uploads/{id}/complete` | upload token | Assemble/verify and commit the object. |
| `DELETE` | `/api/v1/uploads/{id}` | upload token | Abort a pending upload and release quota. |
| `GET` | `/api/v1/files` | bearer | List the caller's active files. |
| `GET` | `/api/v1/files/{id}` | no | Public metadata. |
| `POST` | `/api/v1/files/{id}/download` | no | Short-lived download URL. |
| `DELETE` | `/api/v1/files/{id}` | bearer or token | Delete. |
| `GET` | `/api/v1/status` | no | Upload availability and retention settings. |

`GET /api/v1/status` reports `accepting_uploads`, whether public uploads are
enabled, retention settings, max file size, download TTL and server time. It
does not expose file counts, used/reserved/available bytes, the storage cap or
percentage; admins see those on `/admin`. It also reports
`retention_extend_on_download` and
`retention_max_lifetime_seconds` (the creation-relative ceiling, or 0 when none
is active), so clients can predict sliding-retention expiry. `GET
/api/v1/keys/me` returns the caller's effective `max_file_size_bytes` and
`retention_seconds`; `0` means unlimited for that hash. These fields reflect the
current instance defaults when the hash inherits limits, while explicit admin
overrides stay pinned. File objects include
`never_expires: true` when the uploader's hash has unlimited retention. File
objects report `views` (successful browser navigations to the live page) and
`link_requests` (download links issued by the page or API, not completed byte
transfers). `downloads` remains as a deprecated alias of `link_requests`.

Rate limits use per-client-IP token buckets with continuous refill. A bucket
starts full at its limit, so a client may burst up to that limit; denied
requests do not consume tokens. `429` responses include `Retry-After` seconds
until the next token is available.

- File pages (`GET /f/{id}`) and public metadata (`GET /api/v1/files/{id}`)
  share 120 requests/minute per client IP. Missing IDs and other failed lookups
  count.
- Page and API download-link issuance share 120 requests/10 minutes per client
  IP.
- Delete attempts are limited to 30 requests/10 minutes per client IP.
- Requests that present a user hash share a 120 requests/minute per-hash bucket
  and a 300 requests/minute per-client-IP bucket. This guard runs before the
  user-hash lookup; invalid presented hashes count. Existing upload and delete
  route budgets still apply. A user hash's `last_used_at` is refreshed at most
  once every 5 minutes.
- Upload status, completion, and abort share a 600 requests/minute per-client-IP
  outer budget before upload-token authentication; existing per-intent budgets
  still apply. Multipart part-URL and part-report calls have a 3000
  requests/minute per-client-IP outer budget plus their per-intent budgets.
- User-hash creation (8/hour), status (60/minute), health (60/minute), upload
  intent creation (120/10 minutes), and other route-specific budgets are
  unchanged. Admin login and setup remain separately throttled.

Rate-limit state is bounded per process; least-recently-used buckets can be
evicted, so these limits are abuse controls rather than exact global quotas.
Errors use `{"error":{"code","message","request_id"}}`.

The upload allowlist and admin-side key generation are described in
[Admin](admin.md). Quota and expiry behavior is in
[Capacity, uploads, and retention](capacity-and-retention.md).
