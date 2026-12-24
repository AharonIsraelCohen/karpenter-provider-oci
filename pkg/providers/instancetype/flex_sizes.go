/*
** Karpenter Provider OCI
**
** Copyright (c) 2026 Oracle and/or its affiliates.
** Licensed under the Universal Permissive License v 1.0 as shown at https://oss.oracle.com/licenses/upl/
 */

package instancetype

import (
	"context"

	ociv1beta1 "github.com/oracle/karpenter-provider-oci/pkg/apis/v1beta1"
	ocicore "github.com/oracle/oci-go-sdk/v65/core"
	"github.com/samber/lo"
	"sigs.k8s.io/controller-runtime/pkg/log"
)

// The sizes offered by flexSizes mode Auto.
var (
	autoFlexVcpus            = []int32{2, 4, 8, 16, 32, 48, 64}
	autoFlexMemoryPerVcpuGbs = []int32{2, 4, 8}
)

// flexSizeShapeConfigs expands flexSizes into the shape configs which the flexible shape can run.
// The caller must hold p.lock for reading.
func (p *DefaultProvider) flexSizeShapeConfigs(ctx context.Context, shape *ocicore.Shape,
	flexSizes *ociv1beta1.FlexSizes) []*ociv1beta1.ShapeConfig {
	// Unlike a shapeConfigs list, the generated sizes are not cut to their first entry: that would
	// leave only the smallest size. A cluster known to be older offers none. While the version is
	// unknown the sizes are listed, with no available offering, so that their nodes do not drift.
	if p.k8sVersion != nil && p.k8sVersion.Minor < minK8sMinorForMultiFlex {
		log.FromContext(ctx).V(1).Info("flexSizes requires Kubernetes v1.31+; not offering flexible shape",
			"operation", "list_flex_shape",
			"shape", *shape.Shape,
			"clusterVersion", p.k8sVersion.String())
		return nil
	}

	vcpus, memoryPerVcpuGbs := flexSizes.VCPUs, flexSizes.MemoryPerVcpuGbs
	if lo.FromPtr(flexSizes.Mode) == ociv1beta1.FlexSizesModeAuto {
		vcpus, memoryPerVcpuGbs = autoFlexVcpus, autoFlexMemoryPerVcpuGbs
	}

	vcpuPerOcpu := p.vcpu(shape, 1)
	configs := make([]*ociv1beta1.ShapeConfig, 0, len(vcpus)*len(memoryPerVcpuGbs))
	for _, vcpu := range vcpus {
		ocpus := float32(vcpu) / vcpuPerOcpu
		for _, ratio := range memoryPerVcpuGbs {
			memory := float32(vcpu) * float32(ratio)
			if !shapeSupportsSize(shape, ocpus, memory) {
				log.FromContext(ctx).V(1).Info("size is not supported by shape, skipping",
					"operation", "list_flex_shape",
					"shape", *shape.Shape, "vcpus", vcpu, "memoryInGbs", memory)
				continue
			}
			configs = append(configs, &ociv1beta1.ShapeConfig{Ocpus: &ocpus, MemoryInGbs: &memory})
		}
	}
	return configs
}

// shapeSupportsSize reports whether a flexible shape accepts a whole number of OCPUs with the given
// memory, including the limits on memory per OCPU.
func shapeSupportsSize(shape *ocicore.Shape, ocpus, memoryInGbs float32) bool {
	cpu, memory := shape.OcpuOptions, shape.MemoryOptions
	if cpu == nil || memory == nil || ocpus != float32(int(ocpus)) {
		return false
	}
	return within(ocpus, cpu.Min, cpu.Max) &&
		within(memoryInGbs, memory.MinInGBs, memory.MaxInGBs) &&
		within(memoryInGbs/ocpus, memory.MinPerOcpuInGBs, memory.MaxPerOcpuInGBs)
}

// within reports whether value lies between the bounds. An unset bound does not limit it.
func within(value float32, minimum, maximum *float32) bool {
	return (minimum == nil || value >= *minimum) && (maximum == nil || value <= *maximum)
}
