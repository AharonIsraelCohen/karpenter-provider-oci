/*
** Karpenter Provider OCI
**
** Copyright (c) 2026 Oracle and/or its affiliates.
** Licensed under the Universal Permissive License v 1.0 as shown at https://oss.oracle.com/licenses/upl/
 */

package instancetype

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/runtime"
	k8sversion "k8s.io/apimachinery/pkg/version"
	discoveryfake "k8s.io/client-go/discovery/fake"
	kubefake "k8s.io/client-go/kubernetes/fake"
	clientgotesting "k8s.io/client-go/testing"
)

func TestWatchClusterVersionRetriesUntilTheFirstSuccess(t *testing.T) {
	previous := versionRetryInterval
	versionRetryInterval = time.Millisecond
	t.Cleanup(func() { versionRetryInterval = previous })

	clientset := kubefake.NewClientset()
	discovery, ok := clientset.Discovery().(*discoveryfake.FakeDiscovery)
	require.True(t, ok)
	discovery.FakedServerVersion = &k8sversion.Info{GitVersion: "v1.33.0"}
	var reads atomic.Int32
	discovery.PrependReactor("*", "*", func(clientgotesting.Action) (bool, runtime.Object, error) {
		if reads.Add(1) < 3 {
			return true, nil, errors.New("discovery failed")
		}
		return false, nil, nil
	})

	p := &DefaultProvider{kubernetesInterface: clientset}
	known := func() bool {
		p.lock.RLock()
		defer p.lock.RUnlock()
		return p.k8sVersion != nil
	}
	assert.False(t, known())

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	started := make(chan struct{})
	close(started)
	go func() {
		defer close(done)
		p.watchClusterVersion(ctx, started)
	}()

	assert.Eventually(t, known, 5*time.Second, time.Millisecond)
	// Once read, the version is refreshed at the normal interval only.
	time.Sleep(20 * time.Millisecond)
	assert.Equal(t, int32(3), reads.Load())

	// The loop must have ended before the retry interval is restored.
	cancel()
	<-done
}
