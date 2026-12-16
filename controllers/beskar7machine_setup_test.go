/*
Copyright 2024 The Beskar7 Authors.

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
	"testing"

	infrav1 "github.com/beskar7/beskar7/api/v1beta2"
	"github.com/go-logr/logr"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/scheme"
	"k8s.io/utils/ptr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
)

// PhysicalHostToBeskar7Machine mapping — pure unit tests; no envtest required.
var _ = Describe("PhysicalHostToBeskar7Machine mapping", func() {
	var r *Beskar7MachineReconciler

	BeforeEach(func() {
		r = &Beskar7MachineReconciler{
			Client: k8sClient,
			Scheme: k8sClient.Scheme(),
			Log:    ctrl.Log.WithName("mapping-test"),
		}
	})

	It("Should enqueue Beskar7Machine when host has matching ConsumerRef", func() {
		host := &infrav1.PhysicalHost{
			Spec: infrav1.PhysicalHostSpec{
				ConsumerRef: &corev1.ObjectReference{
					Kind:       "Beskar7Machine",
					APIVersion: InfrastructureAPIVersion,
					Name:       "my-machine",
					Namespace:  "my-ns",
				},
			},
		}
		reqs := r.PhysicalHostToBeskar7Machine(context.Background(), host)
		Expect(reqs).To(HaveLen(1))
		Expect(reqs[0].NamespacedName).To(Equal(types.NamespacedName{Namespace: "my-ns", Name: "my-machine"}))
	})

	It("Should not enqueue when host has no ConsumerRef", func() {
		host := &infrav1.PhysicalHost{
			Spec: infrav1.PhysicalHostSpec{},
		}
		reqs := r.PhysicalHostToBeskar7Machine(context.Background(), host)
		Expect(reqs).To(BeEmpty())
	})

	It("Should not enqueue when ConsumerRef is a different Kind", func() {
		host := &infrav1.PhysicalHost{
			Spec: infrav1.PhysicalHostSpec{
				ConsumerRef: &corev1.ObjectReference{
					Kind:       "SomeOtherKind",
					APIVersion: InfrastructureAPIVersion,
					Name:       "some-object",
					Namespace:  "my-ns",
				},
			},
		}
		reqs := r.PhysicalHostToBeskar7Machine(context.Background(), host)
		Expect(reqs).To(BeEmpty())
	})

	It("Should not enqueue when ConsumerRef APIVersion does not match", func() {
		host := &infrav1.PhysicalHost{
			Spec: infrav1.PhysicalHostSpec{
				ConsumerRef: &corev1.ObjectReference{
					Kind:       "Beskar7Machine",
					APIVersion: "some.other.api/v1",
					Name:       "my-machine",
					Namespace:  "my-ns",
				},
			},
		}
		reqs := r.PhysicalHostToBeskar7Machine(context.Background(), host)
		Expect(reqs).To(BeEmpty())
	})
})

var _ = Describe("Waking waiting Beskar7Machines when a PhysicalHost becomes Available", func() {
	// A machine that reconciles moments before its host finishes enrolling
	// parks on the one-minute no-host requeue. The host's own transition to
	// Available is the only event that can end that wait early, so the
	// predicate must pass exactly that transition and the map must pick
	// exactly the machines that are still looking for a host.

	hostIn := func(state string) *infrav1.PhysicalHost {
		return &infrav1.PhysicalHost{
			ObjectMeta: metav1.ObjectMeta{Name: "wake-host", Namespace: "default"},
			Status:     infrav1.PhysicalHostStatus{State: state},
		}
	}
	claimedIn := func(state string) *infrav1.PhysicalHost {
		h := hostIn(state)
		h.Spec.ConsumerRef = &corev1.ObjectReference{Kind: "Beskar7Machine", Name: "someone", Namespace: "default"}
		return h
	}
	machine := func(ns, name string, mutate func(*infrav1.Beskar7Machine)) *infrav1.Beskar7Machine {
		m := &infrav1.Beskar7Machine{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns, Finalizers: []string{Beskar7MachineFinalizer}},
			Spec: infrav1.Beskar7MachineSpec{
				InspectionImageURL: "http://boot/inspect.ipxe",
				TargetImageURL:     "http://boot/kairos.tar.gz",
				TargetImageDigest:  bootTestDigest,
			},
		}
		if mutate != nil {
			mutate(m)
		}
		return m
	}

	// withNetworkData gives h a network data ref and a NetworkDataReady
	// condition for its current generation.
	withNetworkData := func(h *infrav1.PhysicalHost, status metav1.ConditionStatus) *infrav1.PhysicalHost {
		h.Spec.NetworkDataSecretRef = "wake-host-network"
		h.Status.Conditions = []metav1.Condition{{
			Type: infrav1.NetworkDataReadyCondition, Status: status, Reason: infrav1.NetworkDataAvailableReason,
			ObservedGeneration: h.Generation,
		}}
		return h
	}

	It("admits only the events on which an unclaimed host becomes claimable", func() {
		p := hostBecameClaimable()

		Expect(p.Create(event.CreateEvent{Object: hostIn(infrav1.StateAvailable)})).To(BeTrue(), "created already free")
		Expect(p.Create(event.CreateEvent{Object: hostIn(infrav1.StateEnrolling)})).To(BeFalse(), "created enrolling")
		Expect(p.Create(event.CreateEvent{Object: claimedIn(infrav1.StateAvailable)})).To(BeFalse(), "created with a consumer")

		Expect(p.Update(event.UpdateEvent{ObjectOld: hostIn(""), ObjectNew: hostIn(infrav1.StateAvailable)})).To(BeTrue(), "enrolment finished")
		Expect(p.Update(event.UpdateEvent{ObjectOld: claimedIn(infrav1.StateInUse), ObjectNew: hostIn(infrav1.StateAvailable)})).To(BeTrue(), "released")
		Expect(p.Update(event.UpdateEvent{ObjectOld: hostIn(infrav1.StateAvailable), ObjectNew: hostIn(infrav1.StateAvailable)})).To(BeFalse(), "status churn on a free host")
		Expect(p.Update(event.UpdateEvent{ObjectOld: hostIn(infrav1.StateAvailable), ObjectNew: claimedIn(infrav1.StateAvailable)})).To(BeFalse(), "claimed")

		Expect(p.Create(event.CreateEvent{Object: withNetworkData(hostIn(infrav1.StateAvailable), metav1.ConditionFalse)})).To(BeFalse(), "created free, network data refused")
		Expect(p.Update(event.UpdateEvent{
			ObjectOld: hostIn(""), ObjectNew: withNetworkData(hostIn(infrav1.StateAvailable), metav1.ConditionFalse),
		})).To(BeFalse(), "enrolment finished, network data refused")
		Expect(p.Update(event.UpdateEvent{
			ObjectOld: withNetworkData(hostIn(infrav1.StateAvailable), metav1.ConditionFalse),
			ObjectNew: withNetworkData(hostIn(infrav1.StateAvailable), metav1.ConditionTrue),
		})).To(BeTrue(), "network data fixed on a free host")

		Expect(p.Delete(event.DeleteEvent{Object: hostIn(infrav1.StateAvailable)})).To(BeFalse())
		Expect(p.Generic(event.GenericEvent{Object: hostIn(infrav1.StateAvailable)})).To(BeFalse())
	})

	It("enqueues the machines still waiting for a host in the host's namespace and nothing else", func() {
		never := machine("default", "never-reconciled", nil)
		waiting := machine("default", "waiting", func(m *infrav1.Beskar7Machine) {
			setFalse(m, infrav1.PhysicalHostAssociatedCondition, infrav1.WaitingForPhysicalHostReason, "No available PhysicalHost found")
		})
		placed := machine("default", "no-match", func(m *infrav1.Beskar7Machine) {
			setFalse(m, infrav1.PhysicalHostAssociatedCondition, infrav1.NoMatchingPhysicalHostReason, "no host in rack-1")
		})
		associated := machine("default", "associated", func(m *infrav1.Beskar7Machine) {
			setTrue(m, infrav1.PhysicalHostAssociatedCondition, infrav1.PhysicalHostAssociatedReason)
		})
		// Still unassociated (like "waiting" above) but terminally failed — the
		// isTerminallyFailed guard in AvailablePhysicalHostToWaitingBeskar7Machines
		// must exclude it even though its PhysicalHostAssociatedCondition alone
		// would otherwise mark it as still waiting for a host.
		failed := machine("default", "failed", func(m *infrav1.Beskar7Machine) {
			setFalse(m, infrav1.PhysicalHostAssociatedCondition, infrav1.WaitingForPhysicalHostReason, "No available PhysicalHost found")
			m.Status.Phase = ptr.To(infrav1.PhaseFailed)
		})
		now := metav1.Now()
		deleting := machine("default", "deleting", func(m *infrav1.Beskar7Machine) {
			m.DeletionTimestamp = &now
		})
		elsewhere := machine("other-ns", "waiting-elsewhere", nil)

		c := fake.NewClientBuilder().WithScheme(scheme.Scheme).
			WithObjects(never, waiting, placed, associated, failed, deleting, elsewhere).Build()
		r := &Beskar7MachineReconciler{Client: c, Scheme: scheme.Scheme, Log: ctrl.Log.WithName("wake-test")}

		names := func(reqs []reconcile.Request) []string {
			out := make([]string, 0, len(reqs))
			for _, req := range reqs {
				Expect(req.Namespace).To(Equal("default"))
				out = append(out, req.Name)
			}
			return out
		}

		woken := names(r.AvailablePhysicalHostToWaitingBeskar7Machines(context.Background(), hostIn(infrav1.StateAvailable)))
		Expect(woken).To(ConsistOf("never-reconciled", "waiting", "no-match"))

		By("never waking a terminally-failed machine, even though it is otherwise indistinguishable from \"waiting\"")
		Expect(woken).NotTo(ContainElement("failed"))

		By("mapping nothing for a host that is not claimable")
		Expect(r.AvailablePhysicalHostToWaitingBeskar7Machines(context.Background(), claimedIn(infrav1.StateAvailable))).To(BeEmpty())
		Expect(r.AvailablePhysicalHostToWaitingBeskar7Machines(context.Background(), hostIn(infrav1.StateInUse))).To(BeEmpty())
		Expect(r.AvailablePhysicalHostToWaitingBeskar7Machines(context.Background(),
			withNetworkData(hostIn(infrav1.StateAvailable), metav1.ConditionFalse))).To(BeEmpty())
	})
})

const (
	cleaningClaimNamespace = "cleaning-claim"
	cleaningClaimMachine   = "cleaning-claim-machine"
	cleaningClaimUsable    = "usable"
)

// cleaningClaimHost returns an unclaimed host in state with spec.cleaning.mode Metadata.
func cleaningClaimHost(name, state string) *infrav1.PhysicalHost {
	return &infrav1.PhysicalHost{
		ObjectMeta: metav1.ObjectMeta{Namespace: cleaningClaimNamespace, Name: name},
		Spec:       infrav1.PhysicalHostSpec{Cleaning: &infrav1.CleaningSpec{Mode: infrav1.CleaningModeMetadata}},
		Status:     infrav1.PhysicalHostStatus{State: state},
	}
}

// heldAfterCleaning returns a host held in Error after a failed cleaning run.
func heldAfterCleaning(name string) *infrav1.PhysicalHost {
	h := cleaningClaimHost(name, infrav1.StateError)
	setFalse(h, infrav1.HostCleanedCondition, infrav1.CleaningFailedReason, "wipe failed")
	return h
}

// TestClaimSkipsHostBeingCleaned proves a machine never claims a host that is
// being cleaned or is held after a failed cleaning run, and takes a usable host instead.
func TestClaimSkipsHostBeingCleaned(t *testing.T) {
	tests := []struct {
		name      string
		hosts     []client.Object
		wantClaim string
	}{
		{name: "only a Cleaning host", hosts: []client.Object{cleaningClaimHost("cleaning", infrav1.StateCleaning)}},
		{name: "only a host held after a failed run", hosts: []client.Object{heldAfterCleaning("held")}},
		{
			name: "a Cleaning, a held and a usable host",
			hosts: []client.Object{
				cleaningClaimHost("a-cleaning", infrav1.StateCleaning),
				heldAfterCleaning("b-held"),
				cleaningClaimHost(cleaningClaimUsable, infrav1.StateAvailable),
			},
			wantClaim: cleaningClaimUsable,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			scheme := newSchemeForTest(t)
			machine := &infrav1.Beskar7Machine{
				ObjectMeta: metav1.ObjectMeta{Namespace: cleaningClaimNamespace, Name: cleaningClaimMachine},
			}
			c := fake.NewClientBuilder().WithScheme(scheme).
				WithObjects(append(tt.hosts, machine)...).
				WithStatusSubresource(&infrav1.PhysicalHost{}).
				WithIndex(&infrav1.PhysicalHost{}, PhysicalHostStateIndex, func(o client.Object) []string {
					return []string{o.(*infrav1.PhysicalHost).Status.State}
				}).Build()
			r := &Beskar7MachineReconciler{Client: c, Scheme: scheme, Log: logr.Discard()}

			host, _, err := r.findAndClaimOrGetAssociatedHost(context.Background(), logr.Discard(), machine, nil)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if tt.wantClaim == "" {
				if host != nil {
					t.Fatalf("claimed %s, want no claim", host.Name)
				}
				return
			}
			if host == nil || host.Name != tt.wantClaim {
				t.Fatalf("claimed %v, want %s", host, tt.wantClaim)
			}
		})
	}
}

// TestHostClaimableIgnoresCleaningStates proves a cleaning or held host never
// wakes a waiting machine, and the same host does once it is Available.
func TestHostClaimableIgnoresCleaningStates(t *testing.T) {
	for _, h := range []*infrav1.PhysicalHost{
		cleaningClaimHost("cleaning", infrav1.StateCleaning),
		heldAfterCleaning("held"),
	} {
		if hostClaimable(h) {
			t.Fatalf("host in %s is claimable, want not", h.Status.State)
		}
	}
	if !hostClaimable(cleaningClaimHost("cleaned", infrav1.StateAvailable)) {
		t.Fatal("cleaned Available host is not claimable, want claimable")
	}
}

// TestHostBecameClaimableOnOnboarding proves an Available host wakes waiting machines when it stops awaiting an
// onboarding report: its policy goes back to OnDemand, or its run applies a report.
func TestHostBecameClaimableOnOnboarding(t *testing.T) {
	awaiting := &infrav1.PhysicalHost{
		ObjectMeta: metav1.ObjectMeta{Name: "h", Namespace: "default"},
		Spec: infrav1.PhysicalHostSpec{
			Inspection: &infrav1.InspectionSpec{
				ImageURL: "http://boot/inspector",
				Policy:   infrav1.OnboardingPolicyOnRegistration,
			},
		},
		Status: infrav1.PhysicalHostStatus{State: infrav1.StateAvailable},
	}
	onDemand := awaiting.DeepCopy()
	onDemand.Spec.Inspection.Policy = infrav1.OnboardingPolicyOnDemand
	inventoried := awaiting.DeepCopy()
	setTrue(inventoried, infrav1.HardwareInventoriedCondition, infrav1.InventoryCompleteReason)

	p := hostBecameClaimable()
	if p.Create(event.CreateEvent{Object: awaiting}) {
		t.Fatal("a host awaiting its onboarding report wakes waiting machines, want not")
	}
	for name, host := range map[string]*infrav1.PhysicalHost{"policy OnDemand": onDemand, "report applied": inventoried} {
		if !p.Update(event.UpdateEvent{ObjectOld: awaiting, ObjectNew: host}) {
			t.Fatalf("%s: the host does not wake waiting machines, want it to", name)
		}
	}
}
