/*
** Karpenter Provider OCI
**
** Copyright (c) 2026 Oracle and/or its affiliates.
** Licensed under the Universal Permissive License v 1.0 as shown at https://oss.oracle.com/licenses/upl/
 */

package placement

import (
	"context"
	"errors"
	"testing"

	ociv1beta1 "github.com/oracle/karpenter-provider-oci/pkg/apis/v1beta1"
	"github.com/oracle/karpenter-provider-oci/pkg/providers/identity"
	"github.com/oracle/karpenter-provider-oci/pkg/providers/instancetype"
	"github.com/samber/lo"
	"github.com/stretchr/testify/assert"
	corev1 "k8s.io/api/core/v1"
	karpv1 "sigs.k8s.io/karpenter/pkg/apis/v1"
	"sigs.k8s.io/karpenter/pkg/cloudprovider"
	"sigs.k8s.io/karpenter/pkg/scheduling"
)

var errNoCapacity = errors.New("no capacity")

func isTestNoCapacity(err error) bool { return errors.Is(err, errNoCapacity) }

func onDemand(*instancetype.OciInstanceType) string { return "on-demand" }

// placements runs PlaceInstance and returns the availability domains launched in.
func placements(t *testing.T, state *LaunchState, it *instancetype.OciInstanceType,
	launchErr error) ([]string, error) {
	t.Helper()
	provider := &DefaultProvider{
		instancesByNodePool: make(map[string]*adFdSummary),
		identityProvider:    testIdentity{},
	}
	var ads []string
	err := provider.PlaceInstance(context.Background(), &karpv1.NodeClaim{}, &ociv1beta1.OCINodeClass{},
		it, state, func(p *Proposal) error {
			ads = append(ads, p.Ad)
			return launchErr
		})
	return ads, err
}

func size(ocpus, memory float32, ads ...string) *instancetype.OciInstanceType {
	return newInstanceType("VM.Standard.E5.Flex", lo.ToPtr(ocpus), lo.ToPtr(memory),
		lo.Map(ads, func(ad string, _ int) *cloudprovider.Offering { return newOffering(ad) }))
}

func TestPlaceInstanceSkipsSizesExpectedToHaveNoCapacity(t *testing.T) {
	state := NewLaunchState(0, isTestNoCapacity, onDemand)

	ads, err := placements(t, state, size(4, 32, "ad-1"), errNoCapacity)
	assert.ErrorIs(t, err, errNoCapacity)
	assert.Equal(t, []string{"PHX:ad-1"}, ads)

	// The same size and larger ones are not tried in that AD, other ADs still are.
	ads, err = placements(t, state, size(8, 64, "ad-1", "ad-2"), nil)
	assert.NoError(t, err)
	assert.Equal(t, []string{"PHX:ad-2"}, ads)

	ads, err = placements(t, state, size(4, 32, "ad-1"), nil)
	assert.ErrorIs(t, err, ErrNoProposalLeft)
	assert.Empty(t, ads)

	// A smaller size may still fit.
	for _, smaller := range []*instancetype.OciInstanceType{size(2, 64, "ad-1"), size(8, 16, "ad-1")} {
		ads, err = placements(t, state, smaller, nil)
		assert.NoError(t, err)
		assert.Equal(t, []string{"PHX:ad-1"}, ads)
	}

	// So may another shape.
	other := size(8, 64, "ad-1")
	other.Shape = "VM.Standard.E4.Flex"
	ads, err = placements(t, state, other, nil)
	assert.NoError(t, err)
	assert.Equal(t, []string{"PHX:ad-1"}, ads)
}

func TestPlaceInstanceKeepsSizesAfterOtherErrors(t *testing.T) {
	state := NewLaunchState(0, isTestNoCapacity, onDemand)

	_, err := placements(t, state, size(4, 32, "ad-1"), errors.New("limit exceeded"))
	assert.Error(t, err)

	ads, err := placements(t, state, size(8, 64, "ad-1"), nil)
	assert.NoError(t, err)
	assert.Equal(t, []string{"PHX:ad-1"}, ads)
}

func TestLaunchStateScopesByPlacement(t *testing.T) {
	capacityType := "on-demand"
	state := NewLaunchState(0, isTestNoCapacity, func(*instancetype.OciInstanceType) string { return capacityType })
	it := size(4, 32)
	failed := Proposal{Ad: "ad-1", ClusterPlacementGroupId: lo.ToPtr("group-a")}
	state.recordFailure(it, &failed, errNoCapacity)

	assert.True(t, state.expectsNoCapacity(it, &failed))
	for name, change := range map[string]func(*Proposal){
		"other AD":                      func(p *Proposal) { p.Ad = "ad-2" },
		"other cluster placement group": func(p *Proposal) { p.ClusterPlacementGroupId = lo.ToPtr("group-b") },
		"other fault domain":            func(p *Proposal) { p.Fd = lo.ToPtr("FAULT-DOMAIN-1") },
		"capacity reservation":          func(p *Proposal) { p.CapacityReservationId = lo.ToPtr("reservation") },
		"compute cluster":               func(p *Proposal) { p.ComputeClusterId = lo.ToPtr("cluster") },
	} {
		other := failed
		change(&other)
		assert.False(t, state.expectsNoCapacity(it, &other), name)
	}

	capacityType = "spot"
	assert.False(t, state.expectsNoCapacity(it, &failed), "other capacity type")
}

func TestPlaceInstanceLaunchesOnceForBothCapacityTypes(t *testing.T) {
	spot := func(*instancetype.OciInstanceType) string { return "spot" }
	state := NewLaunchState(5, isTestNoCapacity, spot)
	it := size(4, 32, "ad-1", "ad-2", "ad-3")
	for _, ad := range []string{"ad-1", "ad-2", "ad-3"} {
		offering := newOffering(ad)
		offering.Requirements[karpv1.CapacityTypeLabelKey] = scheduling.NewRequirement(karpv1.CapacityTypeLabelKey,
			corev1.NodeSelectorOpIn, karpv1.CapacityTypeSpot)
		it.Offerings = append(it.Offerings, offering)
	}

	ads, err := placements(t, state, it, errNoCapacity)

	assert.ErrorIs(t, err, errNoCapacity)
	assert.ElementsMatch(t, []string{"PHX:ad-1", "PHX:ad-2", "PHX:ad-3"}, ads)
	assert.False(t, state.Exhausted())
	assert.ElementsMatch(t, []launchScope{
		{shape: it.Shape, ad: "PHX:ad-1", capacityType: "spot"},
		{shape: it.Shape, ad: "PHX:ad-2", capacityType: "spot"},
		{shape: it.Shape, ad: "PHX:ad-3", capacityType: "spot"},
	}, lo.Keys(state.noCapacity))
}

type testIdentity struct{ identity.Provider }

func (testIdentity) GetLogicalAdPrefix() string { return "PHX" }
