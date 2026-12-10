#!/usr/bin/env bash
#
# Deploy the Azure infrastructure a dedicated ARO HCP cluster needs: the
# customer-owned network and Key Vault, the cluster itself, a machine pool,
# and a private blob container for cluster backups.
#
# Re-running is safe: resource groups are created idempotently, and the Bicep
# templates are declarative deployments named after the cluster.
#
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"

# Defaults; every one can be overridden by an environment variable of the same
# name or by the matching flag.
LOCATION="${LOCATION:-uksouth}"
CLUSTER_NAME="${CLUSTER_NAME:-hcp-lifecycle-perf}"
CUSTOMER_RG_NAME="${CUSTOMER_RG_NAME:-}"
MANAGED_RG_NAME="${MANAGED_RG_NAME:-}"
BACKUPS_RG_NAME="${BACKUPS_RG_NAME:-}"
CLUSTER_VERSION="${CLUSTER_VERSION:-5.0}"
NODEPOOL_VERSION="${NODEPOOL_VERSION:-5.0.4}"
NODEPOOL_NAME="${NODEPOOL_NAME:-workers}"
NODEPOOL_VM_SIZE="${NODEPOOL_VM_SIZE:-Standard_D4s_v5}"
NODEPOOL_REPLICAS="${NODEPOOL_REPLICAS:-2}"
PRIVATE_KEYVAULT="${PRIVATE_KEYVAULT:-true}"
SUBSCRIPTION="${AZURE_SUBSCRIPTION:-}"

WHAT_IF=false
SKIP_BACKUP_STORAGE=false

# Tags identifying resources this script owns.
TAGS_JSON='{"purpose":"lifecycle-perf"}'

usage() {
  cat <<'EOF'
usage: deploy-infra.sh [flags]

Deploy a dedicated ARO HCP cluster (customer network + Key Vault + cluster +
node pool) and its backup storage into the current Azure subscription.

Every setting can also be supplied as an environment variable of the same
name, e.g. CLUSTER_NAME=my-cluster deploy-infra.sh.

flags:
  --location <region>        Azure region (default: uksouth)
  --cluster-name <name>      ARO HCP cluster name (default: hcp-lifecycle-perf)
  --customer-rg <name>       resource group holding the cluster's customer
                             resources (default: <cluster>-rg)
  --managed-rg <name>        managed resource group the platform creates
                             (default: <cluster>-managed-rg)
  --backups-rg <name>        resource group holding the backup storage account
                             (default: <cluster>-backups-rg)
  --cluster-version <ver>    control plane version (default: 5.0)
  --nodepool-version <ver>   node pool version (default: 5.0.4)
  --nodepool-name <name>     node pool name (default: workers)
  --nodepool-vm-size <size>  worker VM size (default: Standard_D4s_v5)
  --nodepool-replicas <n>    number of workers (default: 2)
  --private-keyvault <bool>  reach the etcd Key Vault only over a private
                             endpoint (default: true)
  --subscription <id|name>   subscription to deploy into (default: current
                             az CLI subscription, or $AZURE_SUBSCRIPTION)
  --what-if                  validate the templates without creating anything
  --skip-backup-storage      do not deploy the backup storage account
  -h, --help                 show this help
EOF
}

die() {
  printf 'error: %s\n' "$*" >&2
  exit 1
}

log() {
  printf '==> %s\n' "$*" >&2
}

trap 'printf "error: deploy-infra failed (line %s)\n" "$LINENO" >&2' ERR

# Split --flag=value into --flag value so the parser only sees one form.
normalized=()
for arg in "$@"; do
  case "$arg" in
    --*=*) normalized+=("${arg%%=*}" "${arg#*=}") ;;
    *) normalized+=("$arg") ;;
  esac
done
set -- ${normalized[@]+"${normalized[@]}"}

need_value() {
  [[ -n "${2-}" ]] || die "$1 requires a value"
  printf '%s' "$2"
}

while (( $# > 0 )); do
  case "$1" in
    -h|--help)
      usage
      exit 0
      ;;
    --what-if)
      WHAT_IF=true
      shift
      ;;
    --skip-backup-storage)
      SKIP_BACKUP_STORAGE=true
      shift
      ;;
    --location) LOCATION="$(need_value "$1" "${2-}")"; shift 2 ;;
    --cluster-name) CLUSTER_NAME="$(need_value "$1" "${2-}")"; shift 2 ;;
    --customer-rg) CUSTOMER_RG_NAME="$(need_value "$1" "${2-}")"; shift 2 ;;
    --managed-rg) MANAGED_RG_NAME="$(need_value "$1" "${2-}")"; shift 2 ;;
    --backups-rg) BACKUPS_RG_NAME="$(need_value "$1" "${2-}")"; shift 2 ;;
    --cluster-version) CLUSTER_VERSION="$(need_value "$1" "${2-}")"; shift 2 ;;
    --nodepool-version) NODEPOOL_VERSION="$(need_value "$1" "${2-}")"; shift 2 ;;
    --nodepool-name) NODEPOOL_NAME="$(need_value "$1" "${2-}")"; shift 2 ;;
    --nodepool-vm-size) NODEPOOL_VM_SIZE="$(need_value "$1" "${2-}")"; shift 2 ;;
    --nodepool-replicas) NODEPOOL_REPLICAS="$(need_value "$1" "${2-}")"; shift 2 ;;
    --private-keyvault) PRIVATE_KEYVAULT="$(need_value "$1" "${2-}")"; shift 2 ;;
    --subscription) SUBSCRIPTION="$(need_value "$1" "${2-}")"; shift 2 ;;
    *) die "unknown flag: $1 (try --help)" ;;
  esac
done

# Defaults derived from the cluster name are resolved after flag parsing.
CUSTOMER_RG_NAME="${CUSTOMER_RG_NAME:-${CLUSTER_NAME}-rg}"
MANAGED_RG_NAME="${MANAGED_RG_NAME:-${CLUSTER_NAME}-managed-rg}"
BACKUPS_RG_NAME="${BACKUPS_RG_NAME:-${CLUSTER_NAME}-backups-rg}"

PRIVATE_KEYVAULT="$(printf '%s' "$PRIVATE_KEYVAULT" | tr '[:upper:]' '[:lower:]')"
case "$PRIVATE_KEYVAULT" in
  true|false) ;;
  *) die "--private-keyvault must be true or false" ;;
esac

[[ "$NODEPOOL_REPLICAS" =~ ^[0-9]+$ ]] || die "--nodepool-replicas must be a number"

DEPLOY_CUSTOMER_INFRA="${CLUSTER_NAME}-customer-infra"
DEPLOY_CLUSTER="${CLUSTER_NAME}-cluster"
DEPLOY_NODEPOOL="${CLUSTER_NAME}-nodepool"
DEPLOY_BACKUP_STORAGE="${CLUSTER_NAME}-backup-storage"

command -v az >/dev/null 2>&1 || die "az CLI not found"

# --- subscription and provider ------------------------------------------------

if [[ -n "$SUBSCRIPTION" ]]; then
  az account set --subscription "$SUBSCRIPTION"
fi

SUBSCRIPTION_ID="$(az account show --query id --output tsv)" \
  || die "not logged in to Azure; run 'az login'"
SUBSCRIPTION_NAME="$(az account show --query name --output tsv)"

log "subscription: ${SUBSCRIPTION_NAME} (${SUBSCRIPTION_ID})"

PROVIDER_STATE="$(az provider show --namespace Microsoft.RedHatOpenShift \
  --query registrationState --output tsv 2>/dev/null || true)"
[[ "$PROVIDER_STATE" == "Registered" ]] \
  || die "Microsoft.RedHatOpenShift is not registered on this subscription (state: ${PROVIDER_STATE:-unknown}); register it with 'az provider register --namespace Microsoft.RedHatOpenShift'"

normalize_region() {
  printf '%s' "$1" | tr -d '[:space:]' | tr '[:upper:]' '[:lower:]'
}

SUPPORTED_REGIONS="$(az provider show --namespace Microsoft.RedHatOpenShift \
  --query "resourceTypes[?resourceType=='HCPOpenShiftClusters'].locations[]" --output tsv)"

# Provider locations are display names ("UK South"); compare normalized.
region_is_supported() {
  local wanted="$1" region
  while IFS= read -r region; do
    [[ -n "$region" ]] || continue
    [[ "$(normalize_region "$region")" == "$wanted" ]] && return 0
  done <<< "$SUPPORTED_REGIONS"
  return 1
}

region_is_supported "$(normalize_region "$LOCATION")" \
  || die "Microsoft.RedHatOpenShift/hcpOpenShiftClusters is not available in '${LOCATION}'; supported regions: $(printf '%s' "$SUPPORTED_REGIONS" | tr '\n' ' ')"

# --- resource groups ----------------------------------------------------------

ensure_resource_group() {
  local name="$1"
  if [[ "$WHAT_IF" == true ]]; then
    if az group show --name "$name" >/dev/null 2>&1; then
      log "resource group ${name} exists"
    else
      log "would create resource group ${name}"
    fi
    return
  fi
  log "ensuring resource group ${name}"
  az group create \
    --name "$name" \
    --location "$LOCATION" \
    --tags purpose=lifecycle-perf \
    --output none
}

ensure_resource_group "$CUSTOMER_RG_NAME"
[[ "$SKIP_BACKUP_STORAGE" == true ]] || ensure_resource_group "$BACKUPS_RG_NAME"

# --- deployments --------------------------------------------------------------

deploy() {
  local resource_group="$1" deployment="$2" template="$3"
  shift 3
  local args=(
    --resource-group "$resource_group"
    --name "$deployment"
    --template-file "${SCRIPT_DIR}/${template}"
    --parameters "$@"
  )
  if [[ "$WHAT_IF" == true ]]; then
    log "what-if ${deployment}"
    az deployment group what-if "${args[@]}"
  else
    log "deploying ${deployment}"
    az deployment group create "${args[@]}" --output none
  fi
}

deployment_exists() {
  az deployment group show --resource-group "$1" --name "$2" >/dev/null 2>&1
}

# Read a Bicep output from the most recent deployment of a template.
deployment_output() {
  local resource_group="$1" deployment="$2" output="$3"
  az deployment group show \
    --resource-group "$resource_group" \
    --name "$deployment" \
    --query "properties.outputs.${output}.value" \
    --output tsv
}

deploy "$CUSTOMER_RG_NAME" "$DEPLOY_CUSTOMER_INFRA" customer-infra.bicep \
  namePrefix="$CLUSTER_NAME" \
  privateKeyVault="$PRIVATE_KEYVAULT" \
  tags="$TAGS_JSON"

NETWORK_OUTPUTS_READY=false
if deployment_exists "$CUSTOMER_RG_NAME" "$DEPLOY_CUSTOMER_INFRA"; then
  NETWORK_OUTPUTS_READY=true
  NSG_NAME="$(deployment_output "$CUSTOMER_RG_NAME" "$DEPLOY_CUSTOMER_INFRA" nsgName)"
  VNET_NAME="$(deployment_output "$CUSTOMER_RG_NAME" "$DEPLOY_CUSTOMER_INFRA" vnetName)"
  SUBNET_NAME="$(deployment_output "$CUSTOMER_RG_NAME" "$DEPLOY_CUSTOMER_INFRA" subnetName)"
  VNET_INTEGRATION_SUBNET_NAME="$(deployment_output "$CUSTOMER_RG_NAME" "$DEPLOY_CUSTOMER_INFRA" vnetIntegrationSubnetName)"
  KEY_VAULT_NAME="$(deployment_output "$CUSTOMER_RG_NAME" "$DEPLOY_CUSTOMER_INFRA" keyVaultName)"
  ETCD_ENCRYPTION_KEY_NAME="$(deployment_output "$CUSTOMER_RG_NAME" "$DEPLOY_CUSTOMER_INFRA" etcdEncryptionKeyName)"
fi

if [[ "$NETWORK_OUTPUTS_READY" == true ]]; then
  deploy "$CUSTOMER_RG_NAME" "$DEPLOY_CLUSTER" cluster.bicep \
    clusterName="$CLUSTER_NAME" \
    managedResourceGroupName="$MANAGED_RG_NAME" \
    vnetName="$VNET_NAME" \
    subnetName="$SUBNET_NAME" \
    vnetIntegrationSubnetName="$VNET_INTEGRATION_SUBNET_NAME" \
    nsgName="$NSG_NAME" \
    keyVaultName="$KEY_VAULT_NAME" \
    etcdEncryptionKeyName="$ETCD_ENCRYPTION_KEY_NAME" \
    privateKeyVault="$PRIVATE_KEYVAULT" \
    clusterVersion="$CLUSTER_VERSION" \
    tags="$TAGS_JSON"

  deploy "$CUSTOMER_RG_NAME" "$DEPLOY_NODEPOOL" nodepool.bicep \
    clusterName="$CLUSTER_NAME" \
    nodePoolName="$NODEPOOL_NAME" \
    vmSize="$NODEPOOL_VM_SIZE" \
    replicas="$NODEPOOL_REPLICAS" \
    nodePoolVersion="$NODEPOOL_VERSION" \
    tags="$TAGS_JSON"
else
  log "skipping cluster and node pool: '${DEPLOY_CUSTOMER_INFRA}' has not been deployed yet, so the network it provides does not exist. Run without --what-if first."
fi

STORAGE_ACCOUNT_NAME=""
STORAGE_CONTAINER_NAME=""
if [[ "$SKIP_BACKUP_STORAGE" == false ]]; then
  deploy "$BACKUPS_RG_NAME" "$DEPLOY_BACKUP_STORAGE" backup-storage.bicep \
    tags="$TAGS_JSON"

  if deployment_exists "$BACKUPS_RG_NAME" "$DEPLOY_BACKUP_STORAGE"; then
    STORAGE_ACCOUNT_NAME="$(deployment_output "$BACKUPS_RG_NAME" "$DEPLOY_BACKUP_STORAGE" storageAccountName)"
    STORAGE_CONTAINER_NAME="$(deployment_output "$BACKUPS_RG_NAME" "$DEPLOY_BACKUP_STORAGE" containerName)"
  fi
fi

# --- summary ------------------------------------------------------------------

if [[ "$WHAT_IF" == true ]]; then
  SUMMARY_VERB="Would deploy"
else
  SUMMARY_VERB="Deployed"
fi

CLUSTER_SUMMARY="${CLUSTER_NAME} (${CLUSTER_VERSION})"
NODEPOOL_SUMMARY="${NODEPOOL_NAME} (${NODEPOOL_REPLICAS}x ${NODEPOOL_VM_SIZE}, ${NODEPOOL_VERSION})"
if [[ "$NETWORK_OUTPUTS_READY" != true ]]; then
  CLUSTER_SUMMARY="skipped, run without --what-if first"
  NODEPOOL_SUMMARY="skipped, run without --what-if first"
fi

summary_line() {
  printf '  %-23s %s\n' "$1" "$2"
}

printf '\n%s:\n' "$SUMMARY_VERB"
summary_line cluster "$CLUSTER_SUMMARY"
summary_line region "$LOCATION"
summary_line "customer resource group" "$CUSTOMER_RG_NAME"
summary_line "managed resource group" "${MANAGED_RG_NAME} (created by the platform)"
summary_line "node pool" "$NODEPOOL_SUMMARY"

if [[ "$SKIP_BACKUP_STORAGE" == true ]]; then
  summary_line "backup storage" "skipped"
else
  summary_line "backup resource group" "$BACKUPS_RG_NAME"
  if [[ -n "$STORAGE_ACCOUNT_NAME" ]]; then
    summary_line "backup storage account" "$STORAGE_ACCOUNT_NAME"
    summary_line "backup container" "$STORAGE_CONTAINER_NAME"
  fi
fi

cat <<EOF

The cluster keeps provisioning asynchronously. Follow it with:

  az aro hcp cluster show -g ${CUSTOMER_RG_NAME} -n ${CLUSTER_NAME} \\
    --query "{state:properties.provisioningState,version:properties.version}"

Then request a kubeconfig (see README.md).
EOF
