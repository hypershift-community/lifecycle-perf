# ARO HCP infrastructure

Bicep templates that stand up a dedicated ARO HCP cluster plus its backup
storage, so the lifecycle performance dashboard can be exercised against a
cluster nobody else tears down mid-run.

The templates are adapted from ARO-HCP's `demo/bicep/` and use the GA
`Microsoft.RedHatOpenShift/hcpOpenShiftClusters@2026-10-01` API:

| File | Creates |
| --- | --- |
| `customer-infra.bicep` | Customer VNet, worker subnet, delegated VNet-integration subnet, NSG, Key Vault and etcd encryption key. The Key Vault gets a private endpoint unless `privateKeyVault=false`. |
| `cluster.bicep` | The 13 user-assigned identities, the Azure RBAC role assignments each ARO HCP operator needs on the customer network, and the cluster itself. |
| `nodepool.bicep` | A machine pool attached to the cluster. |
| `backup-storage.bicep` | Private `StorageV2` account and blob container for cluster backups (Velero/OADP). |
| `external-auth.bicep` | Optional Microsoft Entra ID external auth for an existing cluster: the `hcpOpenShiftClusters/externalAuths@2026-10-01` sub-resource plus claim mappings (see below). |
| `deploy-infra.sh` | Wires the templates together into one idempotent deploy. |
| `setup-entra-auth.sh` | Optional post-cluster wiring for Entra ID external auth (see below). |

Nothing here is committed with a subscription or tenant ID: every value comes
from the environment, the flags, or the deployment context.

## Prerequisites

- `az` CLI, logged in (`az login`) to the subscription that will host the cluster.
- The `aro` CLI extension: `az extension add --name aro`.
- `Microsoft.RedHatOpenShift` registered on the subscription, with
  `hcpOpenShiftClusters` available in your region. `deploy-infra.sh` checks both
  and fails early with the list of supported regions.
- Permission to create resource groups, managed identities, role assignments,
  Key Vaults, storage accounts and ARO HCP clusters. Creating role assignments
  needs `Owner` or `User Access Administrator` at subscription scope.
- Capacity for the requested VM size in the region (ARO HCP quota is managed by
  the platform team), and the versions you pass must be available:
  `az aro hcp get-versions --location uksouth --control-plane` and
  `--node-pools`.
- Bicep CLI >= 0.45 (`az bicep version`). Bicep's bundled type index does not
  ship the 2026-10-01 ARO HCP types yet, so `az bicep build` reports
  `BCP081` warnings for the `Microsoft.RedHatOpenShift` resources. Those are
  expected and the templates still build with exit code 0.

## Defaults

Every setting can be set as an environment variable or as a flag; flags win.

| Variable | Flag | Default |
| --- | --- | --- |
| `LOCATION` | `--location` | `uksouth` |
| `CLUSTER_NAME` | `--cluster-name` | `hcp-lifecycle-perf` |
| `CUSTOMER_RG_NAME` | `--customer-rg` | `<cluster>-rg` |
| `MANAGED_RG_NAME` | `--managed-rg` | `<cluster>-managed-rg` |
| `BACKUPS_RG_NAME` | `--backups-rg` | `<cluster>-backups-rg` |
| `CLUSTER_VERSION` | `--cluster-version` | `5.0` |
| `NODEPOOL_VERSION` | `--nodepool-version` | `5.0.4` |
| `NODEPOOL_NAME` | `--nodepool-name` | `workers` |
| `NODEPOOL_VM_SIZE` | `--nodepool-vm-size` | `Standard_D4s_v5` |
| `NODEPOOL_REPLICAS` | `--nodepool-replicas` | `2` |
| `PRIVATE_KEYVAULT` | `--private-keyvault` | `true` |
| `AZURE_SUBSCRIPTION` | `--subscription` | current `az` subscription |

Both resource groups the script owns are tagged `purpose=lifecycle-perf`, as
are the cluster and its identities.

## Deploying

Validate first; `--what-if` creates nothing:

```bash
deploy/infra/deploy-infra.sh --what-if
```

Until `customer-infra` has been deployed once, the network and Key Vault the
other templates reference do not exist, so `--what-if` only previews the
customer resources and the backup storage account (it prints why it skips the
rest). Deploy for real:

```bash
deploy/infra/deploy-infra.sh
```

Override anything you need:

```bash
CLUSTER_NAME=hcp-perf CLUSTER_VERSION=5.0 NODEPOOL_VERSION=5.0.4 \
  deploy/infra/deploy-infra.sh --location uksouth --nodepool-replicas 3
```

The script is idempotent: it ensures the resource groups, then runs named
deployments (`<cluster>-customer-infra`, `<cluster>-cluster`,
`<cluster>-nodepool`, `<cluster>-backup-storage`), so re-running picks up
template changes.

Cluster creation is asynchronous. The deployment returns once the platform has
accepted the request; provisioning itself takes tens of minutes. If the node
pool deployment fails because the cluster is still provisioning, re-run the
script once the cluster reports `Succeeded`.

## Requesting credentials

```bash
az aro hcp cluster wait -g hcp-lifecycle-perf-rg -n hcp-lifecycle-perf --created

# Cluster admin kubeconfig printed to stdout.
az aro hcp cluster request-credential -g hcp-lifecycle-perf-rg \
  -n hcp-lifecycle-perf --admin -f -

# ...or written into an existing kubeconfig (drop --admin for a cluster user).
az aro hcp cluster request-credential -g hcp-lifecycle-perf-rg \
  -n hcp-lifecycle-perf --admin -f ~/.kube/config --overwrite-existing
```

Credentials are temporary; revoke them with
`az aro hcp cluster revoke-credential` when you are done.

## Microsoft Entra ID external auth (optional)

`external-auth.bicep` plus `setup-entra-auth.sh` put Microsoft Entra ID in
front of an existing cluster, so users sign in with their Entra identity
instead of a local `kubeadmin`/`htpasswd` account. Both are optional: skip them
and the cluster keeps its default authentication.

The templates use the GA `Microsoft.RedHatOpenShift/hcpOpenShiftClusters/externalAuths@2026-10-01`
API, the same version the other templates target. External auth is opt-in: a
plain `deploy-infra.sh` run leaves the cluster's authentication untouched, so
the pieces below are applied as a separate deployment once the cluster exists.

Division of labour:

- `external-auth.bicep` only wires an **existing** Entra App Registration into
  the cluster. It creates the `externalAuths` sub-resource that points the
  cluster at the tenant's v2.0 OIDC issuer
  (`https://login.microsoftonline.com/<tenant-id>/v2.0`) with the App
  Registration's client ID as the audience, and declares two clients: the
  Console as `Confidential` and the CLI as `Public`.
- `setup-entra-auth.sh` creates and owns that App Registration - its redirect
  URIs, optional claims and Console client secret - and runs the Bicep
  deployment with the resulting `clientId`.

Parameters (`external-auth.bicep`):

| Parameter | Default | Purpose |
| --- | --- | --- |
| `clusterName` | required | The existing ARO HCP cluster to attach external auth to |
| `clientId` | required | Application (client) ID of the Entra App Registration |
| `externalAuthName` | `entra` | Name of the external auth configuration on the cluster |
| `tenantId` | current subscription tenant | Entra tenant whose OIDC issuer is trusted |
| `usernameClaim` | `oid` | ID token claim mapped to the OpenShift username |
| `usernamePrefix` | `entra:` | Prefix prepended to the mapped username |
| `groupsClaim` | `groups` | ID token claim mapped to the OpenShift groups |
| `groupsPrefix` | `entra:` | Prefix prepended to each mapped group |

Mapping the object ID (`oid`) rather than email keeps identities stable across
renames, and the `entra:` prefix keeps Entra-backed users and groups from
colliding with local ones.

The template outputs `externalAuthId`, `issuerUrl` and `consoleSecretName`
(`entra-console-openshift-console` with the default name). Because ARO HCP does
not sync the Console's OAuth secret from the management plane,
`setup-entra-auth.sh` creates `secret/<consoleSecretName>` (key `clientSecret`)
in `openshift-config` on the hosted cluster and upserts
`ClusterRoleBinding/entra-<cluster>-admin` (`cluster-admin`). Secrets are never
committed: no client secret appears in the template or in this repository.

Run it once the cluster is `Succeeded` and you have an admin kubeconfig:

```bash
deploy/infra/setup-entra-auth.sh --what-if --kubeconfig /path/to/kubeconfig
deploy/infra/setup-entra-auth.sh --kubeconfig /path/to/kubeconfig
```

Pass `--admin-group-oid <entra-group-id>` (repeatable or comma-separated) to
grant `cluster-admin` to Entra group(s) in addition to the signed-in user.

Once configured, log in with the `oc` OIDC exec plugin (`setup-entra-auth.sh`
prints the exact command with your tenant and client IDs):

```bash
oc login https://api.<cluster-domain>:443 \
  --exec-plugin=oc-oidc \
  --issuer-url=https://login.microsoftonline.com/<tenant-id>/v2.0 \
  --client-id=<client-id> \
  --callback-port=8080 \
  --extra-scopes=openid,profile,email
```

As always, every value (`<cluster>`, `<tenant-id>`, `<client-id>`, the API
domain) comes from your `az` context and the deployment outputs.

## Backup storage

`backup-storage.bicep` creates a `Standard_LRS` account with public blob access
disabled and TLS 1.2 minimum, plus a private `velero` container. The account
name is derived from the resource group ID (`hcpperf<14 chars>`), so it is
unique per deployment; the script prints it at the end. Point
`deploy/oadp/` at it once the OADP bucket credentials are in place.

## Resource group pruner

Some Azure subscriptions run a resource group pruner that deletes anything it
does not recognize, which would take the cluster down mid-measurement. A
deployment creates **three** resource groups, and a pruner exclusion request
must name all three:

| Variable | Default | Contents |
| --- | --- | --- |
| `CUSTOMER_RG_NAME` | `<cluster>-rg` | The cluster and its customer VNet, subnets, NSG and Key Vault |
| `MANAGED_RG_NAME` | `<cluster>-managed-rg` | Platform-managed cluster resources, including the control plane |
| `BACKUPS_RG_NAME` | `<cluster>-backups-rg` | The backup Storage Account and `velero` container |

Before leaving a cluster running, confirm with the subscription owner whether a
pruner is active, and if so file an exclusion for all three groups listed above.

Every resource group the script *creates* carries `purpose=lifecycle-perf`; use
that tag to identify them. For the internal HyperShift Azure dev subscription
the janitor honours an `openshift_expiryDate` tag instead, so add it to the two
groups the script owns when applicable:

```bash
EXPIRY_DATE=2027-01-09
for rg in hcp-lifecycle-perf-rg hcp-lifecycle-perf-backups-rg; do
  az group update --name "$rg" --set tags.openshift_expiryDate="$EXPIRY_DATE"
done
```

`MANAGED_RG_NAME` is created and owned by the platform: include it in the
pruner exclusion request, but **do not** tag it yourself - the platform manages
that group's tags, and writing to them can be rejected or overwritten.
