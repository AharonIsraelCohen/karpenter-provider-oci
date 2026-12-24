/*
** Karpenter Provider OCI
**
** Copyright (c) 2026 Oracle and/or its affiliates.
** Licensed under the Universal Permissive License v 1.0 as shown at https://oss.oracle.com/licenses/upl/
 */

package instancetype

import (
	"context"
	"testing"
	"time"

	"github.com/coreos/go-semver/semver"
	ociv1beta1 "github.com/oracle/karpenter-provider-oci/pkg/apis/v1beta1"
	"github.com/oracle/karpenter-provider-oci/pkg/cache"
	"github.com/oracle/karpenter-provider-oci/pkg/providers/capacityreservation"
	ocicore "github.com/oracle/oci-go-sdk/v65/core"
	"github.com/samber/lo"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	v1 "k8s.io/api/core/v1"
	k8sversion "k8s.io/apimachinery/pkg/version"
	discoveryfake "k8s.io/client-go/discovery/fake"
	kubefake "k8s.io/client-go/kubernetes/fake"
	corev1 "sigs.k8s.io/karpenter/pkg/apis/v1"
)

const (
	testX86FlexShape = "VM.Standard.E5.Flex"
	testArmFlexShape = "VM.Standard.A1.Flex"
)

func flexTestShape(name string, maxOcpus, maxMemory, maxPerOcpu float32) *ocicore.Shape {
	return &ocicore.Shape{
		Shape:      lo.ToPtr(name),
		IsFlexible: lo.ToPtr(true),
		OcpuOptions: &ocicore.ShapeOcpuOptions{
			Min: lo.ToPtr(float32(1)), Max: lo.ToPtr(maxOcpus),
		},
		MemoryOptions: &ocicore.ShapeMemoryOptions{
			MinInGBs:            lo.ToPtr(float32(1)),
			MaxInGBs:            lo.ToPtr(maxMemory),
			DefaultPerOcpuInGBs: lo.ToPtr(float32(16)),
			MinPerOcpuInGBs:     lo.ToPtr(float32(1)),
			MaxPerOcpuInGBs:     lo.ToPtr(maxPerOcpu),
		},
		MaxVnicAttachments: lo.ToPtr(24),
		MaxVnicAttachmentOptions: &ocicore.ShapeMaxVnicAttachmentOptions{
			Min: lo.ToPtr(2), Max: lo.ToPtr(float32(24)), DefaultPerOcpu: lo.ToPtr(float32(1)),
		},
	}
}

func flexTestProvider() *DefaultProvider {
	price := func(shape string) *ShapePriceInfo {
		return &ShapePriceInfo{ShapeName: lo.ToPtr(shape), OcpuUnitPrice: 0.03, MemoryUnitPrice: 0.002}
	}
	return &DefaultProvider{
		k8sVersion: semver.New("1.31.0"),
		shapeToPrice: map[string]*ShapePriceInfo{
			"VM.STANDARD.E5.FLEX": price(testX86FlexShape),
			"VM.STANDARD.A1.FLEX": price(testArmFlexShape),
		},
		oneVcpuPerOcpuShapes: map[string]struct{}{"VM.STANDARD.A1.FLEX": {}},
	}
}

func flexSizesNodeClass(flexSizes *ociv1beta1.FlexSizes) *ociv1beta1.OCINodeClass {
	return &ociv1beta1.OCINodeClass{Spec: ociv1beta1.OCINodeClassSpec{
		NetworkConfig: &ociv1beta1.NetworkConfig{},
		VolumeConfig:  &ociv1beta1.VolumeConfig{BootVolumeConfig: &ociv1beta1.BootVolumeConfig{}},
		FlexSizes:     flexSizes,
	}}
}

func autoFlexSizes() *ociv1beta1.FlexSizes {
	return &ociv1beta1.FlexSizes{Mode: lo.ToPtr(ociv1beta1.FlexSizesModeAuto)}
}

func flexInstanceTypes(t *testing.T, p *DefaultProvider, shape *ocicore.Shape,
	nodeClass *ociv1beta1.OCINodeClass) []*OciInstanceType {
	t.Helper()
	its, err := p.makeInstanceTypes(context.Background(),
		&ShapeAndAd{Shape: shape, Ads: []string{"tenancy:PHX-AD-1"}}, nodeClass, nil)
	require.NoError(t, err)
	return its
}

func instanceTypeNames(its []*OciInstanceType) []string {
	return lo.Map(its, func(it *OciInstanceType, _ int) string { return it.Name })
}

func TestFlexSizesAuto(t *testing.T) {
	cases := []struct {
		shape       *ocicore.Shape
		vcpuPerOcpu float32
		names       []string
	}{
		{
			shape:       flexTestShape(testX86FlexShape, 94, 1049, 64),
			vcpuPerOcpu: 2,
			names: []string{
				"1o.4g", "1o.8g", "1o.16g",
				"2o.8g", "2o.16g", "2o.32g",
				"4o.16g", "4o.32g", "4o.64g",
				"8o.32g", "8o.64g", "8o.128g",
				"16o.64g", "16o.128g", "16o.256g",
				"24o.96g", "24o.192g", "24o.384g",
				"32o.128g", "32o.256g", "32o.512g",
			},
		},
		{
			shape:       flexTestShape(testArmFlexShape, 80, 512, 64),
			vcpuPerOcpu: 1,
			names: []string{
				"2o.4g", "2o.8g", "2o.16g",
				"4o.8g", "4o.16g", "4o.32g",
				"8o.16g", "8o.32g", "8o.64g",
				"16o.32g", "16o.64g", "16o.128g",
				"32o.64g", "32o.128g", "32o.256g",
				"48o.96g", "48o.192g", "48o.384g",
				"64o.128g", "64o.256g", "64o.512g",
			},
		},
	}
	for _, tc := range cases {
		t.Run(*tc.shape.Shape, func(t *testing.T) {
			its := flexInstanceTypes(t, flexTestProvider(), tc.shape, flexSizesNodeClass(autoFlexSizes()))
			assert.Equal(t, lo.Map(tc.names, func(size string, _ int) string {
				return *tc.shape.Shape + "." + size + ".1_1b"
			}), instanceTypeNames(its))

			for _, it := range its {
				ocpus, memory := *it.Ocpu, *it.MemoryInGbs
				assert.Equal(t, int64(ocpus*tc.vcpuPerOcpu), it.Capacity.Cpu().Value(), it.Name)
				assert.Equal(t, memoryCapacityMiB(tc.shape, memory, VMMemoryOverheadConfig{})*1024*1024,
					it.Capacity.Memory().Value(), it.Name)
				require.Len(t, it.Offerings, 1, it.Name)
				assert.True(t, it.Offerings[0].Available, it.Name)
				assert.InDelta(t, 0.03*float64(ocpus)+0.002*float64(memory), it.Offerings[0].Price, 1e-9, it.Name)
				assert.Equal(t, ociv1beta1.BASELINE_1_1, *it.BaselineOcpuUtilization, it.Name)
				assert.True(t, it.SupportShapeConfig, it.Name)
			}
		})
	}
}

func TestFlexSizesOverrideSkipsUnsupportedSizes(t *testing.T) {
	cases := []struct {
		name      string
		shape     *ocicore.Shape
		flexSizes *ociv1beta1.FlexSizes
		expected  []string
	}{
		{
			name:      "vcpus which are not whole OCPUs",
			shape:     flexTestShape(testX86FlexShape, 94, 1049, 64),
			flexSizes: &ociv1beta1.FlexSizes{VCPUs: []int32{3, 4}, MemoryPerVcpuGbs: []int32{3}},
			expected:  []string{"2o.12g"},
		},
		{
			name:      "OCPUs above the shape maximum",
			shape:     flexTestShape(testX86FlexShape, 4, 1049, 64),
			flexSizes: &ociv1beta1.FlexSizes{VCPUs: []int32{8, 16}, MemoryPerVcpuGbs: []int32{2}},
			expected:  []string{"4o.16g"},
		},
		{
			name:      "memory above the shape maximum",
			shape:     flexTestShape(testX86FlexShape, 94, 64, 64),
			flexSizes: &ociv1beta1.FlexSizes{VCPUs: []int32{16}, MemoryPerVcpuGbs: []int32{4, 8}},
			expected:  []string{"8o.64g"},
		},
		{
			// 8 GB per vCPU is 16 GB per OCPU on x86.
			name:      "memory above the per OCPU maximum",
			shape:     flexTestShape(testX86FlexShape, 94, 1049, 8),
			flexSizes: &ociv1beta1.FlexSizes{VCPUs: []int32{4}, MemoryPerVcpuGbs: []int32{4, 8}},
			expected:  []string{"2o.16g"},
		},
		{
			name: "memory below the per OCPU minimum",
			shape: func() *ocicore.Shape {
				s := flexTestShape(testX86FlexShape, 94, 1049, 64)
				s.MemoryOptions.MinPerOcpuInGBs = lo.ToPtr(float32(6))
				return s
			}(),
			flexSizes: &ociv1beta1.FlexSizes{VCPUs: []int32{4}, MemoryPerVcpuGbs: []int32{2, 4}},
			expected:  []string{"2o.16g"},
		},
		{
			name: "per OCPU limits not reported",
			shape: func() *ocicore.Shape {
				s := flexTestShape(testX86FlexShape, 94, 1049, 8)
				s.MemoryOptions.MinPerOcpuInGBs, s.MemoryOptions.MaxPerOcpuInGBs = nil, nil
				return s
			}(),
			flexSizes: &ociv1beta1.FlexSizes{VCPUs: []int32{2}, MemoryPerVcpuGbs: []int32{32}},
			expected:  []string{"1o.64g"},
		},
		{
			name:      "nothing fits",
			shape:     flexTestShape(testX86FlexShape, 4, 1049, 64),
			flexSizes: &ociv1beta1.FlexSizes{VCPUs: []int32{64}, MemoryPerVcpuGbs: []int32{2}},
			expected:  []string{},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			its := flexInstanceTypes(t, flexTestProvider(), tc.shape, flexSizesNodeClass(tc.flexSizes))
			assert.Equal(t, lo.Map(tc.expected, func(size string, _ int) string {
				return *tc.shape.Shape + "." + size + ".1_1b"
			}), instanceTypeNames(its))
		})
	}
}

func TestFlexSizesPrecedence(t *testing.T) {
	shape := flexTestShape(testX86FlexShape, 94, 1049, 64)
	config := func(ocpus float32) []*ociv1beta1.ShapeConfig {
		return []*ociv1beta1.ShapeConfig{{Ocpus: lo.ToPtr(ocpus), MemoryInGbs: lo.ToPtr(float32(32))}}
	}
	override := &ociv1beta1.FlexSizes{VCPUs: []int32{8}, MemoryPerVcpuGbs: []int32{2}}

	cases := []struct {
		name         string
		shapeConfigs []*ociv1beta1.ShapeConfig
		flexSizes    *ociv1beta1.FlexSizes
		global       []*ociv1beta1.ShapeConfig
		expected     []string
	}{
		{"class shapeConfigs win", config(1), override, config(2), []string{"VM.Standard.E5.Flex.1o.32g.1_1b"}},
		{"class flexSizes replace the global configs", nil, override, config(2),
			[]string{"VM.Standard.E5.Flex.4o.16g.1_1b"}},
		{"global configs apply without class settings", nil, nil, config(2),
			[]string{"VM.Standard.E5.Flex.2o.32g.1_1b"}},
		{"no configs at all", nil, nil, nil, []string{}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := flexTestProvider()
			p.GlobalShapeConfigs = tc.global
			nodeClass := flexSizesNodeClass(tc.flexSizes)
			nodeClass.Spec.ShapeConfigs = tc.shapeConfigs
			assert.Equal(t, tc.expected, instanceTypeNames(flexInstanceTypes(t, p, shape, nodeClass)))
		})
	}
}

func TestFlexSizesAreNotOfferedBelowKubernetes131(t *testing.T) {
	p := flexTestProvider()
	p.k8sVersion = semver.New("1.30.5")
	// The global configs must not stand in for the class's flexSizes.
	p.GlobalShapeConfigs = []*ociv1beta1.ShapeConfig{{Ocpus: lo.ToPtr(float32(1))}}

	assert.Empty(t, flexInstanceTypes(t, p, flexTestShape(testX86FlexShape, 94, 1049, 64),
		flexSizesNodeClass(autoFlexSizes())))
}

func TestFlexSizesCannotBeLaunchedUntilTheKubernetesVersionIsRead(t *testing.T) {
	p := flexTestProvider()
	p.k8sVersion = nil
	p.unavailableOfferings = cache.NewUnavailableOfferings(time.Minute)
	p.capacityReservationProvider = &fakeCapacityReservationProvider{
		results: []capacityreservation.ResolveResult{{
			Ocid: "ocid1.capacityreservation.oc1..res",
			Ad:   "tenancy:PHX-AD-1",
			ShapeAvailabilities: []capacityreservation.ShapeAvailability{{
				Shape: testX86FlexShape, Total: 2,
				Ocpu: lo.ToPtr(float32(4)), MemoryInGbs: lo.ToPtr(float32(32)),
			}},
		}},
	}
	nodeClass := flexSizesNodeClass(&ociv1beta1.FlexSizes{VCPUs: []int32{8, 16}, MemoryPerVcpuGbs: []int32{4}})
	nodeClass.Spec.CapacityReservationConfigs = []*ociv1beta1.CapacityReservationConfig{{}}
	shape := flexTestShape(testX86FlexShape, 94, 1049, 64)

	unknown := flexInstanceTypes(t, p, shape, nodeClass)

	// The on-demand and the reserved offering are both listed, neither can be launched.
	require.Len(t, unknown, 2)
	require.Len(t, unknown[0].Offerings, 2)
	for _, it := range unknown {
		assert.Empty(t, it.Offerings.Available(), it.Name)
	}

	clientset := kubefake.NewClientset()
	discovery, ok := clientset.Discovery().(*discoveryfake.FakeDiscovery)
	require.True(t, ok)
	discovery.FakedServerVersion = &k8sversion.Info{GitVersion: "v1.31.0"}
	p.kubernetesInterface = clientset
	require.NoError(t, p.refreshClusterVersion(context.Background()))

	known := flexInstanceTypes(t, p, shape, nodeClass)

	assert.Equal(t, instanceTypeNames(unknown), instanceTypeNames(known))
	require.Len(t, known[0].Offerings, 2)
	for _, it := range known {
		assert.Len(t, it.Offerings.Available(), len(it.Offerings), it.Name)
	}
}

func TestFlexSizesHonourSecondaryVnicLimit(t *testing.T) {
	nodeClass := flexSizesNodeClass(&ociv1beta1.FlexSizes{VCPUs: []int32{2, 4, 8}, MemoryPerVcpuGbs: []int32{4}})
	// Three secondary VNICs need a shape with four, which takes three OCPUs.
	nodeClass.Spec.NetworkConfig.SecondaryVnicConfigs = []*ociv1beta1.SecondaryVnicConfig{{}, {}, {}}

	its := flexInstanceTypes(t, flexTestProvider(), flexTestShape(testX86FlexShape, 94, 1049, 64), nodeClass)

	assert.Equal(t, map[string]bool{
		"VM.Standard.E5.Flex.1o.8g.1_1b":  false,
		"VM.Standard.E5.Flex.2o.16g.1_1b": false,
		"VM.Standard.E5.Flex.4o.32g.1_1b": true,
	}, lo.SliceToMap(its, func(it *OciInstanceType) (string, bool) {
		return it.Name, len(it.Offerings.Available()) > 0
	}))
}

func TestFlexSizesReservationMatchesExactSizeOnly(t *testing.T) {
	p := flexTestProvider()
	p.capacityReservationProvider = &fakeCapacityReservationProvider{
		results: []capacityreservation.ResolveResult{{
			Ocid: "ocid1.capacityreservation.oc1..res",
			Ad:   "tenancy:PHX-AD-1",
			ShapeAvailabilities: []capacityreservation.ShapeAvailability{{
				Shape: testX86FlexShape, Total: 2,
				Ocpu: lo.ToPtr(float32(4)), MemoryInGbs: lo.ToPtr(float32(32)),
			}},
		}},
	}
	nodeClass := flexSizesNodeClass(&ociv1beta1.FlexSizes{VCPUs: []int32{8, 16}, MemoryPerVcpuGbs: []int32{4}})
	nodeClass.Spec.CapacityReservationConfigs = []*ociv1beta1.CapacityReservationConfig{{}}

	its := flexInstanceTypes(t, p, flexTestShape(testX86FlexShape, 94, 1049, 64), nodeClass)

	capacityTypes := func(it *OciInstanceType) []string {
		values := it.Requirements.Get(corev1.CapacityTypeLabelKey).Values()
		return lo.Uniq(values)
	}
	require.Len(t, its, 2)
	assert.ElementsMatch(t, []string{corev1.CapacityTypeOnDemand, corev1.CapacityTypeReserved},
		capacityTypes(its[0]))
	assert.Equal(t, []string{corev1.CapacityTypeOnDemand}, capacityTypes(its[1]))
	assert.Equal(t, v1.NodeSelectorOpDoesNotExist,
		its[1].Requirements.Get(ociv1beta1.ReservationIDLabel).Operator())
}
