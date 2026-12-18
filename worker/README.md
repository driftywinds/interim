# interim download worker

Private-B2 download proxy for interim. It receives a short-lived HMAC token,
fetches the private object from B2, and streams it to the browser.

The Worker must proxy the bytes. A Worker that only signs a B2 URL and redirects
does not route B2 traffic through Cloudflare, so it does not get the B2 →
Cloudflare free-egress treatment.

## 1. Backblaze setup

1. Create a **private** B2 bucket.
2. Create a read-only application key:
   - bucket access: only the interim bucket
   - prefix: `files/`
   - capabilities: `readFiles`, `listFiles` (list is not required by the Worker,
     but helps operational checks)
3. Note the B2 S3 endpoint, for example:
   - bucket region: `us-west-004`
   - endpoint: `https://s3.us-west-004.backblazeb2.com`

Interim uploads directly to B2; it does not go through this Worker. Configure
B2 bucket CORS for the interim origin, the `PUT` method, and the
`Content-Type` and `Content-Disposition` headers. The generic CORS example is in
the main README.

## 2. Worker configuration

Install dependencies and create your local config:

```sh
cd worker
npm ci
cp example.wrangler.toml wrangler.toml
```

`wrangler.toml` is gitignored. Edit it with your real domains and B2 details:

```toml
name = "interim-download"
routes = [
  { pattern = "dl1.example.com", custom_domain = true }
]

[vars]
B2_ENDPOINT = "https://s3.us-west-004.backblazeb2.com"
B2_REGION = "us-west-004"
B2_BUCKET = "interim"
B2_ACCESS_KEY_ID = "read-only-key-id"
B2_KEY_PREFIX = "files/"
CORS_ORIGIN = "https://interim.example.com"
```

Set secrets:

```sh
npx wrangler secret put B2_SECRET_ACCESS_KEY
npx wrangler secret put DOWNLOAD_TOKEN_SECRET
```

`DOWNLOAD_TOKEN_SECRET` must exactly match interim's
`DOWNLOAD_WORKER_SECRET`. It must be at least 32 characters.

`B2_KEY_PREFIX` is required, must end with `/`, and is enforced fail-closed.
`B2_ENDPOINT` must use HTTPS.

Deploy:

```sh
npx wrangler deploy
```

The custom domain must be proxied through Cloudflare. The Worker gets a public
TLS certificate automatically.

## 3. interim configuration

```dotenv
DOWNLOAD_WORKER_ENABLED=true
DOWNLOAD_WORKER_URLS=https://dl1.example.com
DOWNLOAD_WORKER_SECRET=replace-with-openssl-rand-base64-48
```

The download URL path is always `/d/<token>`. The configured URL must not
include a path.

`DOWNLOAD_WORKER_URLS` accepts only HTTPS URLs. When
`DOWNLOAD_WORKER_ENABLED=false`, interim keeps its existing presigned S3
download behavior.

## Rate limiting and abuse controls

The Worker is stateless, so a valid token can be replayed until it expires, and
every `GET`, `HEAD`, or range request counts against the account's Worker
quota. The supported baseline is an operator-managed Cloudflare **zone WAF
rate-limiting rule** on path `/d/*` for every custom download hostname in a zone
you own. Use the **Block** action (default HTTP 429), not a challenge.

Choose the window and threshold supported by your zone plan:

- **Workers Free zone plan:** one rule, 10-second period and mitigation
  duration. Use 10 requests per 10 seconds per IP, Block for 10 seconds. This
  approximates 60 requests/minute but cannot express a minute window.
- **Pro and above:** use 60 requests per minute per IP, Block for one minute (or
  a threshold based on your traffic).

These rules are approximate, counted per Cloudflare data center with a short
update delay, and shared-IP clients can affect each other. Invalid tokens also
count, and each `HEAD` or range request consumes the same budget as a full GET.
Rules are per zone/account, so separate zones or accounts need their own rule.
`workers.dev` hostnames cannot use your zone's WAF rules; use a dedicated
custom domain in a zone you control for this protection. The rule is included
in the applicable Cloudflare zone plan and is deployed by the operator; interim
does not create it.

`interim` does not implement strict one-time tokens, per-IP token binding, or a
Workers Rate Limiting binding. One-time consumption needs strongly consistent
Durable Objects plus a binding/migration and metered requests, and would break
`HEAD`, retries, and range/resume links. IP binding would break link sharing and
mobile network changes. The WAF rule is approximate rather than a global or
per-token hard cap. Keep `DOWNLOAD_URL_TTL` short (default 5 minutes); links are
clamped to the file's expiry. The Worker's attachment, `nosniff`, no-store and
sandbox-CSP headers are defense-in-depth, not a rate limit.

## Multiple worker URLs / accounts

Interim accepts a comma- or whitespace-separated list:

```dotenv
DOWNLOAD_WORKER_URLS=https://dl1.example.com,https://dl2.example.com
```

It rotates new download links across the list. All workers must:

- use the same `DOWNLOAD_TOKEN_SECRET`
- read the same private B2 bucket/prefix
- be reachable over HTTPS

To deploy to a second Cloudflare account, copy your local `wrangler.toml` to
`wrangler.dl2.toml`, change `name` and the route, then deploy with that account
and config. Both local files are gitignored:

```sh
CLOUDFLARE_ACCOUNT_ID=<account-id> npx wrangler deploy --config wrangler.dl2.toml
```

Set the same B2 read key and token secret in each account.

A Worker custom domain must belong to a zone in the **same Cloudflare account**
as that Worker. If the second account does not own a separate domain/zone, set
`workers_dev = true` in its config and use its
`https://<worker-name>.<account-subdomain>.workers.dev` URL instead of a custom
domain. Do not try to attach `dl2.example.com` to a Worker in a different account
unless that zone is actually in that account.

Cloudflare's free Worker request allowance is per account, not per Worker.
Using multiple accounts to evade the free allowance is a terms-of-service and
quota-abuse risk. Use multiple endpoints only for legitimate redundancy or
separate deployments, and review Cloudflare's terms for your traffic profile.

## Quota and cost

The Worker makes one invocation per download, `HEAD`, or range request. Large
files do not cost more requests, but download managers that issue many ranges
do. Token replay is bounded only by `DOWNLOAD_URL_TTL` and the Cloudflare
rate-limit rule you configure for `/d/*`.

| Plan | Included | Overage |
|---|---:|---:|
| Workers Free | 100,000 requests/day | Hard stop |
| Workers Paid | 10,000,000 requests/month | $0.30 per extra million |

Workers Paid also includes 30 million CPU milliseconds/month; B2 → Cloudflare
and Cloudflare → user have no egress charges. B2 storage and API calls are
separate.

See [Cloudflare Workers pricing](https://developers.cloudflare.com/workers/platform/pricing/).

## What the Worker does

- Verifies the HMAC token and expiry.
- Rejects objects outside the required `B2_KEY_PREFIX` (fail-closed).
- Signs a path-style B2 S3 request with the read-only key.
- Streams the B2 response without buffering it in Worker memory.
- Forwards `Range` / `If-Range` and preserves `206 Partial Content`.
- Supports `HEAD`.
- Sets `Content-Disposition: attachment` and
  `Content-Type: application/octet-stream`, ignoring the stored type.
- Sends `Content-Security-Policy: sandbox; default-src 'none'` and `nosniff`.
- Sets `Cache-Control: private, no-store` so a cached response cannot outlive
  the token.
- Optionally adds CORS headers for `fetch()`-style API clients.

## Why no edge cache

The token is short-lived. If Cloudflare cached a successful download, it could
serve that object after the token expired. B2 egress through Cloudflare is free
anyway, so this worker deliberately disables caching.

If you later want caching, use a separate public-delivery mode with its own
access model; do not cache tokenized private downloads.

## Cloudflare terms

Cloudflare's Free/Pro/Business CDN terms may restrict applications serving
disproportionate amounts of large files or video. The B2 Bandwidth Alliance does
not override Cloudflare's terms. Review Cloudflare's delivery policy before
using this for a large public file host.

## Local checks

```sh
npm ci
node --check src/index.js
npm test
```

`npm test` runs the Node built-in test runner over `test/*.test.js`. Unit tests
cover token verification, object-key validation, URL construction, and
`Content-Disposition` formatting. They do not exercise a real Cloudflare or B2
deployment.
