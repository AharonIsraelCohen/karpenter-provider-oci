/*
** Karpenter Provider OCI
**
** Copyright (c) 2026 Oracle and/or its affiliates.
** Licensed under the Universal Permissive License v 1.0 as shown at https://oss.oracle.com/licenses/upl/
 */

package cache

import "github.com/samber/lo"

// FlexSize is the CPU and memory of a shape. It is used to tell which sizes of a shape are unlikely
// to launch after one of them found no host capacity: those which are at least as large.
type FlexSize struct {
	Ocpus       float32
	MemoryInGbs float32
}

// NewFlexSize returns the size for the given values, which are nil for fixed shapes. All fixed
// sizes compare as equal.
func NewFlexSize(ocpus, memoryInGbs *float32) FlexSize {
	return FlexSize{Ocpus: lo.FromPtr(ocpus), MemoryInGbs: lo.FromPtr(memoryInGbs)}
}

// AtLeast reports whether s needs no less CPU and no less memory than other.
func (s FlexSize) AtLeast(other FlexSize) bool {
	return s.Ocpus >= other.Ocpus && s.MemoryInGbs >= other.MemoryInGbs
}
