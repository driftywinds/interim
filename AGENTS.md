# AGENTS.md — working in the interim repository

This is the operating guide for anyone changing interim, including AI agents.
It covers the project's working rules, the checks expected before a change is
finished, how the separate documentation site is kept current, and how an image
is released. Read it before editing.

When this guide, a comment, or older prose disagree with the code, tests, or
workflow files, those are authoritative: fix the stale text as part of your
change. See "Keeping this guide current" at the end.

## What interim is

interim is a temporary file host backed by an S3-compatible bucket. A Go HTTP
server keeps metadata, quotas, retention, upload intents, and admin state in
SQLite. The browser uploads directly to storage using short-lived presigned
URLs. Downloads are short-lived signed S3 GETs or Cloudflare Worker-proxy
tokens. File bytes do not pass through the Go server.

There is one admin account. Uploads are anonymous/public by default; setting
`PUBLIC_UPLOADS_ENABLED=false` restricts upload intents to admin-approved user
hashes. A user hash looks like `interim_…`; `user hash` is the preferred name
for it in user-facing text.

## Repository map

| Path | What lives there |
| --- | --- |
| `cmd/interim/main.go` | Process entry point: load config, open SQLite, connect storage, start maintenance, serve HTTP, shut down gracefully. |
| `internal/config/` | Environment loading, defaults, parsing, and validation. |
| `internal/server/` | HTTP routes and handlers for pages, API, admin, auth, middleware, rate limiting, and janitor passes. `server.go` wires the router and shared rules; `upload.go` owns upload state transitions; `cleanup.go` owns maintenance. |
| `internal/store/` | SQLite persistence, queries, models, `schema.sql`, and migrations in `store.go`. |
| `internal/objects/` | S3 client wrapper: presign, head, copy, list, multipart, delete. |
| `internal/download/` | HMAC signer for Cloudflare Worker download URLs. |
| `internal/units/` | Size and duration parsing shared by config and templates. |
| `web/` | Embedded server-rendered templates, static JS/CSS, and `openapi.yaml`. `embed.go` defines what ships in the binary. |
| `worker/` | Separate Cloudflare Worker that streams private B2 objects for downloads. |
| `docs/` | In-repository Markdown documentation that ships with the source. |
| `.github/workflows/ci.yml` | Automated Go formatting/tests/vet/build and Worker syntax/unit tests. |
| `.github/workflows/build-push.yml` | The maintainer-run image release workflow. |
| `Dockerfile`, `compose.yaml`, `compose.sss3.yaml`, `Caddyfile.sss3`, `*.example` | Container and deployment examples. |
| `README.md`, `CONTRIBUTING.md`, `SECURITY.md`, `worker/README.md` | User/contributor entry points, private vulnerability reporting, and Worker deployment. |

The published documentation site is a **separate repository**, normally checked
out beside this one at `../interim-docs`. It is not generated from this
repository's `docs/`. See "Documentation rules" before calling a change done.

Runtime and generated material is intentionally untracked: `.env`, real bucket
credentials, `data/`, SQLite files, `interim.exe`, `bin/`, logs, `.gocache/`,
`.gotmp/`, `.research/`, `.local/`, `node_modules/`, `worker/wrangler.toml`,
and local Worker secrets. Do not edit, force-add, or copy from them. Keep secrets
out of commits, tests, screenshots, issue text, and logs.

## Working loop

1. **Reconnoiter.** Check `git status --short`, the current branch, and recent
   history. Read the relevant code, its tests, and the matching docs before
   changing behavior. Existing uncommitted work belongs to the user: build on
   it or leave it alone; do not revert or overwrite it.
2. **Find the source of truth.** Handlers and store methods define behavior;
   tests describe the contract; `web/openapi.yaml` defines the public API shape;
   the workflow files define CI and releases. Provider behavior and external
   service rules should be checked against current primary documentation, not
   assumed from memory.
3. **Make the smallest coherent change.** Fix the cause, not just the symptom.
   Do not fold unrelated refactors, formatting churn, dependency bumps, or copy
   changes into the same change. Avoid new dependencies unless the existing
   standard library and dependencies cannot reasonably do the job; record why
   in the pull request.
4. **Write unit tests for the change.** Every major change — a feature or
   behavior change, bug fix, security/auth/quota/retention change, API or
   schema/migration change, configuration rule, browser UI behavior, or Worker
   request/signing behavior — must include its own unit tests in the same pull
   request. A major change may span multiple commits on the PR branch; the PR
   is the unit of review and merge, and it must not merge without the tests.
   Tests must target the changed rule and its rejection/edge cases, not just
   execute code; bug fixes get a regression test that fails before the fix.
   Go tests live beside the code as `*_test.go` and are picked up automatically
   by `go test -count=1 ./...`; Worker tests live in `worker/test/*.test.js`,
   use `node:test`, and run through `npm test`. If a change needs a new test
   runner or command, add it to the manifest and to
   `.github/workflows/ci.yml` in the same PR so CI runs the new tests. Use the
   existing in-memory fake object store and HTTP test helpers; tests must not
   need real S3, B2, Cloudflare, or network access. When a change affects
   wire-level S3 behavior, CORS, presigning, copying, or multipart, note that
   provider verification is still required: the fake store is not proof
   against a real provider.
5. **Update documentation in the same piece of work.** Use the checklist under
   "Documentation rules". User-facing behavior, defaults, examples, and error
   text are part of the change, not a follow-up.
6. **Review the finished diff.** Re-read `git diff` and `git diff --stat`; run
   `git diff --check`; confirm no secrets, runtime data, generated output, or
   unrelated edits are staged. Make the final report state what changed, what
   was actually run, and anything not verified.

Ask the maintainer when a choice would change public behavior, data
compatibility, security assumptions, supported deployment routes, or release
scope. For ordinary local implementation choices, inspect the existing pattern
and proceed.

## Required checks

Run from the repository root. These mirror `.github/workflows/ci.yml`; the
workflow is authoritative if this list and CI diverge.

```sh
gofmt -l .                         # must print nothing; use gofmt -w on changed files
go test -count=1 ./...
go vet ./...
go build ./...
```

Use the Go toolchain selected by `go.mod` (currently Go 1.27); avoid relying on
an unrelated global version. `go test -count=1` is deliberate: it bypasses the
test cache as CI does. The Go tests cover config parsing, storage wrapper logic,
the download signer, the SQLite store and migrations, and server/upload flows.

For browser changes, run `npm --prefix web test` from the repository root.
The CI worker job runs these Node.js 22+ tests from `web/test/*.test.cjs`.
Use the shared simulated DOM in `web/test/home.cjs` for uploader regressions.
Browser tests need no dependency installation or storage provider.

If anything under `worker/` changed:

```sh
cd worker
npm ci
node --check src/index.js
npm test
```

CI uses Node 22; `worker/package.json` requires Node 22 or newer. `npm test`
runs the Node built-in test runner over `worker/test/*.test.js`. A new Worker
behavior needs unit tests there for the pure logic it touches (token
verification, key/path rules, URL construction, headers, and so on). These are
unit tests, not a deployment or Cloudflare/B2 integration test: test request
handling deliberately when you change it, and report what remains unverified.

Useful local commands:

```sh
go run ./cmd/interim
CGO_ENABLED=0 go build -trimpath -o bin/interim ./cmd/interim
```

`make` targets are conveniences for the same common commands, not a substitute
for the CI checks. The test suite has no real-provider integration tests.
CI also does not build the Docker image or deploy the Worker. If you change
`Dockerfile`, Compose files, Caddy configuration, or a release workflow, validate
those artifacts separately when the tools are available and say explicitly what
you could not run.

A change is done only when all of these are true:

- a major change includes its own unit tests in the PR (and a regression test
  for a bug fix), and those tests run in CI;
- the relevant checks above pass, or every check that could not run is called
  out with the reason;
- code, tests, examples, comments, and all affected documentation agree;
- no credentials, private infrastructure details, ignored runtime files, or
  unrelated edits are present;
- the diff is focused and you can explain any compatibility, migration,
  security, or deployment consequence.

## Rules that protect the data path

These are the invariants to understand before touching upload, download,
storage, quota, retention, or cleanup code. The full behavior is documented in
`docs/capacity-and-retention.md` and `docs/security.md`.

- **Reserve before signing.** An upload intent reserves its declared bytes in
  SQLite before a URL or upload token is issued. Quota checks, reservations, and
  commits happen transactionally so concurrent uploads cannot both spend the
  same capacity. Never add a signing path that bypasses the reservation and
  global/per-owner limits.
- **The declared size is a contract.** Single-PUT URLs sign the declared
  `Content-Length`; completion checks the actual object with `HeadObject` and
  rejects a mismatch. Multipart completion requires every part number, exact
  provider-reported part sizes and ETags, and still checks the final object
  size. Do not loosen an exact check or let a client choose a size after
  reserving.
- **Clients never get a URL for the live object while uploading.** Single PUTs
  write a staging key; completion copies to a fresh random live key with the
  verified ETag as a precondition and commits the row in one SQLite
  transaction. Multipart promotes the staging key by invalidating its upload
  ID. Keep staging objects, upload tokens, and reservations protected until
  their upload URL can no longer be replayed, and release them only through the
  normal terminal states and janitor.
- **Cleanup is idempotent and claimed.** Deletion/expiry paths claim rows before
  touching objects. Abort or provider failures must leave enough state for the
  janitor to retry rather than losing an upload ID or leaving untracked bytes.
  Keep the orphan-sweep refusal thresholds, startup opt-in, and runtime grace
  period unless the change is explicitly about those safeguards; a shared
  prefix must never be swept as if interim owned it.
- **Retention is snapshotted per file.** Existing files keep their stored
  expiry when instance defaults or per-hash limits change. `0` means unlimited
  (and uses the far-future sentinel). Sliding retention is triggered when
  interim issues a download link, not when bytes finish transferring; a link
  request or prefetch therefore extends the file. Do not "fix" that observable
  rule or let per-hash edits rewrite old rows without an explicit product
  decision.
- **Private bucket, short-lived capabilities.** Downloads are signed S3 GETs or
  Worker tokens clamped to the file expiry; they are not public object URLs.
  Presigned upload URLs are scoped to a random staging key. Do not expose raw
  object keys, make buckets public, put upload tokens in URLs, or hand out a
  live-object URL before commit.
- **One server instance per SQLite database.** The state machines depend on
  SQLite's single-writer behavior. Do not introduce multi-instance assumptions
  or write through additional database connections; `internal/store` already
  pools one connection with the required pragmas.

## Code and configuration conventions

- Follow the surrounding Go style and `gofmt`. Keep packages behind their
  existing boundaries: HTTP concerns and state transitions in `internal/server`,
  persistence in `internal/store`, S3 operations in `internal/objects`. Small
  helpers belong beside the rule they implement; new dependencies need a
  concrete reason.
- `internal/config/config.go` is the only place runtime environment variables
  are loaded and validated. New settings need a default, bounds/interaction
  validation, tests in `config_test.go`, a commented entry in `.env.example`
  when operators set it, and documentation in both the configuration reference
  and the site. A `.env.sss3.example` change is only for the sss3 stack's own
  variables. Sizes use binary units; durations accept days and Go duration
  syntax. Reject unsafe or contradictory values at startup rather than
  guessing. Keep placeholder-secret rejection intact.
- API handlers use the existing request decoding, authentication, error, and
  rate-limit helpers. Errors keep the `{"error":{"code","message","request_id"}}`
  shape. `POST /api/v1/keys` and public self-service are disabled when public
  uploads are off; restricted mode's approval checks belong on intent creation,
  while completion/abort use only the upload token. Do not silently change an
  `/api/v1` response field, status, header, or error code. New state-changing
  admin routes must use the existing session and CSRF protections.
- The API contract appears in several places and they must agree:
  `web/openapi.yaml` (OpenAPI 3.1; `__BASE_URL__` is replaced with the
  configured public base URL at serve time), the rendered `/api` page in
  `web/templates/api.html`, `docs/api.md`, and the site's `docs/usage/api.md`.
  Update the spec and tests with any request/response change. Avoid version
  bumps or breaking API changes as cleanup.
- Secrets are stored hashed at rest (user hashes, upload and delete tokens are
  SHA-256; admin passwords are bcrypt). Never log raw credentials, tokens,
  cookies, CSRF values, or sensitive request bodies. Use the existing hashed
  log-ID helper for file and upload IDs, keep the admin hash flash server-side
  and one-time, and compare secrets in constant time where the existing code
  does. Public metadata must not reveal object keys.
- Forwarded client IPs are trusted only through the helpers and only when the
  connecting peer matches `TRUSTED_PROXY_CIDRS`; preserve the IPv6 `/64`
  collapsing and the optional trusted client-IP header restrictions. New
  login, upload, download, key, or multipart actions need the same rate-budget
  care as adjacent routes. A proxy misconfiguration is a security issue, not
  just an ops detail.
- The web UI is server-rendered `html/template` output over embedded templates
  and static files. Its CSP allows no inline scripts/styles and limits
  `connect-src` to the configured public storage origin, so put behavior in
  `web/static/app.js` and styles in `web/static/app.css`, and keep template
  escaping intact. If you add/rename static assets, update `web/embed.go`'s
  embed patterns and the asset list hashed by `staticAssetVersion` in
  `internal/server/server.go`; templates use that versioned query string.
  Browser-stored values include bearer credentials: keep the versioned
  `localStorage` keys, same-origin validation of resumed-session URLs, and the
  rule that the download page never receives the delete token. Preserve the
  deliberately minimal, accessible UI (system fonts, no webfonts/logo images,
  native controls, automatic light/dark mode, monospace filenames). In-app copy
  stays plain-language and avoids storage-provider/signing internals; that
  detail belongs in the documentation.
- Schema changes require both a fresh-database definition in
  `internal/store/schema.sql` and an idempotent migration path for existing
  databases in `internal/store/store.go` (`ensureColumn` or equivalent, plus
  indexes/backfills as needed). Bump the `PRAGMA user_version` assignment in
  `store.Open` when the schema changes, keep old rows compatible, and add store
  migration tests for both a new and an old database. Update models, every
  query that reads/writes the column, `usage_totals` maintenance where relevant,
  and the architecture docs. Never assume a fresh database is the only
  deployment.
- `worker/` is a separate Cloudflare Worker deployment, not part of the Go
  binary or the GHCR image. Follow `worker/README.md` for its configuration,
  secrets, and deploy steps. `worker/wrangler.toml` and `wrangler.*.toml` are
  local, ignored config: edit the tracked `example.wrangler.toml` or README for
  shareable changes, never commit real account/bucket/domain details.
  `DOWNLOAD_TOKEN_SECRET` must match interim's `DOWNLOAD_WORKER_SECRET`, and the
  Worker must stream bytes rather than redirect to B2. Changing Worker behavior
  also updates the Worker README and the B2/Worker docs in both repos.

## Security rules

Treat these as hard boundaries; explain the trust boundary a change touches in
its commit message or pull request.

- Only example values and `*.example` files are committed. Never commit real
  credentials, `.env` files, bucket names, private hostnames, Cloudflare IDs,
  captured browser data, or logs from a real instance. Tests and fixtures use
  fake hosts and generated values.
- Never open a public issue/PR discussion for a vulnerability. Follow
  `SECURITY.md`: GitHub private vulnerability reporting only, without live
  secrets or other people's data.
- Keep the private-bucket/CORS/CSP model intact. Browser uploads are direct to
  the public storage endpoint; server-side Head/Copy/List/Delete use the
  server-side endpoint. Be especially careful with sss3/public proxy header
  stripping, write-only upload credentials, write-only vs read/write
  identities, and the `S3_PUBLIC_ENDPOINT_BLOCKS_COPY` assertion.
- Do not introduce inline scripts/styles, trust arbitrary `X-Forwarded-For`
  peers, expose admin/health detail publicly, add an unauthenticated mutation,
  or log a bearer token to make a test pass. A security-sensitive change needs
  tests for the rejected case as well as the allowed case.

## Documentation rules

There are two documentation surfaces. Keep them both true.

1. **In this repository:** `README.md` is the entry point; `docs/` is the
   operator/user Markdown that ships with the source (`docs/README.md` indexes
   it); `CONTRIBUTING.md`, `SECURITY.md`, and `worker/README.md` cover their
   named areas. Example config comments in `.env.example` and
   `.env.sss3.example`, and user-visible text in templates, are documentation
   too.
2. **The published site:** `../interim-docs` is a separate git repository
   (GitHub `driftywinds/interim-docs`), built with **ProperDocs** and the
   MaterialX theme, and deployed by Cloudflare Pages. Its `docs/` layout is
   `index.md`, `getting-started/`, `guides/`, `usage/`, `reference/`,
   `operations/`, and `contributing/`; `properdocs.yml` holds navigation and
   theme settings. `site/` and `.venv/` there are ignored build/tooling output.
   The site is manually kept in sync with this repo — it is not copied from
   `docs/` by a build.

### Decide, update, verify — after every change

Before you answer the user for any change in this repo:

1. Decide whether anything a user or operator can observe changed: behavior,
   defaults, environment variables, schema, API fields, UI copy, error codes,
   limits, deployment requirements, or a feature. If yes, update the matching
   pages in **both** repositories. Do not leave the site describing old
   behavior.
2. If the change is invisible (an internal refactor, test-only change, comment
   cleanup), say so in your final report instead of silently skipping the docs
   decision. If docs need an accompanying change, make it in the same piece of
   work; when the site lives in another checkout, commit it separately in that
   repo and cross-reference it in the PR/handoff.
3. Update examples, defaults, and output samples as carefully as prose. Prefer
   a small correct example the code supports; do not invent command output or
   claim a provider behavior you have not verified. If code and docs disagree,
   resolve which is correct and fix the stale one; do not document a bug as
   intended behavior.
4. In `../interim-docs`, verify from that repo's root:

   ```sh
   python -m properdocs serve                 # optional preview
   python -m properdocs build --strict        # warnings are failures
   python scripts/check_links.py              # internal links/anchors/assets
   ```

   Create/activate `.venv` and install `requirements.txt` if needed (the README
   has exact Windows and POSIX activation commands; Cloudflare Pages uses
   Python 3.12). Do not switch the command to `mkdocs`; properdocs is the build
   tool. Do not edit generated `site/` files by hand. If you add a page, add it
   to the `nav` in `properdocs.yml`; if you move/delete a page, update every
   internal link that pointed there. `docs/_headers` and `docs/robots.txt` are
   copied to the output and should stay in step with any domain change.

### Where a documentation change belongs

| Change | In-repo updates | Published-site page(s) |
| --- | --- | --- |
| New/changed environment variable, default, validation, or feature toggle | `docs/configuration.md`, commented default in `.env.example` if applicable, config tests | `docs/reference/configuration.md` |
| Upload/download API fields, status codes, headers, limits, error codes | `docs/api.md`, `web/openapi.yaml`, `web/templates/api.html` when the rendered contract changes | `docs/usage/api.md` |
| Browser UI, uploader flow, counts, local storage, restricted-upload prompt | `docs/web-ui.md` | `docs/usage/web-ui.md` |
| Admin page, user hashes, approval/revocation, limits, sessions | `docs/admin.md` | `docs/usage/admin.md` |
| Quota, retention, upload lifecycle, multipart, janitor cleanup | `docs/capacity-and-retention.md` | `docs/operations/capacity-and-retention.md` |
| Package layout, schema, state machine, architecture | `docs/development.md` where contributor-facing; update this guide if working rules changed | `docs/contributing/architecture.md` |
| Proxy/TLS/deployment behavior, Compose/Caddy/backups | `docs/deployment.md`, relevant `*.example` files | `docs/operations/deployment.md` and matching `docs/guides/*.md` |
| Trust boundary, credentials, CSP, rate limits, admin security | `docs/security.md` | `docs/operations/security.md`; route-specific guides when deployment-specific |
| Storage provider/route instructions | `docs/storage.md`, `docs/sss3-cloudflare.md`, `docs/tailscale-sss3.md`, `docs/b2-worker.md` | matching `docs/guides/*.md` |
| Worker configuration, secret or deployment steps | `worker/README.md` and `docs/b2-worker.md` | `docs/guides/b2-worker.md` |
| Development commands, test expectations, contribution policy | `CONTRIBUTING.md`, `docs/development.md`, `README.md` | `docs/contributing/development.md`, `docs/contributing/contributing.md` |
| License or vulnerability-reporting policy | `LICENSE`, `SECURITY.md` | `docs/contributing/license.md`, `docs/contributing/security-policy.md` |

Also update `README.md` links/feature summaries when they are affected. If the
change adds or removes a documented page, keep `docs/README.md` and the site's
nav/index links consistent.

### Writing style and site deployment

Write for a technically capable operator who has not read the source: lead with
what happens and what they need to do, then explain rationale or internals where
useful. Keep the public site calm and direct; keep in-app copy free of storage
provider and signing jargon. Use concrete commands/settings, consistent names
(`interim`, user hash, upload token, delete token, staging key, retention), and
links to related pages. Keep headings and table-of-contents entries useful;
the theme renders tables, admonitions, tabs, and copyable code blocks already.

The site's deployment is Cloudflare Pages connected to
`driftywinds/interim-docs`. Its build command is
`pip install -r requirements.txt && python -m properdocs build --strict`, its
output directory is `site`, and its Pages environment should set
`PYTHON_VERSION=3.12`. Pushes to `main` publish; pull requests get previews.
`wrangler.toml` records the Pages project settings. A custom domain means
updating `site_url` in `properdocs.yml` (and the URL in `docs/robots.txt`) rather
than leaving the `pages.dev` default; domain/project changes are maintainer
decisions. Do not deploy the site manually or change its Pages settings without
being asked. See `../interim-docs/README.md` for the full site runbook.

## Git, commits, and pull requests

The default branch is `main`, with `origin` on GitHub
(`driftywinds/interim`). Work in short-lived branches from an up-to-date
`origin/main` — for example `feat/...`, `fix/...`, `docs/...`, or `chore/...`.
Do not rewrite shared history, force-push `main`, move/delete published tags,
change git identity/hooks, or use destructive commands to clean a dirty tree.

**Every change to `main` goes through a pull request.** `main` is protected on
GitHub: direct pushes are blocked, the branch must be up to date with `main`,
conversations must be resolved, and the required checks `test` and `worker`
must pass before merge. The protection is enforced for administrators too. Do
not bypass it, disable it, or merge a PR with failing, pending, cancelled, or
skipped required checks. Agents may create a branch and commit locally when
asked; push a branch or open a PR only when the task authorizes it, and leave
merging to the maintainer unless explicitly asked to merge.

**A major change is a PR with its own unit tests.** Major changes may span
multiple commits on the PR branch, but they are delivered and reviewed as one
pull request and must add or update unit tests in that PR that cover the new or
changed behavior and the important rejection/edge cases. The tests must run in
CI (see "Required checks"). A major change is any change to shipped behavior,
including features, bug fixes, configuration/defaults/limits, the API or
OpenAPI contract, database schema/migrations, security/auth, quota, retention,
upload/download/janitor logic, browser UI behavior, or Worker request/signing
behavior. Editorial docs-only, comment-only, and formatting-only changes still
need a PR and green CI, but do not need new unit tests.

Write a commit as one logical change. The subject is imperative, specific, and
short (about 72 characters or less), optionally scoped:
`upload: hold staging reservations until the URL expires`, not `fix stuff`.
Use the body to explain why, any user-visible effect, migration or deployment
notes, and testing that is not obvious from the subject. Run code, tests, and
the matching docs together; if the site docs live in the other repository they
are necessarily a separate commit there, with a cross-reference in the PR.
Do not mix unrelated dependency bumps or formatter-wide rewrites into a feature
commit. Do not add generated artifacts or ignored files. Check `git diff --check`
and inspect the staged diff before committing.

For a pull request, follow `.github/PULL_REQUEST_TEMPLATE.md`: a concise
**Summary**, the **Testing** list (run the Go checks; when the Worker changed,
run its syntax check and `npm test`), and **Security notes** describing any
trust-boundary, auth, storage, quota, or configuration impact. Tick the unit
tests and docs items; say explicitly when a change is invisible to users. Do
not put credentials or private infrastructure details in it. Link the issue or
motivation, call out migrations/compatibility/rollback, and list the
corresponding docs-site change. Keep PRs focused and small. CI must pass before
merge: the Go job `test` checks formatting, unit tests with `-count=1`, vet,
and build; the `worker` job runs browser tests, then `npm ci`,
the Worker syntax check and Worker tests. The PR head must be green and up to date. The maintainer reviews
and merges.

Dependabot is configured for Go modules, `/worker` npm, GitHub Actions, and
Docker. Treat those PRs as their own changes: review the bump/release notes,
let CI run, regenerate lockfiles with the package manager rather than hand
editing them, and do not fold unrelated dependency updates into feature work.
GitHub Actions stay pinned to full commit SHAs and Docker base images to
digests; update the pin and its comment together and keep workflow permissions
minimal.

## Releasing and image procedure

The Go server image is published to GHCR through
`.github/workflows/build-push.yml`. This is a maintainer action. An agent must
not create or push a release tag, trigger this workflow, or push directly to
`main` unless the user explicitly asks for that release. The workflow uses the
repository `GITHUB_TOKEN`; no personal registry credential belongs in this
repository.

### How the workflow works

- It is triggered only by **manual `workflow_dispatch`**. Pushing a git tag does
  not start it. It has one required input, `tags`: a comma-separated list of
  Docker tags (default `latest`), each matching `[A-Za-z0-9_.-]+`. The first
  non-empty tag becomes the `org.opencontainers.image.version` label, so put
  the release version first.
- It checks out the selected ref (dispatch from `main` for a normal release),
  builds one image for `linux/amd64` and `linux/arm64`, and pushes every
  requested tag to `ghcr.io/driftywinds/interim:<tag>`. There is no build or test
  inside this workflow beyond its tag validation and metadata; rely on CI for
  the commit first.
- It records OCI labels for title, description, repository URL/source,
  revision (the checked-out commit), version (first input tag), creation time,
  and AGPL-3.0-only license. It publishes provenance and an SBOM. The job has
  `contents: read` and `packages: write`; its `build-push` concurrency group does
  not cancel an in-progress run. It uses GitHub Actions build cache, not a
  registry cache tag.
- It does **not** create a GitHub Release or changelog, and it does not choose a
  semantic version for you. Version identity comes from the git tag; the app
  has no version file. The OpenAPI `info.version` is a separate API-document
  version and is not the app release version.

### Maintainer release runbook

1. **Prepare.** Start from `main` with a clean tree synced to `origin/main`.
   Confirm CI is green on the exact commit to release. Decide the next SemVer
   tag (existing tags are `vMAJOR.MINOR.PATCH`, e.g. `v0.5.0`; annotated tags are
   the convention). Do not reuse a version that exists locally or remotely.
   Update any changelog/release notes the maintainer keeps for that release;
   docs must already describe the released behavior.
2. **Tag the exact commit.** On that commit, create an annotated tag and push
   only the tag:

   ```sh
   git tag -a vX.Y.Z -m "vX.Y.Z"
   git push origin vX.Y.Z
   ```

   Never move, delete, or force-push a published tag. If a release is wrong,
   fix forward with the next patch version.
3. **Dispatch the image build from `main` immediately.** In GitHub Actions,
   choose **Build and Push interim to GHCR** → **Run workflow**, keep the ref on
   `main`, and enter a comma-separated tag list with the release tag first.
   Include `latest` only for the newest stable release:
   `vX.Y.Z,latest`. With `gh` configured, the equivalent is:

   ```sh
   gh workflow run build-push.yml --ref main -f tags=vX.Y.Z,latest
   ```

   The workflow builds the tip of the selected ref, not the tag named in the
   input. Confirm the run's `head_sha` equals
   `git rev-parse vX.Y.Z^{commit}` before treating it as this release. If
   `main` moved, stop and let the maintainer decide how to rebuild from the
   intended commit; do not present a mismatched run as the release.
4. **Verify.** Wait for the workflow to succeed and inspect its summary for the
   tags, commit, built platforms, and digest. Confirm the GHCR tags resolve to
   the expected digest and that the revision/version labels match the tag.
   With Docker/Buildx, `docker buildx imagetools inspect
   ghcr.io/driftywinds/interim:vX.Y.Z` is a useful read-only check.
5. **Report.** Record the release tag, exact commit SHA, GHCR tags, digests,
   and workflow-run URL. If anything fails or the commit is wrong, say so and
   stop; do not claim the image was released.

Only the hand-created git tag and the manual workflow run publish a release;
there is no tag-triggered automation here. Do not substitute a local image
push, another registry, or a modified tag list for this workflow without an
explicit request. Roll forward with a new patch release after a bad release.
Production deployments should pin the published image by digest; tags such as
`latest` are mutable.

The Worker is deployed separately with its own wrangler configuration and
Cloudflare credentials following `worker/README.md`; it is not built or pushed
by the Go image workflow. A Worker deployment or secret rotation is also a
maintainer action and requires explicit authorization.

## Keeping this guide current

This file is part of the repository's operating contract. When a change alters
the CI commands, required checks, branch/PR process, docs repositories or build,
deployment/release workflow, supported toolchain, or security rules, update
`AGENTS.md` in the same change. Prefer linking to the authoritative workflow,
README, or source file over duplicating a long list that can drift. Remove rules
that no longer describe how the repository works rather than layering new ones
on top.
