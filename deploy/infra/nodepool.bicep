// A machine pool for an existing ARO HCP cluster.
//
// Adapted from ARO-HCP's demo/bicep/nodepool.bicep, updated to the GA
// Microsoft.RedHatOpenShift/hcpOpenShiftClusters/nodePools@2026-10-01 API.

@description('Name of the ARO HCP cluster the node pool belongs to')
param clusterName string

@description('Name of the node pool')
param nodePoolName string = 'workers'

@description('Azure VM size for the node pool workers')
param vmSize string = 'Standard_D4s_v5'

@description('Number of worker replicas in the node pool')
param replicas int = 2

@description('Size of each worker OS disk in GiB')
param osDiskSizeGiB int = 64

@description('Storage account type for each worker OS disk')
@allowed([
  'Premium_LRS'
  'StandardSSD_LRS'
  'Standard_LRS'
])
param osDiskStorageAccountType string = 'StandardSSD_LRS'

@description('OpenShift channel group the node pool version tracks')
param channelGroup string = 'stable'

@description('OpenShift version of the node pool (e.g. 5.0.4)')
param nodePoolVersion string = '5.0.4'

@description('Tags applied to the node pool')
param tags object = {}

resource hcp 'Microsoft.RedHatOpenShift/hcpOpenShiftClusters@2026-10-01' existing = {
  name: clusterName
}

resource nodePool 'Microsoft.RedHatOpenShift/hcpOpenShiftClusters/nodePools@2026-10-01' = {
  parent: hcp
  name: nodePoolName
  location: resourceGroup().location
  tags: tags
  properties: {
    autoRepair: true
    platform: {
      subnetId: hcp.properties.platform.subnetId
      vmSize: vmSize
      osDisk: {
        sizeGiB: osDiskSizeGiB
        diskStorageAccountType: osDiskStorageAccountType
        diskType: 'Managed'
      }
    }
    replicas: replicas
    version: {
      channelGroup: channelGroup
      id: nodePoolVersion
    }
  }
}

output nodePoolName string = nodePool.name
