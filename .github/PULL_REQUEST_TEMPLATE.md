## Summary

## Testing

- [ ] `gofmt -l .` is empty
- [ ] `go test -count=1 ./...`
- [ ] `go vet ./...`
- [ ] `go build ./...`
- [ ] `cd worker && node --check src/index.js` and `npm test`, if the worker changed
- [ ] Unit tests added or updated for this major change (or explained why this
      change is docs-only / non-behavioral)
- [ ] Docs updated in this repo and in `interim-docs`, or noted that nothing
      user-visible changed

CI must be green on the PR head before merge. The required checks are `test`
and `worker`.

## Security notes

Describe any trust-boundary, auth, storage, or configuration impact. Do not
include credentials or private infrastructure details.
