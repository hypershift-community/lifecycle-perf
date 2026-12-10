#!/usr/bin/env bash
#
# Set up Microsoft Entra ID external authentication for an existing ARO HCP
# cluster: the App Registration the console and CLI sign in through, the
# cluster's externalAuth resource, the console OAuth client secret, and a
# cluster-admin ClusterRoleBinding for the operator.
#
# No tenant, subscription, object or client ID is hardcoded: they come from
# flags, environment variables, or the current az CLI login. The client secret
# is the only secret involved; it is held in a shell variable and written
# straight into the cluster's secret store, and is never printed.
#
# Re-running is safe: the App Registration is looked up by display name, its
# redirect URIs and token claims are only patched when they are missing, the
# Bicep deployment is named after the cluster, and the console secret and
# ClusterRoleBinding are applied instead of created.

set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"

API_VERSION="2026-10-01"

# Defaults; every one can be overridden by an environment variable of the same
# name or by the matching flag.
CLUSTER_NAME="${CLUSTER_NAME:-hcp-lifecycle-perf}"
CUSTOMER_RG_NAME="${CUSTOMER_RG_NAME:-}"
EXTERNAL_AUTH_NAME="${EXTERNAL_AUTH_NAME:-entra}"
ENTRA_APP_NAME="${ENTRA_APP_NAME:-}"
KUBECONFIG_PATH="${KUBECONFIG:-}"
ADMIN_OID="${ADMIN_OID:-}"
SUBSCRIPTION="${AZURE_SUBSCRIPTION:-}"

WHAT_IF=false
ADMIN_GROUPS=()

usage() {
  cat <<'EOF'
usage: setup-entra-auth.sh [flags]

Set up Microsoft Entra ID external authentication on an existing ARO HCP
cluster: an Entra App Registration with the console redirect URIs, a public
client for the CLI, v2.0 tokens, and email and groups claims; the cluster's
externalAuth resource; the console OAuth client secret; and a cluster-admin
ClusterRoleBinding for the operator.

Every setting can also be supplied as an environment variable of the same
name, e.g. CLUSTER_NAME=my-cluster setup-entra-auth.sh.

flags:
  --cluster-name <name>       ARO HCP cluster name (default: hcp-lifecycle-perf)
  --customer-rg <name>        resource group holding the cluster's customer
                              resources (default: <cluster>-rg)
  --external-auth-name <name> name of the externalAuth resource on the cluster
                              (default: entra)
  --app-name <name>           display name of the Entra App Registration
                              (default: <cluster>-oidc)
  --kubeconfig <path>         kubeconfig of the hosted cluster (default:
                              $KUBECONFIG)
  --admin-oid <object-id>     Entra object ID granted cluster-admin (default:
                              the signed-in user)
  --admin-group-oid <id>      Entra group object ID granted cluster-admin as
                              Group entra:<id>; repeat the flag or
                              comma-separate several IDs
  --subscription <id|name>    subscription holding the cluster (default: the
                              current az CLI subscription, or
                              $AZURE_SUBSCRIPTION)
  --what-if                   show what would change without mutating anything
  -h, --help                  show this help
EOF
}

die() {
  printf 'error: %s\n' "$*" >&2
  exit 1
}

log() {
  printf '==> %s\n' "$*" >&2
}

trap 'printf "error: setup-entra-auth failed (line %s)\n" "$LINENO" >&2' ERR

add_admin_groups() {
  local raw="$1" group
  while IFS= read -r group; do
    [[ -n "$group" ]] || continue
    ADMIN_GROUPS+=("$group")
  done < <(printf '%s\n' "$raw" | tr ',' '\n')
}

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
    --cluster-name) CLUSTER_NAME="$(need_value "$1" "${2-}")"; shift 2 ;;
    --customer-rg) CUSTOMER_RG_NAME="$(need_value "$1" "${2-}")"; shift 2 ;;
    --external-auth-name) EXTERNAL_AUTH_NAME="$(need_value "$1" "${2-}")"; shift 2 ;;
    --app-name) ENTRA_APP_NAME="$(need_value "$1" "${2-}")"; shift 2 ;;
    --kubeconfig) KUBECONFIG_PATH="$(need_value "$1" "${2-}")"; shift 2 ;;
    --admin-oid) ADMIN_OID="$(need_value "$1" "${2-}")"; shift 2 ;;
    --admin-group-oid)
      group_value="$(need_value "$1" "${2-}")"
      add_admin_groups "$group_value"
      shift 2
      ;;
    --subscription) SUBSCRIPTION="$(need_value "$1" "${2-}")"; shift 2 ;;
    *) die "unknown flag: $1 (try --help)" ;;
  esac
done

# Defaults derived from the cluster name are resolved after flag parsing.
CUSTOMER_RG_NAME="${CUSTOMER_RG_NAME:-${CLUSTER_NAME}-rg}"
ENTRA_APP_NAME="${ENTRA_APP_NAME:-${CLUSTER_NAME}-oidc}"

DEPLOYMENT_NAME="${CLUSTER_NAME}-external-auth"
SECRET_NAME="${EXTERNAL_AUTH_NAME}-console-openshift-console"
CRB_NAME="entra-${CLUSTER_NAME}-admin"

# --- prerequisites ------------------------------------------------------------

command -v az >/dev/null 2>&1 || die "az CLI not found"
command -v oc >/dev/null 2>&1 || die "oc CLI not found"
command -v jq >/dev/null 2>&1 || die "jq not found"

if [[ -z "$KUBECONFIG_PATH" ]]; then
  [[ "$WHAT_IF" == true ]] || die "no kubeconfig given; pass --kubeconfig <path> or set KUBECONFIG"
else
  [[ -r "$KUBECONFIG_PATH" ]] || die "kubeconfig '${KUBECONFIG_PATH}' is not readable"
  export KUBECONFIG="$KUBECONFIG_PATH"
fi

# --- subscription and tenant --------------------------------------------------

if [[ -n "$SUBSCRIPTION" ]]; then
  az account set --subscription "$SUBSCRIPTION"
fi

TENANT_ID="$(az account show --query tenantId --output tsv)" \
  || die "not logged in to Azure; run 'az login'"
SUBSCRIPTION_ID="$(az account show --query id --output tsv)" \
  || die "not logged in to Azure; run 'az login'"

log "subscription: ${SUBSCRIPTION_ID}, tenant: ${TENANT_ID}"

# --- cluster console URL ------------------------------------------------------

CONSOLE_URL="$(az aro hcp cluster show \
  --resource-group "$CUSTOMER_RG_NAME" \
  --name "$CLUSTER_NAME" \
  --query properties.console.url \
  --output tsv 2>/dev/null || true)"

case "$CONSOLE_URL" in
  ""|None)
    die "cluster '${CLUSTER_NAME}' in '${CUSTOMER_RG_NAME}' has no console URL yet; wait for provisioning to finish, or check --cluster-name and --customer-rg"
    ;;
esac

CONSOLE_URL="${CONSOLE_URL%/}"
CALLBACK_URL="${CONSOLE_URL}/auth/callback"

log "console URL: ${CONSOLE_URL}"

# --- operator identity --------------------------------------------------------

if [[ "$WHAT_IF" != true && -z "$ADMIN_OID" ]]; then
  ADMIN_OID="$(az ad signed-in-user show --query id --output tsv 2>/dev/null)" \
    || die "could not resolve the signed-in user's Entra object ID; pass --admin-oid <object-id>"
  [[ -n "$ADMIN_OID" ]] \
    || die "the signed-in identity has no Entra user object ID; pass --admin-oid <object-id>"
  log "granting cluster-admin to the signed-in user ${ADMIN_OID}"
fi

# --- Entra App Registration ---------------------------------------------------

find_app_object_id() {
  az ad app list --display-name "$ENTRA_APP_NAME" --query '[0].id' --output tsv
}

APP_OBJECT_ID="$(find_app_object_id)" \
  || die "could not list Entra app registrations; run 'az login' and check the tenant"
APP_ID=""

if [[ -z "$APP_OBJECT_ID" ]]; then
  if [[ "$WHAT_IF" == true ]]; then
    log "would create Entra app registration ${ENTRA_APP_NAME}"
  else
    log "creating Entra app registration ${ENTRA_APP_NAME}"
    APP_OBJECT_ID="$(az ad app create \
      --display-name "$ENTRA_APP_NAME" \
      --sign-in-audience AzureADMyOrg \
      --is-fallback-public-client true \
      --query id --output tsv)" \
      || die "could not create Entra app registration ${ENTRA_APP_NAME}"
  fi
else
  log "found Entra app registration ${ENTRA_APP_NAME} (${APP_OBJECT_ID})"
fi

if [[ -n "$APP_OBJECT_ID" ]]; then
  APP_ID="$(az ad app show --id "$APP_OBJECT_ID" --query appId --output tsv)" \
    || die "could not read Entra app registration ${APP_OBJECT_ID}"
fi

app_needs_update() {
  local app_json="$1"
  printf '%s' "$app_json" | jq -r \
    --arg callback "$CALLBACK_URL" \
    --arg console "$CONSOLE_URL" '
      ((.web.redirectUris // []) | index($callback) == null)
      or ((.web.redirectUris // []) | index($console) == null)
      or ((.publicClient.redirectUris // []) | index("http://localhost") == null)
      or ((.api.requestedAccessTokenVersion // 1) != 2)
      or ((.optionalClaims.idToken // []) | map(.name) | index("email") == null)
      or ((.optionalClaims.idToken // []) | map(.name) | index("groups") == null)
    '
}

app_patch_payload() {
  local app_json="$1"
  printf '%s' "$app_json" | jq \
    --arg callback "$CALLBACK_URL" \
    --arg console "$CONSOLE_URL" '
      def uniq: reduce .[] as $item ([]; if index($item) == null then . + [$item] else . end);
      def without_nulls: with_entries(select(.value != null));
      def ensure_claim($name):
        if (map(.name) | index($name)) != null then .
        else . + [{ name: $name, essential: false, additionalProperties: [] }]
        end;
      {
        web: (((.web // {}) | without_nulls) + {
          redirectUris: (((.web.redirectUris // []) + [$callback, $console]) | uniq)
        }),
        publicClient: (((.publicClient // {}) | without_nulls) + {
          redirectUris: (((.publicClient.redirectUris // []) + ["http://localhost"]) | uniq)
        }),
        api: (((.api // {}) | without_nulls) + { requestedAccessTokenVersion: 2 }),
        optionalClaims: (((.optionalClaims // {}) | without_nulls) + {
          idToken: (((.optionalClaims.idToken // []) | ensure_claim("email")) | ensure_claim("groups"))
        })
      }
    '
}

ensure_app_configuration() {
  local app_json needs_update payload
  app_json="$(az ad app show --id "$APP_OBJECT_ID" --output json)" \
    || die "could not read Entra app registration ${APP_OBJECT_ID}"
  needs_update="$(app_needs_update "$app_json")" \
    || die "could not inspect the redirect URIs of ${ENTRA_APP_NAME}"
  if [[ "$needs_update" != "true" ]]; then
    log "redirect URIs and token claims on ${ENTRA_APP_NAME} are already up to date"
    return
  fi
  if [[ "$WHAT_IF" == true ]]; then
    log "would add redirect URIs and token claims to ${ENTRA_APP_NAME}"
    return
  fi
  payload="$(app_patch_payload "$app_json")" \
    || die "could not build the app registration patch payload"
  log "adding redirect URIs and token claims to ${ENTRA_APP_NAME}"
  az rest \
    --method PATCH \
    --uri "https://graph.microsoft.com/v1.0/applications/${APP_OBJECT_ID}" \
    --headers "Content-Type=application/json" \
    --body "$payload" \
    --output none \
    || die "could not update the redirect URIs of ${ENTRA_APP_NAME}; the signed-in user must own the app registration"
}

if [[ -n "$APP_OBJECT_ID" ]]; then
  ensure_app_configuration
fi

# --- console client secret ----------------------------------------------------

CLIENT_SECRET=""

if [[ "$WHAT_IF" == true ]]; then
  if [[ -n "$APP_OBJECT_ID" ]]; then
    log "would create a client secret on ${ENTRA_APP_NAME} (existing secrets are kept)"
  fi
else
  log "creating a client secret on ${ENTRA_APP_NAME} (existing secrets are kept)"
  CLIENT_SECRET="$(az ad app credential reset \
    --id "$APP_ID" \
    --append \
    --display-name "openshift-console" \
    --years 1 \
    --query password --output tsv)" \
    || die "could not create a client secret on ${ENTRA_APP_NAME}"
  [[ -n "$CLIENT_SECRET" ]] || die "az returned an empty client secret"
fi

# --- externalAuth on the cluster ---------------------------------------------

EXTERNAL_AUTH_URL="https://management.azure.com/subscriptions/${SUBSCRIPTION_ID}/resourceGroups/${CUSTOMER_RG_NAME}/providers/Microsoft.RedHatOpenShift/hcpOpenShiftClusters/${CLUSTER_NAME}/externalAuths/${EXTERNAL_AUTH_NAME}?api-version=${API_VERSION}"

deploy_external_auth() {
  local args=(
    --resource-group "$CUSTOMER_RG_NAME"
    --name "$DEPLOYMENT_NAME"
    --template-file "${SCRIPT_DIR}/external-auth.bicep"
    --parameters
    clusterName="$CLUSTER_NAME"
    externalAuthName="$EXTERNAL_AUTH_NAME"
    tenantId="$TENANT_ID"
    clientId="$APP_ID"
  )
  if [[ "$WHAT_IF" == true ]]; then
    log "what-if ${DEPLOYMENT_NAME}"
    az deployment group what-if "${args[@]}"
  else
    log "deploying ${DEPLOYMENT_NAME}"
    az deployment group create "${args[@]}" --output none
  fi
}

wait_for_external_auth() {
  local state="" waited=0 interval=15 timeout=600
  log "waiting for external auth ${EXTERNAL_AUTH_NAME} to be ready"
  while (( waited < timeout )); do
    state="$(az rest --method get --uri "$EXTERNAL_AUTH_URL" \
      --query properties.provisioningState --output tsv 2>/dev/null || true)"
    case "$state" in
      Succeeded)
        log "external auth ${EXTERNAL_AUTH_NAME} is ready"
        return 0
        ;;
      Failed|Canceled)
        die "external auth ${EXTERNAL_AUTH_NAME} ended in state '${state}'"
        ;;
    esac
    sleep "$interval"
    waited=$(( waited + interval ))
  done
  die "external auth ${EXTERNAL_AUTH_NAME} did not reach Succeeded within ${timeout}s (last state: ${state:-unknown})"
}

if [[ -n "$APP_ID" ]]; then
  deploy_external_auth
  if [[ "$WHAT_IF" != true ]]; then
    wait_for_external_auth
  fi
else
  log "skipping the externalAuth deployment: no client ID exists until the app registration is created"
fi

# --- cluster objects ----------------------------------------------------------

apply_console_secret() {
  log "applying secret ${SECRET_NAME} in namespace openshift-config"
  oc create secret generic "$SECRET_NAME" \
    --namespace openshift-config \
    --from-literal=clientSecret="$CLIENT_SECRET" \
    --dry-run=client --output yaml \
    | oc apply --filename -
}

crb_manifest() {
  local group
  printf 'apiVersion: rbac.authorization.k8s.io/v1\n'
  printf 'kind: ClusterRoleBinding\n'
  printf 'metadata:\n'
  printf '  name: %s\n' "$CRB_NAME"
  printf 'roleRef:\n'
  printf '  apiGroup: rbac.authorization.k8s.io\n'
  printf '  kind: ClusterRole\n'
  printf '  name: cluster-admin\n'
  printf 'subjects:\n'
  printf '  - kind: User\n'
  printf '    apiGroup: rbac.authorization.k8s.io\n'
  printf '    name: "entra:%s"\n' "$ADMIN_OID"
  for group in ${ADMIN_GROUPS[@]+"${ADMIN_GROUPS[@]}"}; do
    printf '  - kind: Group\n'
    printf '    apiGroup: rbac.authorization.k8s.io\n'
    printf '    name: "entra:%s"\n' "$group"
  done
}

if [[ "$WHAT_IF" == true ]]; then
  if [[ -n "$APP_OBJECT_ID" ]]; then
    log "would apply secret ${SECRET_NAME} in namespace openshift-config"
    log "would apply ClusterRoleBinding ${CRB_NAME}"
  fi
else
  apply_console_secret

  log "applying ClusterRoleBinding ${CRB_NAME}"
  crb_manifest | oc apply --filename -
fi

# --- summary ------------------------------------------------------------------

ISSUER_URL=""
if [[ "$WHAT_IF" != true && -n "$APP_ID" ]]; then
  ISSUER_URL="$(az deployment group show \
    --resource-group "$CUSTOMER_RG_NAME" \
    --name "$DEPLOYMENT_NAME" \
    --query properties.outputs.issuerUrl.value \
    --output tsv 2>/dev/null || true)"
fi
ISSUER_URL="${ISSUER_URL:-https://login.microsoftonline.com/${TENANT_ID}/v2.0}"

summary_line() {
  printf '  %-26s %s\n' "$1" "$2"
}

if [[ "$WHAT_IF" == true ]]; then
  printf '\nWould set up Entra ID external authentication:\n'
else
  printf '\nEntra ID external authentication is set up:\n'
fi
summary_line cluster "$CLUSTER_NAME"
summary_line "customer resource group" "$CUSTOMER_RG_NAME"
summary_line "console URL" "$CONSOLE_URL"
summary_line "Entra app registration" "${ENTRA_APP_NAME} (${APP_ID:-not created yet})"
summary_line "externalAuth resource" "$EXTERNAL_AUTH_NAME"
summary_line "console secret" "${SECRET_NAME} (namespace openshift-config)"
summary_line "cluster role binding" "$CRB_NAME"

cat <<EOF

Log in as an Entra ID user with:

  oc login --exec-plugin=oc-oidc \\
    --issuer-url ${ISSUER_URL} \\
    --client-id ${APP_ID:-<client-id>} \\
    --callback-port 8080 \\
    --extra-scopes openid,profile,email

Users are mapped to 'entra:<oid>' and groups to 'entra:<group>' by the
externalAuth claim mappings, and ${CRB_NAME} grants cluster-admin to the
Entra user you nominated (plus any group passed as --admin-group-oid).
EOF
