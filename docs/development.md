# Development

Go 1.27 is used in the Docker image.

```sh
go test ./...
go vet ./...
npm --prefix web test
go run ./cmd/interim
```

The browser tests in `web/test/*.test.cjs` use Node.js 22+ with a simulated
DOM and local responses. They run in the CI worker job without a live bucket.

Every major change is delivered as a pull request with its own unit tests, and
CI must pass before the PR can merge. See [Contributing](../CONTRIBUTING.md)
for the pull-request rules.

The test suite uses an in-memory fake object store and covers setup token
enforcement, auth, upload-intent creation, staging-to-live copy-on-complete,
single-PUT completion, multipart part URLs/reporting/status/completion/abort,
exact part-size validation, oversized-provider-part rejection, abort-failure
retention, orphan multipart sweeping, endpoint rate limits, multipart janitor
cleanup, idempotent completion, direct upload verification, ownership,
per-client and global quota rejection, abort, janitor expiry, orphan sweeping,
expiry cleanup, admin deletion, restricted-upload enforcement, admin-generated
hashes, approval changes, trusted-proxy parsing, cookie naming, file checksum
calculation and lazy caching, and schema migrations. S3 integration, CORS,
CopyObject, multipart, and presigned PUT behaviour must be tested against your
provider.

Build the binary directly:

```sh
CGO_ENABLED=0 go build -trimpath -o bin/interim ./cmd/interim
```

Worker:

```sh
cd worker
npm ci
node --check src/index.js
npm test
```

For runtime settings, see [Configuration](configuration.md). For production
constraints, see [Deployment notes](deployment.md).
