/*
** Karpenter Provider OCI
**
** Copyright (c) 2026 Oracle and/or its affiliates.
** Licensed under the Universal Permissive License v 1.0 as shown at https://oss.oracle.com/licenses/upl/
 */

package placement

import (
	"slices"

	"github.com/oracle/karpenter-provider-oci/pkg/cache"
	"github.com/oracle/karpenter-provider-oci/pkg/providers/instancetype"
	"github.com/samber/lo"
)

// LaunchState is what one CloudProvider.Create call remembers about its failed launches, across all
// the instance types and placement proposals it tries. It is not safe for concurrent use. A nil
// LaunchState sets no limits.
type LaunchState struct {
	maxFailedLaunches int
	failedLaunches    int
	isNoCapacity      func(error) bool
	capacityType      func(*instancetype.OciInstanceType) string
	// noCapacity holds the sizes which found no host capacity.
	noCapacity map[launchScope][]cache.FlexSize
}

// launchScope is where a launch was attempted. The placement restrictions are part of it because a
// failure inside one of them, such as a full cluster placement group, says nothing about another.
type launchScope struct {
	shape, ad, capacityType                                              string
	fd, capacityReservationId, clusterPlacementGroupId, computeClusterId string
}

func scopeOf(shape string, p *Proposal, capacityType string) launchScope {
	return launchScope{
		shape:                   shape,
		ad:                      p.Ad,
		capacityType:            capacityType,
		fd:                      lo.FromPtr(p.Fd),
		capacityReservationId:   lo.FromPtr(p.CapacityReservationId),
		clusterPlacementGroupId: lo.FromPtr(p.ClusterPlacementGroupId),
		computeClusterId:        lo.FromPtr(p.ComputeClusterId),
	}
}

// NewLaunchState returns the state for one Create call. maxFailedLaunches limits the number of
// failed launch calls, 0 means no limit. isNoCapacity tells a host capacity shortage from other
// launch errors. capacityType is the capacity type a launch of an instance type uses.
func NewLaunchState(maxFailedLaunches int, isNoCapacity func(error) bool,
	capacityType func(*instancetype.OciInstanceType) string) *LaunchState {
	return &LaunchState{
		maxFailedLaunches: maxFailedLaunches,
		isNoCapacity:      isNoCapacity,
		capacityType:      capacityType,
		noCapacity:        make(map[launchScope][]cache.FlexSize),
	}
}

// Exhausted reports whether no further launch may be attempted.
func (s *LaunchState) Exhausted() bool {
	return s != nil && s.maxFailedLaunches > 0 && s.failedLaunches >= s.maxFailedLaunches
}

func (s *LaunchState) recordFailure(it *instancetype.OciInstanceType, p *Proposal, err error) {
	if s == nil {
		return
	}
	s.failedLaunches++
	if s.isNoCapacity != nil && s.isNoCapacity(err) {
		scope := s.scope(it, p)
		s.noCapacity[scope] = append(s.noCapacity[scope], cache.NewFlexSize(it.Ocpu, it.MemoryInGbs))
	}
}

// expectsNoCapacity reports whether a size no larger than this one already found no host capacity
// where the proposal would launch.
func (s *LaunchState) expectsNoCapacity(it *instancetype.OciInstanceType, p *Proposal) bool {
	if s == nil {
		return false
	}
	size := cache.NewFlexSize(it.Ocpu, it.MemoryInGbs)
	return slices.ContainsFunc(s.noCapacity[s.scope(it, p)], size.AtLeast)
}

func (s *LaunchState) scope(it *instancetype.OciInstanceType, p *Proposal) launchScope {
	return scopeOf(it.Shape, p, s.capacityType(it))
}
