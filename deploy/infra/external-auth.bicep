// External authentication for an existing ARO HCP cluster, backed by a
// Microsoft Entra ID App Registration.
//
// This only wires an existing App Registration's client ID into the cluster:
// setup-entra-auth.sh owns creating that registration, its redirect URIs, its
// optional claims and its console client secret. The cluster then accepts
// tokens from the tenant's v2.0 OIDC issuer instead of the platform identity
// provider, so `oc login --exec-plugin oc-oidc` works against the cluster.

@description('Name of the ARO HCP cluster the external authentication config belongs to')
param clusterName string

@description('Name of the external authentication configuration on the cluster')
param externalAuthName string = 'entra'

@description('Microsoft Entra ID tenant the OIDC issuer lives in')
param tenantId string = subscription().tenantId

@description('Application (client) ID of the Entra App Registration the console and CLI authenticate as')
param clientId string

@description('ID token claim mapped to the OpenShift username')
param usernameClaim string = 'oid'

@description('Prefix prepended to the mapped username')
param usernamePrefix string = 'entra:'

@description('ID token claim mapped to the OpenShift groups')
param groupsClaim string = 'groups'

@description('Prefix prepended to each mapped group')
param groupsPrefix string = 'entra:'

// Entra ID's v2.0 OIDC issuer. environment().authentication.loginEndpoint is
// the cloud's Entra authority including its trailing slash, so this resolves to
// https://login.microsoftonline.com/<tenantId>/v2.0 in the public cloud (and to
// the matching authority in sovereign clouds) without hardcoding an env URL.
var issuerUrl = '${environment().authentication.loginEndpoint}${tenantId}/v2.0'

resource cluster 'Microsoft.RedHatOpenShift/hcpOpenShiftClusters@2026-10-01' existing = {
  name: clusterName
}

resource externalAuth 'Microsoft.RedHatOpenShift/hcpOpenShiftClusters/externalAuths@2026-10-01' = {
  parent: cluster
  name: externalAuthName
  properties: {
    issuer: {
      url: issuerUrl
      audiences: [
        clientId
      ]
    }
    clients: [
      {
        component: {
          name: 'console'
          authClientNamespace: 'openshift-console'
        }
        clientId: clientId
        extraScopes: [
          'profile'
          'email'
        ]
        type: 'Confidential'
      }
      {
        component: {
          name: 'cli'
          authClientNamespace: 'openshift-console'
        }
        clientId: clientId
        extraScopes: [
          'profile'
          'email'
        ]
        type: 'Public'
      }
    ]
    claim: {
      mappings: {
        username: {
          claim: usernameClaim
          prefixPolicy: 'Prefix'
          prefix: usernamePrefix
        }
        groups: {
          claim: groupsClaim
          prefix: groupsPrefix
        }
      }
    }
  }
}

output externalAuthId string = externalAuth.id
output issuerUrl string = issuerUrl
output consoleSecretName string = '${externalAuthName}-console-openshift-console'
