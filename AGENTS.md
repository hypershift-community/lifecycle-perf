# Agent Instructions

Guidance for AI coding agents working in this repository.

## Branch and PR workflow

`main` is protected. Never push directly to it.

- Create a feature branch off `main` (e.g. `fix/postgres-probe`, `docs/contributing`).
- Open a pull request against `main`; every change lands through review and CI.
- Sign off every commit with the Developer Certificate of Origin: `git commit -s`.
- Do not merge your own PR unless the user explicitly asks you to.
- Never force-push or rewrite public history on `main`.

## Verification before proposing a change

Run all of the following and keep them green:

```bash
gofmt -l ./cmd ./internal          # must print nothing
go vet ./...
golangci-lint run ./...
go test -race -count=1 ./...
oc kustomize deploy/openshift >/dev/null   # when deploy/ manifests change
```

Report the commands you ran and their result. If a gate cannot run locally,
say so instead of claiming it passed.

## Secrets and cluster safety

- Never commit secrets, tokens, webhook URLs, cluster FQDNs, tenant/subscription
  IDs, Azure client IDs, kubeconfigs, dumps, or `.env` files. This repository is
  public; treat every committed value as public forever.
- Do not mutate live clusters (apply/delete resources, change secrets, scale
  workloads) without explicit, specific approval from the user for that action.
- Prefer read-only commands (`oc get`, `oc describe`, `oc kustomize`) when
  inspecting state.

## Local issue tracking (beads)

This project uses **bd** (beads) for local issue tracking.

```bash
bd ready                             # Find available work
bd show <id>                         # View issue details
bd update <id> --status in_progress  # Claim work
bd close <id>                        # Complete work
```

`.beads/` is local state and is gitignored: do not commit it, do not rely on a
`bd sync` step to publish work, and do not let it gate the PR workflow above.
Publish work by pushing a branch and opening a pull request, not by syncing
beads.

## Handing off

Leave the branch pushed and the PR open with a clear summary. Beads status is a
local convenience; the source of truth for whether work is "done" is the merged
PR.
