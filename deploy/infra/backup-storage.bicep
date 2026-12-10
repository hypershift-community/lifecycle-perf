// Backup target for cluster state (Velero / OADP): a private blob container.
//
// ARO HCP does not manage the customer application data or the cluster's own
// backup storage, so this lives next to the customer-owned network.

@description('Globally unique storage account name (3-24 lowercase alphanumeric characters)')
param storageAccountName string = 'hcpperf${take(toLower(uniqueString(resourceGroup().id)), 14)}'

@description('Name of the blob container holding the backups')
param containerName string = 'velero'

@description('Tags applied to the storage account')
param tags object = {}

resource storageAccount 'Microsoft.Storage/storageAccounts@2023-05-01' = {
  name: storageAccountName
  location: resourceGroup().location
  tags: tags
  kind: 'StorageV2'
  sku: {
    name: 'Standard_LRS'
  }
  properties: {
    allowBlobPublicAccess: false
    minimumTlsVersion: 'TLS1_2'
    supportsHttpsTrafficOnly: true
  }
}

resource blobService 'Microsoft.Storage/storageAccounts/blobServices@2023-05-01' = {
  parent: storageAccount
  name: 'default'
}

resource container 'Microsoft.Storage/storageAccounts/blobServices/containers@2023-05-01' = {
  parent: blobService
  name: containerName
  properties: {
    publicAccess: 'None'
  }
}

output storageAccountName string = storageAccount.name
output containerName string = container.name
