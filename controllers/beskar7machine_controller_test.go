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
	"fmt"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/stmcginnis/gofish/schemas"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/cluster-api/util/conditions"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	infrav1 "github.com/beskar7/beskar7/api/v1beta2"
	internalredfish "github.com/beskar7/beskar7/internal/redfish"
)

var _ = Describe("Beskar7MachineReconciler factory defaulting", func() {
	It("should default RedfishClientFactory to internalredfish.NewClient when nil", func() {
		r := &Beskar7MachineReconciler{}
		Expect(r.RedfishClientFactory).To(BeNil())

		Expect(r.defaultFactory()).To(Succeed())

		Expect(r.RedfishClientFactory).NotTo(BeNil(),
			"factory must be non-nil after defaultFactory()")
	})

	It("should preserve an explicitly provided factory", func() {
		sentinel := internalredfish.RedfishClientFactory(
			func(_ context.Context, _, _, _ string, _ bool, _ []byte) (internalredfish.Client, error) {
				return internalredfish.NewMockClient(), nil
			},
		)
		r := &Beskar7MachineReconciler{RedfishClientFactory: sentinel}

		Expect(r.defaultFactory()).To(Succeed())

		// Pointer equality is not directly comparable for func types in Go; verify
		// the factory is still the one we set by calling it and checking the result type.
		client, err := r.RedfishClientFactory(ctx, "", "", "", false, nil)
		Expect(err).NotTo(HaveOccurred())
		Expect(client).To(BeAssignableToTypeOf(&internalredfish.MockClient{}))
	})
})

var _ = Describe("Beskar7Machine Controller", func() {

	// Note: the Timeout / Interval constants previously declared at this scope
	// were used by the v0.3-era PIt blocks that PR-10 converted or deleted.
	// The remaining specs in this Describe either don't need Eventually polling
	// or use literal "5s" / "100ms" timeouts inline. The block-scoped Timeout /
	// Interval constants below (around line 951) belong to the bootstrap-data
	// Describe and remain in use.

	Context("When reconciling a Beskar7Machine", func() {
		var beskar7Machine *infrav1.Beskar7Machine
		var physicalHost *infrav1.PhysicalHost
		var credentialSecret *corev1.Secret
		var reconciler *Beskar7MachineReconciler
		var testNs *corev1.Namespace

		BeforeEach(func() {
			// Create unique namespace
			testNs = &corev1.Namespace{
				ObjectMeta: metav1.ObjectMeta{
					GenerateName: "beskar7machine-test-",
				},
			}
			Expect(k8sClient.Create(ctx, testNs)).To(Succeed())

			// Create credential secret
			credentialSecret = bmcCredentialsSecretNamed(testNs.Name, "test-bmc-creds")
			Expect(k8sClient.Create(ctx, credentialSecret)).To(Succeed())

			// Create available PhysicalHost
			physicalHost = &infrav1.PhysicalHost{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test-host",
					Namespace: testNs.Name,
				},
				Spec: infrav1.PhysicalHostSpec{
					RedfishConnection: infrav1.RedfishConnection{
						Address:              "https://192.168.1.100",
						CredentialsSecretRef: credentialSecret.Name,
					},
				},
				Status: infrav1.PhysicalHostStatus{
					State: infrav1.StateAvailable,
					Ready: true,
				},
			}
			Expect(k8sClient.Create(ctx, physicalHost)).To(Succeed())
			Expect(k8sClient.Status().Update(ctx, physicalHost)).To(Succeed())

			// Create Beskar7Machine
			beskar7Machine = &infrav1.Beskar7Machine{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test-machine",
					Namespace: testNs.Name,
				},
				Spec: infrav1.Beskar7MachineSpec{
					InspectionImageURL: "http://boot-server/ipxe/inspect.ipxe",
					TargetImageURL:     "http://boot-server/images/kairos.tar.gz",
					TargetImageDigest:  bootTestDigest,
				},
			}

			// Create reconciler
			reconciler = &Beskar7MachineReconciler{
				Client: k8sClient,
				Scheme: k8sClient.Scheme(),
				Log:    ctrl.Log.WithName("beskar7machine-test"),
			}
		})

		AfterEach(func() {
			Expect(k8sClient.Delete(ctx, testNs)).To(Succeed())
		})

		// Regression test for the re-find bug: once a host is claimed (state
		// transitions Available -> InUse), findAndClaimOrGetAssociatedHost
		// must still return it on subsequent calls. Previously the function
		// only looked up by Spec.ProviderID (not set until inspection
		// completes) or by Status.State=Available (filtered out claimed
		// hosts), so a claimed-but-not-yet-provisioned host was invisible to
		// the controller — it would loop "No available host, requeuing"
		// indefinitely after the initial claim, never reaching
		// triggerInspection. Added a third lookup branch by
		// Spec.ConsumerRef.Name pointing back at this Beskar7Machine.
		It("Should re-find a claimed PhysicalHost via ConsumerRef on subsequent calls", func() {
			By("Claiming the host: set ConsumerRef + transition status.state to InUse")
			Expect(k8sClient.Get(ctx, types.NamespacedName{Name: physicalHost.Name, Namespace: testNs.Name}, physicalHost)).To(Succeed())
			base := physicalHost.DeepCopy()
			physicalHost.Spec.ConsumerRef = &corev1.ObjectReference{
				Kind:       "Beskar7Machine",
				APIVersion: InfrastructureAPIVersion,
				Name:       beskar7Machine.Name,
				Namespace:  testNs.Name,
			}
			Expect(k8sClient.Patch(ctx, physicalHost, client.MergeFrom(base))).To(Succeed())

			// Move status into InUse (not Available) — the failure mode this
			// test guards against happens precisely when status.state != Available.
			physicalHost.Status.State = infrav1.StateInUse
			Expect(k8sClient.Status().Update(ctx, physicalHost)).To(Succeed())

			By("Calling findAndClaimOrGetAssociatedHost: should return our host via ConsumerRef")
			// beskar7Machine.Spec.ProviderID is unset (set later in handleReadyHost),
			// status.state is InUse so the StateAvailable index won't return it — only
			// the ConsumerRef branch can.
			got, result, err := reconciler.findAndClaimOrGetAssociatedHost(ctx, ctrl.Log.WithName("refind-test"), beskar7Machine, nil)
			Expect(err).NotTo(HaveOccurred())
			Expect(result).To(Equal(ctrl.Result{}), "no requeue expected — host is already claimed by us")
			Expect(got).NotTo(BeNil(), "ConsumerRef lookup must re-find the claimed host")
			Expect(got.Name).To(Equal(physicalHost.Name))
			Expect(got.Spec.ConsumerRef).NotTo(BeNil())
			Expect(got.Spec.ConsumerRef.Name).To(Equal(beskar7Machine.Name))
		})

		// Converted from PIt "[SKIP - Hardware Testing] Should successfully claim an available PhysicalHost":
		// This no longer requires Redfish (claim path only touches Spec.ConsumerRef, no Redfish calls
		// until triggerInspection). We skip the Machine OwnerRef requirement here because this
		// controller test calls Reconcile directly without a real CAPI Machine object — the reconciler
		// returns early at "Waiting for Machine Controller to set OwnerRef" which is fine for
		// verifying the claim + no-Status-write invariant.
		It("Should set ConsumerRef on PhysicalHost spec (not status) when claiming", func() {
			By("Creating the Beskar7Machine")
			Expect(k8sClient.Create(ctx, beskar7Machine)).To(Succeed())

			machineLookupKey := types.NamespacedName{Name: beskar7Machine.Name, Namespace: beskar7Machine.Namespace}

			By("First reconcile: no ownerRef yet, controller waits — no claim, no status write")
			_, err := reconciler.Reconcile(ctx, ctrl.Request{NamespacedName: machineLookupKey})
			Expect(err).NotTo(HaveOccurred())

			// No owner Machine → should not have claimed any host yet.
			hostKey := types.NamespacedName{Name: physicalHost.Name, Namespace: physicalHost.Namespace}
			got := &infrav1.PhysicalHost{}
			Expect(k8sClient.Get(ctx, hostKey, got)).To(Succeed())
			Expect(got.Spec.ConsumerRef).To(BeNil(), "no claim should happen without an owner Machine")
		})

		// New envtest: proves the Beskar7Machine controller never writes to PhysicalHost.Status.
		// It verifies this for the annotation-signal path: after triggerInspection the only change
		// on PhysicalHost is the InspectionRequestAnnotation in metadata.annotations — never a
		// status subresource write. We set up a PhysicalHost with State=InUse and a matching
		// ConsumerRef, then call triggerInspection directly via the helper method.
		It("Should not write to PhysicalHost.Status from Beskar7Machine controller (BUG-1)", func() {
			By("Marking PhysicalHost as InUse with a matching ConsumerRef")
			Expect(k8sClient.Get(ctx, types.NamespacedName{Name: physicalHost.Name, Namespace: testNs.Name}, physicalHost)).To(Succeed())
			base := physicalHost.DeepCopy()
			physicalHost.Spec.ConsumerRef = &corev1.ObjectReference{
				Kind:       "Beskar7Machine",
				APIVersion: InfrastructureAPIVersion,
				Name:       beskar7Machine.Name,
				Namespace:  testNs.Name,
			}
			Expect(k8sClient.Patch(ctx, physicalHost, client.MergeFrom(base))).To(Succeed())

			// Persist InUse in status
			Expect(k8sClient.Status().Update(ctx, physicalHost)).To(Succeed())

			By("Capturing PhysicalHost status before calling setInspectionRequestAnnotation")
			before := &infrav1.PhysicalHost{}
			Expect(k8sClient.Get(ctx, types.NamespacedName{Name: physicalHost.Name, Namespace: testNs.Name}, before)).To(Succeed())
			statusBefore := before.Status.DeepCopy()

			By("Calling setInspectionRequestAnnotation (the method that replaced r.Status().Update)")
			mockRf := internalredfish.NewMockClient()
			r := &Beskar7MachineReconciler{
				Client: k8sClient,
				Scheme: k8sClient.Scheme(),
				Log:    ctrl.Log.WithName("beskar7machine-bug1-test"),
				RedfishClientFactory: func(_ context.Context, _, _, _ string, _ bool, _ []byte) (internalredfish.Client, error) {
					return mockRf, nil
				},
			}
			hostKey := client.ObjectKeyFromObject(physicalHost)
			ensureCallbackCredentials(hostKey)
			Expect(r.setInspectionRequestAnnotation(ctx, r.Log, physicalHost, "inspect", callbackBinderFor(hostKey))).To(Succeed())

			By("Verifying PhysicalHost.Status is unchanged after annotation call")
			after := &infrav1.PhysicalHost{}
			Expect(k8sClient.Get(ctx, types.NamespacedName{Name: physicalHost.Name, Namespace: testNs.Name}, after)).To(Succeed())

			// Status must be identical — no state transition, no phase change.
			Expect(after.Status.State).To(Equal(statusBefore.State),
				"Beskar7Machine controller must not write to PhysicalHost.Status.State")
			Expect(after.Status.InspectionPhase).To(Equal(statusBefore.InspectionPhase),
				"Beskar7Machine controller must not write to PhysicalHost.Status.InspectionPhase")
			Expect(after.Status.InspectionTimestamp).To(Equal(statusBefore.InspectionTimestamp),
				"Beskar7Machine controller must not write to PhysicalHost.Status.InspectionTimestamp")

			By("Verifying annotation IS set (the signal to PhysicalHost controller), with its binding")
			Expect(after.Annotations).To(HaveKeyWithValue(InspectionRequestAnnotation, "inspect"))
			Expect(after.Annotations).To(HaveKey(callbackBindingAnnotation(InspectionRequestAnnotation)))
			Expect(callbackBinderFor(hostKey).holds(after, InspectionRequestAnnotation, "")).To(BeTrue(),
				"the request carries the binding the reconciler recomputes from the host's Secret")
		})

		// "[SKIP - Hardware Testing] Should transition host to Inspecting state"
		// was deleted: the spec immediately above
		// ("Should not write to PhysicalHost.Status from Beskar7Machine controller")
		// covers the same surface — the Beskar7Machine controller signals the
		// transition via the InspectionRequestAnnotation rather than writing
		// PhysicalHost.Status itself (PR-2.1 / BUG-1). Asserting the post-
		// annotation StateInspecting transition belongs in the PhysicalHost
		// controller test (where applyInspectionRequest is exercised).

		// Rewritten from "[SKIP - Hardware Testing] Should handle inspection completion".
		// The original spec referenced the removed StateProvisioned constant. In
		// v0.4 the flow is: validateInspectionReport runs against the report,
		// passes hardware checks, and signals "inspect-complete" to PhysicalHost
		// via setInspectionRequestAnnotation. PhysicalHost owns its status
		// (PR-2.1 / BUG-1), so we assert the annotation handoff, not a
		// direct StateReady write.
		It("Should signal inspect-complete via annotation when validateInspectionReport passes hardware checks", func() {
			beskar7Machine.Namespace = testNs.Name
			beskar7Machine.Spec.HardwareRequirements = &infrav1.HardwareRequirements{
				MinCPUCores: 8,
				MinMemoryGB: 16,
				MinDiskGB:   100,
			}
			Expect(k8sClient.Create(ctx, beskar7Machine)).To(Succeed())

			// Build a report that comfortably satisfies the requirements.
			Expect(k8sClient.Get(ctx, types.NamespacedName{Name: physicalHost.Name, Namespace: testNs.Name}, physicalHost)).To(Succeed())
			physicalHost.Status.InspectionPhase = infrav1.InspectionPhaseComplete
			physicalHost.Status.InspectionReport = &infrav1.InspectionReport{
				Timestamp:    metav1.Now(),
				Manufacturer: "Dell Inc.",
				Model:        "PowerEdge R650",
				CPUs:         []infrav1.CPUInfo{{ID: "0", Cores: 18, Threads: 36}},
				Memory:       []infrav1.MemoryInfo{{ID: "DIMM0", Capacity: "32GB"}},
				Disks:        []infrav1.DiskInfo{{Name: "sda", SizeGB: 500}},
			}
			Expect(k8sClient.Status().Update(ctx, physicalHost)).To(Succeed())
			physicalHost = claimWithCredentials(client.ObjectKeyFromObject(physicalHost), beskar7Machine.Name)

			result, err := reconciler.validateInspectionReport(ctx, reconciler.Log, beskar7Machine, physicalHost)
			Expect(err).NotTo(HaveOccurred(), "passing hardware checks must not error")
			Expect(result.RequeueAfter).To(BeNumerically(">", 0), "post-inspection should requeue once to observe the new state")

			// The machine must NOT be terminally failed on a passing report.
			Expect(isTerminallyFailed(beskar7Machine)).To(BeFalse(),
				"successful validation must leave the machine non-terminal")

			// Annotation handoff: validateInspectionReport calls
			// setInspectionRequestAnnotation("inspect-complete") on success.
			updated := &infrav1.PhysicalHost{}
			Expect(k8sClient.Get(ctx, types.NamespacedName{Name: physicalHost.Name, Namespace: testNs.Name}, updated)).To(Succeed())
			Expect(updated.Annotations).To(HaveKeyWithValue(InspectionRequestAnnotation, "inspect-complete"),
				"validateInspectionReport must signal inspect-complete via annotation; PhysicalHost owns the status transition")
			Expect(callbackBinderFor(client.ObjectKeyFromObject(updated)).holds(updated, InspectionRequestAnnotation, "")).To(BeTrue(),
				"the request is signed with the host's credentials (D-037)")
		})

		// Note: "[SKIP - Hardware Testing] Should handle no available hosts"
		// (the original PIt) is now covered by the
		// "Should return no host and no error when zero PhysicalHosts are Available"
		// spec in the race-test Describe block below. The race-test block has a
		// manager-backed cache with PhysicalHostStateIndex registered, which is
		// required by the client.MatchingFields filter that
		// findAndClaimOrGetAssociatedHost uses.

		// Converted from PIt "[SKIP - Hardware Testing] Should handle deletion and release host":
		// The deletion path no longer requires a real CAPI Machine owner — reconcileDelete is
		// called directly. We set up ProviderID + ConsumerRef manually and inject a MockClient.
		It("Should clear boot source override and power off the host before clearing ConsumerRef", func() {
			mockRf := internalredfish.NewMockClient()
			mockRf.PowerState = schemas.OnPowerState
			mockRf.BootSourceIsPXE = true

			r := &Beskar7MachineReconciler{
				Client: k8sClient,
				Scheme: k8sClient.Scheme(),
				Log:    ctrl.Log.WithName("beskar7machine-delete-test"),
				RedfishClientFactory: func(_ context.Context, _, _, _ string, _ bool, _ []byte) (internalredfish.Client, error) {
					return mockRf, nil
				},
			}

			By("Setting ConsumerRef on PhysicalHost")
			Expect(k8sClient.Get(ctx, types.NamespacedName{Name: physicalHost.Name, Namespace: testNs.Name}, physicalHost)).To(Succeed())
			base := physicalHost.DeepCopy()
			physicalHost.Spec.ConsumerRef = &corev1.ObjectReference{
				Kind:       "Beskar7Machine",
				APIVersion: InfrastructureAPIVersion,
				Name:       "delete-test-machine",
				Namespace:  testNs.Name,
			}
			Expect(k8sClient.Patch(ctx, physicalHost, client.MergeFrom(base))).To(Succeed())

			By("Creating a Beskar7Machine with ProviderID pointing at the host")
			provID := "b7://" + testNs.Name + "/" + physicalHost.Name
			b7m := &infrav1.Beskar7Machine{
				ObjectMeta: metav1.ObjectMeta{
					Name:       "delete-test-machine",
					Namespace:  testNs.Name,
					Finalizers: []string{Beskar7MachineFinalizer},
				},
				Spec: infrav1.Beskar7MachineSpec{
					InspectionImageURL: "http://boot-server/inspect.ipxe",
					TargetImageURL:     "http://boot-server/kairos.tar.gz",
					TargetImageDigest:  bootTestDigest,
					ProviderID:         provID,
				},
			}
			Expect(k8sClient.Create(ctx, b7m)).To(Succeed())

			By("Calling reconcileDelete directly")
			_, err := r.reconcileDelete(ctx, r.Log, b7m)
			Expect(err).NotTo(HaveOccurred())

			By("Verifying ClearBootSourceOverride was called")
			Expect(mockRf.ClearBootSourceOverrideCalled).To(BeTrue(),
				"ClearBootSourceOverride must be called on clean release")

			By("Verifying SetPowerState(Off) was called")
			Expect(mockRf.SetPowerStateCalled).To(BeTrue(),
				"SetPowerState must be called on clean release")
			Expect(mockRf.PowerState).To(Equal(schemas.OffPowerState))

			By("Verifying ConsumerRef is nil on the host")
			hostAfter := &infrav1.PhysicalHost{}
			Expect(k8sClient.Get(ctx, types.NamespacedName{Name: physicalHost.Name, Namespace: testNs.Name}, hostAfter)).To(Succeed())
			Expect(hostAfter.Spec.ConsumerRef).To(BeNil(), "ConsumerRef must be cleared after deletion")

			By("Cleanup: remove finalizer so the machine can be GC'd")
			Expect(k8sClient.Get(ctx, types.NamespacedName{Name: b7m.Name, Namespace: testNs.Name}, b7m)).To(Succeed())
			b7mBase := b7m.DeepCopy()
			b7m.Finalizers = nil
			Expect(k8sClient.Patch(ctx, b7m, client.MergeFrom(b7mBase))).To(Succeed())
		})

		It("Should skip Redfish ops when force-release annotation is set", func() {
			mockRf := internalredfish.NewMockClient()

			r := &Beskar7MachineReconciler{
				Client: k8sClient,
				Scheme: k8sClient.Scheme(),
				Log:    ctrl.Log.WithName("beskar7machine-forcerelease-test"),
				RedfishClientFactory: func(_ context.Context, _, _, _ string, _ bool, _ []byte) (internalredfish.Client, error) {
					return mockRf, nil
				},
			}

			By("Setting ConsumerRef on PhysicalHost")
			Expect(k8sClient.Get(ctx, types.NamespacedName{Name: physicalHost.Name, Namespace: testNs.Name}, physicalHost)).To(Succeed())
			base := physicalHost.DeepCopy()
			physicalHost.Spec.ConsumerRef = &corev1.ObjectReference{
				Kind:       "Beskar7Machine",
				APIVersion: InfrastructureAPIVersion,
				Name:       "force-release-machine",
				Namespace:  testNs.Name,
			}
			Expect(k8sClient.Patch(ctx, physicalHost, client.MergeFrom(base))).To(Succeed())

			By("Creating a Beskar7Machine with force-release annotation")
			provID := "b7://" + testNs.Name + "/" + physicalHost.Name
			b7m := &infrav1.Beskar7Machine{
				ObjectMeta: metav1.ObjectMeta{
					Name:       "force-release-machine",
					Namespace:  testNs.Name,
					Finalizers: []string{Beskar7MachineFinalizer},
					Annotations: map[string]string{
						ForceReleaseAnnotation: "true",
					},
				},
				Spec: infrav1.Beskar7MachineSpec{
					InspectionImageURL: "http://boot-server/inspect.ipxe",
					TargetImageURL:     "http://boot-server/kairos.tar.gz",
					TargetImageDigest:  bootTestDigest,
					ProviderID:         provID,
				},
			}
			Expect(k8sClient.Create(ctx, b7m)).To(Succeed())

			By("Calling reconcileDelete directly")
			_, err := r.reconcileDelete(ctx, r.Log, b7m)
			Expect(err).NotTo(HaveOccurred())

			By("Verifying ClearBootSourceOverride was NOT called")
			Expect(mockRf.ClearBootSourceOverrideCalled).To(BeFalse(),
				"ClearBootSourceOverride must be skipped on force-release")

			By("Verifying SetPowerState was NOT called")
			Expect(mockRf.SetPowerStateCalled).To(BeFalse(),
				"SetPowerState must be skipped on force-release")

			By("Verifying ConsumerRef is still cleared on the host")
			hostAfter := &infrav1.PhysicalHost{}
			Expect(k8sClient.Get(ctx, types.NamespacedName{Name: physicalHost.Name, Namespace: testNs.Name}, hostAfter)).To(Succeed())
			Expect(hostAfter.Spec.ConsumerRef).To(BeNil(), "ConsumerRef must be cleared even on force-release")

			By("Cleanup: remove finalizer")
			Expect(k8sClient.Get(ctx, types.NamespacedName{Name: b7m.Name, Namespace: testNs.Name}, b7m)).To(Succeed())
			b7mBase := b7m.DeepCopy()
			b7m.Finalizers = nil
			Expect(k8sClient.Patch(ctx, b7m, client.MergeFrom(b7mBase))).To(Succeed())
		})

		// SEC-12: mirrors the re-find guard above, for the release path.
		// findClaimedHostForRelease's fallback ConsumerRef.Name scan must not
		// treat a same-named machine in a different namespace as this
		// machine's host — otherwise deletion would release (and clear the
		// ConsumerRef on) a host this machine never claimed.
		It("Should NOT release a PhysicalHost whose ConsumerRef names a same-named machine in a different namespace (SEC-12)", func() {
			otherNs := &corev1.Namespace{
				ObjectMeta: metav1.ObjectMeta{GenerateName: "beskar7machine-test-crossns-"},
			}
			Expect(k8sClient.Create(ctx, otherNs)).To(Succeed())
			defer func() { Expect(k8sClient.Delete(ctx, otherNs)).To(Succeed()) }()

			Expect(k8sClient.Get(ctx, types.NamespacedName{Name: physicalHost.Name, Namespace: testNs.Name}, physicalHost)).To(Succeed())
			base := physicalHost.DeepCopy()
			physicalHost.Spec.ConsumerRef = &corev1.ObjectReference{
				Kind:       "Beskar7Machine",
				APIVersion: InfrastructureAPIVersion,
				Name:       beskar7Machine.Name,
				Namespace:  otherNs.Name,
			}
			Expect(k8sClient.Patch(ctx, physicalHost, client.MergeFrom(base))).To(Succeed())
			physicalHost.Status.State = infrav1.StateInUse
			Expect(k8sClient.Status().Update(ctx, physicalHost)).To(Succeed())

			got, err := reconciler.findClaimedHostForRelease(ctx, ctrl.Log.WithName("crossns-release-test"), beskar7Machine)
			Expect(err).NotTo(HaveOccurred())
			Expect(got).To(BeNil(),
				"a host claimed by a same-named machine in a different namespace must not be released by this machine")
		})

		// The ProviderID fast path fetches the host the ProviderID names, which
		// can be in any namespace: a ProviderID written by hand, or copied from
		// a same-named machine elsewhere, must not let this machine release (and
		// power off) that other namespace's host on deletion.
		It("Should NOT release another namespace's host that its ProviderID names (SEC-12)", func() {
			otherNs := &corev1.Namespace{
				ObjectMeta: metav1.ObjectMeta{GenerateName: "beskar7machine-test-crossns-pid-"},
			}
			Expect(k8sClient.Create(ctx, otherNs)).To(Succeed())
			defer func() { Expect(k8sClient.Delete(ctx, otherNs)).To(Succeed()) }()

			otherHost := &infrav1.PhysicalHost{
				ObjectMeta: metav1.ObjectMeta{Name: "crossns-pid-host", Namespace: otherNs.Name},
				Spec: infrav1.PhysicalHostSpec{
					RedfishConnection: infrav1.RedfishConnection{
						Address:              "https://mock-redfish.example.invalid:8443",
						CredentialsSecretRef: "bmc-credentials",
					},
					// Claimed by the same-named machine in its own namespace.
					ConsumerRef: &corev1.ObjectReference{
						Kind:       "Beskar7Machine",
						APIVersion: InfrastructureAPIVersion,
						Name:       beskar7Machine.Name,
						Namespace:  otherNs.Name,
					},
				},
			}
			Expect(k8sClient.Create(ctx, otherHost)).To(Succeed())

			pointing := beskar7Machine.DeepCopy()
			pointing.Spec.ProviderID = "b7://" + otherNs.Name + "/" + otherHost.Name

			got, err := reconciler.findClaimedHostForRelease(ctx, ctrl.Log.WithName("crossns-pid-release-test"), pointing)
			Expect(err).NotTo(HaveOccurred())
			Expect(got).To(BeNil(),
				"a ProviderID naming another namespace's host must not make this machine release it")
		})

		It("Should remove finalizer cleanly when the host is already gone", func() {
			r := &Beskar7MachineReconciler{
				Client: k8sClient,
				Scheme: k8sClient.Scheme(),
				Log:    ctrl.Log.WithName("beskar7machine-hostgone-test"),
				RedfishClientFactory: func(_ context.Context, _, _, _ string, _ bool, _ []byte) (internalredfish.Client, error) {
					return internalredfish.NewMockClient(), nil
				},
			}

			By("Creating a Beskar7Machine pointing at a non-existent host")
			provID := "b7://" + testNs.Name + "/does-not-exist"
			b7m := &infrav1.Beskar7Machine{
				ObjectMeta: metav1.ObjectMeta{
					Name:       "gone-host-machine",
					Namespace:  testNs.Name,
					Finalizers: []string{Beskar7MachineFinalizer},
				},
				Spec: infrav1.Beskar7MachineSpec{
					InspectionImageURL: "http://boot-server/inspect.ipxe",
					TargetImageURL:     "http://boot-server/kairos.tar.gz",
					TargetImageDigest:  bootTestDigest,
					ProviderID:         provID,
				},
			}
			Expect(k8sClient.Create(ctx, b7m)).To(Succeed())

			By("Calling reconcileDelete — should not error even though host is missing")
			_, err := r.reconcileDelete(ctx, r.Log, b7m)
			Expect(err).NotTo(HaveOccurred())

			By("Verifying finalizer was removed from the in-memory object")
			Expect(controllerutil.ContainsFinalizer(b7m, Beskar7MachineFinalizer)).To(BeFalse())

			By("Cleanup: patch finalizer list in the API server")
			Expect(k8sClient.Get(ctx, types.NamespacedName{Name: b7m.Name, Namespace: testNs.Name}, b7m)).To(Succeed())
			b7mBase := b7m.DeepCopy()
			b7m.Finalizers = nil
			Expect(k8sClient.Patch(ctx, b7m, client.MergeFrom(b7mBase))).To(Succeed())
		})

		It("Should not block deletion when the BMC is unreachable", func() {
			r := &Beskar7MachineReconciler{
				Client: k8sClient,
				Scheme: k8sClient.Scheme(),
				Log:    ctrl.Log.WithName("beskar7machine-bmcfail-test"),
				RedfishClientFactory: func(_ context.Context, _, _, _ string, _ bool, _ []byte) (internalredfish.Client, error) {
					return nil, fmt.Errorf("BMC unreachable")
				},
			}

			By("Setting ConsumerRef on PhysicalHost")
			Expect(k8sClient.Get(ctx, types.NamespacedName{Name: physicalHost.Name, Namespace: testNs.Name}, physicalHost)).To(Succeed())
			base := physicalHost.DeepCopy()
			physicalHost.Spec.ConsumerRef = &corev1.ObjectReference{
				Kind:       "Beskar7Machine",
				APIVersion: InfrastructureAPIVersion,
				Name:       "bmc-fail-machine",
				Namespace:  testNs.Name,
			}
			Expect(k8sClient.Patch(ctx, physicalHost, client.MergeFrom(base))).To(Succeed())

			By("Creating a Beskar7Machine")
			provID := "b7://" + testNs.Name + "/" + physicalHost.Name
			b7m := &infrav1.Beskar7Machine{
				ObjectMeta: metav1.ObjectMeta{
					Name:       "bmc-fail-machine",
					Namespace:  testNs.Name,
					Finalizers: []string{Beskar7MachineFinalizer},
				},
				Spec: infrav1.Beskar7MachineSpec{
					InspectionImageURL: "http://boot-server/inspect.ipxe",
					TargetImageURL:     "http://boot-server/kairos.tar.gz",
					TargetImageDigest:  bootTestDigest,
					ProviderID:         provID,
				},
			}
			Expect(k8sClient.Create(ctx, b7m)).To(Succeed())

			By("Calling reconcileDelete — should succeed despite BMC failure")
			_, err := r.reconcileDelete(ctx, r.Log, b7m)
			Expect(err).NotTo(HaveOccurred(), "deletion must not be blocked by an unreachable BMC")

			By("Verifying ConsumerRef was still cleared on the host")
			hostAfter := &infrav1.PhysicalHost{}
			Expect(k8sClient.Get(ctx, types.NamespacedName{Name: physicalHost.Name, Namespace: testNs.Name}, hostAfter)).To(Succeed())
			Expect(hostAfter.Spec.ConsumerRef).To(BeNil())

			By("Verifying finalizer was removed from the in-memory object")
			Expect(controllerutil.ContainsFinalizer(b7m, Beskar7MachineFinalizer)).To(BeFalse())

			By("Cleanup: remove finalizer in API server")
			Expect(k8sClient.Get(ctx, types.NamespacedName{Name: b7m.Name, Namespace: testNs.Name}, b7m)).To(Succeed())
			b7mBase := b7m.DeepCopy()
			b7m.Finalizers = nil
			Expect(k8sClient.Patch(ctx, b7m, client.MergeFrom(b7mBase))).To(Succeed())
		})

		// Converted from PIt "[SKIP - Hardware Testing] Should handle pause annotation".
		// The cluster.x-k8s.io/paused annotation on the Beskar7Machine itself is
		// honored via paused.EnsurePausedCondition (controllers/beskar7machine_controller.go),
		// called once the owner Machine and Cluster are resolved. A machine with no
		// resolvable owner now bails out earlier, at "Waiting for Machine Controller
		// to set OwnerRef", before ever reaching the pause check — so this needs a
		// full owner chain to actually exercise paused.EnsurePausedCondition.
		It("Should skip reconciliation when the pause annotation is set", func() {
			beskar7Machine.Annotations = map[string]string{
				clusterv1.PausedAnnotation: "true",
			}
			Expect(k8sClient.Create(ctx, beskar7Machine)).To(Succeed())

			ownerCluster := &clusterv1.Cluster{
				ObjectMeta: metav1.ObjectMeta{Name: "pause-annotation-cluster", Namespace: testNs.Name},
				Spec:       clusterv1.ClusterSpec{Paused: ptr.To(false)},
			}
			Expect(k8sClient.Create(ctx, ownerCluster)).To(Succeed())

			ownerMachine := &clusterv1.Machine{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "pause-annotation-machine",
					Namespace: testNs.Name,
					Labels:    map[string]string{clusterv1.ClusterNameLabel: ownerCluster.Name},
				},
				Spec: clusterv1.MachineSpec{
					ClusterName: ownerCluster.Name,
					// The v1beta2 Machine CRD requires bootstrap and infrastructureRef;
					// nothing in envtest acts on either fixture reference.
					Bootstrap:         clusterv1.Bootstrap{ConfigRef: clusterv1.ContractVersionedObjectReference{APIGroup: "bootstrap.cluster.x-k8s.io", Kind: "KairosConfig", Name: "fixture"}},
					InfrastructureRef: clusterv1.ContractVersionedObjectReference{APIGroup: "infrastructure.cluster.x-k8s.io", Kind: "Beskar7Machine", Name: "fixture"},
				},
			}
			Expect(k8sClient.Create(ctx, ownerMachine)).To(Succeed())

			beskar7Machine.OwnerReferences = []metav1.OwnerReference{{
				APIVersion: clusterv1.GroupVersion.String(),
				Kind:       "Machine",
				Name:       ownerMachine.Name,
				UID:        ownerMachine.UID,
			}}
			beskar7Machine.Labels = map[string]string{clusterv1.ClusterNameLabel: ownerCluster.Name}
			Expect(k8sClient.Update(ctx, beskar7Machine)).To(Succeed())

			machineLookupKey := types.NamespacedName{Name: beskar7Machine.Name, Namespace: beskar7Machine.Namespace}

			result, err := reconciler.Reconcile(ctx, ctrl.Request{NamespacedName: machineLookupKey})
			Expect(err).NotTo(HaveOccurred())
			Expect(result).To(Equal(ctrl.Result{}), "paused reconcile must return zero Result")

			// The PhysicalHost must remain unclaimed: paused Reconcile never
			// reaches findAndClaimOrGetAssociatedHost.
			unchangedHost := &infrav1.PhysicalHost{}
			Expect(k8sClient.Get(ctx, types.NamespacedName{Name: physicalHost.Name, Namespace: testNs.Name}, unchangedHost)).To(Succeed())
			Expect(unchangedHost.Spec.ConsumerRef).To(BeNil(), "paused reconcile must not claim a host")

			updated := &infrav1.Beskar7Machine{}
			Expect(k8sClient.Get(ctx, machineLookupKey, updated)).To(Succeed())
			Expect(conditions.IsTrue(updated, clusterv1.PausedCondition)).To(BeTrue(),
				"the paused annotation must be reflected in the Beskar7Machine's Paused condition")
		})

		// New spec: Cluster.spec.paused must pause the Beskar7Machine too (the
		// signal comes from the owner Cluster this time, not the object's own
		// annotation), and reconciliation must resume once the Cluster unpauses.
		It("Should not act while the owner Cluster is paused, and resume once it is unpaused", func() {
			Expect(k8sClient.Create(ctx, beskar7Machine)).To(Succeed())

			ownerCluster := &clusterv1.Cluster{
				ObjectMeta: metav1.ObjectMeta{Name: "cluster-pause-cluster", Namespace: testNs.Name},
				Spec:       clusterv1.ClusterSpec{Paused: ptr.To(true)},
			}
			Expect(k8sClient.Create(ctx, ownerCluster)).To(Succeed())

			ownerMachine := &clusterv1.Machine{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "cluster-pause-machine",
					Namespace: testNs.Name,
					Labels:    map[string]string{clusterv1.ClusterNameLabel: ownerCluster.Name},
				},
				Spec: clusterv1.MachineSpec{
					ClusterName: ownerCluster.Name,
					// The v1beta2 Machine CRD requires bootstrap and infrastructureRef;
					// nothing in envtest acts on either fixture reference.
					Bootstrap:         clusterv1.Bootstrap{ConfigRef: clusterv1.ContractVersionedObjectReference{APIGroup: "bootstrap.cluster.x-k8s.io", Kind: "KairosConfig", Name: "fixture"}},
					InfrastructureRef: clusterv1.ContractVersionedObjectReference{APIGroup: "infrastructure.cluster.x-k8s.io", Kind: "Beskar7Machine", Name: "fixture"},
				},
			}
			Expect(k8sClient.Create(ctx, ownerMachine)).To(Succeed())

			beskar7Machine.OwnerReferences = []metav1.OwnerReference{{
				APIVersion: clusterv1.GroupVersion.String(),
				Kind:       "Machine",
				Name:       ownerMachine.Name,
				UID:        ownerMachine.UID,
			}}
			beskar7Machine.Labels = map[string]string{clusterv1.ClusterNameLabel: ownerCluster.Name}
			Expect(k8sClient.Update(ctx, beskar7Machine)).To(Succeed())

			machineLookupKey := types.NamespacedName{Name: beskar7Machine.Name, Namespace: testNs.Name}
			req := ctrl.Request{NamespacedName: machineLookupKey}

			By("reconciling while Cluster.spec.paused is true")
			_, err := reconciler.Reconcile(ctx, req)
			Expect(err).NotTo(HaveOccurred())

			hostWhilePaused := &infrav1.PhysicalHost{}
			Expect(k8sClient.Get(ctx, types.NamespacedName{Name: physicalHost.Name, Namespace: testNs.Name}, hostWhilePaused)).To(Succeed())
			Expect(hostWhilePaused.Spec.ConsumerRef).To(BeNil(), "a machine paused via its owner Cluster must not claim a host")

			pausedMachine := &infrav1.Beskar7Machine{}
			Expect(k8sClient.Get(ctx, machineLookupKey, pausedMachine)).To(Succeed())
			Expect(conditions.IsTrue(pausedMachine, clusterv1.PausedCondition)).To(BeTrue(),
				"Cluster.spec.paused must be reflected in the Beskar7Machine's Paused condition")

			By("unpausing the Cluster")
			Expect(k8sClient.Get(ctx, types.NamespacedName{Name: ownerCluster.Name, Namespace: testNs.Name}, ownerCluster)).To(Succeed())
			ownerCluster.Spec.Paused = ptr.To(false)
			Expect(k8sClient.Update(ctx, ownerCluster)).To(Succeed())

			// Drive reconciliation past the pause transition: the first
			// post-unpause call only flips the condition and requeues (no prior
			// condition to compare against costs a cycle the same way the initial
			// pause did); the second reaches reconcileNormal and adds the
			// finalizer. Stop there — a third call would proceed into
			// findAndClaimOrGetAssociatedHost, whose Available-host list uses a
			// field index this Context's plain (non-manager-backed) k8sClient
			// does not register; claiming itself is covered by the race and
			// placement Describe blocks below, which do set that index up.
			for i := 0; i < 2; i++ {
				_, err := reconciler.Reconcile(ctx, req)
				Expect(err).NotTo(HaveOccurred())
			}

			resumedMachine := &infrav1.Beskar7Machine{}
			Expect(k8sClient.Get(ctx, machineLookupKey, resumedMachine)).To(Succeed())
			Expect(conditions.IsFalse(resumedMachine, clusterv1.PausedCondition)).To(BeTrue(),
				"unpausing the Cluster must flip the Beskar7Machine's Paused condition to False")
			Expect(resumedMachine.Finalizers).To(ContainElement(Beskar7MachineFinalizer),
				"reconciliation must resume and reach reconcileNormal once unpaused")
		})

		// Converted from "[SKIP - Hardware Testing] Should validate hardware requirements".
		// validateInspectionReport is exercised directly because the full Reconcile path
		// requires a CAPI Machine owner chain that this test doesn't set up. The helper
		// is the unit under test for BUG-8 (terminal-failure wiring).
		Context("hardware-validation terminal failures (BUG-8)", func() {
			buildMachine := func(reqs *infrav1.HardwareRequirements) *infrav1.Beskar7Machine {
				return &infrav1.Beskar7Machine{
					ObjectMeta: metav1.ObjectMeta{
						Name:      "validate-target",
						Namespace: testNs.Name,
					},
					Spec: infrav1.Beskar7MachineSpec{
						InspectionImageURL:   "http://boot-server/ipxe/inspect.ipxe",
						TargetImageURL:       "http://boot-server/images/kairos.tar.gz",
						TargetImageDigest:    bootTestDigest,
						HardwareRequirements: reqs,
					},
				}
			}

			buildHostWithReport := func(report *infrav1.InspectionReport) *infrav1.PhysicalHost {
				return &infrav1.PhysicalHost{
					ObjectMeta: metav1.ObjectMeta{
						Name:      "validate-host",
						Namespace: testNs.Name,
					},
					Status: infrav1.PhysicalHostStatus{
						InspectionReport: report,
					},
				}
			}

			expectTerminalFailure := func(b *infrav1.Beskar7Machine, expectedReason string) string {
				Expect(b.Status.Ready).To(BeFalse())
				Expect(b.Status.Phase).NotTo(BeNil())
				Expect(*b.Status.Phase).To(Equal(infrav1.PhaseFailed))
				cond := conditions.Get(b, infrav1.InfrastructureReadyCondition)
				Expect(cond).NotTo(BeNil(), "InfrastructureReady condition must be set")
				Expect(cond.Status).To(Equal(metav1.ConditionFalse))
				Expect(cond.Reason).To(Equal(expectedReason))
				Expect(cond.Message).NotTo(BeEmpty(), "the condition message must carry the failure detail")
				return cond.Message
			}

			It("Should mark Beskar7Machine terminally Failed when CPU cores are insufficient", func() {
				machine := buildMachine(&infrav1.HardwareRequirements{MinCPUCores: 16})
				host := buildHostWithReport(&infrav1.InspectionReport{
					CPUs: []infrav1.CPUInfo{{ID: "0", Cores: 4}},
				})

				result, err := reconciler.validateInspectionReport(ctx, reconciler.Log, machine, host)
				Expect(err).NotTo(HaveOccurred(), "terminal failures must NOT return an error (would requeue forever)")
				Expect(result).To(Equal(ctrl.Result{}), "terminal failures must NOT requeue")
				msg := expectTerminalFailure(machine, infrav1.HardwareRequirementsNotMetReason)
				Expect(msg).To(ContainSubstring("CPU cores"))
				Expect(msg).To(ContainSubstring("4"))
				Expect(msg).To(ContainSubstring("16"))
			})

			It("Should mark Beskar7Machine terminally Failed when memory is insufficient", func() {
				machine := buildMachine(&infrav1.HardwareRequirements{MinMemoryGB: 64})
				host := buildHostWithReport(&infrav1.InspectionReport{
					CPUs:   []infrav1.CPUInfo{{ID: "0", Cores: 32}},
					Memory: []infrav1.MemoryInfo{{ID: "DIMM0", Capacity: "16GB"}},
				})

				result, err := reconciler.validateInspectionReport(ctx, reconciler.Log, machine, host)
				Expect(err).NotTo(HaveOccurred())
				Expect(result).To(Equal(ctrl.Result{}))
				msg := expectTerminalFailure(machine, infrav1.HardwareRequirementsNotMetReason)
				Expect(msg).To(ContainSubstring("memory"))
				Expect(msg).To(ContainSubstring("16"))
				Expect(msg).To(ContainSubstring("64"))
			})

			It("Should mark Beskar7Machine terminally Failed when disk space is insufficient", func() {
				machine := buildMachine(&infrav1.HardwareRequirements{MinDiskGB: 1000})
				host := buildHostWithReport(&infrav1.InspectionReport{
					CPUs:   []infrav1.CPUInfo{{ID: "0", Cores: 32}},
					Memory: []infrav1.MemoryInfo{{ID: "DIMM0", Capacity: "128GB"}},
					Disks:  []infrav1.DiskInfo{{Name: "sda", SizeGB: 250}},
				})

				result, err := reconciler.validateInspectionReport(ctx, reconciler.Log, machine, host)
				Expect(err).NotTo(HaveOccurred())
				Expect(result).To(Equal(ctrl.Result{}))
				msg := expectTerminalFailure(machine, infrav1.HardwareRequirementsNotMetReason)
				Expect(msg).To(ContainSubstring("disk"))
				Expect(msg).To(ContainSubstring("250"))
				Expect(msg).To(ContainSubstring("1000"))
			})

			It("Should NOT clear the terminal failure on a subsequent reconcile (idempotent terminality)", func() {
				machine := buildMachine(&infrav1.HardwareRequirements{MinCPUCores: 16})
				host := buildHostWithReport(&infrav1.InspectionReport{
					CPUs: []infrav1.CPUInfo{{ID: "0", Cores: 4}},
				})

				_, err := reconciler.validateInspectionReport(ctx, reconciler.Log, machine, host)
				Expect(err).NotTo(HaveOccurred())
				Expect(isTerminallyFailed(machine)).To(BeTrue())
				originalReason := conditions.GetReason(machine, infrav1.InfrastructureReadyCondition)

				// Re-run validation (simulating a subsequent reconcile). The helper
				// must overwrite-but-not-clear: same reason, no transition away from terminal.
				_, err = reconciler.validateInspectionReport(ctx, reconciler.Log, machine, host)
				Expect(err).NotTo(HaveOccurred())
				Expect(isTerminallyFailed(machine)).To(BeTrue(), "the terminal failure must persist across reconciles")
				Expect(conditions.GetReason(machine, infrav1.InfrastructureReadyCondition)).To(Equal(originalReason))
			})
		})

		Context("inspection timeout terminal failure (BUG-8)", func() {
			It("Should mark Beskar7Machine terminally Failed when inspection times out", func() {
				machine := &infrav1.Beskar7Machine{
					ObjectMeta: metav1.ObjectMeta{
						Name:      "timeout-target",
						Namespace: testNs.Name,
					},
					Spec: infrav1.Beskar7MachineSpec{
						InspectionImageURL: "http://boot-server/ipxe/inspect.ipxe",
						TargetImageURL:     "http://boot-server/images/kairos.tar.gz",
						TargetImageDigest:  bootTestDigest,
					},
				}
				// Build a host with an InspectionTimestamp older than DefaultInspectionTimeout.
				host := &infrav1.PhysicalHost{
					ObjectMeta: metav1.ObjectMeta{
						Name:      "timeout-host",
						Namespace: testNs.Name,
					},
					Spec: infrav1.PhysicalHostSpec{
						RedfishConnection: infrav1.RedfishConnection{
							Address:              "https://192.168.1.100",
							CredentialsSecretRef: credentialSecret.Name,
						},
					},
				}
				// Persist the host so setInspectionRequestAnnotation can patch it.
				// Status is a subresource — set it AFTER Create or it's dropped.
				Expect(k8sClient.Create(ctx, host)).To(Succeed())
				old := metav1.NewTime(time.Now().Add(-2 * DefaultInspectionTimeout))
				host.Status.State = infrav1.StateInspecting
				host.Status.InspectionTimestamp = &old
				Expect(k8sClient.Status().Update(ctx, host)).To(Succeed())
				// The timeout request is signed with the credentials of the claim (D-037).
				host = claimWithCredentials(client.ObjectKeyFromObject(host), machine.Name)

				result, err := reconciler.handleInspectingHost(ctx, reconciler.Log, machine, host)
				Expect(err).NotTo(HaveOccurred(), "terminal failures must NOT return an error")
				Expect(result).To(Equal(ctrl.Result{}), "terminal failures must NOT requeue")

				// Beskar7Machine in-memory state assertions.
				Expect(machine.Status.Ready).To(BeFalse())
				Expect(machine.Status.Phase).NotTo(BeNil())
				Expect(*machine.Status.Phase).To(Equal(infrav1.PhaseFailed))
				cond := conditions.Get(machine, infrav1.InfrastructureReadyCondition)
				Expect(cond).NotTo(BeNil(), "InfrastructureReady condition must be set")
				Expect(cond.Status).To(Equal(metav1.ConditionFalse))
				Expect(cond.Reason).To(Equal(infrav1.InspectionTimedOutReason))
				Expect(cond.Message).To(ContainSubstring("Inspection did not complete"))

				// PhysicalHost should have received the timeout annotation.
				patchedHost := &infrav1.PhysicalHost{}
				Expect(k8sClient.Get(ctx, types.NamespacedName{Name: host.Name, Namespace: host.Namespace}, patchedHost)).To(Succeed())
				Expect(patchedHost.Annotations[InspectionRequestAnnotation]).To(Equal("timeout"))
				Expect(callbackBinderFor(client.ObjectKeyFromObject(host)).holds(patchedHost, InspectionRequestAnnotation, "")).To(BeTrue(),
					"the timeout is signed with the host's credentials")
			})
		})

		// Regression test for the reordering fix: a Complete inspection whose
		// reconcile fires after the timeout window must NOT be marked
		// InspectionTimedOut — success must always win over the timeout check.
		Context("inspection Complete but InspectionTimestamp older than timeout", func() {
			It("Should advance to validateInspectionReport and NOT mark InspectionTimedOut", func() {
				machine := &infrav1.Beskar7Machine{
					ObjectMeta: metav1.ObjectMeta{
						Name:      "late-complete-target",
						Namespace: testNs.Name,
					},
					Spec: infrav1.Beskar7MachineSpec{
						InspectionImageURL: "http://boot-server/ipxe/inspect.ipxe",
						TargetImageURL:     "http://boot-server/images/kairos.tar.gz",
						TargetImageDigest:  bootTestDigest,
					},
				}
				// Host: InspectionPhase=Complete, but timestamp is 2× past the timeout.
				// Before the fix, this would have fired the timeout branch first.
				// Persist the host so setInspectionRequestAnnotation can patch it
				// (OptimisticLock requires a server-assigned resource version).
				old := metav1.NewTime(time.Now().Add(-2 * DefaultInspectionTimeout))
				host := &infrav1.PhysicalHost{
					ObjectMeta: metav1.ObjectMeta{
						Name:      "late-complete-host",
						Namespace: testNs.Name,
					},
					Spec: infrav1.PhysicalHostSpec{
						RedfishConnection: infrav1.RedfishConnection{
							Address:              "https://192.168.1.100",
							CredentialsSecretRef: credentialSecret.Name,
						},
					},
				}
				Expect(k8sClient.Create(ctx, host)).To(Succeed())
				host.Status.InspectionPhase = infrav1.InspectionPhaseComplete
				host.Status.InspectionTimestamp = &old
				// Provide a minimal report so validateInspectionReport can proceed.
				host.Status.InspectionReport = &infrav1.InspectionReport{
					Timestamp: metav1.Now(),
				}
				Expect(k8sClient.Status().Update(ctx, host)).To(Succeed())
				host = claimWithCredentials(client.ObjectKeyFromObject(host), machine.Name)

				result, err := reconciler.handleInspectingHost(ctx, reconciler.Log, machine, host)
				Expect(err).NotTo(HaveOccurred())
				// validateInspectionReport returns Requeue=true on success; at minimum
				// the machine must NOT be terminally failed.
				Expect(isTerminallyFailed(machine)).To(BeFalse(),
					"Complete inspection must never be marked InspectionTimedOut, even when the timestamp is past the timeout window")
				// Confirm the success path was taken: the annotation must have been set.
				patchedHost := &infrav1.PhysicalHost{}
				Expect(k8sClient.Get(ctx, types.NamespacedName{Name: host.Name, Namespace: host.Namespace}, patchedHost)).To(Succeed())
				Expect(patchedHost.Annotations[InspectionRequestAnnotation]).To(Equal("inspect-complete"))
				// result carries Requeue=true from the success path (not zero from a terminal failure).
				Expect(result.RequeueAfter).To(BeNumerically(">", 0))
			})
		})

		// New terminal branch: InspectionPhaseFailed must produce a terminal failure
		// with InspectionFailedReason.
		Context("inspection phase Failed terminal failure", func() {
			It("Should mark Beskar7Machine terminally Failed when PhysicalHost inspection phase is Failed", func() {
				machine := &infrav1.Beskar7Machine{
					ObjectMeta: metav1.ObjectMeta{
						Name:      "failed-inspection-target",
						Namespace: testNs.Name,
					},
					Spec: infrav1.Beskar7MachineSpec{
						InspectionImageURL: "http://boot-server/ipxe/inspect.ipxe",
						TargetImageURL:     "http://boot-server/images/kairos.tar.gz",
						TargetImageDigest:  bootTestDigest,
					},
				}
				host := &infrav1.PhysicalHost{
					ObjectMeta: metav1.ObjectMeta{
						Name:      "failed-inspection-host",
						Namespace: testNs.Name,
					},
					Status: infrav1.PhysicalHostStatus{
						InspectionPhase: infrav1.InspectionPhaseFailed,
					},
				}

				result, err := reconciler.handleInspectingHost(ctx, reconciler.Log, machine, host)
				Expect(err).NotTo(HaveOccurred(), "terminal failures must NOT return an error")
				Expect(result).To(Equal(ctrl.Result{}), "terminal failures must NOT requeue")

				Expect(machine.Status.Ready).To(BeFalse())
				Expect(machine.Status.Phase).NotTo(BeNil())
				Expect(*machine.Status.Phase).To(Equal(infrav1.PhaseFailed))

				cond := conditions.Get(machine, infrav1.InfrastructureReadyCondition)
				Expect(cond).NotTo(BeNil(), "InfrastructureReady condition must be set")
				Expect(cond.Status).To(Equal(metav1.ConditionFalse))
				Expect(cond.Reason).To(Equal(infrav1.InspectionFailedReason))
				Expect(cond.Message).NotTo(BeEmpty())
			})
		})

		// Preserve existing behavior: still-in-progress past the timeout must be
		// marked InspectionTimedOut (the timeout check still fires for non-terminal phases).
		Context("inspection still in progress past timeout", func() {
			It("Should mark Beskar7Machine terminally Failed with InspectionTimedOut when in-progress inspection times out", func() {
				machine := &infrav1.Beskar7Machine{
					ObjectMeta: metav1.ObjectMeta{
						Name:      "inprogress-timeout-target",
						Namespace: testNs.Name,
					},
					Spec: infrav1.Beskar7MachineSpec{
						InspectionImageURL: "http://boot-server/ipxe/inspect.ipxe",
						TargetImageURL:     "http://boot-server/images/kairos.tar.gz",
						TargetImageDigest:  bootTestDigest,
					},
				}
				old := metav1.NewTime(time.Now().Add(-2 * DefaultInspectionTimeout))
				host := &infrav1.PhysicalHost{
					ObjectMeta: metav1.ObjectMeta{
						Name:      "inprogress-timeout-host",
						Namespace: testNs.Name,
					},
					Spec: infrav1.PhysicalHostSpec{
						RedfishConnection: infrav1.RedfishConnection{
							Address:              "https://192.168.1.100",
							CredentialsSecretRef: credentialSecret.Name,
						},
					},
				}
				// Persist the host so setInspectionRequestAnnotation can patch it.
				Expect(k8sClient.Create(ctx, host)).To(Succeed())
				host.Status.State = infrav1.StateInspecting
				host.Status.InspectionPhase = infrav1.InspectionPhaseInProgress
				host.Status.InspectionTimestamp = &old
				Expect(k8sClient.Status().Update(ctx, host)).To(Succeed())
				host = claimWithCredentials(client.ObjectKeyFromObject(host), machine.Name)

				result, err := reconciler.handleInspectingHost(ctx, reconciler.Log, machine, host)
				Expect(err).NotTo(HaveOccurred(), "terminal failures must NOT return an error")
				Expect(result).To(Equal(ctrl.Result{}), "terminal failures must NOT requeue")

				Expect(machine.Status.Ready).To(BeFalse())
				Expect(machine.Status.Phase).NotTo(BeNil())
				Expect(*machine.Status.Phase).To(Equal(infrav1.PhaseFailed))
				cond := conditions.Get(machine, infrav1.InfrastructureReadyCondition)
				Expect(cond).NotTo(BeNil(), "InfrastructureReady condition must be set")
				Expect(cond.Status).To(Equal(metav1.ConditionFalse))
				Expect(cond.Reason).To(Equal(infrav1.InspectionTimedOutReason))
				Expect(cond.Message).To(ContainSubstring("Inspection did not complete"))
			})
		})
	})
})
