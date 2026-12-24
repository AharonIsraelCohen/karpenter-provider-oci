/*
** Karpenter Provider OCI
**
** Copyright (c) 2026 Oracle and/or its affiliates.
** Licensed under the Universal Permissive License v 1.0 as shown at https://oss.oracle.com/licenses/upl/
 */

package cache

import (
	"context"
	"testing"
	"time"

	"github.com/samber/lo"
	"github.com/stretchr/testify/assert"
)

const (
	floorShape = "VM.Standard.E5.Flex"
	floorZone  = "PHX-AD-1"
	onDemand   = "on-demand"
)

func unavailableAt(u *UnavailableOfferings, ocpus, memory float32) bool {
	return u.IsUnavailable(floorShape, &ocpus, &memory, floorZone, onDemand, "")
}

func markFloor(u *UnavailableOfferings, ocpus, memory float32) {
	u.MarkHostCapacityFloor(context.Background(), floorShape, &ocpus, &memory, floorZone, onDemand)
}

func TestHostCapacityFloor(t *testing.T) {
	u := NewUnavailableOfferings(time.Minute)
	markFloor(u, 4, 32)

	assert.True(t, unavailableAt(u, 4, 32), "the recorded size")
	assert.True(t, unavailableAt(u, 8, 32), "more CPU")
	assert.True(t, unavailableAt(u, 4, 64), "more memory")
	assert.True(t, unavailableAt(u, 8, 64), "more of both")
	assert.False(t, unavailableAt(u, 2, 32), "less CPU")
	assert.False(t, unavailableAt(u, 4, 16), "less memory")
	assert.False(t, unavailableAt(u, 8, 16), "incomparable")

	ocpus, memory := lo.ToPtr(float32(8)), lo.ToPtr(float32(64))
	assert.False(t, u.IsUnavailable("VM.Standard.E4.Flex", ocpus, memory, floorZone, onDemand, ""), "other shape")
	assert.False(t, u.IsUnavailable(floorShape, ocpus, memory, "PHX-AD-2", onDemand, ""), "other zone")
	assert.False(t, u.IsUnavailable(floorShape, ocpus, memory, floorZone, "spot", ""), "other capacity type")
	// The floor is tenancy-wide, so it is found by the tenancy-wide check only.
	assert.False(t, u.IsUnavailable(floorShape, ocpus, memory, floorZone, onDemand, "compartment"))

	u.Flush()
	assert.False(t, unavailableAt(u, 4, 32))
}

func TestHostCapacityFloorKeepsIncomparableSizes(t *testing.T) {
	u := NewUnavailableOfferings(time.Minute)
	markFloor(u, 4, 64)
	markFloor(u, 8, 16)

	assert.True(t, unavailableAt(u, 4, 64))
	assert.True(t, unavailableAt(u, 8, 16))
	assert.False(t, unavailableAt(u, 4, 32))

	markFloor(u, 2, 8)
	assert.True(t, unavailableAt(u, 4, 32), "a smaller size covers both")
	assert.Len(t, u.floors(floorKey(floorShape, floorZone, onDemand)), 1)
}

func TestHostCapacityFloorExpires(t *testing.T) {
	u := NewUnavailableOfferings(100 * time.Millisecond)
	markFloor(u, 4, 32)
	assert.True(t, unavailableAt(u, 8, 64))

	assert.Eventually(t, func() bool { return !unavailableAt(u, 8, 64) }, time.Second, 10*time.Millisecond)
}

func TestHostCapacityFloorExpiresPerSize(t *testing.T) {
	u := NewUnavailableOfferings(200 * time.Millisecond)
	markFloor(u, 4, 64)
	time.Sleep(120 * time.Millisecond)
	// Recording an incomparable size must not extend the first one.
	markFloor(u, 8, 16)

	assert.Eventually(t, func() bool { return !unavailableAt(u, 4, 64) }, time.Second, 10*time.Millisecond)
	assert.True(t, unavailableAt(u, 8, 16))
}

func TestHostCapacityFloorIgnoredWhenDisabledOrFixed(t *testing.T) {
	disabled := NewUnavailableOfferings(0)
	markFloor(disabled, 4, 32)
	assert.False(t, unavailableAt(disabled, 8, 64))

	u := NewUnavailableOfferings(time.Minute)
	u.MarkHostCapacityFloor(context.Background(), "BM.Standard.E5.192", nil, nil, floorZone, onDemand)
	assert.False(t, u.IsUnavailable("BM.Standard.E5.192", nil, nil, floorZone, onDemand, ""))
}
