# Self-Hosted Actions Runner (`arc-lifecycle-perf`)

The CI workflow [`.github/workflows/ci.yml`](../../.github/workflows/ci.yml) targets
**`arc-runner-set`** on the shared ARM64 ARC cluster, not GitHub-hosted runners.
Workflow permissions remain read-only.

The existing pool is registered only to `openshift/hypershift`. Sharing that
cluster does not authorize another repository, especially one in the separate
`hypershift-community` organization. This repository needs its own GitHub
registration and RunnerScaleSet on the shared controller, isolated in its own
namespace so that the `arc-runners` and `arc-test-results` policies do not apply.

**Live GitHub App, secret, namespace, and Helm changes require separate operator
approval.** The commands below are an onboarding procedure, not actions taken by
CI. Adding these files does not provision a runner or grant access.

Values live in [`values.yaml`](values.yaml) and follow the
[shared HyperShift runner configuration](https://github.com/openshift/hypershift/tree/main/hack/github-actions-runner).
The image is pinned by digest rather than a mutable tag. Before live deployment,
confirm that digest, image-pull access, admission/SCC behavior, and
namespace/network isolation.

## Read-Only Preflight

Use an explicitly approved runner-cluster kubeconfig, not an unrelated current
context. Keep credentials out of the repository and command output.

```sh
export KUBECONFIG=/path/to/approved-runner-kubeconfig
helm list --all-namespaces
oc get autoscalingrunnersets.actions.github.com -A \
  -o 'custom-columns=NAMESPACE:.metadata.namespace,NAME:.metadata.name,GITHUB:.spec.githubConfigUrl'
```

Confirm the controller watches the new namespace and that the proposed release
does not conflict with existing resources. The controller service account is
`arc-systems/arc-gha-rs-controller`; the values name it explicitly so rendering
does not depend on cluster discovery.

## GitHub App Prerequisite

An administrator must grant the existing `hypershift-community` ARC GitHub App
access to `hypershift-community/lifecycle-perf`. Repository-scoped registration
requires the App installation to include this repository.

The App secret is reused: the installation credential lives in `arc-lifecycle-perf`
as Secret `github-app` (keys `github_app_id`, `github_app_installation_id`,
`github_app_private_key`) and `values.yaml` references it by name only. Obtain the
existing installation credential through the approved credential-management
process and never commit, print, or echo the private key or access token. If the
credential is already in the cluster, verify it serves this repository's
installation and obtain explicit approval before reusing it. Leave any existing
Secret in other namespaces unchanged.

Review fork changes to `go.mod`, `go.sum`, new or replaced dependency source,
Makefiles, workflows, and Go code before approving a run. Tests can execute
dependency initialization code without changes to the test files. Retain
fork-contributor workflow approval and review public-PR isolation before
enabling execution on a self-hosted pool.

## Apply Isolation Before Installing

The namespace and its [network policies](networkpolicies.yaml) must exist
**before** the Helm release starts any job pod. Apply them first, after separate
policy approval:

```sh
oc create namespace arc-lifecycle-perf
oc -n arc-lifecycle-perf create secret generic github-app \
  --from-literal=github_app_id="$APP_ID" \
  --from-literal=github_app_installation_id="$INSTALLATION_ID" \
  --from-file=github_app_private_key="$APP_KEY_FILE"
oc create -f deploy/github-actions-runner/networkpolicies.yaml
```

`APP_ID`, `INSTALLATION_ID`, and `APP_KEY_FILE` must already refer to approved
credentials; the private-key file stays outside this repository. Inspect existing
resources rather than overwriting them.

The policies default-deny Pod ingress/egress in `arc-lifecycle-perf`. Only
labeled runner pods (`app.kubernetes.io/component=runner`) receive cluster-DNS
and public IPv4 HTTPS egress allowances. Private, link-local, shared, and
reserved destination ranges are excluded from the HTTPS rule. Controller and
listener traffic in `arc-systems` is outside this scope. This is not a
GitHub-only domain allowlist or a complete sandbox: public HTTPS remains broad,
node/loopback exceptions apply, and policies are additive.

## Render and Install

Review the rendered manifest locally first; this renders without cluster access:

```sh
helm template arc-lifecycle-perf \
  oci://ghcr.io/actions/actions-runner-controller-charts/gha-runner-scale-set \
  --version 0.14.2 --namespace arc-lifecycle-perf --kubeconfig /dev/null \
  -f deploy/github-actions-runner/values.yaml >/dev/null
```

After reviewing the result and obtaining deployment approval:

```sh
helm install arc-lifecycle-perf \
  oci://ghcr.io/actions/actions-runner-controller-charts/gha-runner-scale-set \
  --version 0.14.2 --namespace arc-lifecycle-perf \
  -f deploy/github-actions-runner/values.yaml \
  --skip-crds --wait --timeout 5m
```

Use the approved cluster kubeconfig for installation. Leave the existing `arc`
and other repositories' releases unchanged.

## Verification

1. Confirm the scale set and its listener registered against this repository:

   ```sh
   kubectl -n arc-lifecycle-perf get autoscalingrunnersets.actions.github.com
   kubectl -n arc-lifecycle-perf get pods -l app.kubernetes.io/component=runner
   ```

   Inspect the listener pod logs for a successful registration and scale-set
   match. With `minRunners: 0`, an idle repository shows no individual runners;
   inspect scale-set/listener state and an actual queued job rather than runner
   count alone.

2. Trigger a run and confirm it dispatches to `arc-runner-set`:

   ```sh
   gh workflow run ci.yml --repo hypershift-community/lifecycle-perf --ref main
   ```

3. Confirm the job runs on the ARM64 pool and completes. Re-run an existing
   workflow run to verify reuse of the registered runner:

   ```sh
   gh run rerun <RUN_ID> --repo hypershift-community/lifecycle-perf
   ```

4. With the approved image, confirm the toolchain (Node 24 support for
   `actions/checkout`, the `go.mod` version, and the native compiler needed by
   `go test -race`) is present. A local cross-build alone does not establish
   runner readiness.

Only after onboarding and a successful workflow run should `verify` be made a
required check on `main`.
