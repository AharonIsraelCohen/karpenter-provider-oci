/*
** Karpenter Provider OCI
**
** Copyright (c) 2026 Oracle and/or its affiliates.
** Licensed under the Universal Permissive License v 1.0 as shown at https://oss.oracle.com/licenses/upl/
 */

package cloudprovider

import (
	"context"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/oracle/karpenter-provider-oci/pkg/apis/v1beta1"
	ocicache "github.com/oracle/karpenter-provider-oci/pkg/cache"
	"github.com/oracle/karpenter-provider-oci/pkg/providers/image"
	"github.com/oracle/karpenter-provider-oci/pkg/providers/instance"
	"github.com/oracle/karpenter-provider-oci/pkg/providers/instancetype"
	"github.com/oracle/karpenter-provider-oci/pkg/providers/kms"
	"github.com/oracle/karpenter-provider-oci/pkg/providers/network"
	"github.com/oracle/karpenter-provider-oci/pkg/providers/placement"
	"github.com/oracle/karpenter-provider-oci/pkg/utils"
	"github.com/oracle/oci-go-sdk/v65/common"
	ocicore "github.com/oracle/oci-go-sdk/v65/core"
	"github.com/samber/lo"
	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	v1 "sigs.k8s.io/karpenter/pkg/apis/v1"
	karpentercloudprovider "sigs.k8s.io/karpenter/pkg/cloudprovider"
	"sigs.k8s.io/karpenter/pkg/scheduling"
)

const (
	drift2vcpu  = catalogX86Shape + ".1o.8g.1_1b"
	drift8vcpu  = catalogX86Shape + ".4o.32g.1_1b"
	drift16vcpu = catalogX86Shape + ".8o.64g.1_1b"
)

// driftFixture launches nodes of chosen sizes through the CloudProvider, then changes the node class
// and asks whether each of them has drifted.
type driftFixture struct {
	cp        *CloudProvider
	nodeClass *v1beta1.OCINodeClass
	instances map[string]*ocicore.Instance
}

func newDriftFixture(configure func(*v1beta1.OCINodeClassSpec),
	globalConfigs ...v1beta1.ShapeConfig) *driftFixture {
	f := &driftFixture{
		nodeClass: testReadyNodeClass(uniqueName("drift")),
		instances: map[string]*ocicore.Instance{},
	}
	configure(&f.nodeClass.Spec)
	f.nodeClass.Status.Network = &v1beta1.Network{
		PrimaryVnic: &v1beta1.Vnic{Subnet: v1beta1.Subnet{SubnetId: "subnet-ipv4"}},
	}
	f.hashNodeClass()

	provider := newCatalogInstanceTypeProvider([]ocicore.Shape{catalogFlexShape(catalogX86Shape)}, "31",
		ocicache.NewUnavailableOfferings(0), globalConfigs...)
	Eventually(func() ([]*instancetype.OciInstanceType, error) {
		return provider.ListInstanceTypes(ctx, f.nodeClass, nil)
	}).ShouldNot(BeEmpty())

	getInstance := func(_ context.Context, id string) (*instance.InstanceInfo, error) {
		return &instance.InstanceInfo{Instance: f.instances[id]}, nil
	}
	vnics := func(context.Context, string, string) ([]*ocicore.VnicAttachment, error) {
		return []*ocicore.VnicAttachment{{
			LifecycleState: ocicore.VnicAttachmentLifecycleStateAttached,
			VnicId:         lo.ToPtr("ocid1.vnic.oc1..primary"),
			SubnetId:       lo.ToPtr("subnet-ipv4"),
		}}, nil
	}
	bootVolumes := func(context.Context, string, string, string) ([]*ocicore.BootVolumeAttachment, error) {
		return []*ocicore.BootVolumeAttachment{{
			BootVolumeId: lo.ToPtr("ocid1.bootvolume.oc1..boot"),
			TimeCreated:  &common.SDKTime{Time: testCreatedAt},
		}}, nil
	}
	f.cp = newUnitTestCloudProvider(unitTestCloudProviderOptions{
		kubeClient:           newFakeKubeClient(f.nodeClass),
		instanceTypeProvider: provider,
		networkProvider: &FakeNetworkProvider{
			GetVnicFn: func(context.Context, string) (*ocicore.Vnic, error) {
				return &ocicore.Vnic{IsPrimary: lo.ToPtr(true)}, nil
			},
		},
		instanceProvider: &FakeInstanceProvider{
			ListInstanceVnicAttachmentsFn:       vnics,
			ListInstanceVnicAttachmentsCachedFn: vnics,

			ListInstanceBootVolumeAttachmentsFn:  bootVolumes,
			ListInstanceBootVolumeAttachmentsCFn: bootVolumes,
			GetInstanceFn:                        getInstance,
			GetInstanceCachedFn:                  getInstance,
			GetInstanceCompartmentFn:             func(*v1beta1.OCINodeClass) string { return nodeClassClusterCompartmentID },
			LaunchInstanceFn: func(_ context.Context, nc *v1.NodeClaim, _ *v1beta1.OCINodeClass,
				it *instancetype.OciInstanceType, _ *image.ImageResolveResult, _ *network.NetworkResolveResult,
				_ *kms.KmsKeyResolveResult, _ *placement.Proposal) (*instance.InstanceInfo, error) {
				i := testInstanceWithShape(it.Shape, nc.Labels[v1.NodePoolLabelKey])
				i.Id = lo.ToPtr("ocid1.instance.oc1.." + nc.Name)
				i.CompartmentId = lo.ToPtr(nodeClassClusterCompartmentID)
				i.ShapeConfig = &ocicore.InstanceShapeConfig{Ocpus: it.Ocpu, MemoryInGBs: it.MemoryInGbs}
				f.instances[*i.Id] = i
				return &instance.InstanceInfo{Instance: i}, nil
			},
		},
	})
	return f
}

// hashNodeClass annotates the node class with its hash, as its controller does.
func (f *driftFixture) hashNodeClass() {
	f.nodeClass.Annotations = map[string]string{
		v1beta1.NodeClassHash:        utils.HashNodeClassSpec(f.nodeClass),
		v1beta1.NodeClassHashVersion: v1beta1.OCINodeClassHashVersion,
	}
}

func (f *driftFixture) launch(size string) *v1.NodeClaim {
	claim := testNodeClaim(f.nodeClass.Name)
	claim.Name = uniqueName("drift-claim")
	claim.Spec.Requirements = []v1.NodeSelectorRequirementWithMinValues{
		requirement(corev1.LabelInstanceTypeStable, corev1.NodeSelectorOpIn, size),
	}
	launched, err := f.cp.Create(ctx, claim)
	ExpectWithOffset(1, err).ToNot(HaveOccurred())

	claim.Labels = lo.Assign(claim.Labels, launched.Labels)
	claim.Annotations = launched.Annotations
	claim.Status.ProviderID = launched.Status.ProviderID
	ExpectWithOffset(1, claim.Labels).To(HaveKeyWithValue(corev1.LabelInstanceTypeStable, size))
	ExpectWithOffset(1, f.drift(claim)).To(BeEmpty(), "a new node must not be drifted")
	return claim
}

func (f *driftFixture) change(mutate func(*v1beta1.OCINodeClassSpec)) {
	stored := &v1beta1.OCINodeClass{}
	Expect(f.cp.kubeClient.Get(ctx, client.ObjectKeyFromObject(f.nodeClass), stored)).To(Succeed())
	mutate(&stored.Spec)
	f.nodeClass = stored
	f.hashNodeClass()
	Expect(f.cp.kubeClient.Update(ctx, stored)).To(Succeed())
}

func (f *driftFixture) drift(claim *v1.NodeClaim) karpentercloudprovider.DriftReason {
	reason, err := f.cp.IsDrifted(ctx, claim)
	ExpectWithOffset(1, err).ToNot(HaveOccurred())
	return reason
}

var _ = Describe("CloudProvider flexSizes drift", func() {
	override := func(vcpus ...int32) *v1beta1.FlexSizes {
		return &v1beta1.FlexSizes{VCPUs: vcpus, MemoryPerVcpuGbs: []int32{4}}
	}
	auto := &v1beta1.FlexSizes{Mode: lo.ToPtr(v1beta1.FlexSizesModeAuto)}
	withFlexSizes := func(flexSizes *v1beta1.FlexSizes) func(*v1beta1.OCINodeClassSpec) {
		return func(spec *v1beta1.OCINodeClassSpec) { spec.FlexSizes = flexSizes }
	}
	shapeConfig := func(ocpus float32) v1beta1.ShapeConfig {
		return v1beta1.ShapeConfig{Ocpus: lo.ToPtr(ocpus), MemoryInGbs: lo.ToPtr(ocpus * 8)}
	}

	It("drifts nothing when a size is added to an override", func() {
		f := newDriftFixture(withFlexSizes(override(2, 8)))
		small, medium := f.launch(drift2vcpu), f.launch(drift8vcpu)

		f.change(withFlexSizes(override(2, 8, 16)))

		Expect(f.drift(small)).To(BeEmpty())
		Expect(f.drift(medium)).To(BeEmpty())
	})

	It("drifts only the nodes of a removed size", func() {
		f := newDriftFixture(withFlexSizes(override(2, 8, 16)))
		small, medium, large := f.launch(drift2vcpu), f.launch(drift8vcpu), f.launch(drift16vcpu)

		f.change(withFlexSizes(override(2, 16)))

		Expect(f.drift(small)).To(BeEmpty())
		Expect(f.drift(medium)).To(Equal(karpentercloudprovider.DriftReason("ShapeNotFound")))
		Expect(f.drift(large)).To(BeEmpty())
	})

	It("keeps a node whose size an override replacing Auto still has", func() {
		f := newDriftFixture(withFlexSizes(auto))
		small, medium := f.launch(drift2vcpu), f.launch(drift8vcpu)

		f.change(withFlexSizes(override(8)))

		Expect(f.drift(medium)).To(BeEmpty())
		Expect(f.drift(small)).To(Equal(karpentercloudprovider.DriftReason("ShapeNotFound")))
	})

	It("drifts only ungenerated sizes when a class on the global shape configs gets flexSizes", func() {
		f := newDriftFixture(func(*v1beta1.OCINodeClassSpec) {}, shapeConfig(1), shapeConfig(4))
		small, medium := f.launch(drift2vcpu), f.launch(drift8vcpu)
		hash := f.nodeClass.Annotations[v1beta1.NodeClassHash]

		f.change(withFlexSizes(override(8, 16)))

		Expect(f.nodeClass.Annotations[v1beta1.NodeClassHash]).To(Equal(hash))
		Expect(f.drift(medium)).To(BeEmpty())
		Expect(f.drift(small)).To(Equal(karpentercloudprovider.DriftReason("ShapeNotFound")))
	})

	// restartWith replaces the provider by one for a cluster of the given version, as a restart of the
	// controller would. A fixed shape keeps its list from being empty.
	restartWith := func(f *driftFixture, k8sMinor string) {
		fixed := catalogFlexShape("VM.Standard2.1")
		fixed.IsFlexible, fixed.OcpuOptions, fixed.MemoryOptions = lo.ToPtr(false), nil, nil
		provider := newCatalogInstanceTypeProvider(
			[]ocicore.Shape{catalogFlexShape(catalogX86Shape), fixed}, k8sMinor, ocicache.NewUnavailableOfferings(0))
		Eventually(func() ([]*instancetype.OciInstanceType, error) {
			return provider.ListInstanceTypes(ctx, f.nodeClass, nil)
		}).ShouldNot(BeEmpty())
		f.cp.instanceTypeProvider = provider
	}

	It("keeps nodes but launches nothing while the cluster version is unknown", func() {
		f := newDriftFixture(withFlexSizes(override(8)))
		medium := f.launch(drift8vcpu)

		restartWith(f, "")

		// Core drifts a node before asking IsDrifted unless its instance type is listed with a
		// compatible offering, available or not.
		its, err := f.cp.GetInstanceTypes(ctx, testNodePool("pool-a", f.nodeClass.Name))
		Expect(err).ToNot(HaveOccurred())
		listed, ok := lo.Find(its, func(it *karpentercloudprovider.InstanceType) bool { return it.Name == drift8vcpu })
		Expect(ok).To(BeTrue())
		Expect(listed.Offerings.HasCompatible(scheduling.NewLabelRequirements(medium.Labels))).To(BeTrue())
		Expect(listed.Offerings.Available()).To(BeEmpty())

		Expect(f.drift(medium)).To(BeEmpty())

		claim := testNodeClaim(f.nodeClass.Name)
		claim.Spec.Requirements = []v1.NodeSelectorRequirementWithMinValues{
			requirement(corev1.LabelInstanceTypeStable, corev1.NodeSelectorOpIn, drift8vcpu),
		}
		_, err = f.cp.Create(ctx, claim)
		Expect(err).To(HaveOccurred())
		Expect(f.instances).To(HaveLen(1))
	})

	It("drifts generated sizes on a cluster known to be older than 1.31", func() {
		f := newDriftFixture(withFlexSizes(override(8)))
		medium := f.launch(drift8vcpu)

		restartWith(f, "30")

		Eventually(func() (karpentercloudprovider.DriftReason, error) {
			return f.cp.IsDrifted(ctx, medium)
		}).Should(Equal(karpentercloudprovider.DriftReason("ShapeNotFound")))
	})

	It("drifts every node when a class moves from shapeConfigs to flexSizes", func() {
		f := newDriftFixture(func(spec *v1beta1.OCINodeClassSpec) {
			spec.ShapeConfigs = []*v1beta1.ShapeConfig{lo.ToPtr(shapeConfig(4))}
		})
		medium := f.launch(drift8vcpu)
		hash := f.nodeClass.Annotations[v1beta1.NodeClassHash]

		f.change(func(spec *v1beta1.OCINodeClassSpec) {
			spec.ShapeConfigs = nil
			spec.FlexSizes = auto
		})

		Expect(f.nodeClass.Annotations[v1beta1.NodeClassHash]).ToNot(Equal(hash))
		Expect(f.drift(medium)).To(Equal(karpentercloudprovider.DriftReason("NodeClassStaticFieldDrift")))
	})
})
