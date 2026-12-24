/*
** Karpenter Provider OCI
**
** Copyright (c) 2026 Oracle and/or its affiliates.
** Licensed under the Universal Permissive License v 1.0 as shown at https://oss.oracle.com/licenses/upl/
 */

package cloudprovider

import (
	"context"
	"errors"
	"fmt"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/oracle/karpenter-provider-oci/pkg/apis/v1beta1"
	"github.com/oracle/karpenter-provider-oci/pkg/providers/capacityreservation"
	"github.com/oracle/karpenter-provider-oci/pkg/providers/image"
	"github.com/oracle/karpenter-provider-oci/pkg/providers/instance"
	"github.com/oracle/karpenter-provider-oci/pkg/providers/instancetype"
	"github.com/oracle/karpenter-provider-oci/pkg/providers/kms"
	"github.com/oracle/karpenter-provider-oci/pkg/providers/network"
	"github.com/oracle/karpenter-provider-oci/pkg/providers/placement"
	"github.com/oracle/karpenter-provider-oci/pkg/utils"
	v1 "sigs.k8s.io/karpenter/pkg/apis/v1"
	"sigs.k8s.io/karpenter/pkg/cloudprovider"
)

var launchTestAds = []string{"PHX-AD-1", "PHX-AD-2", "PHX-AD-3"}

// launchTestInstanceType is a flex size offered on demand in three availability domains.
func launchTestInstanceType(shape string, ocpu, memory float32, price float64) *instancetype.OciInstanceType {
	name := fmt.Sprintf("%s.%.0fo.%.0fg.1_1b", shape, ocpu, memory)
	it := testFlexConfigInstanceType(shape, name, ocpu, memory, price)
	it.Offerings = nil
	for _, ad := range launchTestAds {
		it.Offerings = append(it.Offerings, createOffering(shape, v1.CapacityTypeOnDemand, ad, price))
	}
	return it
}

// launchRecorder is a CloudProvider with the real placement provider, so that both the instance type
// loop and the availability domain loop run. Its launch calls are recorded and fail as fail says.
type launchRecorder struct {
	cp       *CloudProvider
	launches []string
}

func newLaunchRecorder(maxAttempts int, instanceTypes []*instancetype.OciInstanceType,
	fail func(call int, it *instancetype.OciInstanceType, ad string) error) (*launchRecorder, string) {
	nodeClass := testReadyNodeClass(uniqueName("launch"))
	placementProvider, err := placement.NewProvider(ctx, &capacityreservation.DefaultProvider{}, nil, nil,
		catalogIdentity{})
	Expect(err).ToNot(HaveOccurred())

	r := &launchRecorder{}
	r.cp = newUnitTestCloudProvider(unitTestCloudProviderOptions{
		kubeClient:                    newFakeKubeClient(nodeClass),
		instanceTypes:                 instanceTypes,
		placementProvider:             placementProvider,
		maxLaunchAttemptsPerNodeClaim: maxAttempts,
		instanceProvider: &FakeInstanceProvider{
			LaunchInstanceFn: func(_ context.Context, nc *v1.NodeClaim, _ *v1beta1.OCINodeClass,
				it *instancetype.OciInstanceType, _ *image.ImageResolveResult, _ *network.NetworkResolveResult,
				_ *kms.KmsKeyResolveResult, proposal *placement.Proposal) (*instance.InstanceInfo, error) {
				ad := utils.AdToZoneLabelValue(proposal.Ad)
				r.launches = append(r.launches, it.Name+"@"+ad)
				if failure := fail(len(r.launches), it, ad); failure != nil {
					return nil, failure
				}
				return &instance.InstanceInfo{
					Instance: testInstanceWithShape(it.Shape, nc.Labels[v1.NodePoolLabelKey]),
				}, nil
			},
		},
	})
	return r, nodeClass.Name
}

var _ = Describe("CloudProvider launch attempt limit", func() {
	outOfCapacity := func(int, *instancetype.OciInstanceType, string) error { return instance.NoCapacityError{} }

	// Four shapes, so that no size is related to another one.
	instanceTypes := func() []*instancetype.OciInstanceType {
		return []*instancetype.OciInstanceType{
			launchTestInstanceType(testShapeA, 2, 16, 1),
			launchTestInstanceType("shape-b", 2, 16, 2),
			launchTestInstanceType("shape-c", 2, 16, 3),
			launchTestInstanceType("shape-d", 2, 16, 4),
		}
	}

	It("makes no sixth launch call and reports insufficient capacity", func() {
		r, nodeClass := newLaunchRecorder(5, instanceTypes(), outOfCapacity)

		_, err := r.cp.Create(ctx, testNodeClaim(nodeClass))

		Expect(cloudprovider.IsInsufficientCapacityError(err)).To(BeTrue(), "%v", err)
		Expect(err.Error()).To(ContainSubstring("launch attempt limit reached"))
		Expect(r.launches).To(HaveLen(5))
	})

	It("tries every offering when the limit is 0", func() {
		r, nodeClass := newLaunchRecorder(0, instanceTypes(), outOfCapacity)

		_, err := r.cp.Create(ctx, testNodeClaim(nodeClass))

		Expect(cloudprovider.IsInsufficientCapacityError(err)).To(BeTrue(), "%v", err)
		Expect(r.launches).To(HaveLen(12))
	})

	It("launches when the last allowed call succeeds", func() {
		r, nodeClass := newLaunchRecorder(5, instanceTypes(),
			func(call int, _ *instancetype.OciInstanceType, _ string) error {
				if call < 5 {
					return instance.NoCapacityError{}
				}
				return nil
			})

		_, err := r.cp.Create(ctx, testNodeClaim(nodeClass))

		Expect(err).ToNot(HaveOccurred())
		Expect(r.launches).To(HaveLen(5))
	})

	It("reports insufficient capacity when the call reaching the limit fails for another reason", func() {
		r, nodeClass := newLaunchRecorder(2, instanceTypes(),
			func(call int, _ *instancetype.OciInstanceType, _ string) error {
				if call == 1 {
					return instance.NoCapacityError{}
				}
				return errors.New("429 TooManyRequests")
			})

		_, err := r.cp.Create(ctx, testNodeClaim(nodeClass))

		Expect(cloudprovider.IsInsufficientCapacityError(err)).To(BeTrue(), "%v", err)
		Expect(r.launches).To(HaveLen(2))
	})

	It("reports the launch error when the limit is reached without a capacity shortage", func() {
		r, nodeClass := newLaunchRecorder(2, instanceTypes(),
			func(int, *instancetype.OciInstanceType, string) error { return errors.New("429 TooManyRequests") })

		_, err := r.cp.Create(ctx, testNodeClaim(nodeClass))

		Expect(cloudprovider.IsInsufficientCapacityError(err)).To(BeFalse())
		Expect(err.Error()).To(ContainSubstring("429 TooManyRequests"))
		Expect(r.launches).To(HaveLen(2))
	})
})

var _ = Describe("CloudProvider larger sizes after a capacity shortage", func() {
	// Three sizes of one shape, cheapest first, then another shape.
	instanceTypes := func() []*instancetype.OciInstanceType {
		return []*instancetype.OciInstanceType{
			launchTestInstanceType(testShapeA, 2, 16, 1),
			launchTestInstanceType(testShapeA, 4, 32, 2),
			launchTestInstanceType(testShapeA, 8, 64, 3),
			launchTestInstanceType("shape-b", 4, 32, 4),
		}
	}

	It("does not try them in the availability domain which was short", func() {
		r, nodeClass := newLaunchRecorder(0, instanceTypes(),
			func(_ int, it *instancetype.OciInstanceType, ad string) error {
				if it.Shape == testShapeA && (ad == "PHX-AD-1" || *it.Ocpu == 2) {
					return instance.NoCapacityError{}
				}
				return nil
			})
		// The smallest size fails in PHX-AD-1 only, so the next size goes elsewhere.
		_, err := r.cp.Create(ctx, testNodeClaim(nodeClass))

		Expect(err).ToNot(HaveOccurred())
		Expect(r.launches).To(HaveLen(4))
		Expect(r.launches[:3]).To(ConsistOf("shape-a.2o.16g.1_1b@PHX-AD-1", "shape-a.2o.16g.1_1b@PHX-AD-2",
			"shape-a.2o.16g.1_1b@PHX-AD-3"))
		Expect(r.launches[3]).To(HavePrefix("shape-b."))
	})

	It("still tries the other availability domains", func() {
		r, nodeClass := newLaunchRecorder(0, instanceTypes(),
			func(call int, _ *instancetype.OciInstanceType, _ string) error {
				if call == 1 {
					return instance.NoCapacityError{}
				}
				return errors.New("limit")
			})
		_, err := r.cp.Create(ctx, testNodeClaim(nodeClass))

		Expect(err).To(HaveOccurred())
		Expect(r.launches).To(HaveLen(3))
	})

	It("goes to another shape when every size of one is out, within the limit", func() {
		r, nodeClass := newLaunchRecorder(5, instanceTypes(),
			func(_ int, it *instancetype.OciInstanceType, _ string) error {
				if it.Shape == testShapeA {
					return instance.NoCapacityError{}
				}
				return nil
			})

		_, err := r.cp.Create(ctx, testNodeClaim(nodeClass))

		Expect(err).ToNot(HaveOccurred())
		Expect(r.launches).To(HaveLen(4))
		Expect(r.launches[3]).To(HavePrefix("shape-b."))
	})

	It("launches once per availability domain when a claim allows spot and on-demand", func() {
		types := instanceTypes()
		for _, it := range types {
			for _, ad := range launchTestAds {
				it.Offerings = append(it.Offerings, createOffering(it.Shape, v1.CapacityTypeSpot, ad, it.Offerings[0].Price))
			}
		}
		r, nodeClass := newLaunchRecorder(5, types,
			func(int, *instancetype.OciInstanceType, string) error { return instance.NoCapacityError{} })
		claim := testNodeClaim(nodeClass)
		claim.Spec.Requirements[0].Values = []string{v1.CapacityTypeSpot, v1.CapacityTypeOnDemand}

		_, err := r.cp.Create(ctx, claim)

		Expect(cloudprovider.IsInsufficientCapacityError(err)).To(BeTrue(), "%v", err)
		Expect(r.launches).To(HaveLen(5))
		Expect(r.launches[:3]).To(ConsistOf("shape-a.2o.16g.1_1b@PHX-AD-1", "shape-a.2o.16g.1_1b@PHX-AD-2",
			"shape-a.2o.16g.1_1b@PHX-AD-3"))
		Expect(r.launches[3]).To(HavePrefix("shape-b."))
		Expect(r.launches[4]).To(HavePrefix("shape-b."))
	})

	It("reports insufficient capacity when every size is skipped or out", func() {
		r, nodeClass := newLaunchRecorder(0, instanceTypes()[:3], func(int, *instancetype.OciInstanceType, string) error {
			return instance.NoCapacityError{}
		})

		_, err := r.cp.Create(ctx, testNodeClaim(nodeClass))

		Expect(cloudprovider.IsInsufficientCapacityError(err)).To(BeTrue(), "%v", err)
		Expect(r.launches).To(HaveLen(3))
	})
})
