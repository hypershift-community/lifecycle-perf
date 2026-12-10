## Summary

<!-- What changed and why. Link issues: Fixes #123 -->

## Testing

<!-- Commands run and their result, e.g. `go test -race -count=1 ./...` -->

## Security / hygiene checklist

- [ ] No secrets, webhook URLs, cluster FQDNs, Azure IDs, dumps, or `.env` files
- [ ] `gofmt -l ./cmd ./internal` prints nothing; `go vet` and `golangci-lint` pass
- [ ] `go test -race -count=1 ./...` passes
- [ ] `oc kustomize` validated for any `deploy/` manifests changed
- [ ] Commits signed off (`git commit -s`)
