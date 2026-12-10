// An ARO HCP (Hosted Control Plane) cluster plus the user-assigned identities
// and Azure RBAC role assignments it needs in the customer subscription.
//
// Adapted from ARO-HCP's demo/bicep/cluster.bicep, updated to the GA
// Microsoft.RedHatOpenShift/hcpOpenShiftClusters@2026-10-01 API.

@description('Name of the ARO HCP cluster')
param clusterName string

@description('Name of the managed resource group the platform creates for the cluster')
param managedResourceGroupName string

@description('Name of the customer virtual network')
param vnetName string

@description('Name of the customer subnet the platform workers are placed in')
param subnetName string

@description('Name of the delegated subnet used for VNet integration')
param vnetIntegrationSubnetName string

@description('Name of the customer network security group')
param nsgName string

@description('Name of the Key Vault holding the etcd data encryption key')
param keyVaultName string

@description('Name of the Key Vault key used to encrypt etcd data')
param etcdEncryptionKeyName string = 'etcd-data-kms-encryption-key'

@description('Whether the etcd encryption Key Vault is only reachable privately')
param privateKeyVault bool = true

@description('OpenShift version of the control plane (e.g. 5.0)')
param clusterVersion string = '5.0'

@description('OpenShift channel group the control plane version tracks')
param channelGroup string = 'stable'

@description('Tags applied to the cluster and its identities')
param tags object = {}

var randomSuffix = toLower(uniqueString(clusterName))

//
// E X I S T I N G   R E S O U R C E S
//

resource vnet 'Microsoft.Network/virtualNetworks@2022-07-01' existing = {
  name: vnetName
}

resource subnet 'Microsoft.Network/virtualNetworks/subnets@2022-07-01' existing = {
  parent: vnet
  name: subnetName
}

resource vnetIntegrationSubnet 'Microsoft.Network/virtualNetworks/subnets@2022-07-01' existing = {
  parent: vnet
  name: vnetIntegrationSubnetName
}

resource nsg 'Microsoft.Network/networkSecurityGroups@2022-07-01' existing = {
  name: nsgName
}

resource keyVault 'Microsoft.KeyVault/vaults@2026-02-01' existing = {
  name: keyVaultName
}

resource etcdEncryptionKey 'Microsoft.KeyVault/vaults/keys@2026-02-01' existing = {
  parent: keyVault
  name: etcdEncryptionKeyName
}

//
// R O L E S
//

var roleIds = {
  // Reader
  reader: subscriptionResourceId('Microsoft.Authorization/roleDefinitions', 'acdd72a7-3385-48ef-bd42-f606fba81ae7')
  // Azure Red Hat OpenShift Hosted Control Planes Cluster API Provider
  clusterApiProvider: subscriptionResourceId('Microsoft.Authorization/roleDefinitions', '88366f10-ed47-4cc0-9fab-c8a06148393e')
  // Key Vault Crypto User
  keyVaultCryptoUser: subscriptionResourceId('Microsoft.Authorization/roleDefinitions', '12338af0-0e69-4776-bea7-57ae8d297424')
  // Azure Red Hat OpenShift Hosted Control Planes Control Plane Operator
  controlPlaneOperator: subscriptionResourceId('Microsoft.Authorization/roleDefinitions', 'fc0c873f-45e9-4d0d-a7d1-585aab30c6ed')
  // Azure Red Hat OpenShift Cloud Controller Manager
  cloudControllerManager: subscriptionResourceId('Microsoft.Authorization/roleDefinitions', 'a1f96423-95ce-4224-ab27-4e3dc72facd4')
  // Azure Red Hat OpenShift Cluster Ingress Operator
  ingressOperator: subscriptionResourceId('Microsoft.Authorization/roleDefinitions', '0336e1d3-7a87-462b-b6db-342b63f7802c')
  // Azure Red Hat OpenShift File Storage Operator
  fileStorageOperator: subscriptionResourceId('Microsoft.Authorization/roleDefinitions', '0d7aedc0-15fd-4a67-a412-efad370c947e')
  // Azure Red Hat OpenShift Image Registry Operator
  imageRegistryOperator: subscriptionResourceId('Microsoft.Authorization/roleDefinitions', '8b32b316-c2f5-4ddf-b05b-83dacd2d08b5')
  // Azure Red Hat OpenShift Network Operator
  networkOperator: subscriptionResourceId('Microsoft.Authorization/roleDefinitions', 'be7a6435-15ae-4171-8f30-4a343eff9e8f')
  // Azure Red Hat OpenShift Federated Credential
  federatedCredential: subscriptionResourceId('Microsoft.Authorization/roleDefinitions', 'ef318e2a-8334-4a05-9e4a-295a196c6a6e')
  // Azure Red Hat OpenShift Hosted Control Planes Service Managed Identity
  serviceManagedIdentity: subscriptionResourceId('Microsoft.Authorization/roleDefinitions', 'c0ff367d-66d8-445e-917c-583feb0ef0d4')
}

//
// C O N T R O L   P L A N E   I D E N T I T I E S
//

resource clusterApiAzureMi 'Microsoft.ManagedIdentity/userAssignedIdentities@2023-01-31' = {
  name: '${clusterName}-cp-cluster-api-azure-${randomSuffix}'
  location: resourceGroup().location
  tags: tags
}

resource kmsMi 'Microsoft.ManagedIdentity/userAssignedIdentities@2023-01-31' = {
  name: '${clusterName}-cp-kms-${randomSuffix}'
  location: resourceGroup().location
  tags: tags
}

resource controlPlaneMi 'Microsoft.ManagedIdentity/userAssignedIdentities@2023-01-31' = {
  name: '${clusterName}-cp-control-plane-${randomSuffix}'
  location: resourceGroup().location
  tags: tags
}

resource cloudControllerManagerMi 'Microsoft.ManagedIdentity/userAssignedIdentities@2023-01-31' = {
  name: '${clusterName}-cp-cloud-controller-manager-${randomSuffix}'
  location: resourceGroup().location
  tags: tags
}

resource ingressMi 'Microsoft.ManagedIdentity/userAssignedIdentities@2023-01-31' = {
  name: '${clusterName}-cp-ingress-${randomSuffix}'
  location: resourceGroup().location
  tags: tags
}

resource diskCsiDriverMi 'Microsoft.ManagedIdentity/userAssignedIdentities@2023-01-31' = {
  name: '${clusterName}-cp-disk-csi-driver-${randomSuffix}'
  location: resourceGroup().location
  tags: tags
}

resource fileCsiDriverMi 'Microsoft.ManagedIdentity/userAssignedIdentities@2023-01-31' = {
  name: '${clusterName}-cp-file-csi-driver-${randomSuffix}'
  location: resourceGroup().location
  tags: tags
}

resource imageRegistryMi 'Microsoft.ManagedIdentity/userAssignedIdentities@2023-01-31' = {
  name: '${clusterName}-cp-image-registry-${randomSuffix}'
  location: resourceGroup().location
  tags: tags
}

resource cloudNetworkConfigMi 'Microsoft.ManagedIdentity/userAssignedIdentities@2023-01-31' = {
  name: '${clusterName}-cp-cloud-network-config-${randomSuffix}'
  location: resourceGroup().location
  tags: tags
}

//
// D A T A   P L A N E   I D E N T I T I E S
//

resource dpDiskCsiDriverMi 'Microsoft.ManagedIdentity/userAssignedIdentities@2023-01-31' = {
  name: '${clusterName}-dp-disk-csi-driver-${randomSuffix}'
  location: resourceGroup().location
  tags: tags
}

resource dpFileCsiDriverMi 'Microsoft.ManagedIdentity/userAssignedIdentities@2023-01-31' = {
  name: '${clusterName}-dp-file-csi-driver-${randomSuffix}'
  location: resourceGroup().location
  tags: tags
}

resource dpImageRegistryMi 'Microsoft.ManagedIdentity/userAssignedIdentities@2023-01-31' = {
  name: '${clusterName}-dp-image-registry-${randomSuffix}'
  location: resourceGroup().location
  tags: tags
}

//
// S E R V I C E   M A N A G E D   I D E N T I T Y
//

resource serviceManagedIdentity 'Microsoft.ManagedIdentity/userAssignedIdentities@2023-01-31' = {
  name: '${clusterName}-service-managed-identity-${randomSuffix}'
  location: resourceGroup().location
  tags: tags
}

//
// C L U S T E R   S C O P E D   R O L E   A S S I G N M E N T S
//
// Each operator gets the least privilege it needs on the customer-provided
// network. VNet-scoped grants cover the subnets through RBAC scope
// inheritance, so the file storage and image registry operators are granted at
// VNet scope (plus NSG scope for file storage) rather than per subnet.
//

resource clusterApiProviderSubnetAssignment 'Microsoft.Authorization/roleAssignments@2022-04-01' = {
  name: guid(resourceGroup().id, clusterApiAzureMi.id, roleIds.clusterApiProvider, subnet.id)
  scope: subnet
  properties: {
    principalId: clusterApiAzureMi.properties.principalId
    principalType: 'ServicePrincipal'
    roleDefinitionId: roleIds.clusterApiProvider
  }
}

resource kmsKeyVaultAssignment 'Microsoft.Authorization/roleAssignments@2022-04-01' = {
  name: guid(resourceGroup().id, kmsMi.id, roleIds.keyVaultCryptoUser, keyVault.id)
  scope: keyVault
  properties: {
    principalId: kmsMi.properties.principalId
    principalType: 'ServicePrincipal'
    roleDefinitionId: roleIds.keyVaultCryptoUser
  }
}

resource controlPlaneOperatorVnetAssignment 'Microsoft.Authorization/roleAssignments@2022-04-01' = {
  name: guid(resourceGroup().id, controlPlaneMi.id, roleIds.controlPlaneOperator, vnet.id)
  scope: vnet
  properties: {
    principalId: controlPlaneMi.properties.principalId
    principalType: 'ServicePrincipal'
    roleDefinitionId: roleIds.controlPlaneOperator
  }
}

resource controlPlaneOperatorNsgAssignment 'Microsoft.Authorization/roleAssignments@2022-04-01' = {
  name: guid(resourceGroup().id, controlPlaneMi.id, roleIds.controlPlaneOperator, nsg.id)
  scope: nsg
  properties: {
    principalId: controlPlaneMi.properties.principalId
    principalType: 'ServicePrincipal'
    roleDefinitionId: roleIds.controlPlaneOperator
  }
}

resource cloudControllerManagerSubnetAssignment 'Microsoft.Authorization/roleAssignments@2022-04-01' = {
  name: guid(resourceGroup().id, cloudControllerManagerMi.id, roleIds.cloudControllerManager, subnet.id)
  scope: subnet
  properties: {
    principalId: cloudControllerManagerMi.properties.principalId
    principalType: 'ServicePrincipal'
    roleDefinitionId: roleIds.cloudControllerManager
  }
}

resource cloudControllerManagerNsgAssignment 'Microsoft.Authorization/roleAssignments@2022-04-01' = {
  name: guid(resourceGroup().id, cloudControllerManagerMi.id, roleIds.cloudControllerManager, nsg.id)
  scope: nsg
  properties: {
    principalId: cloudControllerManagerMi.properties.principalId
    principalType: 'ServicePrincipal'
    roleDefinitionId: roleIds.cloudControllerManager
  }
}

resource ingressOperatorSubnetAssignment 'Microsoft.Authorization/roleAssignments@2022-04-01' = {
  name: guid(resourceGroup().id, ingressMi.id, roleIds.ingressOperator, subnet.id)
  scope: subnet
  properties: {
    principalId: ingressMi.properties.principalId
    principalType: 'ServicePrincipal'
    roleDefinitionId: roleIds.ingressOperator
  }
}

resource fileStorageOperatorVnetAssignment 'Microsoft.Authorization/roleAssignments@2022-04-01' = {
  name: guid(resourceGroup().id, fileCsiDriverMi.id, roleIds.fileStorageOperator, vnet.id)
  scope: vnet
  properties: {
    principalId: fileCsiDriverMi.properties.principalId
    principalType: 'ServicePrincipal'
    roleDefinitionId: roleIds.fileStorageOperator
  }
}

resource fileStorageOperatorNsgAssignment 'Microsoft.Authorization/roleAssignments@2022-04-01' = {
  name: guid(resourceGroup().id, fileCsiDriverMi.id, roleIds.fileStorageOperator, nsg.id)
  scope: nsg
  properties: {
    principalId: fileCsiDriverMi.properties.principalId
    principalType: 'ServicePrincipal'
    roleDefinitionId: roleIds.fileStorageOperator
  }
}

resource imageRegistryOperatorVnetAssignment 'Microsoft.Authorization/roleAssignments@2022-04-01' = {
  name: guid(resourceGroup().id, imageRegistryMi.id, roleIds.imageRegistryOperator, vnet.id)
  scope: vnet
  properties: {
    principalId: imageRegistryMi.properties.principalId
    principalType: 'ServicePrincipal'
    roleDefinitionId: roleIds.imageRegistryOperator
  }
}

resource networkOperatorSubnetAssignment 'Microsoft.Authorization/roleAssignments@2022-04-01' = {
  name: guid(resourceGroup().id, cloudNetworkConfigMi.id, roleIds.networkOperator, subnet.id)
  scope: subnet
  properties: {
    principalId: cloudNetworkConfigMi.properties.principalId
    principalType: 'ServicePrincipal'
    roleDefinitionId: roleIds.networkOperator
  }
}

resource networkOperatorVnetAssignment 'Microsoft.Authorization/roleAssignments@2022-04-01' = {
  name: guid(resourceGroup().id, cloudNetworkConfigMi.id, roleIds.networkOperator, vnet.id)
  scope: vnet
  properties: {
    principalId: cloudNetworkConfigMi.properties.principalId
    principalType: 'ServicePrincipal'
    roleDefinitionId: roleIds.networkOperator
  }
}

resource dpFileStorageOperatorVnetAssignment 'Microsoft.Authorization/roleAssignments@2022-04-01' = {
  name: guid(resourceGroup().id, dpFileCsiDriverMi.id, roleIds.fileStorageOperator, vnet.id)
  scope: vnet
  properties: {
    principalId: dpFileCsiDriverMi.properties.principalId
    principalType: 'ServicePrincipal'
    roleDefinitionId: roleIds.fileStorageOperator
  }
}

resource dpFileStorageOperatorNsgAssignment 'Microsoft.Authorization/roleAssignments@2022-04-01' = {
  name: guid(resourceGroup().id, dpFileCsiDriverMi.id, roleIds.fileStorageOperator, nsg.id)
  scope: nsg
  properties: {
    principalId: dpFileCsiDriverMi.properties.principalId
    principalType: 'ServicePrincipal'
    roleDefinitionId: roleIds.fileStorageOperator
  }
}

resource dpImageRegistryOperatorVnetAssignment 'Microsoft.Authorization/roleAssignments@2022-04-01' = {
  name: guid(resourceGroup().id, dpImageRegistryMi.id, roleIds.imageRegistryOperator, vnet.id)
  scope: vnet
  properties: {
    principalId: dpImageRegistryMi.properties.principalId
    principalType: 'ServicePrincipal'
    roleDefinitionId: roleIds.imageRegistryOperator
  }
}

resource dpDiskCsiDriverFederatedCredentialAssignment 'Microsoft.Authorization/roleAssignments@2022-04-01' = {
  name: guid(resourceGroup().id, dpDiskCsiDriverMi.id, roleIds.federatedCredential)
  scope: dpDiskCsiDriverMi
  properties: {
    principalId: serviceManagedIdentity.properties.principalId
    principalType: 'ServicePrincipal'
    roleDefinitionId: roleIds.federatedCredential
  }
}

resource dpFileCsiDriverFederatedCredentialAssignment 'Microsoft.Authorization/roleAssignments@2022-04-01' = {
  name: guid(resourceGroup().id, dpFileCsiDriverMi.id, roleIds.federatedCredential)
  scope: dpFileCsiDriverMi
  properties: {
    principalId: serviceManagedIdentity.properties.principalId
    principalType: 'ServicePrincipal'
    roleDefinitionId: roleIds.federatedCredential
  }
}

resource dpImageRegistryFederatedCredentialAssignment 'Microsoft.Authorization/roleAssignments@2022-04-01' = {
  name: guid(resourceGroup().id, dpImageRegistryMi.id, roleIds.federatedCredential)
  scope: dpImageRegistryMi
  properties: {
    principalId: serviceManagedIdentity.properties.principalId
    principalType: 'ServicePrincipal'
    roleDefinitionId: roleIds.federatedCredential
  }
}

resource serviceManagedIdentityVnetAssignment 'Microsoft.Authorization/roleAssignments@2022-04-01' = {
  name: guid(resourceGroup().id, serviceManagedIdentity.id, roleIds.serviceManagedIdentity, vnet.id)
  scope: vnet
  properties: {
    principalId: serviceManagedIdentity.properties.principalId
    principalType: 'ServicePrincipal'
    roleDefinitionId: roleIds.serviceManagedIdentity
  }
}

resource serviceManagedIdentityNsgAssignment 'Microsoft.Authorization/roleAssignments@2022-04-01' = {
  name: guid(resourceGroup().id, serviceManagedIdentity.id, roleIds.serviceManagedIdentity, nsg.id)
  scope: nsg
  properties: {
    principalId: serviceManagedIdentity.properties.principalId
    principalType: 'ServicePrincipal'
    roleDefinitionId: roleIds.serviceManagedIdentity
  }
}

//
// S E R V I C E   M A N A G E D   I D E N T I T Y   R E A D E R   O N   O P E R A T O R   I D E N T I T I E S
//

resource readerOnClusterApiAzureMi 'Microsoft.Authorization/roleAssignments@2022-04-01' = {
  name: guid(resourceGroup().id, serviceManagedIdentity.id, roleIds.reader, clusterApiAzureMi.id)
  scope: clusterApiAzureMi
  properties: {
    principalId: serviceManagedIdentity.properties.principalId
    principalType: 'ServicePrincipal'
    roleDefinitionId: roleIds.reader
  }
}

resource readerOnKmsMi 'Microsoft.Authorization/roleAssignments@2022-04-01' = {
  name: guid(resourceGroup().id, serviceManagedIdentity.id, roleIds.reader, kmsMi.id)
  scope: kmsMi
  properties: {
    principalId: serviceManagedIdentity.properties.principalId
    principalType: 'ServicePrincipal'
    roleDefinitionId: roleIds.reader
  }
}

resource readerOnControlPlaneMi 'Microsoft.Authorization/roleAssignments@2022-04-01' = {
  name: guid(resourceGroup().id, serviceManagedIdentity.id, roleIds.reader, controlPlaneMi.id)
  scope: controlPlaneMi
  properties: {
    principalId: serviceManagedIdentity.properties.principalId
    principalType: 'ServicePrincipal'
    roleDefinitionId: roleIds.reader
  }
}

resource readerOnCloudControllerManagerMi 'Microsoft.Authorization/roleAssignments@2022-04-01' = {
  name: guid(resourceGroup().id, serviceManagedIdentity.id, roleIds.reader, cloudControllerManagerMi.id)
  scope: cloudControllerManagerMi
  properties: {
    principalId: serviceManagedIdentity.properties.principalId
    principalType: 'ServicePrincipal'
    roleDefinitionId: roleIds.reader
  }
}

resource readerOnIngressMi 'Microsoft.Authorization/roleAssignments@2022-04-01' = {
  name: guid(resourceGroup().id, serviceManagedIdentity.id, roleIds.reader, ingressMi.id)
  scope: ingressMi
  properties: {
    principalId: serviceManagedIdentity.properties.principalId
    principalType: 'ServicePrincipal'
    roleDefinitionId: roleIds.reader
  }
}

resource readerOnDiskCsiDriverMi 'Microsoft.Authorization/roleAssignments@2022-04-01' = {
  name: guid(resourceGroup().id, serviceManagedIdentity.id, roleIds.reader, diskCsiDriverMi.id)
  scope: diskCsiDriverMi
  properties: {
    principalId: serviceManagedIdentity.properties.principalId
    principalType: 'ServicePrincipal'
    roleDefinitionId: roleIds.reader
  }
}

resource readerOnFileCsiDriverMi 'Microsoft.Authorization/roleAssignments@2022-04-01' = {
  name: guid(resourceGroup().id, serviceManagedIdentity.id, roleIds.reader, fileCsiDriverMi.id)
  scope: fileCsiDriverMi
  properties: {
    principalId: serviceManagedIdentity.properties.principalId
    principalType: 'ServicePrincipal'
    roleDefinitionId: roleIds.reader
  }
}

resource readerOnImageRegistryMi 'Microsoft.Authorization/roleAssignments@2022-04-01' = {
  name: guid(resourceGroup().id, serviceManagedIdentity.id, roleIds.reader, imageRegistryMi.id)
  scope: imageRegistryMi
  properties: {
    principalId: serviceManagedIdentity.properties.principalId
    principalType: 'ServicePrincipal'
    roleDefinitionId: roleIds.reader
  }
}

resource readerOnCloudNetworkConfigMi 'Microsoft.Authorization/roleAssignments@2022-04-01' = {
  name: guid(resourceGroup().id, serviceManagedIdentity.id, roleIds.reader, cloudNetworkConfigMi.id)
  scope: cloudNetworkConfigMi
  properties: {
    principalId: serviceManagedIdentity.properties.principalId
    principalType: 'ServicePrincipal'
    roleDefinitionId: roleIds.reader
  }
}

resource readerOnDpDiskCsiDriverMi 'Microsoft.Authorization/roleAssignments@2022-04-01' = {
  name: guid(resourceGroup().id, serviceManagedIdentity.id, roleIds.reader, dpDiskCsiDriverMi.id)
  scope: dpDiskCsiDriverMi
  properties: {
    principalId: serviceManagedIdentity.properties.principalId
    principalType: 'ServicePrincipal'
    roleDefinitionId: roleIds.reader
  }
}

resource readerOnDpFileCsiDriverMi 'Microsoft.Authorization/roleAssignments@2022-04-01' = {
  name: guid(resourceGroup().id, serviceManagedIdentity.id, roleIds.reader, dpFileCsiDriverMi.id)
  scope: dpFileCsiDriverMi
  properties: {
    principalId: serviceManagedIdentity.properties.principalId
    principalType: 'ServicePrincipal'
    roleDefinitionId: roleIds.reader
  }
}

resource readerOnDpImageRegistryMi 'Microsoft.Authorization/roleAssignments@2022-04-01' = {
  name: guid(resourceGroup().id, serviceManagedIdentity.id, roleIds.reader, dpImageRegistryMi.id)
  scope: dpImageRegistryMi
  properties: {
    principalId: serviceManagedIdentity.properties.principalId
    principalType: 'ServicePrincipal'
    roleDefinitionId: roleIds.reader
  }
}

//
// T H E   C L U S T E R
//

resource hcp 'Microsoft.RedHatOpenShift/hcpOpenShiftClusters@2026-10-01' = {
  name: clusterName
  location: resourceGroup().location
  tags: tags
  identity: {
    type: 'UserAssigned'
    userAssignedIdentities: {
      '${serviceManagedIdentity.id}': {}
      '${clusterApiAzureMi.id}': {}
      '${controlPlaneMi.id}': {}
      '${cloudControllerManagerMi.id}': {}
      '${ingressMi.id}': {}
      '${diskCsiDriverMi.id}': {}
      '${fileCsiDriverMi.id}': {}
      '${imageRegistryMi.id}': {}
      '${cloudNetworkConfigMi.id}': {}
      '${kmsMi.id}': {}
    }
  }
  properties: {
    version: {
      id: clusterVersion
      channelGroup: channelGroup
    }
    dns: {}
    network: {
      networkType: 'OVNKubernetes'
      podCidr: '10.128.0.0/14'
      serviceCidr: '172.30.0.0/16'
      machineCidr: '10.0.0.0/16'
      hostPrefix: 23
    }
    console: {}
    etcd: {
      dataEncryption: {
        keyManagementMode: 'CustomerManaged'
        customerManaged: {
          encryptionType: 'KMS'
          kms: {
            keyVaultType: 'KeyVault'
            vaultName: keyVaultName
            visibility: privateKeyVault ? 'Private' : 'Public'
            activeKey: {
              name: etcdEncryptionKey.name
              version: last(split(etcdEncryptionKey.properties.keyUriWithVersion, '/'))
            }
          }
        }
      }
    }
    api: {
      visibility: 'Public'
    }
    ingress: {
      type: 'Public'
    }
    clusterImageRegistry: {
      state: 'Enabled'
    }
    platform: {
      managedResourceGroup: managedResourceGroupName
      subnetId: subnet.id
      vnetIntegrationSubnetId: vnetIntegrationSubnet.id
      outboundType: 'LoadBalancer'
      networkSecurityGroupId: nsg.id
      operatorsAuthentication: {
        userAssignedIdentities: {
          controlPlaneOperators: {
            'cluster-api-azure': clusterApiAzureMi.id
            'control-plane': controlPlaneMi.id
            'cloud-controller-manager': cloudControllerManagerMi.id
            ingress: ingressMi.id
            'disk-csi-driver': diskCsiDriverMi.id
            'file-csi-driver': fileCsiDriverMi.id
            'image-registry': imageRegistryMi.id
            'cloud-network-config': cloudNetworkConfigMi.id
            kms: kmsMi.id
          }
          dataPlaneOperators: {
            'disk-csi-driver': dpDiskCsiDriverMi.id
            'file-csi-driver': dpFileCsiDriverMi.id
            'image-registry': dpImageRegistryMi.id
          }
          serviceManagedIdentity: serviceManagedIdentity.id
        }
      }
    }
  }
  dependsOn: [
    clusterApiProviderSubnetAssignment
    kmsKeyVaultAssignment
    controlPlaneOperatorVnetAssignment
    controlPlaneOperatorNsgAssignment
    cloudControllerManagerSubnetAssignment
    cloudControllerManagerNsgAssignment
    ingressOperatorSubnetAssignment
    fileStorageOperatorVnetAssignment
    fileStorageOperatorNsgAssignment
    imageRegistryOperatorVnetAssignment
    networkOperatorSubnetAssignment
    networkOperatorVnetAssignment
    dpFileStorageOperatorVnetAssignment
    dpFileStorageOperatorNsgAssignment
    dpImageRegistryOperatorVnetAssignment
    dpDiskCsiDriverFederatedCredentialAssignment
    dpFileCsiDriverFederatedCredentialAssignment
    dpImageRegistryFederatedCredentialAssignment
    serviceManagedIdentityVnetAssignment
    serviceManagedIdentityNsgAssignment
    readerOnClusterApiAzureMi
    readerOnKmsMi
    readerOnControlPlaneMi
    readerOnCloudControllerManagerMi
    readerOnIngressMi
    readerOnDiskCsiDriverMi
    readerOnFileCsiDriverMi
    readerOnImageRegistryMi
    readerOnCloudNetworkConfigMi
    readerOnDpDiskCsiDriverMi
    readerOnDpFileCsiDriverMi
    readerOnDpImageRegistryMi
  ]
}

output clusterName string = hcp.name
output clusterId string = hcp.id
