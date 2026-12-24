# OCINodeClass

`OCINodeClass` is the OCI-specific NodeClass used by Karpenter Provider OCI (KPO). It provides OCI launch configuration such as image selection, networking, boot volume settings, and optional features like capacity reservations and compute clusters.

For the full schema, see the generated reference: [OCI v1beta1 API](../reference/v1beta1-api-raw.md).

## Minimal example

```yaml
apiVersion: oci.oraclecloud.com/v1beta1
kind: OCINodeClass
metadata:
  name: my-ocinodeclass
spec:
  volumeConfig:
    bootVolumeConfig:
      imageConfig:
        imageType: OKEImage
        imageId: <oke-image-ocid>
  networkConfig:
    primaryVnicConfig:
      subnetConfig:
        subnetId: <subnet-ocid>
```

At minimum, every `OCINodeClass` must define:

- `spec.volumeConfig.bootVolumeConfig.imageConfig`
- `spec.networkConfig.primaryVnicConfig.subnetConfig`

KPO combines the `OCINodeClass` with a Karpenter `NodePool` during provisioning. The `NodePool` expresses scheduling intent, while the `OCINodeClass` supplies the OCI-specific launch details that KPO applies to the worker node.

## Common fields

- `spec.volumeConfig.bootVolumeConfig.imageConfig`
  - Use `imageId` to pin a specific image OCID.
  - Use `imageFilter` to let KPO select a compatible OKE image for the cluster (drift will occur when the desired image changes).
- `spec.networkConfig.primaryVnicConfig.subnetConfig`
  - Select the primary VNIC subnet via `subnetId` or `subnetFilter`.
- `spec.shapeConfigs`
  - Use this to enable flexible/burstable shapes and set `ocpus`/`memoryInGbs` on a per-`OCINodeClass` basis.
  - If you prefer a global default, you can also set `settings.flexibleShapeConfigs` in the Helm values and override it here when needed.
- `spec.flexSizes`
  - Use this instead of `spec.shapeConfigs` to have KPO generate the flexible shape sizes, so the `NodePool` requirements decide which size is launched. See [Generated flexible shape sizes](#generated-flexible-shape-sizes).
- `spec.kubeletConfig`
  - Configure kubelet limits and reservations (`maxPods`, `podsPerCore`, `systemReserved`, `kubeReserved`, etc.).
- `spec.platformConfig`
  - Set the OCI Compute platform configuration for launched instances. See [Platform Configuration](platform-config.md).
- `spec.agentPlugins`
  - Optional list of Oracle Cloud Agent plugin names to enable on each launched instance. See [Oracle Cloud Agent plugins](agent-plugins.md) for examples, prerequisites, and lifecycle behavior.

## Operator notes

- Flexible and burstable shapes require shape configuration. KPO takes it from the first of these which is set: `spec.shapeConfigs`, `spec.flexSizes`, or the Helm chart default `settings.flexibleShapeConfigs`. If none is set, flexible and burstable shapes are excluded from scheduling consideration.
- `spec.shapeConfigs` and `spec.flexSizes` are mutually exclusive.
- `spec.nodeCompartmentId` is optional and specifies the OCI compartment where worker instances are created. When omitted, the cluster compartment is used. It is immutable after creation. Create a new `OCINodeClass` if you need to provision nodes in a different compartment.
- `spec.computeClusterConfig` is optional and immutable after creation. Create a new `OCINodeClass` if you need to move a node class to a different compute cluster.
- `spec.capacityReservationConfigs`, `spec.clusterPlacementGroupConfigs`, and `spec.computeClusterConfig` are mutually exclusive. 
- Resource selector fields such as `subnetFilter`, `networkSecurityGroupFilter`, and reservation or placement-group filters must resolve to exactly one OCI resource.
- `spec.preBootstrapInitScript` and `spec.postBootstrapInitScript` must contain base64-encoded scripts.
- KPO does not guarantee drift detection for changes made directly in OCI outside Karpenter.

## Generated flexible shape sizes

With `spec.flexSizes`, KPO offers several sizes of every flexible shape that the `NodePool` allows, and Karpenter picks among them by price and by the pending pods. Use `mode: Auto` for the built-in list:

```yaml
spec:
  flexSizes:
    mode: Auto
```

`Auto` combines 2, 4, 8, 16, 32, 48 and 64 vCPUs with 2, 4 and 8 GB of memory per vCPU. A later KPO release may change this list. To choose the sizes yourself, set both lists instead of `mode`:

```yaml
spec:
  flexSizes:
    vcpus: [16, 32]
    memoryPerVcpuGbs: [3]
```

The two lists can produce at most 64 combinations.

- A vCPU count is converted to OCPUs using the shape's ratio: 2 vCPUs per OCPU, or 1 on Ampere A1. Combinations which need a fraction of an OCPU, or which fall outside the shape's OCPU, memory or memory-per-OCPU limits, are skipped. The controller logs them at debug level.
- Generated sizes always use the full OCPU. For burstable instances use `spec.shapeConfigs`.
- `spec.flexSizes` requires Kubernetes 1.31 or later. Below that, no flexible shapes are offered for the node class. While KPO has not yet read the cluster version, the sizes are listed but none can be launched, so existing nodes do not drift. KPO retries the read every 30 seconds until it succeeds.
- DenseIO and GPU flexible shapes are expanded too. Restrict them in the `NodePool` with the `oci.oraclecloud.com/denseio-shape` and `oci.oraclecloud.com/gpu-shape` labels, or with taints.
- Secondary VNICs: the number of VNICs a flexible shape supports grows with its OCPUs, so sizes too small for `spec.networkConfig.secondaryVnicConfigs` are not used.
- Capacity reservations: reserved capacity is used only by a size whose shape, OCPUs and memory exactly match the reservation. Other sizes launch on-demand.
- Every generated size is a separate instance type, so allowing many shape families increases the controller's scheduling work.

Limit the sizes a `NodePool` may use with the `oci.oraclecloud.com/instance-cpu` (vCPUs) and `oci.oraclecloud.com/instance-memory` (MiB) [labels](scheduling-labels.md).

### Adding CPU or memory limits to an existing NodePool

Nodes launched by a KPO release without the `instance-cpu` and `instance-memory` labels do not carry them. Karpenter treats a node which lacks a label that its `NodePool` limits with `Gt` or `Lt` as drifted (`RequirementsDrifted`). Adding these requirements to an existing `NodePool` therefore replaces all the nodes launched by the older release, within the pool's [disruption budget](https://karpenter.sh/docs/concepts/disruption/#nodepool-disruption-budgets).

### Changing the sizes

Changing `spec.flexSizes` alone does not drift every node. A node drifts when its size is no longer offered. Moving a node class from `spec.shapeConfigs` to `spec.flexSizes` changes the node class hash, so all of its nodes drift; use a [disruption budget](https://karpenter.sh/docs/concepts/disruption/#nodepool-disruption-budgets) for the `Drifted` reason to control when they are replaced.

To enable or revert this feature on an existing installation, follow the order in [Upgrade KPO Helm Chart](installation-using-helm.md#upgrade-kpo-helm-chart).

## Status and troubleshooting

Use `status` and `conditions` to verify that KPO has resolved the OCI resources referenced by the `OCINodeClass`.

```shell
kubectl describe ocinodeclass <name>
```

Key areas to inspect in `status`:

- `status.conditions` for readiness and reconciliation errors
- `status.network` for resolved subnet, VNIC, and NSG details
- `status.volume` for resolved image, boot volume, and KMS details
- `status.capacityReservations`, `status.clusterPlacementGroups`, and `status.computeCluster` when optional placement features are configured

## Related

- Node selection and OCI labels: [Scheduling Labels](scheduling-labels.md)
- Example configs: [Usage](usage.md)
- Oracle Cloud Agent plugins: [Agent Plugins](agent-plugins.md)
- [Platform Configuration](platform-config.md)
