/*
** Karpenter Provider OCI
**
** Copyright (c) 2026 Oracle and/or its affiliates.
** Licensed under the Universal Permissive License v 1.0 as shown at https://oss.oracle.com/licenses/upl/
 */

package cloudprovider

// Helpers that wire the real instance type provider, with a fake OCI shape listing, into the
// CloudProvider suite. They let specs exercise the generated instance types and their labels rather
// than hand-built stand-ins.

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/oracle/karpenter-provider-oci/pkg/apis/v1beta1"
	ocicache "github.com/oracle/karpenter-provider-oci/pkg/cache"
	"github.com/oracle/karpenter-provider-oci/pkg/fakes"
	"github.com/oracle/karpenter-provider-oci/pkg/providers/image"
	"github.com/oracle/karpenter-provider-oci/pkg/providers/instance"
	"github.com/oracle/karpenter-provider-oci/pkg/providers/instancetype"
	"github.com/oracle/karpenter-provider-oci/pkg/providers/kms"
	"github.com/oracle/karpenter-provider-oci/pkg/providers/network"
	"github.com/oracle/karpenter-provider-oci/pkg/providers/placement"
	ocicore "github.com/oracle/oci-go-sdk/v65/core"
	ociidentity "github.com/oracle/oci-go-sdk/v65/identity"
	"github.com/samber/lo"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/apimachinery/pkg/runtime"
	k8sversion "k8s.io/apimachinery/pkg/version"
	discoveryfake "k8s.io/client-go/discovery/fake"
	kubefake "k8s.io/client-go/kubernetes/fake"
	clientgotesting "k8s.io/client-go/testing"
	"k8s.io/client-go/tools/record"
	"k8s.io/utils/clock"
	v1 "sigs.k8s.io/karpenter/pkg/apis/v1"
	"sigs.k8s.io/karpenter/pkg/controllers/dynamicresources/deviceallocation"
	"sigs.k8s.io/karpenter/pkg/controllers/provisioning"
	"sigs.k8s.io/karpenter/pkg/controllers/state"
	"sigs.k8s.io/karpenter/pkg/events"
	coreoptions "sigs.k8s.io/karpenter/pkg/operator/options"
	"sigs.k8s.io/karpenter/pkg/state/virtualpods"
	coretest "sigs.k8s.io/karpenter/pkg/test"
	. "sigs.k8s.io/karpenter/pkg/test/expectations"
)

const (
	catalogZone      = "PHX-AD-1"
	catalogX86Shape  = "VM.Standard.E5.Flex"
	catalogArmShape  = "VM.Standard.A1.Flex"
	catalogBaseShape = "VM.Standard.E3.8"
)

type catalogIdentity struct{}

func (catalogIdentity) GetAdMap() map[string]string {
	return map[string]string{"tenancy:" + catalogZone: catalogZone}
}

func (catalogIdentity) ResolveCompartment(context.Context, string) (*ociidentity.Compartment, error) {
	return &ociidentity.Compartment{}, nil
}

func (catalogIdentity) GetLogicalAdPrefix() string { return "tenancy" }

func catalogFlexShape(name string) ocicore.Shape {
	return ocicore.Shape{
		Shape:       lo.ToPtr(name),
		IsFlexible:  lo.ToPtr(true),
		Ocpus:       lo.ToPtr(float32(1)),
		MemoryInGBs: lo.ToPtr(float32(16)),
		OcpuOptions: &ocicore.ShapeOcpuOptions{Min: lo.ToPtr(float32(1)), Max: lo.ToPtr(float32(94))},
		MemoryOptions: &ocicore.ShapeMemoryOptions{
			MinInGBs:            lo.ToPtr(float32(1)),
			MaxInGBs:            lo.ToPtr(float32(1049)),
			DefaultPerOcpuInGBs: lo.ToPtr(float32(16)),
			MinPerOcpuInGBs:     lo.ToPtr(float32(1)),
			MaxPerOcpuInGBs:     lo.ToPtr(float32(64)),
		},
		MaxVnicAttachments: lo.ToPtr(2),
	}
}

// newCatalogInstanceTypeProvider returns the real instance type provider serving the given shapes.
// It stops refreshing when the spec ends.
func newCatalogInstanceTypeProvider(shapes []ocicore.Shape, k8sMinor string,
	unavailable *ocicache.UnavailableOfferings, globalConfigs ...v1beta1.ShapeConfig) *instancetype.DefaultProvider {
	meta := instancetype.OciShapeMeta{Prices: lo.Map(shapes,
		func(s ocicore.Shape, _ int) instancetype.ShapePriceInfo {
			return instancetype.ShapePriceInfo{ShapeName: s.Shape, OcpuUnitPrice: 0.03, MemoryUnitPrice: 0.002}
		}), OneVcpuPerOcpuShapes: []string{catalogArmShape}}
	raw, err := json.Marshal(meta)
	Expect(err).ToNot(HaveOccurred())
	metaFile := filepath.Join(GinkgoT().TempDir(), "shape_meta.json")
	Expect(os.WriteFile(metaFile, raw, 0o600)).To(Succeed())

	kubeClientset := kubefake.NewClientset()
	discovery, ok := kubeClientset.Discovery().(*discoveryfake.FakeDiscovery)
	Expect(ok).To(BeTrue())
	discovery.FakedServerVersion = &k8sversion.Info{GitVersion: "v1." + k8sMinor + ".0"}
	// An empty minor version stands for a cluster whose version cannot be read.
	if k8sMinor == "" {
		discovery.PrependReactor("*", "*", func(clientgotesting.Action) (bool, runtime.Object, error) {
			return true, nil, errors.New("discovery failed")
		})
	}

	compute := &fakes.FakeCompute{
		OnListShapes: func(context.Context, ocicore.ListShapesRequest) (ocicore.ListShapesResponse, error) {
			return ocicore.ListShapesResponse{Items: shapes}, nil
		},
	}

	started := make(chan struct{})
	close(started)
	providerCtx, stop := context.WithCancel(ctx)
	DeferCleanup(stop)

	provider, err := instancetype.New(providerCtx, "us-phoenix-1", "compartment", compute, catalogIdentity{},
		kubeClientset, k8sClient, nil, nil, nil, metaFile, time.Hour, globalConfigs, nil, unavailable,
		nil, instancetype.VMMemoryOverheadConfig{}, started)
	Expect(err).ToNot(HaveOccurred())
	return provider
}

// catalogSuite runs the provisioner against a CloudProvider backed by the real instance type
// provider.
type catalogSuite struct {
	cp        *CloudProvider
	cluster   *state.Cluster
	prov      *provisioning.Provisioner
	ctx       context.Context
	nodeClass *v1beta1.OCINodeClass
	pool      *v1.NodePool
}

func newCatalogSuite(shapes []ocicore.Shape, configure func(*v1beta1.OCINodeClass),
	requirements ...v1.NodeSelectorRequirementWithMinValues) *catalogSuite {
	s := &catalogSuite{
		ctx:       coreoptions.ToContext(ctx, coretest.Options()),
		nodeClass: testReadyNodeClass(uniqueName("catalog")),
	}
	s.nodeClass.Spec.VolumeConfig = &v1beta1.VolumeConfig{BootVolumeConfig: &v1beta1.BootVolumeConfig{
		ImageConfig: &v1beta1.ImageConfig{ImageType: v1beta1.OKEImage, ImageId: lo.ToPtr("ocid1.image.123")},
	}}
	if configure != nil {
		configure(s.nodeClass)
	}

	provider := newCatalogInstanceTypeProvider(shapes, "31",
		ocicache.NewUnavailableOfferings(ocicache.UnavailableOfferingsTTL))
	Eventually(func() ([]*instancetype.OciInstanceType, error) {
		return provider.ListInstanceTypes(s.ctx, s.nodeClass, nil)
	}).ShouldNot(BeEmpty())

	s.cp = newUnitTestCloudProvider(unitTestCloudProviderOptions{
		kubeClient:           k8sClient,
		instanceTypeProvider: provider,
		instanceProvider: &FakeInstanceProvider{
			LaunchInstanceFn: func(_ context.Context, nc *v1.NodeClaim, _ *v1beta1.OCINodeClass,
				it *instancetype.OciInstanceType, _ *image.ImageResolveResult, _ *network.NetworkResolveResult,
				_ *kms.KmsKeyResolveResult, _ *placement.Proposal) (*instance.InstanceInfo, error) {
				return &instance.InstanceInfo{
					Instance: testInstanceWithShape(it.Shape, nc.Labels[v1.NodePoolLabelKey]),
				}, nil
			},
		},
	})

	clk := clock.RealClock{}
	recorder := events.NewRecorder(&record.FakeRecorder{})
	s.cluster = state.NewCluster(clk, k8sClient, s.cp)
	s.prov = provisioning.NewProvisioner(k8sClient, recorder, s.cp, s.cluster, clk,
		deviceallocation.NewController(k8sClient), virtualpods.NewVirtualPodCache(k8sClient))

	s.pool = fallbackTestNodePool(uniqueName("catalog-pool"), s.nodeClass.Name, 100)
	s.pool.Spec.Template.Spec.Requirements = append(s.pool.Spec.Template.Spec.Requirements, requirements...)
	ExpectApplied(s.ctx, k8sClient, s.nodeClass, s.pool)
	DeferCleanup(func() { ExpectDeleted(s.ctx, k8sClient, s.pool, s.nodeClass) })
	return s
}

// provision schedules a pod with the given requests and returns the labels of the NodeClaim the
// CloudProvider launched for it, or nil when the pod could not be scheduled.
func (s *catalogSuite) provision(cpu, memory string) map[string]string {
	pod := coretest.UnschedulablePod(coretest.PodOptions{ResourceRequirements: corev1.ResourceRequirements{
		Requests: corev1.ResourceList{
			corev1.ResourceCPU:    resource.MustParse(cpu),
			corev1.ResourceMemory: resource.MustParse(memory),
		},
	}})
	// A pod left pending would be batched into the next spec's scheduling round.
	DeferCleanup(func() { ExpectDeleted(s.ctx, k8sClient, pod) })
	binding := ExpectProvisioned(s.ctx, k8sClient, s.cluster, s.cp, s.prov, pod).Get(pod)
	if binding == nil || binding.NodeClaim == nil {
		return nil
	}
	return binding.NodeClaim.Labels
}

func requirement(key string, operator corev1.NodeSelectorOperator,
	values ...string) v1.NodeSelectorRequirementWithMinValues {
	return v1.NodeSelectorRequirementWithMinValues{Key: key, Operator: operator, Values: values}
}
