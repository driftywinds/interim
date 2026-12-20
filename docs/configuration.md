# Configuration

All runtime configuration is read from the environment. `.env` is loaded
automatically for local runs, and Compose uses it via `env_file`. See
[.env.example](../.env.example) for commented defaults.

Sizes use binary units. Decimal values such as `1.5GB` must resolve to a
whole number of bytes below 8 EiB. Individual settings may have lower limits
or allow `0` to disable a cap.

| Variable | Required | Default | Notes |
| --- | --- | --- | --- |
| `PUBLIC_BASE_URL` | yes | — | Public origin used in links and API examples. No trailing slash or path prefix. |
| `LISTEN_ADDR` | no | `:8080` | HTTP listen address. |
| `DATA_DIR` | no | `./data` | Directory for SQLite and generated files. Compose overrides this to `/data` inside the container. |
| `DATABASE_PATH` | no | `DATA_DIR/interim.db` | Explicit SQLite path. |
| `SESSION_SECRET` | no | auto-generated | At least 32 chars. If absent, a 0600 secret is generated in `DATA_DIR`. |
| `SETUP_TOKEN` | no | auto-generated | One-time token required to create the first admin. At least 32 chars. If absent, `DATA_DIR/setup_token` is generated (0600) and deleted after setup. |
| `COOKIE_SECURE` | no | `auto` | `auto` follows the scheme of `PUBLIC_BASE_URL`. `__Host-` cookie names are used when secure. |
| `TRUST_PROXY` | no | `false` | Trust forwarded headers from peers in `TRUSTED_PROXY_CIDRS`. |
| `TRUSTED_PROXY_CIDRS` | with `TRUST_PROXY` | — | Comma/space-separated proxy CIDRs or IPs. Required and validated when `TRUST_PROXY=true`. |
| `TRUSTED_CLIENT_IP_HEADER` | no | — | Optional header carrying the real client IP (for example `CF-Connecting-IP`). Only read when the peer is in `TRUSTED_PROXY_CIDRS`; requires `TRUST_PROXY=true`. `Forwarded`, `X-Forwarded-For`, and `X-Real-IP` are rejected. |
| `ADMIN_SESSION_TTL` | no | `12h` | Absolute session lifetime, 15m–168h. |
| `ADMIN_IDLE_TIMEOUT` | no | `2h` | Revoke an admin session after this much inactivity, 5m–168h. |
| `LOG_LEVEL` | no | `info` | `debug`, `info`, `warn`, `error`. |
| `CONTACT_EMAIL` | no | — | Optional contact address shown on the restricted-upload page. |
| `DONATION_URL` | no | — | Optional https support link shown on the home page. |
| `S3_ENDPOINT` | AWS no | — | Include scheme. Leave empty for AWS S3. Used for server-side Head/Copy/List/Delete. |
| `S3_PUBLIC_ENDPOINT` | no | `S3_ENDPOINT` | Endpoint embedded in presigned URLs; must be browser-reachable. |
| `S3_REGION` | no | `us-east-1` | Any non-empty value for servers that ignore regions. |
| `S3_BUCKET` | yes | — | Must be a bare bucket name. |
| `S3_ACCESS_KEY` / `S3_SECRET_KEY` | AWS no | — | Leave both empty to use the instance-role/default credential chain. Placeholder values such as `change-me` or `replace-with-*` are rejected. |
| `S3_PUT_ACCESS_KEY` / `S3_PUT_SECRET_KEY` | no | — | Optional write-only identity used only for presigned browser PUTs. Required for multipart unless the next flag is set. |
| `S3_PUBLIC_ENDPOINT_BLOCKS_COPY` | no | `false` | Operator assertion that the public endpoint strips every `X-Amz-*` request header. It is trusted, not verified; prefer `S3_PUT_ACCESS_KEY`/`S3_PUT_SECRET_KEY`. Requires a public endpoint distinct from `S3_ENDPOINT`. |
| `S3_FORCE_PATH_STYLE` | no | `true` | Keep true for sss3/MinIO/Garage; false for AWS. |
| `S3_AUTO_CREATE_BUCKET` | no | `false` | Attempts `CreateBucket` if missing. Prefer pre-creating it. |
| `S3_OBJECT_PREFIX` | no | `files` | Key prefix; normalized with a trailing `/`. |
| `PUBLIC_UPLOADS_ENABLED` | no | `true` | `false` restricts upload intents to admin-approved user hashes and disables public hash creation. Existing hashes start unapproved. |
| `UPLOAD_URL_TTL` | no | `30m` | Presigned PUT / part URL lifetime. 5m–2h. A completed/aborted single-PUT reservation is held until this deadline. |
| `UPLOAD_INTENT_TTL` | no | `45m` | Deadline for completion; must be at least `UPLOAD_URL_TTL`. Max 6h. |
| `MULTIPART_UPLOAD_ENABLED` | no | `false` | Enable S3 multipart uploads for files above `MULTIPART_THRESHOLD`. |
| `MULTIPART_THRESHOLD` | no | `64MB` | Size above which multipart is used. `0` makes every upload multipart. Max 5GB. |
| `MULTIPART_PART_SIZE` | no | `16MB` | Requested part size. 5MB–5GB; raised automatically for the 10,000-part limit. |
| `MULTIPART_CONCURRENCY` | no | `3` | Browser part parallelism, 1–8. |
| `MULTIPART_SIGN_PART_LENGTH` | no | `true` | Sign the exact part Content-Length into presigned URLs. When false, the fast janitor audits up to 100 pending multipart uploads per pass with `ListParts` and aborts out-of-bound provider-reported parts; this is asynchronous detection, not a hard cap, so require provider-side part limits. |
| `FILE_HASHING_ENABLED` | no | `false` | Opt in to lazy file checksums. When false, interim performs no server-side hashing and shows no checksum section. When true, uncached files up to 8 MiB get a bounded two-second server-side read on a live page view; cached hashes display immediately. |
| `MAX_PENDING_UPLOADS_PER_CLIENT` | no | `2` | Pending intent cap per approved hash or per client network. `0` disables. Unapproved/self-service hashes share the per-IP bucket. |
| `MAX_RESERVED_BYTES_PER_CLIENT` | no | `MAX_FILE_SIZE` | Reserved-byte cap per approved hash or per client network. `0` disables. A per-hash file-size grant can raise this for that hash. |
| `MAX_STORAGE` | no | `20GB` | Hard total cap, binary units. Set to `0` or `unlimited` to disable the global cap. |
| `MAX_FILE_SIZE` | no | `5GB` | Default per-file cap for anonymous uploads and hashes that inherit limits. Hashes with an explicit admin override keep that value; provider limits still apply. Cannot exceed `MAX_STORAGE` when a cap is set. Files above 5GB require multipart uploads. |
| `MAX_FILES` | no | `100000` | Global committed-file count cap. `0` disables. |
| `MAX_UNAPPROVED_KEYS` | no | `1000` | Global cap on unapproved user hashes created through `POST /api/v1/keys`. Approved hashes do not count; `0` disables. At the cap creation returns `503 key_capacity_reached`; approving an unapproved hash frees a slot. |
| `RETENTION` | no | `7d` | File lifetime. Supports `7d`, `30d`, `1.5d`, or Go durations like `12h`. 1h–3650d. Hashes that inherit limits follow changes for new uploads. Existing files keep their original expiry until their next download when sliding retention is enabled. |
| `RETENTION_EXTEND_ON_DOWNLOAD` | no | `false` | Slide retention from the last download: each download-link request moves the file expiry to `now + RETENTION`. Downloads bypass interim, so the extension is triggered when the link is issued. |
| `RETENTION_MAX_LIFETIME` | no | unset (30d, or `RETENTION` if larger, when sliding is enabled) | Creation-relative ceiling for sliding retention. Must be `0` or at least `RETENTION`. `0` disables the ceiling; a positive value is ignored when sliding retention is off. Existing expiry is never shortened. |
| `DOWNLOAD_URL_TTL` | no | `5m` | 30s–1h. Also the worker download token lifetime. |
| `DOWNLOAD_WORKER_ENABLED` | no | `false` | Use Cloudflare Worker download URLs instead of presigned S3 GETs. |
| `DOWNLOAD_WORKER_URLS` | worker mode yes | — | Comma/space-separated HTTPS worker base URLs. The `/d/<token>` path is appended. |
| `DOWNLOAD_WORKER_SECRET` | worker mode yes | — | At least 32 characters; must match the worker's `DOWNLOAD_TOKEN_SECRET`. Placeholder values are rejected. |
| `SWEEP_ORPHANS` | no | `false` | Enable the every-30-minute deep orphan sweep. Only exact interim-generated `objects/` and `uploads/` key shapes are considered. Set true only when the bucket/prefix is dedicated to this database; foreign or legacy shapes are left untouched. |
| `SWEEP_ON_STARTUP` | no | `false` | Also run the deep orphan sweep at startup. Setting true is a dedicated-prefix opt-in and enables runtime sweeps too, even when `SWEEP_ORPHANS=false`. Leave false unless the prefix is dedicated to this database. |
| `MAX_CONCURRENT_COMPLETIONS` | no | `8` | Upper bound on detached upload finalizations, 1–256. |

## Per-hash limits

User hashes carry two optional overrides, edited in `/admin`:

- **Max file size** defaults to `MAX_FILE_SIZE`; `0` means unlimited for that
  hash. The S3 single-PUT limit (5 GB) or multipart object limit (5 TiB) and
  `MAX_STORAGE` still apply.
- **Retention** defaults to `RETENTION`; `0` means the hash's files never expire.
  A positive value is captured when the upload is committed, so changing the
  hash later does not rewrite existing files.

Hashes that inherit (including new self-service hashes and admin-created hashes
with blank fields) follow later instance changes. Explicit values stay pinned;
clear a field in `/admin` to return to inheritance. Existing concrete values,
including hashes created before this feature, remain pinned until cleared.

For storage endpoint details and provider-specific settings, see
[S3-compatible storage](storage.md). For Worker-backed downloads, see
[B2 private bucket with Cloudflare Worker](b2-worker.md). For quota and expiry
behavior, see [Capacity, uploads, and retention](capacity-and-retention.md).
