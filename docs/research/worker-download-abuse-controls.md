# Worker download abuse controls: Cloudflare capabilities and limits

Research for [issue #44](https://github.com/driftywinds/interim/issues/44), against
`origin/main` at `15e8942f3286c14a3bfdf1f144bbf80f32f443ec`.

- **Researched:** 17 December 2026
- **Scope:** research only. No production code, Cloudflare configuration, or
  deployment was changed.
- **Where this note lives:** there was no existing research-note convention in
  the repository, so this is in `docs/research/` on the throwaway branch
  `research/worker-download-abuse-controls`.
- **Method:** read the repository's Worker, signer, server handlers, and
  deployment docs, then checked the current Cloudflare documentation and the
  CSP and `Content-Disposition` specifications. Primary-source links are inline
  and collected at the end. Nothing here was tested against a live Cloudflare
  account or Backblaze bucket.

## Summary

1. **Of the controls reviewed, a zone-level WAF rate limiting rule is the
   only rate-limiting control that stops requests before they invoke the
   download Worker.** WAF-blocked requests do
   not reach the Worker and do not count against Worker requests or billing.
   The cheapest useful rule is path `/d/*`, keyed by IP, with a `Block` action
   (the default is HTTP 429). It does not require Worker code or new state.
   Its weaknesses are plan limits, per-data-center/approximate counting,
   shared-IP false positives, and no per-token keying below Enterprise
   Advanced Rate Limiting.

2. **The Workers Rate Limiting binding is useful for code-level, approximate
   limits**, especially a per-token-hash or per-IP key, but it runs inside the
   Worker. A request rejected by the binding has already consumed a Worker
   invocation. It is per Cloudflare location, eventually consistent, and not
   a strict global counter.

3. **Strict per-token counts and one-time tokens need shared, strongly
   consistent state, which means Durable Objects in the Workers platform.**
   KV is explicitly unsuitable for atomic one-time consumption. Durable
   Objects are available on Free (SQLite-backed only) and Paid, but add a
   binding/migration, a second metered request per check, storage and cleanup
   for consumed-token tombstones, and latency. They also do not automatically
   coordinate across the repository's multiple Worker accounts.

4. **Binding a token to the client IP is stateless and cheap, but it is an
   authorization change, not a rate limit.** It breaks link sharing, mobile
   network changes, and some download-manager/resume flows; it must account
   for IPv6 `/64` rotation and shared NAT. A bound IP can still replay the
   token indefinitely until expiry.

5. **One-time tokens conflict with the current HEAD and Range/resume
   contract.** Browsers, link previewers, scanners, retries, and download
   managers can make more than one request for one download. The product must
   first decide whether "one-time" means one full GET, one transfer session, or
   a bounded number of range requests.

6. **CSP/sandbox response headers are cheap defense-in-depth for active
   content, not an abuse control.** The Worker already forces
   `Content-Disposition: attachment`, `nosniff`, and no-store. A restrictive
   `Content-Security-Policy` with `sandbox` can constrain a browser that
   renders uploaded HTML/SVG/PDF as a document, but it cannot stop `curl`,
   replay, extra Range requests, or bandwidth use.

7. **Suggested baseline to take to the Worker policy ticket:** a WAF rate
   limiting rule on every download hostname in a zone the operator controls,
   using `Block` (429), plus keeping the short TTL and the existing
   attachment/nosniff/no-store headers, and adding a restrictive CSP with
   `sandbox`. Consider a Workers Rate Limiting binding only if an approximate
   per-token or per-IP cap inside the Worker is worth the extra invocation
   work. Reserve Durable Objects for a requirement for strict/global counts
   or genuinely one-time tokens, and resolve the Range/resume and
   multi-worker semantics first. Do not add per-IP token claims unless losing
   link portability is an explicit, accepted product change.

## What interim does today

The Go server signs a version-1 HMAC-SHA-256 token whose payload contains only
`v`, `k` (object key), `n` (filename), and `e` (expiry). It rotates new links
across `DOWNLOAD_WORKER_URLS`; all workers share the same token secret. There
is no token ID, client-IP claim, host/audience claim, or server-side token
table. See [`internal/download/signer.go`](https://github.com/driftywinds/interim/blob/15e8942/internal/download/signer.go#L18-L23)
and the payload construction at
[`internal/download/signer.go`](https://github.com/driftywinds/interim/blob/15e8942/internal/download/signer.go#L66-L85).

`DOWNLOAD_URL_TTL` defaults to 5 minutes and is validated between 30 seconds
and 1 hour; link expiry is clamped to the file's own expiry. See
[`internal/config/config.go`](https://github.com/driftywinds/interim/blob/15e8942/internal/config/config.go#L217-L223)
and
[`internal/server/server.go`](https://github.com/driftywinds/interim/blob/15e8942/internal/server/server.go#L341-L356).

The Worker:

- verifies the token and expiry, requires the key to be under the configured
  bucket prefix, and rejects traversal/empty segments/control characters;
- streams the upstream response rather than buffering it;
- forwards `Range`, `If-Range`, `If-None-Match`, and `If-Modified-Since`, and
  preserves `206 Partial Content`;
- supports `HEAD`;
- returns `Content-Disposition: attachment`, `Cache-Control: private, no-store`,
  `CDN-Cache-Control: no-store`, `Referrer-Policy: no-referrer`, and
  `X-Content-Type-Options: nosniff`;
- has no host/audience check, no state, and no rate limiting of its own.

See [`worker/src/index.js`](https://github.com/driftywinds/interim/blob/15e8942/worker/src/index.js#L8-L114)
and its token/path checks at
[`worker/src/index.js`](https://github.com/driftywinds/interim/blob/15e8942/worker/src/index.js#L116-L162).
The example Wrangler config has no bindings, only a custom-domain route
([`worker/example.wrangler.toml`](https://github.com/driftywinds/interim/blob/15e8942/worker/example.wrangler.toml#L1-L29)).

The origin already limits **link issuance** to 120 requests per 10 minutes per
client network, for both the HTML redirect and the API endpoint
([`internal/server/pages.go`](https://github.com/driftywinds/interim/blob/15e8942/internal/server/pages.go#L104-L110),
[`internal/server/api.go`](https://github.com/driftywinds/interim/blob/15e8942/internal/server/api.go#L439-L445)).
That limit does not apply when an already-issued token is replayed against the
Worker. The server also increments its download counter when it issues a link,
not when the Worker serves bytes
([`internal/server/pages.go`](https://github.com/driftywinds/interim/blob/15e8942/internal/server/pages.go#L127-L137),
[`internal/server/api.go`](https://github.com/driftywinds/interim/blob/15e8942/internal/server/api.go#L462-L475)).
Worker-side replay is therefore invisible to interim's own counters.

The repository's current documentation recommends a Cloudflare rate-limiting
rule for `/d/*`, for example 60 requests/minute per IP, and states that a
token can be replayed until expiry
([`docs/b2-worker.md`](https://github.com/driftywinds/interim/blob/15e8942/docs/b2-worker.md#L47-L51),
[`worker/README.md`](https://github.com/driftywinds/interim/blob/15e8942/worker/README.md#L91-L93)).
The plan details below mean that example should not be assumed to be
expressible as one Free-plan rule.

### Multi-worker constraints that matter to every stateful option

- The token has no audience/host claim. A token issued for one configured
  worker base verifies at any other worker using the same secret, provided
  its bucket/prefix configuration accepts the key.
- `DOWNLOAD_WORKER_URLS` may span separate Cloudflare accounts. The Worker
  README explicitly describes a second account using its own domain or a
  `workers.dev` URL
  ([`worker/README.md`](https://github.com/driftywinds/interim/blob/15e8942/worker/README.md#L95-L129)).
  Rate-limit namespaces, WAF rules, and Durable Object namespaces are
  account-scoped. None gives one shared counter across accounts.
- A `workers.dev` hostname is on Cloudflare's managed zone, not a zone the
  operator can add WAF rules to. Cloudflare recommends a Custom Domain or
  route in a zone you own when you need zone rules/configuration
  ([workers.dev](https://developers.cloudflare.com/workers/configuration/routing/workers-dev/)).
- The signer is deterministic: two links with the same key, filename, and
  expiry second are the same token. There is no random token ID.

## 1. Cloudflare WAF rate limiting rules

### Where they run and what they can key on

Rate limiting rules are zone-level Ruleset Engine rules. They are evaluated in
the `http_ratelimit` phase after custom rules and before Managed Rules. A
terminating action stops later phases
([Security features interoperability](https://developers.cloudflare.com/waf/feature-interoperability/#execution-order)).
Cloudflare's Workers metrics say requests blocked by WAF or other security
features do not count as Worker requests
([Workers metrics: Requests](https://developers.cloudflare.com/workers/observability/metrics-and-analytics/#requests)),
and Workers pricing says only requests that hit a Worker count against limits
and the bill
([Workers pricing: Fine Print](https://developers.cloudflare.com/workers/platform/pricing/#fine-print)).
So a WAF block saves the Worker invocation; a check inside the Worker does not.

A rate limiting rule has a matching expression, counting characteristics, a
counting period, a request threshold, an action, and a mitigation timeout.
Cloudflare supports `block`, `log`, and challenge actions. A block can return
a custom 400–499 response on Pro and above; the default block response is 429
([Rate limiting parameters](https://developers.cloudflare.com/waf/rate-limiting-rules/parameters/#then-take-action),
[Create in the dashboard](https://developers.cloudflare.com/waf/rate-limiting-rules/create-zone-dashboard/)).

### Current plan matrix (relevant columns)

From the [availability table](https://developers.cloudflare.com/waf/rate-limiting-rules/#availability):

| Plan | Match fields (relevant subset) | Counting characteristics | Counting period | Mitigation timeout | Rules |
| --- | --- | --- | --- | --- | --- |
| Free | Path, Verified Bot | IP | 10 s | 10 s | 1 |
| Pro | Host, URI, Path, Full URI, Query, Verified Bot | IP | Up to 1 min | Up to 1 h | 2 |
| Business | Adds Method, Source IP, User Agent | IP, IP with NAT support | Up to 10 min | Up to 1 day | 5 |
| Enterprise with app security | General request and request-header fields, Bot Management fields | IP, IP with NAT support | Up to 65,535 s | Up to 1 day | 100 (contract-dependent) |
| Enterprise with Advanced Rate Limiting | Adds body fields and more | Adds Query, Host, Headers, Cookie, ASN, Country, Path, JA3/JA4, JSON/body/form, custom | Up to 65,535 s | Up to 1 day | 100 (contract-dependent) |

The full table also shows that custom counting expressions are available on
Business and above, but a custom counting expression filters which requests
increment a counter; the **characteristics** still determine the counter key.
Keying by a token, header, cookie, query parameter, or path needs Advanced
Rate Limiting on Enterprise. Free and Pro count by IP only; Business adds
Cloudflare's cookie-based "IP with NAT support"
([Rate limiting parameters: characteristics](https://developers.cloudflare.com/waf/rate-limiting-rules/parameters/#with-the-same-characteristics)).

Cloudflare's Free-plan guidance uses a 10-second period, a 10-second
duration, IP counting, and `Block` (for example, 3 requests per 10 seconds in
its leaked-credentials walkthrough). It does not offer the 1-minute window or
the broader match fields used in the Pro/Business examples
([Leaked-credentials Free-plan walkthrough](https://developers.cloudflare.com/use-cases/solutions/stop-account-takeover-attacks/#create-a-rate-limiting-rule-with-leaked-credentials)).
That is why the repository's existing "60 requests/minute per IP" example
needs revision for a Free-plan deployment: a Free rule can approximate it
with a 10-second bucket, but cannot express a 60-second window or match the
HTTP method/host.

The rules are included in zone plans rather than sold as a separate
per-rule add-on; the cost is the plan tier needed for the fields, periods,
timeout, and rule count. The prior-version documentation explicitly contrasts
the old usage-billed add-on with the current rules being included in plans
([legacy Rate Limiting upgrade notes](https://developers.cloudflare.com/waf/reference/legacy/old-rate-limiting/upgrade/#main-differences)).
Current Cloudflare zone-plan prices are on the
[plans page](https://www.cloudflare.com/plans/); Advanced Rate Limiting is an
Enterprise contracted capability.

### Accuracy and scope limits

- Rate limiting rules are approximate. There can be a delay of up to a few
  seconds between observing a request and updating counters, so excess
  requests can reach the Worker before mitigation
  ([Rate limiting rules: important remarks](https://developers.cloudflare.com/waf/rate-limiting-rules/#important-remarks)).
- Counters are per Cloudflare data center (or shared within a geographic
  location), not global. Every rule includes `cf.colo.id` as a mandatory
  characteristic, including when the IP is also a characteristic
  ([How Cloudflare determines the request rate](https://developers.cloudflare.com/waf/rate-limiting-rules/request-rate/)).
  An attacker spread across locations gets separate allowances.
- A path-only Free rule matches all `/d/*` requests before HMAC verification.
  Invalid tokens consume the same per-IP budget as valid ones. That is useful
  for absorbing probes, but an attacker sharing a victim's IP can consume the
  victim's allowance with invalid requests.
- The rule counts every HTTP request equally. `HEAD`, one full `GET`, and each
  Range request each count as one; it cannot weight by bytes transferred.
- The documentation reviewed does not state that the WAF `ip.src`
  characteristic collapses IPv6 clients to a `/64`. interim's own limiter
  deliberately does collapse IPv6 to `/64`
  ([`internal/server/server.go`](https://github.com/driftywinds/interim/blob/15e8942/internal/server/server.go#L662-L669)).
  Do not assume the two behave identically without checking on the account.
- WAF rules are per zone/account. Multiple download hostnames in one zone can
  share a path rule; hostnames in other zones/accounts need their own rules.
  `workers.dev` cannot be configured with the operator's zone rules.
- Cloudflare's best-practices page warns that path matching depends on URL
  normalization agreeing between Cloudflare and the application. Test encoded
  and alternate path forms for the `/d/*` rule
  ([Rate limiting best practices: path matching](https://developers.cloudflare.com/waf/rate-limiting-rules/best-practices/)).

Challenge actions are a poor fit for a raw file endpoint. Cloudflare notes
that Managed Challenge and other challenges require an HTML response to
render and do not work for non-HTML responses such as AJAX/XHR
([rate limiting login walkthrough](https://developers.cloudflare.com/use-cases/solutions/stop-account-takeover-attacks/#rate-limit-your-login-endpoint)).
The Worker supports `fetch()` clients and download managers, not just browser
navigations. Use `Block` (429) for interoperability.

## 2. Workers Rate Limiting binding

The Worker binding is the in-code counterpart, backed by the same
infrastructure as rate limiting rules. The current docs describe:

- a `[[ratelimits]]`/`ratelimits` binding with `name`, `namespace_id`, and
  `simple = { limit, period }`;
- `period` only `10` or `60` seconds, with the threshold applied **per
  Cloudflare location**;
- `await env.LIMITER.limit({ key })`, where `key` can be any string, and an
  optional positive integer `delta` for weighted requests;
- no blocking/allowlisting action other than what the Worker code returns;
- Wrangler 4.36.0 or later.

See [Workers Rate Limiting](https://developers.cloudflare.com/workers/runtime-apis/bindings/rate-limit/)
and [Weighted requests](https://developers.cloudflare.com/workers/runtime-apis/bindings/rate-limit/#weighted-requests).

### Accuracy and cost

The binding is approximate and eventually consistent even within one
location; bursts can exceed the limit before counts synchronize. Sharing a
`namespace_id` across Workers on the same account shares counters, but still
does not make the combined limit strict. Counts are not shared across
locations. Cloudflare explicitly recommends Durable Objects if a strict
global limit is required
([Accuracy and strict limits](https://developers.cloudflare.com/workers/runtime-apis/bindings/rate-limit/#accuracy)).

The binding is invoked inside the Worker, after the Worker has been invoked
and has verified the token if placed there. Rejected requests therefore still
consume Worker invocations/CPU and only save the upstream B2 fetch/egress.
This is the main reason to prefer a WAF rule for the outer budget.

The Rate Limiting page lists no plan prerequisite, and the Workers pricing
page lists no separate usage price for the binding. That suggests it is
included with Workers, but the documentation reviewed did not state plan
availability explicitly; confirm it on the target account before relying on
it. Rate limiting bindings are not shown in the Cloudflare dashboard; monitor
429s through Workers Logs/Traces or emit custom Analytics Engine events
([Monitoring](https://developers.cloudflare.com/workers/runtime-apis/bindings/rate-limit/#monitoring)).

### Keys that fit this repository

- **Token hash** (`SHA-256` of the token or a future `jti`) gives an
  approximate per-link request cap, independent of IP. Cloudflare's own best
  practices discourage IP keys because mobile networks and privacy proxies
  share addresses
  ([Best practices](https://developers.cloudflare.com/workers/runtime-apis/bindings/rate-limit/#best-practices)).
  A token hash is fixed-length and does not require putting the bearer token
  itself into the limiter key.
- **IP or IPv6 `/64`** mirrors interim's existing client-network model but has
  the same NAT/shared-address false positives. The Worker would need to derive
  the `/64` from `CF-Connecting-IP` if parity is wanted.
- The binding could weight a full `GET` more than `HEAD`, or skip the limiter
  for invalid tokens, because it runs after verification. It still cannot
  weight by actual bytes.
- Because the same token can be sent to any configured worker and counters
  are per account/location, a per-token cap is not a single global cap. A
  token-audience claim and/or one account is needed for that.

The Worker currently has no rate-limit binding, so adopting this requires a
code change, Wrangler config, tests for the rejection path, and matching
Worker/README and B2/Worker docs. None was done for this research ticket.

## 3. Token binding, per-IP checks, and one-time tokens

### Stateless per-IP token binding

The simplest code change is to add a claim derived from the client IP (for
example, a keyed hash or a normalized network prefix) and have the Worker
compare it with `CF-Connecting-IP` for direct requests. That needs no state
and adds no metered request. For a direct client request,
`CF-Connecting-IP` is the client IP; Cloudflare strips the internal
`x-real-ip` header. The header is not an authentication credential, however,
and Cloudflare warns about shared IPs and trusting visitor-IP headers
([Cloudflare HTTP headers: CF-Connecting-IP](https://developers.cloudflare.com/fundamentals/reference/http-headers/#cf-connecting-ip),
[Trust visitor IP headers](https://developers.cloudflare.com/fundamentals/reference/http-headers/#trust-visitor-ip-headers)).

For Worker subrequests, the header's value is not a reliable original client
IP: same-zone subrequests can be influenced by a Worker's `x-real-ip`, and
cross-zone subrequests receive a fixed Cloudflare client IP. That is not the
normal browser download path, but it matters if other Workers are allowed to
fetch these URLs.

Trade-offs:

- It is an **authorization binding**, not a limit. One IP can still replay
  the token until expiry.
- It breaks copying a link to another user/network, mobile handovers, and
  some proxy/VPN changes. A token for a shared NAT lets everyone behind that
  NAT use it.
- It must use a network prefix consistent with the repository's IPv6 `/64`
  handling; binding to the exact IPv6 address would let an attacker rotate
  inside the same `/64`.
- The payload is base64url JSON, not encrypted. A raw IP claim would expose
  the first requester's IP to anyone holding the URL. A keyed hash or prefix
  avoids putting the raw address in the URL, but still narrows the audience.
- Range/resume requests must come from the same network. A connection that
  changes networks mid-download will fail.
- To roll it out without breaking old links, the Worker would need to accept
  old payloads until their short TTL expires, or use a new token version.

### One-time tokens need shared state

A stateless Worker cannot revoke or consume a token. The HMAC proves only
that interim created the payload and that it is unexpired. One-time use
therefore requires a state transition recorded somewhere all relevant
Workers can reach.

Workers KV is not suitable: reads are eventually consistent, changes can take
up to 60 seconds or more to be visible in other locations, and Cloudflare
explicitly says KV is not for atomic operations or read/write transactions
([How KV works: Consistency](https://developers.cloudflare.com/kv/concepts/how-kv-works/#consistency)).
A check-then-write in KV could let two concurrent requests both pass.

Cloudflare's own recommendation for strict limits is Durable Objects
([Rate Limiting: Strict limits](https://developers.cloudflare.com/workers/runtime-apis/bindings/rate-limit/#strict-limits)).
A Durable Object is a single-threaded, globally addressable actor with
transactional, strongly consistent storage colocated with it; an object is
created near where it is first requested
([What are Durable Objects?](https://developers.cloudflare.com/durable-objects/concepts/what-are-durable-objects/)).
One object per token ID can atomically check-and-mark a token consumed, or
atomically increment a per-token counter. One object for a global counter
would concentrate load (Cloudflare documents a soft limit of about 1,000
requests/second per object), so per-token or sharded objects are the
scalable shape
([Durable Objects limits: how much work](https://developers.cloudflare.com/durable-objects/platform/limits/#how-much-work-can-a-single-durable-object-do)).

#### Durable Objects availability and cost

Durable Objects are available on Workers Free and Paid. Free accounts can use
only SQLite-backed objects; Paid can also retain existing legacy KV-backed
namespaces. Adding a class means exporting it and declaring a Durable Object
binding/class lifecycle in Wrangler; that is a deployment change, not just a
code line
([Durable Object class exports](https://developers.cloudflare.com/durable-objects/reference/durable-objects-migrations/)).

From [Workers pricing: Durable Objects](https://developers.cloudflare.com/workers/platform/pricing/#durable-objects):

| | Workers Free | Workers Paid |
| --- | --- | --- |
| Durable Object requests | 100,000/day | 1 million/month included, then $0.15/million |
| Duration | 13,000 GB-s/day | 400,000 GB-s/month included, then $12.50/million GB-s |
| SQLite rows read | 5 million/day | 25 billion/month included, then $0.001/million |
| SQLite rows written | 100,000/day | 50 million/month included, then $1.00/million |
| SQLite stored data | 5 GB total | 5 GB-month included, then $0.20/GB-month |

Each download check that calls the object is a Durable Object request in
addition to the Worker request. A simple consume typically also writes one
row/key. At the Workers Paid included level of 10 million Worker
requests/month, 10 million DO checks would exceed the 1 million included DO
requests by 9 million (about $1.35/month at $0.15/million), before duration
and storage. Duration is billed while an object is active and not eligible
for hibernation, in 128 MB units
([Durable Objects compute billing](https://developers.cloudflare.com/workers/platform/pricing/#durable-objects)).
The actual cost depends on check latency, whether objects stay active, and
how much token state is retained.

#### One-time semantics versus the existing download contract

- The Worker supports `HEAD` and Range requests. A browser or download
  manager may send `HEAD`, multiple ranges, retries, or a resume after a
  network failure. Consuming on the first request would break resumable and
  multi-part downloads; consuming only on a full `GET` still breaks retries.
- Link previewers, chat unfurlers, antivirus scanners, and browsers can issue
  requests before the human does. A one-time link can be consumed by a `HEAD`
  or prefetch if the rule is not carefully scoped.
- A consumed marker must remain until the token's expiry; deleting it
  immediately would let a replay recreate the state and pass. Cleanup needs
  an alarm or another sweep, which adds another billable invocation/write.
  Keeping a tombstone per used token also consumes storage.
- The token has no random `jti`, so there is no per-link identity to consume.
  Adding one requires a signer change (and probably a token version bump) and
  tests for old/new token handling.
- A one-time token only covers the Worker. If a link is fetched through a
  different worker account, that account's Durable Object namespace has no
  record. Either all workers must share one state owner, or tokens must carry
  an audience and each worker must enforce its own state.
- Durable Object state is per object; a per-token object is created only
  when first used, but it is provisioned near that first request. A link
  first used from a distant location pins that object there, so later
  legitimate requests may cross the network to reach it.

If the product goal is only to bound abuse rather than guarantee exact
single use, a per-token-hash approximate count with the Workers Rate
Limiting binding is much simpler. If exact one-time use is required, a
small per-token Durable Object with a clearly defined Range/HEAD policy is
the Cloudflare-native option.

## 4. CSP and sandbox headers

The Worker already sets `Content-Disposition: attachment`. RFC 6266 says
`attachment` tells the recipient to save the response locally rather than
process it normally as its media type; non-HTTP clients are free to ignore
that hint
([RFC 6266 §4.2](https://www.rfc-editor.org/rfc/rfc6266.html#section-4.2)).
This is the primary browser-side control for untrusted uploaded content and
should stay.

For defense-in-depth if a browser nevertheless treats an uploaded HTML, SVG,
or PDF response as a document, the Worker can add a response header such as:

```http
Content-Security-Policy: default-src 'none'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'; sandbox
```

The CSP `sandbox` directive applies an HTML sandbox policy to the resource
as though it were in an iframe with a `sandbox` attribute. An empty sandbox
value applies the restrictive default (no scripts, forms, same-origin
access, and so on). CSP `sandbox` is ignored in
`Content-Security-Policy-Report-Only` and in a `<meta>` element, so it must
be delivered in the enforced `Content-Security-Policy` response header
([CSP Level 3 §6.3.2](https://www.w3.org/TR/CSP3/#directive-sandbox)).
`frame-ancestors 'none'` and `default-src 'none'` add embedding and
subresource restrictions for documents; `X-Content-Type-Options: nosniff` is
already present.

What this does and does not do:

- It can reduce script execution, form submission, subresource loading, and
  framing if uploaded content is rendered as a document.
- It does **not** stop a download, a `curl` request, token replay, extra
  Range requests, or B2/Worker bandwidth use. It is not a rate limit or a
  substitute for a WAF rule.
- It adds no Cloudflare plan dependency, state, or billing. It should be
  added in the Worker response header construction alongside the existing
  `content-disposition`, `cache-control`, and `nosniff` headers.
- It should be tested against HTML, SVG, and PDF downloads and against
  `fetch()`/CORS clients; a header-only change still needs Worker unit tests
  for success, 206, HEAD, and error responses if adopted.

## 5. Adjacent options that are not a good fit

- **WAF challenge actions** are browser-oriented and require an HTML
  response; direct file downloads and API clients do not solve them. A block
  response is the interoperable choice.
- **Bot Fight Mode** is an all-or-nothing Free-plan toggle that cannot be
  skipped or customized. It can block legitimate CLI/download clients and
  cannot target `/d/*` as precisely as a rate rule
  ([Security features interoperability](https://developers.cloudflare.com/waf/feature-interoperability/#bot-fight-mode)).
- **Caching** is deliberately disabled for tokenized downloads so a cached
  object cannot outlive the token; it is not an abuse control here
  ([worker README: Why no edge cache](https://github.com/driftywinds/interim/blob/15e8942/worker/README.md#L162-L169)).

## 6. Plan and cost summary

| Control | Plan prerequisite | Metered cost / limit |
| --- | --- | --- |
| WAF rate limiting rule (path/IP, standard) | Free (1 rule, 10 s/10 s), Pro, Business, Enterprise; more fields/periods/rules by tier | Included in the zone plan; no separate per-rule price in current docs. Advanced Rate Limiting is an Enterprise add-on/contract capability. |
| Workers Rate Limiting binding | Available in Workers docs; no explicit plan gate found | No separate price listed on the Rate Limiting or Workers pricing pages; confirm on the target account. |
| Workers requests | Free: 100,000/day, 10 ms CPU per invocation; Paid: $5/month minimum | Paid includes 10 million requests/month and 30 million CPU ms/month; extra requests $0.30/million, extra CPU $0.02/million ms. No egress charge. |
| Durable Objects | Free: SQLite-backed only; Paid: SQLite plus existing KV-backed namespaces | Free: 100,000 requests/day, 13,000 GB-s/day, 5M row reads/day, 100k row writes/day, 5 GB total. Paid: 1M requests/month included + $0.15/M; 400k GB-s/month + $12.50/M; 25B row reads/month + $0.001/M; 50M row writes/month + $1/M; 5 GB-month + $0.20/GB-month. |
| CSP/sandbox headers | None beyond Worker | No additional Cloudflare charge or state. |

Workers Free daily limits reset at 00:00 UTC and excess requests return Error
1027; route fail mode controls whether that is fail-open or fail-closed.
Workers Paid is a separate subscription from a Cloudflare zone plan, and
Cloudflare notes that requests to a Worker count even when the request would
otherwise be served from cache
([Workers limits: Daily requests](https://developers.cloudflare.com/workers/platform/limits/#daily-requests),
[Workers pricing](https://developers.cloudflare.com/workers/platform/pricing/)).
The Workers Paid base also includes Durable Objects usage; the DO table above
is separate metering on top of that base.

## 7. Decisions and follow-up for the Worker policy ticket

The research supports these options, in increasing order of complexity:

1. **Immediate / lowest risk:** configure a WAF rate limiting rule for `/d/*`
   on each custom download hostname in a zone the operator owns, with `Block`
   and a threshold appropriate to that plan's window. Keep the short
   `DOWNLOAD_URL_TTL`; keep attachment/nosniff/no-store; add the restrictive
   CSP sandbox header. Document that this is per-IP/per-location and
   approximate, and revise the "60 requests/minute" example if the operator
   is on Free.
2. **If per-token or code-level policy is required:** add the Workers Rate
   Limiting binding with a hashed token (or IP/`/64`) key. Decide whether an
   approximate, per-location cap is acceptable; it does not prevent
   distributed replay and does not save the Worker invocation.
3. **If strict/global counts or one-time use are required:** add Durable
   Objects and define the unit of consumption, HEAD/Range behavior, link
   preview behavior, token ID/version, cleanup, and multi-worker/account
   topology. This is a larger change than a WAF rule and needs explicit
   product decisions.
4. **Per-IP token binding** should be treated as a separate authorization
   policy: useful only if links are meant to be single-client and are not
   expected to be shared or survive network changes.

Open questions the policy ticket should settle before implementation:

- Which Cloudflare plan(s) and account topology are supported: one zone,
  multiple zones, or multiple accounts? Are `workers.dev` download hosts
  allowed?
- Is the desired limit per IP, per token/link, per file, or global? Is an
  approximate per-location limit acceptable, or must it be strict?
- Are link sharing and resumable/multi-range downloads requirements? What
  counts as "one-time"?
- What should happen to old tokens when a new claim/version is introduced?
- Do we want to rely on Cloudflare's IP interpretation for IPv6, or replicate
  interim's `/64` network key in Worker code?

## Sources

All sources accessed 17 December 2026. Cloudflare "last updated" dates are
the dates shown on the pages.

1. [Rate limiting rules](https://developers.cloudflare.com/waf/rate-limiting-rules/) (updated 25 Aug 2026)
2. [Rate limiting parameters](https://developers.cloudflare.com/waf/rate-limiting-rules/parameters/) (updated 27 Nov 2026)
3. [How Cloudflare determines the request rate](https://developers.cloudflare.com/waf/rate-limiting-rules/request-rate/) (updated 16 Apr 2026)
4. [Create a rate limiting rule in the dashboard](https://developers.cloudflare.com/waf/rate-limiting-rules/create-zone-dashboard/) (updated 3 Aug 2026)
5. [Create a rate limiting rule via API](https://developers.cloudflare.com/waf/rate-limiting-rules/create-api/) (updated 16 Apr 2026)
6. [Rate limiting best practices](https://developers.cloudflare.com/waf/rate-limiting-rules/best-practices/) (updated 23 Oct 2026)
7. [Security features interoperability](https://developers.cloudflare.com/waf/feature-interoperability/) (updated 12 Nov 2026)
8. [Legacy Rate Limiting upgrade notes](https://developers.cloudflare.com/waf/reference/legacy/old-rate-limiting/upgrade/#main-differences)
9. [Free-plan rate limiting walkthrough (leaked credentials)](https://developers.cloudflare.com/use-cases/solutions/stop-account-takeover-attacks/#create-a-rate-limiting-rule-with-leaked-credentials)
10. [Rate limiting login endpoint guidance](https://developers.cloudflare.com/use-cases/solutions/stop-account-takeover-attacks/#rate-limit-your-login-endpoint)
11. [Workers Rate Limiting binding](https://developers.cloudflare.com/workers/runtime-apis/bindings/rate-limit/) (updated 12 Nov 2026)
12. [Workers pricing](https://developers.cloudflare.com/workers/platform/pricing/) (updated 8 Dec 2026)
13. [Workers limits](https://developers.cloudflare.com/workers/platform/limits/) (updated 15 Dec 2026)
14. [Workers metrics: Requests](https://developers.cloudflare.com/workers/observability/metrics-and-analytics/#requests)
15. [Workers Request API and incoming `cf` properties](https://developers.cloudflare.com/workers/runtime-apis/request/) (updated 15 Dec 2026)
16. [Cloudflare HTTP headers](https://developers.cloudflare.com/fundamentals/reference/http-headers/) (updated 8 Dec 2026)
17. [Workers Custom Domains](https://developers.cloudflare.com/workers/configuration/routing/custom-domains/) (updated 16 Dec 2026)
18. [workers.dev](https://developers.cloudflare.com/workers/configuration/routing/workers-dev/) (updated 6 Nov 2026)
19. [What are Durable Objects?](https://developers.cloudflare.com/durable-objects/concepts/what-are-durable-objects/) (updated 21 Nov 2026)
20. [Durable Objects limits](https://developers.cloudflare.com/durable-objects/platform/limits/) (updated 13 Nov 2026)
21. [Durable Object class exports and lifecycle](https://developers.cloudflare.com/durable-objects/reference/durable-objects-migrations/) (updated 28 Sep 2026)
22. [How Workers KV works](https://developers.cloudflare.com/kv/concepts/how-kv-works/) (updated 21 Apr 2026)
23. [Cloudflare plans](https://www.cloudflare.com/plans/)
24. [CSP Level 3 §6.3.2 `sandbox`](https://www.w3.org/TR/CSP3/#directive-sandbox) (W3C Working Draft, 8 Dec 2026)
25. [RFC 6266: Content-Disposition in HTTP](https://www.rfc-editor.org/rfc/rfc6266.html) (June 2011)
26. [Cloudflare blog: New tools for production safety](https://blog.cloudflare.com/workers-production-safety/) (4 Apr 2024) — background on the Rate Limiting API; current limits are taken from the current docs above.
