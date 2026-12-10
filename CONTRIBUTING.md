# Contributing

Thanks for contributing to `lifecycle-perf`. `main` is protected, so every change
lands through a pull request.

## Branch and PR flow

1. Fork the repository (or create a branch in it if you have write access) and
   branch off `main`:
   ```bash
   git switch -c fix/postgres-probe main
   ```
2. Make a focused change, commit with a sign-off, and push your branch.
3. Open a pull request against `main` and fill in the template checklist.
4. Wait for CI (`Vet, test, build`) and at least one review before merge.
   Squash-merge keeps history readable.

Never push directly to `main` and never force-push shared branches.

## Developer Certificate of Origin

Every commit must be signed off under the [DCO](https://developercertificate.org/):

```bash
git commit -s -m "deploy: pin postgres image digest"
```

This appends `Signed-off-by: Your Name <you@example.com>` to the commit message.
Sign-off certifies you have the right to submit the code under the project's
[Apache-2.0 license](LICENSE).

## Verify locally

Run these before you open or update a PR; CI runs the same gates:

```bash
gofmt -l ./cmd ./internal           # must print nothing
go vet ./...
golangci-lint run ./...
go test -race -count=1 ./...
oc kustomize deploy/openshift >/dev/null   # when deploy/ manifests change
oc kustomize deploy/oadp >/dev/null        # when deploy/oadp/ changes
```

Install `golangci-lint` v2.7.0 (see [installation docs](https://golangci-lint.run/docs/welcome/install/))
to match CI.

## Zero-secrets rule

This repository is public. Do not commit:

- secrets, tokens, passwords, or API keys (including Slack webhook URLs)
- kubeconfigs, database dumps, `.env` files
- cluster FQDNs, Azure tenant/subscription/client IDs, or account numbers

Use placeholders in docs (`<cluster-fqdn>`, `<subscription-id>`) and provision
real values through a secret manager or `oc create secret` at deploy time.

Do not mutate live clusters as part of a PR; describe the change instead.

## CI and builds

- **GitHub Actions** (`.github/workflows/ci.yml`) runs on a self-hosted
  `arc-runner-set` with `contents: read`: format check, lint, vet, race tests,
  build, shell syntax check, and YAML validation.
- **Konflux** builds the container image on merge to `main`
  (`.tekton/` Pipelines as Code) and pushes it to
  `quay.io/redhat-user-workloads/crt-redhat-acm-tenant/hypershift-lifecycle-perf`.
  Cluster `ImageStream` import rolls the deployment forward.

Pipelines as Code PRs get the Konflux `pull-request` pipeline; expect both the
GitHub Action and Konflux checks before merge.

## Reporting security issues

Do not open a public issue for a vulnerability. See [SECURITY.md](SECURITY.md).
