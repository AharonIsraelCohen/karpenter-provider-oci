/*
** Karpenter Provider OCI
**
** Copyright (c) 2026 Oracle and/or its affiliates.
** Licensed under the Universal Permissive License v 1.0 as shown at https://oss.oracle.com/licenses/upl/
 */

package cache

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/patrickmn/go-cache"
	"sigs.k8s.io/controller-runtime/pkg/log"
)

// UnavailableOfferings stores offerings that recently failed to launch because of host-capacity
// exhaustion. Offerings present in the cache are treated as unavailable (Available=false) when
// instance types are listed, so the scheduler routes around them (including spot->on-demand and
// cross-NodePool fallback) until the entry's TTL expires.
type UnavailableOfferings struct {
	cache *cache.Cache
	ttl   time.Duration
	// disabled reports whether the feature is turned off (ttl of 0). When disabled, MarkUnavailable
	// is a no-op and IsUnavailable always returns false, so Karpenter never routes around
	// capacity-exhausted offerings.
	disabled bool
	// floorLock serializes updates of the host capacity floors.
	floorLock sync.Mutex
}

// floorSize is one size which found no host capacity, remembered until expires.
type floorSize struct {
	size    FlexSize
	expires time.Time
}

// NewUnavailableOfferings creates the cache with the given TTL for how long an offering observed to
// be out of host capacity stays unavailable before Karpenter retries it.
//
// A ttl of 0 disables the feature entirely: offerings are never recorded as unavailable and
// IsUnavailable always returns false. A negative ttl is treated as invalid and falls back to
// UnavailableOfferingsTTL.
func NewUnavailableOfferings(ttl time.Duration) *UnavailableOfferings {
	if ttl == 0 {
		return &UnavailableOfferings{disabled: true}
	}
	if ttl < 0 {
		ttl = UnavailableOfferingsTTL
	}
	return &UnavailableOfferings{
		cache: cache.New(ttl, UnavailableOfferingsCleanupInterval),
		ttl:   ttl,
	}
}

// MarkUnavailable records the given offering as unavailable for the configured TTL. Calling it
// again for an already-cached offering refreshes the TTL. For flexible shapes, ocpu and memoryInGbs
// scope the entry to a specific CPU/memory configuration so that a failure for one config does not
// suppress every other config of the same shape; they are nil for fixed shapes.
//
// compartment scopes the entry to a single compartment. It should be set for compartment-scoped
// failures (OCI QuotaExceeded, an administrator-defined quota for a specific compartment and
// resource) so the offering is not suppressed for NodeClasses launching into other compartments.
// It must be empty for failures that apply regardless of compartment (host-capacity exhaustion and
// tenancy-scoped LimitExceeded service limits).
func (u *UnavailableOfferings) MarkUnavailable(ctx context.Context, shape string, ocpu, memoryInGbs *float32,
	zone, capacityType, compartment string) {
	if u.disabled {
		return
	}
	log.FromContext(ctx).WithValues(
		"shape", shape,
		"ocpu", flexResourceLogValue(ocpu),
		"memory-in-gbs", flexResourceLogValue(memoryInGbs),
		"zone", zone,
		"capacity-type", capacityType,
		"compartment", compartmentLogValue(compartment),
		"ttl", u.ttl,
	).Info("marking offering as unavailable")
	u.cache.SetDefault(u.key(shape, ocpu, memoryInGbs, zone, capacityType, compartment), struct{}{})
}

// MarkHostCapacityFloor records that a flexible shape found no host capacity at the given size, so
// that sizes at least as large are also unavailable for the configured TTL. It is only meaningful
// for host capacity, which is tenancy-wide, and does nothing for fixed shapes.
func (u *UnavailableOfferings) MarkHostCapacityFloor(ctx context.Context, shape string,
	ocpu, memoryInGbs *float32, zone, capacityType string) {
	if u.disabled || ocpu == nil || memoryInGbs == nil {
		return
	}
	size := NewFlexSize(ocpu, memoryInGbs)

	u.floorLock.Lock()
	defer u.floorLock.Unlock()

	now := time.Now()
	key := floorKey(shape, zone, capacityType)
	// Two sizes can be incomparable, such as more CPU with less memory, so keep each of them until
	// it expires or a size no larger than it is recorded. The stored slice is never modified, which
	// lets readers use it without the lock.
	floors := []floorSize{{size: size, expires: now.Add(u.ttl)}}
	for _, f := range u.floors(key) {
		if now.Before(f.expires) && !f.size.AtLeast(size) {
			floors = append(floors, f)
		}
	}
	log.FromContext(ctx).WithValues(
		"shape", shape,
		"ocpu", flexResourceLogValue(ocpu),
		"memory-in-gbs", flexResourceLogValue(memoryInGbs),
		"zone", zone,
		"capacity-type", capacityType,
		"ttl", u.ttl,
	).Info("marking sizes at least this large as unavailable")
	u.cache.SetDefault(key, floors)
}

// IsUnavailable returns true if the offering is currently cached as unavailable for the given
// compartment scope. Pass an empty compartment to check tenancy-wide entries (host capacity /
// LimitExceeded); pass the target compartment to check compartment-scoped entries (QuotaExceeded).
// A tenancy-wide check also covers the host capacity floors of flexible shapes.
func (u *UnavailableOfferings) IsUnavailable(shape string, ocpu, memoryInGbs *float32,
	zone, capacityType, compartment string) bool {
	if u.disabled {
		return false
	}
	if _, found := u.cache.Get(u.key(shape, ocpu, memoryInGbs, zone, capacityType, compartment)); found {
		return true
	}
	if compartment != "" || ocpu == nil || memoryInGbs == nil {
		return false
	}
	size, now := NewFlexSize(ocpu, memoryInGbs), time.Now()
	return slices.ContainsFunc(u.floors(floorKey(shape, zone, capacityType)), func(f floorSize) bool {
		return now.Before(f.expires) && size.AtLeast(f.size)
	})
}

func (u *UnavailableOfferings) floors(key string) []floorSize {
	value, found := u.cache.Get(key)
	if !found {
		return nil
	}
	floors, _ := value.([]floorSize)
	return floors
}

// floorKey cannot collide with the offering keys, which have more fields.
func floorKey(shape, zone, capacityType string) string {
	return fmt.Sprintf("floor:%s:%s:%s", capacityType, shape, zone)
}

func (u *UnavailableOfferings) Flush() {
	if u.disabled {
		return
	}
	u.cache.Flush()
}

// key returns the cache key for an offering. Format:
// <capacityType>:<shape>:<ocpu>:<memoryInGbs>:<zone>:<compartment>. The ocpu and memoryInGbs fields
// distinguish flexible-shape CPU/memory configurations and are empty for fixed shapes. compartment
// is empty for tenancy-wide entries and set for compartment-scoped (QuotaExceeded) entries.
func (u *UnavailableOfferings) key(shape string, ocpu, memoryInGbs *float32,
	zone, capacityType, compartment string) string {
	return fmt.Sprintf("%s:%s:%s:%s:%s:%s", capacityType, shape,
		flexResourceKeyValue(ocpu), flexResourceKeyValue(memoryInGbs), zone, compartment)
}

// flexResourceKeyValue renders a flexible-shape resource quantity for use in the cache key,
// returning an empty string when the quantity is unset (fixed shapes).
func flexResourceKeyValue(v *float32) string {
	if v == nil {
		return ""
	}
	return strconv.FormatFloat(float64(*v), 'f', -1, 32)
}

func flexResourceLogValue(v *float32) string {
	if v == nil {
		return "<nil>"
	}
	return flexResourceKeyValue(v)
}

// compartmentLogValue renders the compartment scope for logging, distinguishing tenancy-wide
// entries (empty compartment) from compartment-scoped entries.
func compartmentLogValue(compartment string) string {
	if compartment == "" {
		return "<tenancy-wide>"
	}
	return compartment
}
