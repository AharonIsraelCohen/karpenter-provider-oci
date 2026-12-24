/*
** Karpenter Provider OCI
**
** Copyright (c) 2026 Oracle and/or its affiliates.
** Licensed under the Universal Permissive License v 1.0 as shown at https://oss.oracle.com/licenses/upl/
 */

package cloudprovider

import (
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/oracle/karpenter-provider-oci/pkg/apis/v1beta1"
	ocicore "github.com/oracle/oci-go-sdk/v65/core"
	"github.com/samber/lo"
	corev1 "k8s.io/api/core/v1"
)

var _ = Describe("CloudProvider instance size labels", func() {
	sizes := func(nc *v1beta1.OCINodeClass) {
		for _, ocpus := range []float32{1, 4, 32, 40} {
			nc.Spec.ShapeConfigs = append(nc.Spec.ShapeConfigs,
				&v1beta1.ShapeConfig{Ocpus: lo.ToPtr(ocpus), MemoryInGbs: lo.ToPtr(ocpus * 8)})
		}
	}
	shapes := []ocicore.Shape{catalogFlexShape(catalogX86Shape)}

	It("launches only sizes inside the NodePool's instance-cpu bounds", func() {
		s := newCatalogSuite(shapes, sizes,
			requirement(v1beta1.OciInstanceCPU, corev1.NodeSelectorOpGt, "4"),
			requirement(v1beta1.OciInstanceCPU, corev1.NodeSelectorOpLt, "68"))

		// The 1 OCPU (2 vCPU) size fits the pod and is cheaper, but is below the lower bound.
		labels := s.provision("500m", "1Gi")
		Expect(labels).To(HaveKeyWithValue(v1beta1.OciInstanceCPU, "8"))
		Expect(labels).To(HaveKeyWithValue(v1beta1.OciInstanceMemory, "32768"))

		// Only the 40 OCPU (80 vCPU) size fits this pod, and it is above the upper bound.
		Expect(s.provision("70", "1Gi")).To(BeNil())
	})

	It("launches only sizes inside the NodePool's instance-memory bounds", func() {
		s := newCatalogSuite(shapes, sizes,
			requirement(v1beta1.OciInstanceMemory, corev1.NodeSelectorOpGt, "32768"))

		Expect(s.provision("500m", "1Gi")).To(HaveKeyWithValue(v1beta1.OciInstanceMemory, "262144"))
	})
})

var _ = Describe("CloudProvider flexSizes", func() {
	It("launches the cheapest built-in size which fits the pod and the NodePool's limits", func() {
		s := newCatalogSuite([]ocicore.Shape{catalogFlexShape(catalogX86Shape)},
			func(nc *v1beta1.OCINodeClass) {
				nc.Spec.FlexSizes = &v1beta1.FlexSizes{Mode: lo.ToPtr(v1beta1.FlexSizesModeAuto)}
			},
			requirement(v1beta1.OciInstanceCPU, corev1.NodeSelectorOpGt, "4"),
			requirement(v1beta1.OciInstanceCPU, corev1.NodeSelectorOpLt, "68"))

		labels := s.provision("6", "20Gi")
		Expect(labels).To(HaveKeyWithValue(corev1.LabelInstanceTypeStable, catalogX86Shape+".4o.32g.1_1b"))
		Expect(labels).To(HaveKeyWithValue(v1beta1.OciInstanceCPU, "8"))
	})
})
