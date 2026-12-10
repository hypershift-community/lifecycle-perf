# Security Policy

## Reporting a vulnerability

Please report security issues **privately**. Do not open a public issue or PR
describing an unfixed vulnerability.

- Preferred: open a private advisory at
  <https://github.com/hypershift-community/lifecycle-perf/security/advisories/new>.
- Alternatively, report through
  [Red Hat Product Security](https://access.redhat.com/security/team/contact/)
  if the issue affects a Red Hat product built from this repository.

Include the affected version or commit, a description, reproduction steps, and
any suggested remediation. We aim to acknowledge reports within five business
days.

## Scope

In scope:

- the `hcp-perf` server binary (`cmd/`, `internal/`)
- the container image and `Dockerfile`
- deployment manifests under `deploy/` and `.tekton/`
- CI workflows under `.github/`

Out of scope: vulnerabilities in third-party dependencies that are already
publicly disclosed and tracked upstream (report those upstream), and issues in
clusters you operate but do not configure from this repository.

## Data exposure notes

The dashboard serves **public CI metadata** scraped from OpenShift prowjobs:
job names, build IDs, durations, and run results. It is not intended to store
credentials or customer data.

Operationally:

- Database credentials come from `secret/postgres-credentials`, provisioned by
  the deploy script or an external secret manager. Never commit them.
- Never commit Slack webhook URLs, cluster FQDNs, kubeconfigs, dumps, or Azure
  subscription/tenant/client IDs.
- Treat every committed value as permanently public.
