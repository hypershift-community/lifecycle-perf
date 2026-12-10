// Customer-owned prerequisites for an ARO HCP cluster: the network, the NSG
// and the Key Vault that holds the etcd encryption key.
//
// Adapted from ARO-HCP's demo/bicep/customer-infra.bicep.

@description('Prefix used to derive the names of every resource created here (usually the cluster name)')
param namePrefix string

@description('If the Key Vault used for etcd encryption should only be reachable over a private endpoint')
param privateKeyVault bool = true

@description('Tags applied to every resource created here')
param tags object = {}

var randomSuffix = toLower(uniqueString(resourceGroup().id))

var customerNsgName = '${namePrefix}-nsg'
var customerVnetName = '${namePrefix}-vnet'
var customerVnetSubnetName = '${namePrefix}-nodes'
var customerVnetIntegrationSubnetName = '${namePrefix}-vnet-integration'

// Key Vault names are globally unique, 3-24 alphanumeric/hyphen characters
// without consecutive hyphens, so strip hyphens from the prefix before sizing.
var customerKeyVaultName = '${take(replace(toLower(namePrefix), '-', ''), 10)}-kv-${take(randomSuffix, 8)}'
var etcdEncryptionKeyName = 'etcd-data-kms-encryption-key'

var addressPrefix = '10.0.0.0/16'
var subnetPrefix = '10.0.0.0/24'
var virtualNetworkIntegrationSubnetPrefix = '10.0.1.0/24'

resource customerNsg 'Microsoft.Network/networkSecurityGroups@2023-05-01' = {
  name: customerNsgName
  location: resourceGroup().location
  tags: tags
}

resource customerVnet 'Microsoft.Network/virtualNetworks@2023-05-01' = {
  name: customerVnetName
  location: resourceGroup().location
  tags: tags
  properties: {
    addressSpace: {
      addressPrefixes: [
        addressPrefix
      ]
    }
    subnets: [
      {
        name: customerVnetSubnetName
        properties: {
          addressPrefix: subnetPrefix
          privateEndpointNetworkPolicies: 'Disabled'
          networkSecurityGroup: {
            id: customerNsg.id
          }
        }
      }
      {
        name: customerVnetIntegrationSubnetName
        properties: {
          addressPrefix: virtualNetworkIntegrationSubnetPrefix
          delegations: [
            {
              name: 'aro-hcp-delegation'
              properties: {
                serviceName: 'Microsoft.RedHatOpenShift/hcpOpenShiftClusters'
              }
            }
          ]
        }
      }
    ]
  }
}

resource customerKeyVault 'Microsoft.KeyVault/vaults@2026-02-01' = {
  name: customerKeyVaultName
  location: resourceGroup().location
  tags: tags
  properties: {
    enableRbacAuthorization: true
    enableSoftDelete: true
    tenantId: subscription().tenantId
    publicNetworkAccess: privateKeyVault ? 'Disabled' : 'Enabled'
    sku: {
      family: 'A'
      name: 'standard'
    }
  }
}

resource etcdEncryptionKey 'Microsoft.KeyVault/vaults/keys@2026-02-01' = {
  parent: customerKeyVault
  name: etcdEncryptionKeyName
  properties: {
    kty: 'RSA'
    keySize: 2048
  }
}

resource privateEndpointDnsZone 'Microsoft.Network/privateDnsZones@2020-06-01' = if (privateKeyVault) {
  name: 'privatelink.vaultcore.azure.net'
  location: 'global'
  tags: tags
  properties: {}
}

resource privateEndpoint 'Microsoft.Network/privateEndpoints@2023-09-01' = if (privateKeyVault) {
  name: 'kv-private-endpoint'
  location: resourceGroup().location
  tags: tags
  properties: {
    privateLinkServiceConnections: [
      {
        name: 'kv-private-endpoint'
        properties: {
          privateLinkServiceId: customerKeyVault.id
          groupIds: [
            'vault'
          ]
        }
      }
    ]
    subnet: {
      id: '${customerVnet.id}/subnets/${customerVnetSubnetName}'
    }
  }
}

resource privateEndpointDnsGroup 'Microsoft.Network/privateEndpoints/privateDnsZoneGroups@2023-09-01' = if (privateKeyVault) {
  parent: privateEndpoint
  name: 'kv-private-ep-dns-group'
  properties: {
    privateDnsZoneConfigs: [
      {
        name: 'config1'
        properties: {
          privateDnsZoneId: privateEndpointDnsZone.id
        }
      }
    ]
  }
}

resource privateDnsZoneVnetLink 'Microsoft.Network/privateDnsZones/virtualNetworkLinks@2020-06-01' = if (privateKeyVault) {
  parent: privateEndpointDnsZone
  name: uniqueString('kv-private-dns-zone-link')
  location: 'global'
  tags: tags
  properties: {
    registrationEnabled: false
    virtualNetwork: {
      id: customerVnet.id
    }
  }
}

output nsgName string = customerNsg.name
output vnetName string = customerVnet.name
output subnetName string = customerVnetSubnetName
output vnetIntegrationSubnetName string = customerVnetIntegrationSubnetName
output keyVaultName string = customerKeyVault.name
output etcdEncryptionKeyName string = etcdEncryptionKey.name
output subnetId string = '${customerVnet.id}/subnets/${customerVnetSubnetName}'
output vnetIntegrationSubnetId string = '${customerVnet.id}/subnets/${customerVnetIntegrationSubnetName}'
output networkSecurityGroupId string = customerNsg.id
output etcdEncryptionKeyVersion string = last(split(etcdEncryptionKey.properties.keyUriWithVersion, '/'))
