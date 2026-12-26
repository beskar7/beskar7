/*
Copyright 2026 The Beskar7 Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package controllers

import (
	"context"
	"errors"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/events"
	"k8s.io/utils/ptr"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/cluster-api/util/conditions"
	ctrl "sigs.k8s.io/controller-runtime"

	infrav1 "github.com/beskar7/beskar7/api/v1beta2"
	internalredfish "github.com/beskar7/beskar7/internal/redfish"
)

// Releases before v0.17.0 stored what the BMC reported in status.addresses on
// the PhysicalHost and copied them to the Beskar7Machine (#414). Both fields
// stay in the API, empty, and every reconcile clears a value left behind.
var _ = Describe("status.addresses left by an earlier release", func() {
	staleAddresses := func() []clusterv1.MachineAddress {
		return []clusterv1.MachineAddress{{Type: clusterv1.MachineInternalIP, Address: "192.0.2.50"}}
	}

	var ns *corev1.Namespace

	BeforeEach(func() {
		ns = &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{GenerateName: "stale-addresses-"}}
		Expect(k8sClient.Create(ctx, ns)).To(Succeed())
		Expect(k8sClient.Create(ctx, bmcCredentialsSecret(ns.Name))).To(Succeed())
	})

	AfterEach(func() {
		Expect(k8sClient.Delete(ctx, ns)).To(Succeed())
	})

	Describe("on a PhysicalHost", func() {
		reconcileHost := func(factory internalredfish.RedfishClientFactory, key types.NamespacedName) {
			r := &PhysicalHostReconciler{
				Client:               k8sClient,
				Scheme:               k8sClient.Scheme(),
				Log:                  ctrl.Log.WithName("stale-addresses-host"),
				Recorder:             events.NewFakeRecorder(100),
				RedfishClientFactory: factory,
			}
			// The result and error do not matter: an unreachable BMC fails the pass.
			_, _ = r.Reconcile(ctx, ctrl.Request{NamespacedName: key})
		}

		healthyBMC := func(_ context.Context, _, _, _ string, _ bool, _ []byte) (internalredfish.Client, error) {
			return internalredfish.NewMockClient(), nil
		}

		// The finalizer is already there, so the first pass goes on to the BMC
		// instead of returning after adding it.
		hostWithStaleAddresses := func(consumer string) types.NamespacedName {
			host := claimedPhysicalHost(ns.Name, "stale-host", consumer)
			host.Finalizers = []string{PhysicalHostFinalizer}
			if consumer == "" {
				host.Spec.ConsumerRef = nil
			}
			Expect(k8sClient.Create(ctx, host)).To(Succeed())
			host.Status.Addresses = staleAddresses()
			Expect(k8sClient.Status().Update(ctx, host)).To(Succeed())
			return types.NamespacedName{Name: host.Name, Namespace: ns.Name}
		}

		expectCleared := func(key types.NamespacedName) {
			got := &infrav1.PhysicalHost{}
			Expect(k8sClient.Get(ctx, key, got)).To(Succeed())
			Expect(got.Status.Addresses).To(BeEmpty())
		}

		It("clears them on an unclaimed host", func() {
			key := hostWithStaleAddresses("")
			reconcileHost(healthyBMC, key)
			expectCleared(key)
		})

		It("clears them on a claimed host", func() {
			key := hostWithStaleAddresses("some-machine")
			reconcileHost(healthyBMC, key)
			expectCleared(key)
		})

		It("clears them when the BMC cannot be reached", func() {
			key := hostWithStaleAddresses("")
			reconcileHost(failingBMC(errors.New("connection refused")), key)

			got := &infrav1.PhysicalHost{}
			Expect(k8sClient.Get(ctx, key, got)).To(Succeed())
			Expect(got.Status.Addresses).To(BeEmpty())
			Expect(got.Status.State).To(Equal(infrav1.StateError), "the pass reached the BMC and failed there")
		})

		It("leaves a paused host alone", func() {
			host := claimedPhysicalHost(ns.Name, "paused-host", "some-machine")
			host.Annotations = map[string]string{clusterv1.PausedAnnotation: "true"}
			Expect(k8sClient.Create(ctx, host)).To(Succeed())
			host.Status.Addresses = staleAddresses()
			Expect(k8sClient.Status().Update(ctx, host)).To(Succeed())

			key := types.NamespacedName{Name: host.Name, Namespace: ns.Name}
			reconcileHost(healthyBMC, key)

			got := &infrav1.PhysicalHost{}
			Expect(k8sClient.Get(ctx, key, got)).To(Succeed())
			Expect(got.Status.Addresses).To(Equal(staleAddresses()))
		})
	})

	Describe("on a Beskar7Machine", func() {
		// machineWith creates a Beskar7Machine under a Machine and a Cluster,
		// with the stale addresses and whatever else mutate sets in its status.
		machineWith := func(mutate func(*infrav1.Beskar7Machine)) types.NamespacedName {
			cluster := &clusterv1.Cluster{
				ObjectMeta: metav1.ObjectMeta{Name: "stale-cluster", Namespace: ns.Name},
				Spec:       clusterv1.ClusterSpec{Paused: ptr.To(false)},
			}
			Expect(k8sClient.Create(ctx, cluster)).To(Succeed())
			owner := &clusterv1.Machine{
				ObjectMeta: metav1.ObjectMeta{
					Name: "stale-owner", Namespace: ns.Name,
					Labels: map[string]string{clusterv1.ClusterNameLabel: cluster.Name},
				},
				Spec: clusterv1.MachineSpec{
					ClusterName:       cluster.Name,
					Bootstrap:         clusterv1.Bootstrap{ConfigRef: clusterv1.ContractVersionedObjectReference{APIGroup: "bootstrap.cluster.x-k8s.io", Kind: "KairosConfig", Name: "fixture"}},
					InfrastructureRef: clusterv1.ContractVersionedObjectReference{APIGroup: "infrastructure.cluster.x-k8s.io", Kind: "Beskar7Machine", Name: "fixture"},
				},
			}
			Expect(k8sClient.Create(ctx, owner)).To(Succeed())

			b7m := &infrav1.Beskar7Machine{
				ObjectMeta: metav1.ObjectMeta{
					Name: "stale-machine", Namespace: ns.Name,
					Labels: map[string]string{clusterv1.ClusterNameLabel: cluster.Name},
					OwnerReferences: []metav1.OwnerReference{{
						APIVersion: clusterv1.GroupVersion.String(), Kind: "Machine", Name: owner.Name, UID: owner.UID,
					}},
				},
				Spec: infrav1.Beskar7MachineSpec{
					InspectionImageURL: "http://boot-server/ipxe/inspect.ipxe",
					TargetImageURL:     "http://boot-server/images/kairos.raw",
					TargetImageDigest:  bootTestDigest,
				},
			}
			Expect(k8sClient.Create(ctx, b7m)).To(Succeed())
			b7m.Status.Addresses = staleAddresses()
			mutate(b7m)
			Expect(k8sClient.Status().Update(ctx, b7m)).To(Succeed())
			return types.NamespacedName{Name: b7m.Name, Namespace: ns.Name}
		}

		// reconcileUntilCleared reconciles until the stored addresses are gone.
		// The first passes may only add the finalizer or the Paused condition.
		reconcileUntilCleared := func(key types.NamespacedName) *infrav1.Beskar7Machine {
			r := &Beskar7MachineReconciler{
				Client: k8sClient,
				Scheme: k8sClient.Scheme(),
				Log:    ctrl.Log.WithName("stale-addresses-machine"),
			}
			got := &infrav1.Beskar7Machine{}
			Eventually(func(g Gomega) {
				_, _ = r.Reconcile(ctx, ctrl.Request{NamespacedName: key})
				g.Expect(k8sClient.Get(ctx, key, got)).To(Succeed())
				g.Expect(got.Status.Addresses).To(BeEmpty())
			}, "10s", "100ms").Should(Succeed())
			return got
		}

		It("clears them on a Ready machine and leaves it Ready", func() {
			key := machineWith(func(b *infrav1.Beskar7Machine) {
				b.Status.Ready = true
				b.Status.Phase = ptr.To(infrav1.PhaseProvisioned)
				b.Status.Initialization.Provisioned = ptr.To(true)
				conditions.Set(b, metav1.Condition{Type: infrav1.InfrastructureReadyCondition, Status: metav1.ConditionTrue, Reason: infrav1.ProvisionedReason})
			})
			got := reconcileUntilCleared(key)
			Expect(got.Status.Ready).To(BeTrue())
			Expect(ptr.Deref(got.Status.Phase, "")).To(Equal(infrav1.PhaseProvisioned))
		})

		It("clears them on a machine that is not Ready yet", func() {
			key := machineWith(func(b *infrav1.Beskar7Machine) {
				b.Status.Phase = ptr.To(infrav1.PhasePending)
			})
			reconcileUntilCleared(key)
		})

		It("clears them on a terminally failed machine and keeps it failed", func() {
			key := machineWith(func(b *infrav1.Beskar7Machine) {
				b.Status.Phase = ptr.To(infrav1.PhaseFailed)
				conditions.Set(b, metav1.Condition{Type: infrav1.InfrastructureReadyCondition, Status: metav1.ConditionFalse, Reason: infrav1.InspectionTimedOutReason, Message: "timed out"})
			})
			got := reconcileUntilCleared(key)
			Expect(isTerminallyFailed(got)).To(BeTrue())
		})
	})
})
