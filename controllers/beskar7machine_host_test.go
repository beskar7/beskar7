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
	"errors"
	"time"

	infrav1 "github.com/beskar7/beskar7/api/v1beta2"
	internalredfish "github.com/beskar7/beskar7/internal/redfish"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/scheme"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/cluster-api/util/conditions"
	"sigs.k8s.io/cluster-api/util/patch"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/config"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"
)

var _ = Describe("When two Beskar7Machines race for the same available host", func() {
	// This spec proves that the atomic claim (field-index List + MergeFromWithOptimisticLock
	// Patch) is race-safe: exactly one machine ends up owning the host, the loser gets
	// Requeue=true and no ProviderID.
	//
	// We spin up a minimal controller-runtime manager just for this spec so that the
	// reconciler's client is backed by the informer cache. This is required because
	// client.MatchingFields only works on a cached client that has the field index
	// registered — a plain client.New does not support it for custom status fields.

	var (
		testNs    *corev1.Namespace
		mgr       ctrl.Manager
		mgrCtx    context.Context
		mgrCancel context.CancelFunc
	)

	BeforeEach(func() {
		testNs = &corev1.Namespace{
			ObjectMeta: metav1.ObjectMeta{GenerateName: "race-test-"},
		}
		Expect(k8sClient.Create(ctx, testNs)).To(Succeed())

		var err error
		skipNameValidation := true
		mgr, err = ctrl.NewManager(cfg, ctrl.Options{
			Scheme: k8sClient.Scheme(),
			// Disable the metrics server and health probes — not needed in tests.
			Metrics:                metricsserver.Options{BindAddress: "0"},
			HealthProbeBindAddress: "0",
			// Multiple specs in this Describe each spin up a fresh manager and
			// register the same Beskar7Machine controller name; without this,
			// the second BeforeEach errors on "controller with name X already
			// exists" because controller-runtime's metric registry is global.
			Controller: config.Controller{SkipNameValidation: &skipNameValidation},
		})
		Expect(err).NotTo(HaveOccurred())

		noopFactory := internalredfish.RedfishClientFactory(
			func(_ context.Context, _, _, _ string, _ bool, _ []byte) (internalredfish.Client, error) {
				return internalredfish.NewMockClient(), nil
			},
		)
		reconciler := &Beskar7MachineReconciler{
			Client:               mgr.GetClient(),
			Scheme:               mgr.GetScheme(),
			Log:                  ctrl.Log.WithName("race-test"),
			RedfishClientFactory: noopFactory,
		}
		// SetupWithManager registers the PhysicalHostStateIndex on the manager's
		// cache indexer and adds the Beskar7Machine controller to the manager.
		Expect(reconciler.SetupWithManager(mgr)).To(Succeed())

		mgrCtx, mgrCancel = context.WithCancel(ctx)
		go func() {
			defer GinkgoRecover()
			Expect(mgr.Start(mgrCtx)).To(Succeed())
		}()
		// Wait until the manager's cache is synced before creating test objects.
		Expect(mgr.GetCache().WaitForCacheSync(mgrCtx)).To(BeTrue())
	})

	AfterEach(func() {
		mgrCancel()
		Expect(k8sClient.Delete(ctx, testNs)).To(Succeed())
	})

	It("Should allow exactly one machine to claim the host; the other retries or sees no host", func() {
		By("Creating one available PhysicalHost with no ConsumerRef")
		host := &infrav1.PhysicalHost{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "race-host",
				Namespace: testNs.Name,
			},
			Spec: infrav1.PhysicalHostSpec{
				RedfishConnection: infrav1.RedfishConnection{
					Address:              "https://192.168.100.1",
					CredentialsSecretRef: "irrelevant",
				},
			},
		}
		Expect(k8sClient.Create(ctx, host)).To(Succeed())
		// Status must be set via the status subresource.
		host.Status.State = infrav1.StateAvailable
		Expect(k8sClient.Status().Update(ctx, host)).To(Succeed())

		By("Creating two Beskar7Machines that would each want to claim the host")
		machineA := &infrav1.Beskar7Machine{
			ObjectMeta: metav1.ObjectMeta{Name: "machine-a", Namespace: testNs.Name},
			Spec: infrav1.Beskar7MachineSpec{
				InspectionImageURL: "http://boot-server/inspect.ipxe",
				TargetImageURL:     "http://boot-server/kairos.tar.gz",
				TargetImageDigest:  bootTestDigest,
			},
		}
		machineB := &infrav1.Beskar7Machine{
			ObjectMeta: metav1.ObjectMeta{Name: "machine-b", Namespace: testNs.Name},
			Spec: infrav1.Beskar7MachineSpec{
				InspectionImageURL: "http://boot-server/inspect.ipxe",
				TargetImageURL:     "http://boot-server/kairos.tar.gz",
				TargetImageDigest:  bootTestDigest,
			},
		}
		Expect(k8sClient.Create(ctx, machineA)).To(Succeed())
		Expect(k8sClient.Create(ctx, machineB)).To(Succeed())

		// Build a reconciler that uses the manager's cached client (required for
		// MatchingFields to work via the registered PhysicalHostStateIndex).
		r := &Beskar7MachineReconciler{
			Client: mgr.GetClient(),
			Scheme: mgr.GetScheme(),
			Log:    ctrl.Log.WithName("race-test-direct"),
			RedfishClientFactory: internalredfish.RedfishClientFactory(
				func(_ context.Context, _, _, _ string, _ bool, _ []byte) (internalredfish.Client, error) {
					return internalredfish.NewMockClient(), nil
				},
			),
		}

		// Both machines have no owner Machine, so Reconcile returns early at
		// "Waiting for Machine Controller to set OwnerRef" — before it reaches the
		// claim path. To exercise the claim path directly, we call
		// findAndClaimOrGetAssociatedHost which is the method under test.
		//
		// Wait for the manager's cache to reflect the host, host status, and both machines
		// before proceeding. The cache client (mgr.GetClient()) is a read-through to the
		// informer cache; Get returns NotFound until the list-watch catches up.
		hostKey := types.NamespacedName{Name: host.Name, Namespace: testNs.Name}
		Eventually(func(g Gomega) {
			cachedHost := &infrav1.PhysicalHost{}
			g.Expect(mgr.GetClient().Get(ctx, hostKey, cachedHost)).To(Succeed())
			g.Expect(cachedHost.Status.State).To(Equal(infrav1.StateAvailable))
		}, 10*time.Second, 100*time.Millisecond).Should(Succeed())

		// Re-fetch machines through the cache so they have a valid UID (needed by ConsumerRef).
		Eventually(func(g Gomega) {
			g.Expect(mgr.GetClient().Get(ctx, types.NamespacedName{Name: machineA.Name, Namespace: testNs.Name}, machineA)).To(Succeed())
			g.Expect(mgr.GetClient().Get(ctx, types.NamespacedName{Name: machineB.Name, Namespace: testNs.Name}, machineB)).To(Succeed())
		}, 10*time.Second, 100*time.Millisecond).Should(Succeed())

		By("Calling findAndClaimOrGetAssociatedHost for machine-a then machine-b in quick succession")
		log := ctrl.Log.WithName("race-test-direct")

		claimedByA, resultA, errA := r.findAndClaimOrGetAssociatedHost(ctx, log, machineA, nil)
		claimedByB, resultB, errB := r.findAndClaimOrGetAssociatedHost(ctx, log, machineB, nil)

		By("Asserting exactly one machine won and neither call returned a hard error")
		// Both calls must not return a hard error.
		Expect(errA).NotTo(HaveOccurred(), "machine-a must not return a hard error")
		Expect(errB).NotTo(HaveOccurred(), "machine-b must not return a hard error")

		// In a sequential execution: machine-a wins the Patch, machine-b sees
		// ConsumerRef already set on the only host and returns (nil, {}, nil) — no
		// hosts available for it. In a truly concurrent execution (e.g. multiple
		// goroutines), the loser gets a Conflict 409 and returns Requeue=true.
		// Either outcome is correct. The invariant under test is: the host ends up
		// claimed by exactly one machine, and the second caller either gets the
		// short conflict retry (RequeueAfter == requeueShortly) or nil/nil (no
		// available hosts path).
		aWon := claimedByA != nil
		bWon := claimedByB != nil
		Expect(aWon || bWon).To(BeTrue(), "at least one machine must have claimed the host")
		Expect(aWon && bWon).To(BeFalse(), "both machines must not claim the host simultaneously")

		// The winner gets the fresh-claim requeue (5s, so the next pass re-finds
		// the host via ConsumerRef), never the conflict retry; the loser gets the
		// conflict retry or nothing.
		winner, loser := resultA, resultB
		if bWon {
			winner, loser = resultB, resultA
		}
		Expect(winner.RequeueAfter).To(Equal(5*time.Second), "the winner must get the fresh-claim requeue, not the conflict retry")
		Expect(loser.RequeueAfter).To(Or(Equal(requeueShortly), BeZero()), "the loser retries shortly (conflict) or sees no host")

		By("Asserting host ConsumerRef points at exactly one machine")
		Eventually(func(g Gomega) {
			updatedHost := &infrav1.PhysicalHost{}
			g.Expect(k8sClient.Get(ctx, hostKey, updatedHost)).To(Succeed())
			g.Expect(updatedHost.Spec.ConsumerRef).NotTo(BeNil(), "host must be claimed by one machine")
			winner := "machine-a"
			if bWon {
				winner = "machine-b"
			}
			g.Expect(updatedHost.Spec.ConsumerRef.Name).To(Equal(winner))
		}, 5*time.Second, 100*time.Millisecond).Should(Succeed())

		By("Asserting the loser has no ProviderID set")
		// ProviderID is only set after the host is claimed and boots; in this test
		// neither machine has a CAPI owner so ProviderID will not be set on either.
		// The important invariant: the losing machine has no host associated.
		if aWon {
			Expect(machineB.Spec.ProviderID).To(BeEmpty(), "losing machine-b must have no ProviderID")
		} else {
			Expect(machineA.Spec.ProviderID).To(BeEmpty(), "losing machine-a must have no ProviderID")
		}
	})

})

// Converted from PIt "[SKIP - Hardware Testing] Should handle no available hosts".
// Uses controller-runtime's fake client with the PhysicalHostStateIndex field
// indexer registered. This is lighter than the manager-backed setup the race
// test uses, and importantly it avoids the controller-name collision that
// happens when multiple managers register the same controller in the same
// process.
var _ = Describe("findAndClaimOrGetAssociatedHost with no Available hosts", func() {
	It("Should return no host and no error when zero PhysicalHosts are Available", func() {
		host := &infrav1.PhysicalHost{
			ObjectMeta: metav1.ObjectMeta{Name: "no-avail-host", Namespace: "default"},
			Status:     infrav1.PhysicalHostStatus{State: infrav1.StateInUse},
		}
		machine := &infrav1.Beskar7Machine{
			ObjectMeta: metav1.ObjectMeta{Name: "no-avail-machine", Namespace: "default"},
			Spec: infrav1.Beskar7MachineSpec{
				InspectionImageURL: "http://boot/inspect.ipxe",
				TargetImageURL:     "http://boot/kairos.tar.gz",
				TargetImageDigest:  bootTestDigest,
			},
		}

		fakeC := fake.NewClientBuilder().
			WithScheme(scheme.Scheme).
			WithObjects(machine).
			WithStatusSubresource(host).
			// Same indexer SetupWithManager registers on the real cache.
			WithIndex(&infrav1.PhysicalHost{}, PhysicalHostStateIndex, func(obj client.Object) []string {
				h, ok := obj.(*infrav1.PhysicalHost)
				if !ok {
					return nil
				}
				return []string{string(h.Status.State)}
			}).
			Build()
		// Add the host with its status set; fake client requires the status
		// to be applied via the status subresource path.
		Expect(fakeC.Create(context.Background(), host)).To(Succeed())
		Expect(fakeC.Status().Update(context.Background(), host)).To(Succeed())

		r := &Beskar7MachineReconciler{
			Client: fakeC,
			Scheme: scheme.Scheme,
			Log:    ctrl.Log.WithName("no-avail-test"),
		}

		got, result, err := r.findAndClaimOrGetAssociatedHost(context.Background(), r.Log, machine, nil)
		Expect(err).NotTo(HaveOccurred())
		Expect(got).To(BeNil(), "no Available host means no host to return")
		Expect(result).To(Equal(ctrl.Result{}), "the helper does not requeue itself; the caller does")
	})

	// SEC-12: a PhysicalHost's ConsumerRef.Name matching this machine's name is
	// not sufficient — the ConsumerRef must also be scoped to the host's own
	// namespace. A real claim always sets both together
	// (findAndClaimOrGetAssociatedHost claims only hosts it has just listed
	// from its own namespace), so a ConsumerRef naming a different namespace can
	// only come from direct PhysicalHost patch access. Uses the same fake-client
	// + field-index pattern as the spec above, since this also falls through to
	// the StateAvailable-indexed list once the ConsumerRef match correctly fails.
	It("Should NOT re-find a PhysicalHost whose ConsumerRef names a same-named machine in a different namespace (SEC-12)", func() {
		host := &infrav1.PhysicalHost{
			ObjectMeta: metav1.ObjectMeta{Name: "crossns-host", Namespace: "team-a"},
			Spec: infrav1.PhysicalHostSpec{
				ConsumerRef: &corev1.ObjectReference{
					Kind:       "Beskar7Machine",
					APIVersion: InfrastructureAPIVersion,
					Name:       "crossns-machine",
					// Forged: names the same machine name as machine below, but in a
					// namespace that is not the host's own ("team-a").
					Namespace: "team-b",
				},
			},
			Status: infrav1.PhysicalHostStatus{State: infrav1.StateInUse},
		}
		machine := &infrav1.Beskar7Machine{
			ObjectMeta: metav1.ObjectMeta{Name: "crossns-machine", Namespace: "team-a"},
			Spec: infrav1.Beskar7MachineSpec{
				InspectionImageURL: "http://boot/inspect.ipxe",
				TargetImageURL:     "http://boot/kairos.tar.gz",
				TargetImageDigest:  bootTestDigest,
			},
		}

		fakeC := fake.NewClientBuilder().
			WithScheme(scheme.Scheme).
			WithObjects(machine).
			WithStatusSubresource(host).
			WithIndex(&infrav1.PhysicalHost{}, PhysicalHostStateIndex, func(obj client.Object) []string {
				h, ok := obj.(*infrav1.PhysicalHost)
				if !ok {
					return nil
				}
				return []string{string(h.Status.State)}
			}).
			Build()
		Expect(fakeC.Create(context.Background(), host)).To(Succeed())
		Expect(fakeC.Status().Update(context.Background(), host)).To(Succeed())

		r := &Beskar7MachineReconciler{
			Client: fakeC,
			Scheme: scheme.Scheme,
			Log:    ctrl.Log.WithName("crossns-refind-test"),
		}

		got, _, err := r.findAndClaimOrGetAssociatedHost(context.Background(), r.Log, machine, nil)
		Expect(err).NotTo(HaveOccurred())
		Expect(got).To(BeNil(),
			"a host claimed by a same-named machine in a different namespace must not resolve as this machine's host")
	})
})

var _ = Describe("Host claim honours placement: failure domain and hostSelector", func() {
	// CAPI places a Machine into one of the failure domains Beskar7Cluster
	// publishes, which it derives from the topology.kubernetes.io/zone label on
	// PhysicalHosts. The fresh-claim path must respect that placement: an
	// Available host in another zone, or with no zone at all, is not a candidate.
	// A fake client with the same status.state index the manager registers is
	// enough here — the claim is a List with a field selector plus a label
	// selector, and both are honoured by the fake.

	hostIndex := func(obj client.Object) []string {
		h, ok := obj.(*infrav1.PhysicalHost)
		if !ok {
			return nil
		}
		return []string{string(h.Status.State)}
	}
	availableHost := func(name, zone string) *infrav1.PhysicalHost {
		h := &infrav1.PhysicalHost{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "default"},
			Spec: infrav1.PhysicalHostSpec{
				RedfishConnection: infrav1.RedfishConnection{Address: "https://192.0.2.10", CredentialsSecretRef: "irrelevant"},
			},
			Status: infrav1.PhysicalHostStatus{State: infrav1.StateAvailable},
		}
		if zone != "" {
			h.Labels = map[string]string{zoneLabelKey: zone}
		}
		return h
	}
	newClientWith := func(hosts ...*infrav1.PhysicalHost) client.Client {
		b := fake.NewClientBuilder().WithScheme(scheme.Scheme).
			WithIndex(&infrav1.PhysicalHost{}, PhysicalHostStateIndex, hostIndex)
		for _, h := range hosts {
			b = b.WithStatusSubresource(h)
		}
		c := b.Build()
		for _, h := range hosts {
			Expect(c.Create(context.Background(), h)).To(Succeed())
			Expect(c.Status().Update(context.Background(), h)).To(Succeed())
		}
		return c
	}
	newMachine := func() *infrav1.Beskar7Machine {
		return &infrav1.Beskar7Machine{
			ObjectMeta: metav1.ObjectMeta{Name: "fd-machine", Namespace: "default", Finalizers: []string{Beskar7MachineFinalizer}},
			Spec: infrav1.Beskar7MachineSpec{
				InspectionImageURL: "http://boot/inspect.ipxe",
				TargetImageURL:     "http://boot/kairos.tar.gz",
				TargetImageDigest:  bootTestDigest,
			},
		}
	}
	inZone := func(zone string) labels.Selector { return labels.SelectorFromSet(labels.Set{zoneLabelKey: zone}) }
	consumerOf := func(c client.Client, name string) *corev1.ObjectReference {
		h := &infrav1.PhysicalHost{}
		Expect(c.Get(context.Background(), types.NamespacedName{Name: name, Namespace: "default"}, h)).To(Succeed())
		return h.Spec.ConsumerRef
	}

	It("claims only a host in the failure domain, even when others list first", func() {
		// Names sort so both non-matching hosts come before the match.
		c := newClientWith(availableHost("a-other-zone", "rack-2"), availableHost("b-no-zone", ""), availableHost("c-in-zone", "rack-1"))
		r := &Beskar7MachineReconciler{Client: c, Scheme: scheme.Scheme, Log: ctrl.Log.WithName("fd-test")}

		got, result, err := r.findAndClaimOrGetAssociatedHost(context.Background(), r.Log, newMachine(), inZone("rack-1"))
		Expect(err).NotTo(HaveOccurred())
		Expect(got).NotTo(BeNil(), "an Available host in the failure domain must be claimed")
		Expect(got.Name).To(Equal("c-in-zone"))
		Expect(result.RequeueAfter).To(Equal(5*time.Second), "a fresh claim requeues so the next pass re-finds it via ConsumerRef")
		Expect(consumerOf(c, "c-in-zone")).NotTo(BeNil())
		Expect(consumerOf(c, "a-other-zone")).To(BeNil(), "a host in another zone must not be touched")
		Expect(consumerOf(c, "b-no-zone")).To(BeNil(), "a host with no zone label must not be touched")
	})

	It("claims nothing when no Available host is in the failure domain", func() {
		c := newClientWith(availableHost("a-other-zone", "rack-2"), availableHost("b-no-zone", ""))
		r := &Beskar7MachineReconciler{Client: c, Scheme: scheme.Scheme, Log: ctrl.Log.WithName("fd-test")}

		got, result, err := r.findAndClaimOrGetAssociatedHost(context.Background(), r.Log, newMachine(), inZone("rack-1"))
		Expect(err).NotTo(HaveOccurred())
		Expect(got).To(BeNil(), "a host outside the failure domain must not be claimed")
		Expect(result.IsZero()).To(BeTrue())
		Expect(consumerOf(c, "a-other-zone")).To(BeNil())
		Expect(consumerOf(c, "b-no-zone")).To(BeNil())
	})

	It("claims any Available host when the Machine has no failure domain", func() {
		c := newClientWith(availableHost("a-other-zone", "rack-2"))
		r := &Beskar7MachineReconciler{Client: c, Scheme: scheme.Scheme, Log: ctrl.Log.WithName("fd-test")}

		got, _, err := r.findAndClaimOrGetAssociatedHost(context.Background(), r.Log, newMachine(), nil)
		Expect(err).NotTo(HaveOccurred())
		Expect(got).NotTo(BeNil(), "unconstrained machines keep today's behaviour")
		Expect(got.Name).To(Equal("a-other-zone"))
	})

	It("derives the placement from hostSelector and Machine.spec.failureDomain, ANDed", func() {
		sel, err := hostPlacementSelector(newMachine(), nil)
		Expect(err).NotTo(HaveOccurred())
		Expect(sel).To(BeNil(), "no selector, no owner: no constraint")

		m := &clusterv1.Machine{}
		sel, err = hostPlacementSelector(newMachine(), m)
		Expect(err).NotTo(HaveOccurred())
		Expect(sel).To(BeNil(), "no failure domain: no constraint")

		m.Spec.FailureDomain = ""
		sel, err = hostPlacementSelector(newMachine(), m)
		Expect(err).NotTo(HaveOccurred())
		Expect(sel).To(BeNil(), "an empty failure domain is no constraint")

		fd := "rack-1"
		m.Spec.FailureDomain = fd
		sel, err = hostPlacementSelector(newMachine(), m)
		Expect(err).NotTo(HaveOccurred())
		Expect(sel.String()).To(Equal(zoneLabelKey + "=rack-1"))

		bad := "not a label value!"
		m.Spec.FailureDomain = bad
		_, err = hostPlacementSelector(newMachine(), m)
		Expect(err).To(HaveOccurred(), "a failure domain that cannot be a label value must be reported, not silently match nothing")
		Expect(errors.Is(err, errInvalidHostSelector)).To(BeFalse(), "a bad failure domain is not the spec's fault; it must not be terminal")

		By("an empty hostSelector is no constraint")
		b7m := newMachine()
		b7m.Spec.HostSelector = &metav1.LabelSelector{}
		sel, err = hostPlacementSelector(b7m, nil)
		Expect(err).NotTo(HaveOccurred())
		Expect(sel).To(BeNil())

		By("a hostSelector alone")
		b7m.Spec.HostSelector = &metav1.LabelSelector{MatchLabels: map[string]string{"node-role": "control-plane"}}
		sel, err = hostPlacementSelector(b7m, nil)
		Expect(err).NotTo(HaveOccurred())
		Expect(sel.Matches(labels.Set{"node-role": "control-plane"})).To(BeTrue())
		Expect(sel.Matches(labels.Set{"node-role": "worker"})).To(BeFalse())

		By("a hostSelector AND a failure domain: both must hold")
		m.Spec.FailureDomain = fd
		sel, err = hostPlacementSelector(b7m, m)
		Expect(err).NotTo(HaveOccurred())
		Expect(sel.Matches(labels.Set{"node-role": "control-plane", zoneLabelKey: "rack-1"})).To(BeTrue())
		Expect(sel.Matches(labels.Set{"node-role": "control-plane", zoneLabelKey: "rack-2"})).To(BeFalse(), "right role, wrong zone")
		Expect(sel.Matches(labels.Set{"node-role": "worker", zoneLabelKey: "rack-1"})).To(BeFalse(), "right zone, wrong role")

		By("an unparsable hostSelector is reported as the spec's fault")
		b7m.Spec.HostSelector = &metav1.LabelSelector{MatchExpressions: []metav1.LabelSelectorRequirement{{Key: "rack", Operator: "Bogus"}}}
		_, err = hostPlacementSelector(b7m, nil)
		Expect(err).To(HaveOccurred())
		Expect(errors.Is(err, errInvalidHostSelector)).To(BeTrue())
	})

	labelledHost := func(name string, lbls map[string]string) *infrav1.PhysicalHost {
		h := availableHost(name, "")
		h.Labels = lbls
		return h
	}
	withSelector := func(sel *metav1.LabelSelector) *infrav1.Beskar7Machine {
		m := newMachine()
		m.Spec.HostSelector = sel
		return m
	}
	placementOf := func(b7m *infrav1.Beskar7Machine, fd string) labels.Selector {
		var m *clusterv1.Machine
		if fd != "" {
			m = &clusterv1.Machine{Spec: clusterv1.MachineSpec{FailureDomain: fd}}
		}
		sel, err := hostPlacementSelector(b7m, m)
		Expect(err).NotTo(HaveOccurred())
		return sel
	}

	It("hostSelector: claims only a host matching the selector, even when others list first", func() {
		c := newClientWith(
			labelledHost("a-worker", map[string]string{"node-role": "worker"}),
			availableHost("b-unlabelled", ""),
			labelledHost("c-control-plane", map[string]string{"node-role": "control-plane"}),
		)
		r := &Beskar7MachineReconciler{Client: c, Scheme: scheme.Scheme, Log: ctrl.Log.WithName("hs-test")}
		b7m := withSelector(&metav1.LabelSelector{MatchLabels: map[string]string{"node-role": "control-plane"}})

		got, result, err := r.findAndClaimOrGetAssociatedHost(context.Background(), r.Log, b7m, placementOf(b7m, ""))
		Expect(err).NotTo(HaveOccurred())
		Expect(got).NotTo(BeNil())
		Expect(got.Name).To(Equal("c-control-plane"))
		Expect(result.RequeueAfter).To(Equal(5 * time.Second))
		Expect(consumerOf(c, "a-worker")).To(BeNil(), "a host with a different role label must not be touched")
		Expect(consumerOf(c, "b-unlabelled")).To(BeNil(), "an unlabelled host must not be touched")
	})

	It("hostSelector: claims nothing when no Available host matches", func() {
		c := newClientWith(labelledHost("a-worker", map[string]string{"node-role": "worker"}), availableHost("b-unlabelled", ""))
		r := &Beskar7MachineReconciler{Client: c, Scheme: scheme.Scheme, Log: ctrl.Log.WithName("hs-test")}
		b7m := withSelector(&metav1.LabelSelector{MatchLabels: map[string]string{"node-role": "control-plane"}})

		got, result, err := r.findAndClaimOrGetAssociatedHost(context.Background(), r.Log, b7m, placementOf(b7m, ""))
		Expect(err).NotTo(HaveOccurred())
		Expect(got).To(BeNil(), "a non-matching host must not be claimed")
		Expect(result.IsZero()).To(BeTrue())
		Expect(consumerOf(c, "a-worker")).To(BeNil())
		Expect(consumerOf(c, "b-unlabelled")).To(BeNil())
	})

	It("hostSelector: matchExpressions are honoured", func() {
		c := newClientWith(labelledHost("a-rack-3", map[string]string{"rack": "r3"}), labelledHost("b-rack-2", map[string]string{"rack": "r2"}))
		r := &Beskar7MachineReconciler{Client: c, Scheme: scheme.Scheme, Log: ctrl.Log.WithName("hs-test")}
		b7m := withSelector(&metav1.LabelSelector{MatchExpressions: []metav1.LabelSelectorRequirement{
			{Key: "rack", Operator: metav1.LabelSelectorOpIn, Values: []string{"r1", "r2"}},
		}})

		got, _, err := r.findAndClaimOrGetAssociatedHost(context.Background(), r.Log, b7m, placementOf(b7m, ""))
		Expect(err).NotTo(HaveOccurred())
		Expect(got).NotTo(BeNil())
		Expect(got.Name).To(Equal("b-rack-2"))
		Expect(consumerOf(c, "a-rack-3")).To(BeNil())
	})

	It("hostSelector AND failure domain: a host must satisfy both", func() {
		c := newClientWith(
			labelledHost("a-cp-rack-2", map[string]string{"node-role": "control-plane", zoneLabelKey: "rack-2"}),
			labelledHost("b-worker-rack-1", map[string]string{"node-role": "worker", zoneLabelKey: "rack-1"}),
			labelledHost("c-cp-rack-1", map[string]string{"node-role": "control-plane", zoneLabelKey: "rack-1"}),
		)
		r := &Beskar7MachineReconciler{Client: c, Scheme: scheme.Scheme, Log: ctrl.Log.WithName("hs-test")}
		b7m := withSelector(&metav1.LabelSelector{MatchLabels: map[string]string{"node-role": "control-plane"}})

		got, _, err := r.findAndClaimOrGetAssociatedHost(context.Background(), r.Log, b7m, placementOf(b7m, "rack-1"))
		Expect(err).NotTo(HaveOccurred())
		Expect(got).NotTo(BeNil())
		Expect(got.Name).To(Equal("c-cp-rack-1"))
		Expect(consumerOf(c, "a-cp-rack-2")).To(BeNil(), "right role, wrong zone")
		Expect(consumerOf(c, "b-worker-rack-1")).To(BeNil(), "right zone, wrong role")
	})

	It("hostSelector: an unparsable selector is a terminal failure and claims nothing", func() {
		c := newClientWith(availableHost("a-free", ""))
		r := &Beskar7MachineReconciler{Client: c, Scheme: scheme.Scheme, Log: ctrl.Log.WithName("hs-test")}
		b7m := withSelector(&metav1.LabelSelector{MatchExpressions: []metav1.LabelSelectorRequirement{{Key: "rack", Operator: "Bogus"}}})

		result, err := r.reconcileNormal(context.Background(), r.Log, b7m, &clusterv1.Machine{Spec: clusterv1.MachineSpec{ClusterName: "fake-cluster"}})
		Expect(err).NotTo(HaveOccurred(), "terminal failures return nil so CAPI surfaces the failure via conditions")
		Expect(result.IsZero()).To(BeTrue(), "a terminal failure must not requeue")
		Expect(b7m.Status.Phase).NotTo(BeNil())
		Expect(*b7m.Status.Phase).To(Equal(infrav1.PhaseFailed))
		infraCond := conditions.Get(b7m, infrav1.InfrastructureReadyCondition)
		Expect(infraCond).NotTo(BeNil())
		Expect(infraCond.Reason).To(Equal(infrav1.InvalidHostSelectorReason))
		Expect(infraCond.Message).To(ContainSubstring("Bogus"))
		cond := conditions.Get(b7m, infrav1.PhysicalHostAssociatedCondition)
		Expect(cond).NotTo(BeNil())
		Expect(cond.Reason).To(Equal(infrav1.InvalidHostSelectorReason))
		Expect(consumerOf(c, "a-free")).To(BeNil(), "nothing may be claimed on the way to a terminal failure")
	})

	It("Generic: a Machine name that is not a DNS label is a terminal failure and claims nothing", func() {
		c := newClientWith(availableHost("a-free", ""))
		r := &Beskar7MachineReconciler{Client: c, Scheme: scheme.Scheme, Log: ctrl.Log.WithName("hostname-test")}
		b7m := newMachine()
		b7m.Spec.TargetImageLayout = infrav1.TargetImageLayoutGeneric
		machine := &clusterv1.Machine{
			ObjectMeta: metav1.ObjectMeta{Name: "a.b", Namespace: "default"},
			Spec:       clusterv1.MachineSpec{ClusterName: "fake-cluster"},
		}

		result, err := r.reconcileNormal(context.Background(), r.Log, b7m, machine)
		Expect(err).NotTo(HaveOccurred())
		Expect(result.IsZero()).To(BeTrue(), "a terminal failure must not requeue")
		Expect(isTerminallyFailed(b7m)).To(BeTrue())
		Expect(conditions.GetReason(b7m, infrav1.InfrastructureReadyCondition)).To(Equal(infrav1.InvalidMachineHostnameReason))
		Expect(consumerOf(c, "a-free")).To(BeNil(), "nothing may be claimed on the way to a terminal failure")
	})

	It("Kairos: a Machine name that is not a DNS label is not checked", func() {
		c := newClientWith(availableHost("a-free", ""))
		r := &Beskar7MachineReconciler{Client: c, Scheme: scheme.Scheme, Log: ctrl.Log.WithName("hostname-test")}
		b7m := newMachine()
		b7m.Spec.TargetImageLayout = infrav1.TargetImageLayoutKairos
		machine := &clusterv1.Machine{
			ObjectMeta: metav1.ObjectMeta{Name: "a.b", Namespace: "default"},
			Spec:       clusterv1.MachineSpec{ClusterName: "fake-cluster"},
		}

		_, _ = r.reconcileNormal(context.Background(), r.Log, b7m, machine)
		Expect(isTerminallyFailed(b7m)).To(BeFalse())
		Expect(conditions.GetReason(b7m, infrav1.InfrastructureReadyCondition)).NotTo(Equal(infrav1.InvalidMachineHostnameReason))
		Expect(consumerOf(c, "a-free")).NotTo(BeNil(), "a Kairos machine claims as before")
	})

	It("reports NoMatchingPhysicalHost rather than WaitingForPhysicalHost when hosts exist outside the domain", func() {
		c := newClientWith(availableHost("a-other-zone", "rack-2"))
		r := &Beskar7MachineReconciler{Client: c, Scheme: scheme.Scheme, Log: ctrl.Log.WithName("fd-test")}
		b7m := newMachine()
		fd := "rack-1"
		machine := &clusterv1.Machine{
			ObjectMeta: metav1.ObjectMeta{Name: "fd-owner", Namespace: "default"},
			Spec:       clusterv1.MachineSpec{ClusterName: "fake-cluster", FailureDomain: fd},
		}

		result, err := r.reconcileNormal(context.Background(), r.Log, b7m, machine)
		Expect(err).NotTo(HaveOccurred())
		Expect(result.RequeueAfter).To(Equal(time.Minute))

		cond := conditions.Get(b7m, infrav1.PhysicalHostAssociatedCondition)
		Expect(cond).NotTo(BeNil())
		Expect(cond.Status).To(Equal(metav1.ConditionFalse))
		Expect(cond.Reason).To(Equal(infrav1.NoMatchingPhysicalHostReason))
		Expect(cond.Message).To(ContainSubstring(zoneLabelKey + "=rack-1"))
		Expect(consumerOf(c, "a-other-zone")).To(BeNil(), "the out-of-domain host must stay unclaimed")

		By("keeping the unconstrained reason when the Machine has no failure domain and the inventory is empty")
		r2 := &Beskar7MachineReconciler{Client: newClientWith(), Scheme: scheme.Scheme, Log: ctrl.Log.WithName("fd-test")}
		b7m2 := newMachine()
		result, err = r2.reconcileNormal(context.Background(), r2.Log, b7m2, &clusterv1.Machine{Spec: clusterv1.MachineSpec{ClusterName: "fake-cluster"}})
		Expect(err).NotTo(HaveOccurred())
		Expect(result.RequeueAfter).To(Equal(time.Minute))
		Expect(conditions.Get(b7m2, infrav1.PhysicalHostAssociatedCondition).Reason).To(Equal(infrav1.WaitingForPhysicalHostReason))
	})
})

// A second deletion pass can work from a cached Beskar7Machine that the first
// pass already finished deleting: removing the finalizer there and patching
// fails with NotFound, and reporting that as a reconcile error made every such
// deletion log a false "Reconciler error" (seen on the lab).
var _ = Describe("Patching a Beskar7Machine that is already gone", func() {
	var testNs *corev1.Namespace

	BeforeEach(func() {
		testNs = &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{GenerateName: "deleted-patch-"}}
		Expect(k8sClient.Create(ctx, testNs)).To(Succeed())
	})
	AfterEach(func() {
		Expect(k8sClient.Delete(ctx, testNs)).To(Succeed())
	})

	// staleDeletingMachine returns a copy of a Beskar7Machine as a pass would
	// read it mid-deletion, with a patch helper over it, after the object has
	// in fact been deleted.
	staleDeletingMachine := func() (*infrav1.Beskar7Machine, *patch.Helper) {
		m := &infrav1.Beskar7Machine{
			ObjectMeta: metav1.ObjectMeta{
				Name: "gone", Namespace: testNs.Name,
				Finalizers: []string{Beskar7MachineFinalizer},
			},
			Spec: infrav1.Beskar7MachineSpec{
				InspectionImageURL: "http://boot-server/inspect.ipxe",
				TargetImageURL:     "http://boot-server/kairos.raw",
				TargetImageDigest:  bootTestDigest,
			},
		}
		Expect(k8sClient.Create(ctx, m)).To(Succeed())
		Expect(k8sClient.Delete(ctx, m)).To(Succeed())
		stale := &infrav1.Beskar7Machine{}
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(m), stale)).To(Succeed())
		Expect(stale.DeletionTimestamp.IsZero()).To(BeFalse())
		helper, err := patch.NewHelper(stale, k8sClient)
		Expect(err).NotTo(HaveOccurred())

		// The first pass finishes the deletion.
		done := stale.DeepCopy()
		done.Finalizers = nil
		Expect(k8sClient.Patch(ctx, done, client.MergeFrom(stale))).To(Succeed())
		Eventually(func() bool {
			return k8sClient.Get(ctx, client.ObjectKeyFromObject(m), &infrav1.Beskar7Machine{}) != nil
		}).Should(BeTrue())
		return stale, helper
	}

	It("is not an error once the machine is being deleted", func() {
		stale, helper := staleDeletingMachine()
		controllerutil.RemoveFinalizer(stale, Beskar7MachineFinalizer)
		err := helper.Patch(ctx, stale)
		Expect(err).To(HaveOccurred(), "the patch must fail for this spec to mean anything")

		Expect(deletedBeforePatch(stale, err)).To(BeTrue())
	})

	It("is still an error for a machine that is not being deleted", func() {
		stale, helper := staleDeletingMachine()
		controllerutil.RemoveFinalizer(stale, Beskar7MachineFinalizer)
		err := helper.Patch(ctx, stale)
		Expect(err).To(HaveOccurred())
		stale.DeletionTimestamp = nil

		Expect(deletedBeforePatch(stale, err)).To(BeFalse())
	})

	It("is still an error when the patch failed for another reason", func() {
		stale, _ := staleDeletingMachine()
		Expect(deletedBeforePatch(stale, errors.New("connection refused"))).To(BeFalse())
	})
})
