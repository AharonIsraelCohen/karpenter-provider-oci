/*
** Karpenter Provider OCI
**
** Copyright (c) 2026 Oracle and/or its affiliates.
** Licensed under the Universal Permissive License v 1.0 as shown at https://oss.oracle.com/licenses/upl/
 */

package nodeclasses

import (
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	ociv1beta1 "github.com/oracle/karpenter-provider-oci/pkg/apis/v1beta1"
	"github.com/oracle/karpenter-provider-oci/pkg/fakes"
	"github.com/samber/lo"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
)

var _ = Describe("OCINodeClass flexSizes validation", func() {
	const (
		exclusive = "At most one of shapeConfigs or flexSizes may be set"
		oneForm   = "must specify either mode, or both vcpus and memoryPerVcpuGbs"
		tooMany   = "vcpus and memoryPerVcpuGbs may produce at most 64 sizes"
	)
	auto := lo.ToPtr(ociv1beta1.FlexSizesModeAuto)
	sequence := func(n int) []int32 {
		return lo.RepeatBy(n, func(i int) int32 { return int32(i + 1) })
	}
	shapeConfigs := []*ociv1beta1.ShapeConfig{{Ocpus: lo.ToPtr(float32(1))}}

	create := func(flexSizes *ociv1beta1.FlexSizes, configs []*ociv1beta1.ShapeConfig) error {
		nodeClass := fakes.CreateBasicOciNodeClass()
		nodeClass.Spec.FlexSizes = flexSizes
		nodeClass.Spec.ShapeConfigs = configs
		err := k8sClient.Create(ctx, &nodeClass)
		if err == nil {
			DeferCleanup(func() { Expect(k8sClient.Delete(ctx, &nodeClass)).To(Succeed()) })
		}
		return err
	}

	DescribeTable("accepts",
		func(flexSizes *ociv1beta1.FlexSizes, configs []*ociv1beta1.ShapeConfig) {
			Expect(create(flexSizes, configs)).To(Succeed())
		},
		Entry("mode Auto", &ociv1beta1.FlexSizes{Mode: auto}, nil),
		Entry("both lists", &ociv1beta1.FlexSizes{VCPUs: []int32{16, 32}, MemoryPerVcpuGbs: []int32{3}}, nil),
		Entry("lists producing exactly 64 sizes",
			&ociv1beta1.FlexSizes{VCPUs: sequence(16), MemoryPerVcpuGbs: sequence(4)}, nil),
		Entry("shapeConfigs without flexSizes", nil, shapeConfigs),
	)

	DescribeTable("rejects",
		func(flexSizes *ociv1beta1.FlexSizes, configs []*ociv1beta1.ShapeConfig, message string) {
			err := create(flexSizes, configs)
			Expect(apierrors.IsInvalid(err)).To(BeTrue(), "%v", err)
			Expect(err.Error()).To(ContainSubstring(message))
		},
		Entry("flexSizes together with shapeConfigs",
			&ociv1beta1.FlexSizes{Mode: auto}, shapeConfigs, exclusive),
		Entry("an empty flexSizes", &ociv1beta1.FlexSizes{}, nil, oneForm),
		Entry("vcpus alone", &ociv1beta1.FlexSizes{VCPUs: []int32{4}}, nil, oneForm),
		Entry("memoryPerVcpuGbs alone", &ociv1beta1.FlexSizes{MemoryPerVcpuGbs: []int32{4}}, nil, oneForm),
		Entry("mode with a list", &ociv1beta1.FlexSizes{Mode: auto, VCPUs: []int32{4}}, nil, oneForm),
		Entry("an unknown mode",
			&ociv1beta1.FlexSizes{Mode: lo.ToPtr(ociv1beta1.FlexSizesMode("Manual"))}, nil, "Unsupported value"),
		Entry("a zero vCPU count",
			&ociv1beta1.FlexSizes{VCPUs: []int32{0}, MemoryPerVcpuGbs: []int32{4}}, nil, "greater than or equal to 1"),
		Entry("a zero memory ratio",
			&ociv1beta1.FlexSizes{VCPUs: []int32{4}, MemoryPerVcpuGbs: []int32{0}}, nil, "greater than or equal to 1"),
		Entry("duplicate vCPU counts",
			&ociv1beta1.FlexSizes{VCPUs: []int32{4, 4}, MemoryPerVcpuGbs: []int32{4}}, nil, "Duplicate value"),
		Entry("duplicate memory ratios",
			&ociv1beta1.FlexSizes{VCPUs: []int32{4}, MemoryPerVcpuGbs: []int32{4, 4}}, nil, "Duplicate value"),
		Entry("lists producing more than 64 sizes",
			&ociv1beta1.FlexSizes{VCPUs: sequence(13), MemoryPerVcpuGbs: sequence(5)}, nil, tooMany),
	)

	It("rejects adding flexSizes to a class which has shapeConfigs", func() {
		nodeClass := fakes.CreateBasicOciNodeClass()
		nodeClass.Spec.ShapeConfigs = shapeConfigs
		Expect(k8sClient.Create(ctx, &nodeClass)).To(Succeed())
		DeferCleanup(func() { Expect(k8sClient.Delete(ctx, &nodeClass)).To(Succeed()) })

		nodeClass.Spec.FlexSizes = &ociv1beta1.FlexSizes{Mode: auto}
		err := k8sClient.Update(ctx, &nodeClass)
		Expect(apierrors.IsInvalid(err)).To(BeTrue(), "%v", err)

		nodeClass.Spec.ShapeConfigs = nil
		Expect(k8sClient.Update(ctx, &nodeClass)).To(Succeed())
	})
})
