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
	"errors"
	"net/http"
	"net/http/httptest"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/stmcginnis/gofish/schemas"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/tools/events"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/cluster-api/util/conditions"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	infrav1 "github.com/beskar7/beskar7/api/v1beta2"
	"github.com/beskar7/beskar7/internal/auth"
	internalredfish "github.com/beskar7/beskar7/internal/redfish"
)

const (
	fixtureOnboardingImageURL = "https://images.example.invalid/onboarding"
	fixtureOnboardingAddress  = "https://mock-redfish.example.invalid:8443"
	fixtureOnboardingMAC      = "52:54:00:12:34:56"
)

// newOnboardingCallbackServer serves /boot and /inspection with the verifiers SetupCallbackServer uses.
func newOnboardingCallbackServer() *httptest.Server {
	log := ctrl.Log.WithName("onboarding-callbacks")
	claims := claimReader{Reader: k8sClient}
	mux := http.NewServeMux()
	mux.Handle("POST /api/v1/inspection/{namespace}/{hostName}",
		auth.RequireBearer(log, newInspectionTokenVerifier(claims, log), &InspectionHandler{Client: k8sClient, Log: log}))
	mux.Handle("GET /api/v1/bootstrap/{namespace}/{hostName}",
		auth.RequireBearer(log, newBearerTokenVerifier(claims, log), &BootstrapHandler{Client: k8sClient, Log: log}))
	mux.Handle("GET /api/v1/boot/{namespace}/{hostName}/{nonce}",
		&BootHandler{Client: k8sClient, Log: log, Config: bootTestConfig()})
	return httptest.NewServer(mux)
}

// onboardingHostSpec returns an unclaimed host with spec.inspection set to request.
func onboardingHostSpec(namespace, name, request string) *infrav1.PhysicalHost {
	return &infrav1.PhysicalHost{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace},
		Spec: infrav1.PhysicalHostSpec{
			RedfishConnection: infrav1.RedfishConnection{
				Address:              fixtureOnboardingAddress,
				CredentialsSecretRef: "bmc-credentials",
			},
			Inspection: &infrav1.InspectionSpec{
				ImageURL: fixtureOnboardingImageURL,
				Request:  request,
			},
		},
	}
}

// editHostSpec applies edit to the host's spec with a merge patch.
func editHostSpec(key client.ObjectKey, edit func(*infrav1.PhysicalHost)) {
	current := getPhysicalHost(key)
	edited := current.DeepCopy()
	edit(edited)
	Expect(k8sClient.Patch(ctx, edited, client.MergeFrom(current))).To(Succeed())
}

// runCredentials returns the credentials in the host's bootstrap-token Secret.
func runCredentials(key client.ObjectKey) bootstrapCredentials {
	return readBootstrapCredentials(getCredentialSecret(key))
}

var _ = Describe("Onboarding an unclaimed PhysicalHost (spec.inspection)", func() {
	var (
		ns     *corev1.Namespace
		bmc    *internalredfish.MockClient
		server *httptest.Server
	)

	BeforeEach(func() {
		ns = &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{GenerateName: "onboarding-"}}
		Expect(k8sClient.Create(ctx, ns)).To(Succeed())
		Expect(k8sClient.Create(ctx, bmcCredentialsSecret(ns.Name))).To(Succeed())
		bmc = internalredfish.NewMockClient()
		server = newOnboardingCallbackServer()
	})

	AfterEach(func() {
		server.Close()
		Expect(k8sClient.Delete(ctx, ns)).To(Succeed())
	})

	newReconciler := func() *PhysicalHostReconciler {
		return &PhysicalHostReconciler{
			Client:               k8sClient,
			Scheme:               k8sClient.Scheme(),
			Log:                  ctrl.Log.WithName("onboarding-host"),
			Recorder:             events.NewFakeRecorder(100),
			RedfishClientFactory: fixedBMC(bmc),
			CleaningTimeout:      time.Minute,
			OnboardingTimeout:    time.Minute,
		}
	}

	reconcile := func(r *PhysicalHostReconciler, key client.ObjectKey) {
		_, err := r.Reconcile(ctx, ctrl.Request{NamespacedName: key})
		Expect(err).NotTo(HaveOccurred())
	}

	// reconcileUntil reconciles until done holds for the persisted host, and returns it.
	reconcileUntil := func(r *PhysicalHostReconciler, key client.ObjectKey, done func(*infrav1.PhysicalHost) bool) *infrav1.PhysicalHost {
		for range 8 {
			reconcile(r, key)
			if host := getPhysicalHost(key); done(host) {
				return host
			}
		}
		Fail("the PhysicalHost did not reach the expected state within 8 reconciles")
		return nil
	}

	inState := func(state string) func(*infrav1.PhysicalHost) bool {
		return func(h *infrav1.PhysicalHost) bool { return h.Status.State == state }
	}

	powered := func(h *infrav1.PhysicalHost) bool { return h.OnboardingStartedAt() != nil }

	createHost := func(host *infrav1.PhysicalHost) client.ObjectKey {
		Expect(k8sClient.Create(ctx, host)).To(Succeed())
		return client.ObjectKeyFromObject(host)
	}

	// pendingHost is a host taken through the pass that starts its run.
	pendingHost := func(r *PhysicalHostReconciler, name string) client.ObjectKey {
		key := createHost(onboardingHostSpec(ns.Name, name, "1"))
		reconcileUntil(r, key, inState(infrav1.StateOnboarding))
		return key
	}

	// bootedHost is a host taken through the pass that powers it into the inspector.
	bootedHost := func(r *PhysicalHostReconciler, name string) client.ObjectKey {
		key := pendingHost(r, name)
		reconcileUntil(r, key, powered)
		return key
	}

	fetchBoot := func(key client.ObjectKey) (int, string) {
		nonce := runCredentials(key).nonce
		url := server.URL + "/api/v1/boot/" + key.Namespace + "/" + key.Name + "/" + nonce + "?mac=" + fixtureOnboardingMAC
		resp, err := http.Get(url)
		Expect(err).NotTo(HaveOccurred())
		return resp.StatusCode, readBody(resp)
	}

	postReport := func(key client.ObjectKey, token string) int {
		status, _ := callbackRequest(http.MethodPost, server.URL+"/api/v1/inspection/"+key.Namespace+"/"+key.Name, token)
		return status
	}

	It("boots the inspector in inspect mode, applies its report and makes the host Available again", func() {
		r := newReconciler()
		key := pendingHost(r, "happy")

		host := getPhysicalHost(key)
		Expect(host.OnboardingPhase()).To(Equal(infrav1.InspectionPhasePending))
		Expect(host.InspectionRunID()).NotTo(BeEmpty())
		Expect(host.ObservedInspectionRequest()).To(Equal("1"))
		Expect(host.Status.Ready).To(BeFalse())
		Expect(conditions.GetReason(host, infrav1.HostAvailableCondition)).To(Equal(infrav1.OnboardingInProgressReason))
		Expect(bmc.SetBootSourcePXECalled).To(BeFalse(), "nothing is booted in the pass that starts the run")

		host = reconcileUntil(r, key, powered)
		runID := host.InspectionRunID()
		Expect(host.OnboardingPhase()).To(Equal(infrav1.InspectionPhaseBooting))
		Expect(bmc.SetBootSourcePXECalled).To(BeTrue())
		Expect(bmc.PowerState).To(Equal(schemas.OnPowerState))
		creds := runCredentials(key)
		Expect(creds.forInspection()).To(BeTrue())
		Expect(creds.runID).To(Equal(runID))
		Expect(creds.inspectImage).To(Equal(fixtureOnboardingImageURL))

		status, script := fetchBoot(key)
		Expect(status).To(Equal(http.StatusOK))
		Expect(script).To(ContainSubstring("kernel " + fixtureOnboardingImageURL + "/vmlinuz "))
		Expect(script).To(ContainSubstring(" beskar7.mode=inspect "))
		Expect(script).To(ContainSubstring(" beskar7.token=" + creds.token + " "))
		for _, param := range []string{"beskar7.target", "beskar7.provider-id", "beskar7.disk"} {
			Expect(script).NotTo(ContainSubstring(param))
		}

		Expect(postReport(key, creds.token)).To(Equal(http.StatusAccepted))

		host = reconcileUntil(r, key, inState(infrav1.StateAvailable))
		Expect(host.Status.Ready).To(BeTrue())
		Expect(host.Status.InspectionReport).NotTo(BeNil())
		Expect(host.Status.InspectionReport.Manufacturer).To(Equal("Acme"))
		Expect(host.OnboardingPhase()).To(Equal(infrav1.InspectionPhaseComplete))
		Expect(host.Status.Inspection.CompletedAt).NotTo(BeNil())
		Expect(host.InspectionRunID()).To(Equal(runID))
		Expect(conditions.IsTrue(host, infrav1.HardwareInventoriedCondition)).To(BeTrue())
		Expect(conditions.GetReason(host, infrav1.HardwareInventoriedCondition)).To(Equal(infrav1.InventoryCompleteReason))
		Expect(conditions.IsTrue(host, infrav1.HostAvailableCondition)).To(BeTrue())
		Expect(conditions.Get(host, infrav1.HostInspectedCondition)).To(BeNil(), "a claim's condition is left alone")
		Expect(host.Status.InspectionPhase).To(BeEmpty(), "a claim's phase is left alone")
		Expect(bmc.ForcePowerOffCalled).To(BeTrue(), "the inspector ignores ACPI, so the host is forced off")
		Expect(bmc.ClearBootSourceOverrideCalled).To(BeTrue())
		Expect(bmc.PowerState).To(Equal(schemas.OffPowerState))
		Expect(runCredentials(key).tokenValid(time.Now())).To(BeFalse(), "the run's token is retired")

		Expect(postReport(key, creds.token)).To(Equal(http.StatusUnauthorized), "the run is over")

		By("refusing a report signed with the finished run's token")
		forged := `{"manufacturer":"Forged"}`
		Expect(k8sClient.Create(ctx, &corev1.ConfigMap{
			ObjectMeta: metav1.ObjectMeta{Name: "forged", Namespace: key.Namespace},
			Data:       map[string]string{inspectionResultDataKey: forged},
		})).To(Succeed())
		current := getPhysicalHost(key)
		binder, err := newCallbackBinder(current, creds)
		Expect(err).NotTo(HaveOccurred())
		signed := current.DeepCopy()
		binder.setAnnotation(signed, InspectionResultAnnotation, "forged", contentDigest(forged))
		Expect(k8sClient.Patch(ctx, signed, client.MergeFrom(current))).To(Succeed())

		reconcile(r, key)
		host = getPhysicalHost(key)
		Expect(host.Status.InspectionReport.Manufacturer).To(Equal("Acme"))
		Expect(host.Annotations).NotTo(HaveKey(InspectionResultAnnotation))
	})

	It("forces the host off and makes it Available without a report when the run times out", func() {
		r := newReconciler()
		r.OnboardingTimeout = time.Millisecond
		key := bootedHost(r, "timeout")
		token := runCredentials(key).token

		host := reconcileUntil(r, key, inState(infrav1.StateAvailable))
		Expect(host.OnboardingPhase()).To(Equal(infrav1.InspectionPhaseTimeout))
		Expect(host.Status.InspectionReport).To(BeNil())
		Expect(conditions.GetReason(host, infrav1.HardwareInventoriedCondition)).To(Equal(infrav1.OnboardingTimedOutReason))
		msg := conditions.GetMessage(host, infrav1.HardwareInventoriedCondition)
		Expect(msg).To(ContainSubstring("older than contract v4.5"))
		Expect(bmc.ForcePowerOffCalled).To(BeTrue())
		Expect(bmc.PowerState).To(Equal(schemas.OffPowerState))
		Expect(postReport(key, token)).To(Equal(http.StatusUnauthorized))
	})

	Describe("claims", func() {
		It("makes a claim read before the run started fail on its optimistic lock", func() {
			r := newReconciler()
			key := createHost(onboardingHostSpec(ns.Name, "claim-after", ""))
			reconcileUntil(r, key, inState(infrav1.StateAvailable))
			seenByMachine := getPhysicalHost(key)

			editHostSpec(key, func(h *infrav1.PhysicalHost) { h.Spec.Inspection.Request = "1" })
			reconcileUntil(r, key, inState(infrav1.StateOnboarding))

			claim := seenByMachine.DeepCopy()
			claim.Spec.ConsumerRef = claimedPhysicalHost(ns.Name, "claim-after", "machine").Spec.ConsumerRef
			err := k8sClient.Patch(ctx, claim, client.MergeFromWithOptions(seenByMachine, client.MergeFromWithOptimisticLock{}))
			Expect(apierrors.IsConflict(err)).To(BeTrue(), "got %v", err)
		})

		It("does not start a run on a host claimed after the pass read it", func() {
			r := newReconciler()
			key := createHost(onboardingHostSpec(ns.Name, "claim-before", ""))
			reconcileUntil(r, key, inState(infrav1.StateAvailable))
			editHostSpec(key, func(h *infrav1.PhysicalHost) { h.Spec.Inspection.Request = "1" })
			readByPass := getPhysicalHost(key)
			Expect(mayStartOnboarding(readByPass)).To(BeTrue())

			editHostSpec(key, func(h *infrav1.PhysicalHost) {
				h.Spec.ConsumerRef = claimedPhysicalHost(ns.Name, "claim-before", "machine").Spec.ConsumerRef
			})
			_, err := r.enterOnboarding(ctx, r.Log, readByPass)
			Expect(err).NotTo(HaveOccurred())

			host := getPhysicalHost(key)
			Expect(host.Status.State).To(Equal(infrav1.StateAvailable))
			Expect(host.InspectionRunID()).To(BeEmpty())
			Expect(bmc.SetBootSourcePXECalled).To(BeFalse())
		})

		It("ends the run of a host claimed during it without any power action", func() {
			r := newReconciler()
			key := bootedHost(r, "claim-during")
			editHostSpec(key, func(h *infrav1.PhysicalHost) {
				h.Spec.ConsumerRef = claimedPhysicalHost(ns.Name, "claim-during", "machine").Spec.ConsumerRef
			})
			bmc = internalredfish.NewMockClient()
			bmc.PowerState = schemas.OnPowerState
			r.RedfishClientFactory = fixedBMC(bmc)

			host := reconcileUntil(r, key, inState(infrav1.StateInUse))
			Expect(host.OnboardingPhase()).To(Equal(infrav1.InspectionPhaseFailed))
			Expect(conditions.GetReason(host, infrav1.HardwareInventoriedCondition)).To(Equal(infrav1.OnboardingFailedReason))
			Expect(bmc.ForcePowerOffCalled).To(BeFalse())
			Expect(bmc.SetPowerStateCalled).To(BeFalse())
			Expect(bmc.ResetCalled).To(BeFalse())
			Expect(bmc.SetBootSourcePXECalled).To(BeFalse())
		})

		It("ignores a request on a claimed host for good", func() {
			r := newReconciler()
			claimed := claimedPhysicalHost(ns.Name, "claimed", "machine")
			claimed.Spec.Inspection = &infrav1.InspectionSpec{ImageURL: fixtureOnboardingImageURL, Request: "1"}
			key := createHost(claimed)

			host := reconcileUntil(r, key, inState(infrav1.StateInUse))
			Expect(host.ObservedInspectionRequest()).To(Equal("1"))
			Expect(host.Status.Inspection.Message).To(ContainSubstring("claimed"))
			Expect(host.InspectionRunID()).To(BeEmpty())

			releasePhysicalHost(key)
			reconcileUntil(r, key, inState(infrav1.StateAvailable))
			reconcile(r, key)
			Expect(getPhysicalHost(key).Status.State).To(Equal(infrav1.StateAvailable),
				"an ignored request never starts a run later")
		})
	})

	Describe("pause", func() {
		pause := func(key client.ObjectKey, paused bool) {
			editHostSpec(key, func(h *infrav1.PhysicalHost) {
				if paused {
					h.Annotations = map[string]string{clusterv1.PausedAnnotation: "true"}
					return
				}
				delete(h.Annotations, clusterv1.PausedAnnotation)
			})
		}

		It("does not start a run on a paused host", func() {
			r := newReconciler()
			host := onboardingHostSpec(ns.Name, "paused", "1")
			host.Annotations = map[string]string{clusterv1.PausedAnnotation: "true"}
			key := createHost(host)
			reconcile(r, key)
			reconcile(r, key)

			Expect(getPhysicalHost(key).Status.Inspection).To(BeNil())
			Expect(bmc.SetBootSourcePXECalled).To(BeFalse())
		})

		It("holds a paused run, and times it out once unpaused", func() {
			r := newReconciler()
			key := bootedHost(r, "paused-run")
			pause(key, true)
			r.OnboardingTimeout = time.Millisecond
			reconcile(r, key)
			Expect(getPhysicalHost(key).Status.State).To(Equal(infrav1.StateOnboarding))
			Expect(bmc.ForcePowerOffCalled).To(BeFalse())

			pause(key, false)
			host := reconcileUntil(r, key, inState(infrav1.StateAvailable))
			Expect(host.OnboardingPhase()).To(Equal(infrav1.InspectionPhaseTimeout))
		})
	})

	Describe("a manager restart", func() {
		It("keeps a booted run's credentials and does not boot the host again", func() {
			key := bootedHost(newReconciler(), "restart-booted")
			before := getPhysicalHost(key)
			token := runCredentials(key).token

			bmc = internalredfish.NewMockClient()
			bmc.PowerState = schemas.OnPowerState
			restarted := newReconciler()
			reconcile(restarted, key)

			host := getPhysicalHost(key)
			Expect(host.OnboardingPhase()).To(Equal(infrav1.InspectionPhaseBooting))
			Expect(host.OnboardingStartedAt().Equal(before.OnboardingStartedAt())).To(BeTrue())
			Expect(runCredentials(key).token).To(Equal(token))
			Expect(bmc.ResetCalled).To(BeFalse())
			Expect(bmc.SetPowerStateCalled).To(BeFalse())
			Expect(postReport(key, token)).To(Equal(http.StatusAccepted))
		})

		It("powers on a run that was recorded as booting with the credentials minted before", func() {
			r := newReconciler()
			key := pendingHost(r, "restart-booting")
			reconcileUntil(r, key, func(h *infrav1.PhysicalHost) bool {
				return h.OnboardingPhase() == infrav1.InspectionPhaseBooting
			})
			Expect(bmc.SetBootSourcePXECalled).To(BeFalse())
			token := runCredentials(key).token

			host := reconcileUntil(newReconciler(), key, powered)
			Expect(host.OnboardingPhase()).To(Equal(infrav1.InspectionPhaseBooting))
			Expect(runCredentials(key).token).To(Equal(token))
			Expect(bmc.SetBootSourcePXECalled).To(BeTrue())
		})
	})

	It("ignores a new request while a run is in progress", func() {
		r := newReconciler()
		key := bootedHost(r, "mid-run")
		runID := getPhysicalHost(key).InspectionRunID()
		editHostSpec(key, func(h *infrav1.PhysicalHost) { h.Spec.Inspection.Request = "2" })

		reconcile(r, key)
		host := getPhysicalHost(key)
		Expect(host.ObservedInspectionRequest()).To(Equal("2"))
		Expect(host.Status.Inspection.Message).To(ContainSubstring("in progress"))
		Expect(host.InspectionRunID()).To(Equal(runID))
		Expect(host.OnboardingPhase()).To(Equal(infrav1.InspectionPhaseBooting))
	})

	Describe("ignored request events", func() {
		It("emits OnboardingRequestIgnored naming the claim on a claimed host", func() {
			r := newReconciler()
			recorder := &captureRecorder{}
			r.Recorder = recorder
			claimed := claimedPhysicalHost(ns.Name, "claimed-event", "machine")
			claimed.Spec.Inspection = &infrav1.InspectionSpec{ImageURL: fixtureOnboardingImageURL, Request: "1"}
			key := createHost(claimed)

			reconcileUntil(r, key, inState(infrav1.StateInUse))
			reconcile(r, key)

			ignored := recorder.withReason(eventOnboardingRequestIgnored)
			Expect(ignored).To(HaveLen(1), "one event per request change")
			Expect(ignored[0].EventType).To(Equal(corev1.EventTypeWarning))
			Expect(ignored[0].Action).To(Equal(eventActionOnboard))
			Expect(ignored[0].Note).To(Equal(`Ignored spec.inspection.request "1": the host is claimed (state InUse)`))
		})

		It("emits OnboardingRequestIgnored when a request comes during a run", func() {
			r := newReconciler()
			recorder := &captureRecorder{}
			r.Recorder = recorder
			key := bootedHost(r, "mid-run-event")
			editHostSpec(key, func(h *infrav1.PhysicalHost) { h.Spec.Inspection.Request = "2" })

			reconcile(r, key)

			ignored := recorder.withReason(eventOnboardingRequestIgnored)
			Expect(ignored).To(HaveLen(1))
			Expect(ignored[0].Note).To(Equal(`Ignored spec.inspection.request "2": ` +
				"an onboarding run is in progress (state Onboarding)"))
		})

		It("emits no OnboardingRequestIgnored when a request starts a run", func() {
			r := newReconciler()
			recorder := &captureRecorder{}
			r.Recorder = recorder

			pendingHost(r, "started-no-event")

			Expect(recorder.withReason(eventOnboardingStarted)).To(HaveLen(1))
			Expect(recorder.withReason(eventOnboardingRequestIgnored)).To(BeEmpty())
		})

		It("labels onboarding events with action Onboard", func() {
			r := newReconciler()
			recorder := &captureRecorder{}
			r.Recorder = recorder

			bootedHost(r, "onboard-action")

			Expect(recorder.withReason(eventOnboardingStarted)).To(ConsistOf(
				HaveField("Action", eventActionOnboard)))
			Expect(recorder.withReason(eventOnboardingBooted)).To(ConsistOf(
				HaveField("Action", eventActionOnboard)))
		})
	})

	It("ends the run and makes the host Available when the BMC refuses the PXE boot", func() {
		bmc.ShouldFail["SetBootSourcePXE"] = errors.New("boot override refused")
		r := newReconciler()
		key := pendingHost(r, "pxe-refused")

		host := reconcileUntil(r, key, inState(infrav1.StateAvailable))
		Expect(host.OnboardingPhase()).To(Equal(infrav1.InspectionPhaseFailed))
		Expect(conditions.GetReason(host, infrav1.HardwareInventoriedCondition)).To(Equal(infrav1.OnboardingFailedReason))
		Expect(bmc.PowerState).To(Equal(schemas.OffPowerState))
		Expect(runCredentials(key).tokenValid(time.Now())).To(BeFalse())
	})

	It("keeps the run booting through a transient BMC error and boots it once the BMC answers", func() {
		bmc.ShouldFail["SetBootSourcePXE"] = &schemas.Error{HTTPReturnedStatusCode: http.StatusServiceUnavailable}
		r := newReconciler()
		key := pendingHost(r, "pxe-transient")

		reconcile(r, key)
		reconcile(r, key)
		host := getPhysicalHost(key)
		Expect(host.Status.State).To(Equal(infrav1.StateOnboarding))
		Expect(host.OnboardingPhase()).To(Equal(infrav1.InspectionPhaseBooting))
		Expect(host.OnboardingStartedAt()).To(BeNil())
		Expect(conditions.GetReason(host, infrav1.RedfishConnectionReadyCondition)).To(Equal(infrav1.BMCUnreachableReason))

		delete(bmc.ShouldFail, "SetBootSourcePXE")
		host = reconcileUntil(r, key, powered)
		Expect(host.OnboardingPhase()).To(Equal(infrav1.InspectionPhaseBooting))
		Expect(bmc.SetBootSourcePXECalled).To(BeTrue())
		Expect(conditions.IsTrue(host, infrav1.RedfishConnectionReadyCondition)).To(BeTrue())
	})

	Describe("boot timeout", func() {
		unavailable := &schemas.Error{HTTPReturnedStatusCode: http.StatusServiceUnavailable}

		It("sets InspectorBooted False when the run starts and True once the power-on goes through", func() {
			r := newReconciler()
			key := pendingHost(r, "boot-clock")
			Expect(conditions.GetReason(getPhysicalHost(key), infrav1.InspectorBootedCondition)).
				To(Equal(infrav1.BootPendingReason))

			host := reconcileUntil(r, key, powered)
			Expect(conditions.IsTrue(host, infrav1.InspectorBootedCondition)).To(BeTrue())
		})

		It("keeps retrying a refused boot within the onboarding timeout, on the same clock", func() {
			bmc.ShouldFail["SetBootSourcePXE"] = unavailable
			r := newReconciler()
			key := pendingHost(r, "boot-retry")
			started := bootClock(key)

			for range 3 {
				reconcile(r, key)
			}
			host := getPhysicalHost(key)
			Expect(host.Status.State).To(Equal(infrav1.StateOnboarding))
			Expect(host.OnboardingPhase()).To(Equal(infrav1.InspectionPhaseBooting))
			Expect(conditions.GetReason(host, infrav1.InspectorBootedCondition)).To(Equal(infrav1.BootPendingReason))
			Expect(conditions.GetMessage(host, infrav1.InspectorBootedCondition)).To(Equal(bootRefusedMessage))
			Expect(bootClock(key)).To(Equal(started))
		})

		It("ends the run Timeout when the BMC keeps refusing the boot past the onboarding timeout", func() {
			bmc.ShouldFail["SetBootSourcePXE"] = unavailable
			r := newReconciler()
			key := pendingHost(r, "boot-refused")
			reconcile(r, key)
			ageBootClock(key, 2*time.Minute)

			host := reconcileUntil(r, key, inState(infrav1.StateAvailable))
			Expect(host.OnboardingPhase()).To(Equal(infrav1.InspectionPhaseTimeout))
			Expect(host.OnboardingStartedAt()).To(BeNil())
			Expect(conditions.GetReason(host, infrav1.InspectorBootedCondition)).To(Equal(infrav1.BootTimedOutReason))
			Expect(conditions.GetReason(host, infrav1.HardwareInventoriedCondition)).To(Equal(infrav1.OnboardingTimedOutReason))
			Expect(conditions.GetMessage(host, infrav1.HardwareInventoriedCondition)).To(ContainSubstring("refused the boot"))
			Expect(conditions.GetReason(host, infrav1.RedfishConnectionReadyCondition)).To(Equal(infrav1.BMCUnreachableReason))
			Expect(bmc.ClearBootSourceOverrideCalled).To(BeTrue(), "the controller tries to leave the host off")
			Expect(runCredentials(key).tokenValid(time.Now())).To(BeFalse())
		})

		It("ends the run Timeout when the BMC keeps refusing the power-on past the onboarding timeout", func() {
			bmc.ShouldFail["SetPowerState"] = unavailable
			r := newReconciler()
			key := pendingHost(r, "power-on-unavailable")
			reconcile(r, key)
			ageBootClock(key, 2*time.Minute)

			host := reconcileUntil(r, key, inState(infrav1.StateAvailable))
			Expect(host.OnboardingPhase()).To(Equal(infrav1.InspectionPhaseTimeout))
			Expect(conditions.GetReason(host, infrav1.InspectorBootedCondition)).To(Equal(infrav1.BootTimedOutReason))
		})

		It("gives a run that waited out an unreachable BMC the whole timeout again", func() {
			bmc.ShouldFail["SetBootSourcePXE"] = unavailable
			r := newReconciler()
			key := pendingHost(r, "boot-after-outage")
			reconcile(r, key)
			ageBootClock(key, 2*time.Minute)

			By("removing the boot clock while the BMC does not answer")
			r.RedfishClientFactory = failingBMC(refusedConnection(fixtureOnboardingAddress))
			reconcile(r, key)
			Expect(conditions.Get(getPhysicalHost(key), infrav1.InspectorBootedCondition)).To(BeNil())

			By("retrying a boot the BMC refuses once it is back, on a fresh clock")
			r.RedfishClientFactory = fixedBMC(bmc)
			reconcile(r, key)
			host := getPhysicalHost(key)
			Expect(host.Status.State).To(Equal(infrav1.StateOnboarding))
			Expect(host.OnboardingPhase()).To(Equal(infrav1.InspectionPhaseBooting))
			Expect(conditions.GetReason(host, infrav1.InspectorBootedCondition)).To(Equal(infrav1.BootPendingReason))
			Expect(bootClock(key)).To(BeTemporally("~", time.Now(), 30*time.Second))

			delete(bmc.ShouldFail, "SetBootSourcePXE")
			host = reconcileUntil(r, key, powered)
			Expect(conditions.IsTrue(host, infrav1.InspectorBootedCondition)).To(BeTrue())
		})

		It("counts the report timeout from startedAt once the power-on goes through", func() {
			r := newReconciler()
			key := bootedHost(r, "boot-then-wait")
			ageBootClock(key, 2*time.Minute)

			reconcile(r, key)
			host := getPhysicalHost(key)
			Expect(host.Status.State).To(Equal(infrav1.StateOnboarding))
			Expect(host.OnboardingPhase()).To(Equal(infrav1.InspectionPhaseBooting))
		})

		It("removes a pending boot clock when the BMC refuses the boot for good", func() {
			bmc.ShouldFail["SetBootSourcePXE"] = errors.New("boot override refused")
			r := newReconciler()
			key := pendingHost(r, "boot-failed")

			host := reconcileUntil(r, key, inState(infrav1.StateAvailable))
			Expect(host.OnboardingPhase()).To(Equal(infrav1.InspectionPhaseFailed))
			Expect(conditions.Get(host, infrav1.InspectorBootedCondition)).To(BeNil())
		})
	})

	Describe("pre-boot hooks", func() {
		noRunSecret := func(key client.ObjectKey) {
			secret := &corev1.Secret{}
			secretKey := client.ObjectKey{Namespace: key.Namespace, Name: bootstrapTokenSecretName(key.Name)}
			err := k8sClient.Get(ctx, secretKey, secret)
			Expect(apierrors.IsNotFound(err)).To(BeTrue(), "a held run minted its credentials")
		}

		It("holds an onboarding run in Pending without minting its credentials", func() {
			r := newReconciler()
			key := pendingHost(r, "onboard-hook-pending")
			setBootHook(key, fixtureHookOwner)

			reconcile(r, key)

			host := getPhysicalHost(key)
			Expect(host.OnboardingPhase()).To(Equal(infrav1.InspectionPhasePending))
			reason := conditions.GetReason(host, infrav1.HardwareInventoriedCondition)
			Expect(reason).To(Equal(infrav1.WaitingForBootHookReason))
			Expect(host.Status.Inspection.Message).To(HavePrefix(bootHeldMessagePrefix + fixtureHookOwner))
			noRunSecret(key)
			Expect(bmc.SetBootSourcePXECalled).To(BeFalse())

			By("booting the run once the hook is removed")
			removeBootHook(key, fixtureHookOwner)
			host = reconcileUntil(r, key, powered)
			Expect(conditions.IsTrue(host, infrav1.InspectorBootedCondition)).To(BeTrue())
			Expect(host.Status.Inspection.Message).NotTo(HavePrefix(bootHeldMessagePrefix))
		})

		It("holds an onboarding run recorded as Booting before its power-on", func() {
			r := newReconciler()
			key := pendingHost(r, "onboard-hook-booting")
			reconcile(r, key)
			Expect(getPhysicalHost(key).OnboardingPhase()).To(Equal(infrav1.InspectionPhaseBooting))
			setBootHook(key, fixtureHookOwner)

			reconcile(r, key)

			host := getPhysicalHost(key)
			Expect(host.OnboardingStartedAt()).To(BeNil())
			booted := conditions.Get(host, infrav1.InspectorBootedCondition)
			Expect(booted.Reason).To(Equal(infrav1.WaitingForBootHookReason))
			Expect(bmc.SetBootSourcePXECalled).To(BeFalse())
			Expect(bmc.PowerState).NotTo(Equal(schemas.OnPowerState))
		})

		It("retires the credentials of a run recorded as Booting when a hook holds its power-on", func() {
			r := newReconciler()
			key := pendingHost(r, "onboard-hook-retire")
			reconcile(r, key)
			held := bootNonce(key)
			Expect(held).NotTo(BeEmpty(), "the run minted no nonce before the hook")
			setBootHook(key, fixtureHookOwner)

			reconcile(r, key)

			expectBootRefuses(key, held)
			Expect(callbackTokenOf(key)).To(BeEmpty())
			Expect(getPhysicalHost(key).Status.Bootstrap.BootNonceHash).To(BeEmpty(), "the status mirror kept the nonce")
			Expect(bmc.SetBootSourcePXECalled).To(BeFalse())
		})

		It("mints new credentials for the power-on once the hold ends", func() {
			r := newReconciler()
			key := pendingHost(r, "onboard-hook-remint")
			reconcile(r, key)
			held := bootNonce(key)
			setBootHook(key, fixtureHookOwner)
			reconcile(r, key)

			removeBootHook(key, fixtureHookOwner)
			reconcileUntil(r, key, powered)

			Expect(bootNonce(key)).NotTo(BeEmpty())
			Expect(bootNonce(key)).NotTo(Equal(held))
			Expect(callbackTokenOf(key)).NotTo(BeEmpty())
		})

		It("clears the hold message when a hook is removed during a BMC outage", func() {
			r := newReconciler()
			gate := &bmcGate{reachable: true}
			r.RedfishClientFactory = gate.factory()
			key := pendingHost(r, "onboard-hook-outage")
			setBootHook(key, fixtureHookOwner)

			reconcile(r, key)
			host := getPhysicalHost(key)
			Expect(conditions.GetReason(host, infrav1.HardwareInventoriedCondition)).To(Equal(infrav1.WaitingForBootHookReason))
			Expect(host.Status.Inspection.Message).To(HavePrefix(bootHeldMessagePrefix + fixtureHookOwner))

			By("taking the BMC away so the outage clears InspectorBooted while HardwareInventoried stays held")
			gate.setReachable(false)
			reconcile(r, key)
			Expect(conditions.Get(getPhysicalHost(key), infrav1.InspectorBootedCondition)).To(BeNil())

			By("removing the hook during the outage and bringing the BMC back")
			removeBootHook(key, fixtureHookOwner)
			gate.setReachable(true)
			reconcile(r, key)

			host = getPhysicalHost(key)
			Expect(conditions.GetReason(host, infrav1.HardwareInventoriedCondition)).To(Equal(infrav1.OnboardingInProgressReason))
			Expect(host.Status.Inspection.Message).To(Equal(onboardingPendingMessage))
			Expect(conditions.GetReason(host, infrav1.InspectorBootedCondition)).To(Equal(infrav1.BootPendingReason))
		})

		It("restarts the hold on a fresh clock when a hook stays through a BMC outage", func() {
			r := newReconciler()
			gate := &bmcGate{reachable: true}
			r.RedfishClientFactory = gate.factory()
			key := pendingHost(r, "onboard-hook-outage-kept")
			setBootHook(key, fixtureHookOwner)

			reconcile(r, key)
			Expect(conditions.GetReason(getPhysicalHost(key), infrav1.InspectorBootedCondition)).To(Equal(infrav1.WaitingForBootHookReason))

			gate.setReachable(false)
			reconcile(r, key)
			Expect(conditions.Get(getPhysicalHost(key), infrav1.InspectorBootedCondition)).To(BeNil())

			gate.setReachable(true)
			reconcile(r, key)

			host := getPhysicalHost(key)
			Expect(conditions.GetReason(host, infrav1.InspectorBootedCondition)).To(Equal(infrav1.WaitingForBootHookReason))
			Expect(conditions.GetReason(host, infrav1.HardwareInventoriedCondition)).To(Equal(infrav1.WaitingForBootHookReason))
			Expect(host.Status.Inspection.Message).To(HavePrefix(bootHeldMessagePrefix + fixtureHookOwner))
		})
	})

	It("clears the boot override and forces the host off when the BMC errors on the power-on", func() {
		bmc.PowerState = schemas.OnPowerState
		bmc.ShouldFail["Reset"] = errors.New("reset accepted, then the BMC answered 500")
		r := newReconciler()
		key := pendingHost(r, "power-on-refused")

		host := reconcileUntil(r, key, inState(infrav1.StateAvailable))
		Expect(host.OnboardingPhase()).To(Equal(infrav1.InspectionPhaseFailed))
		Expect(bmc.ClearBootSourceOverrideCalled).To(BeTrue())
		Expect(bmc.ForcePowerOffCalled).To(BeTrue())
		Expect(bmc.PowerState).To(Equal(schemas.OffPowerState))
	})

	It("ends a run whose spec.inspection was removed", func() {
		r := newReconciler()
		key := bootedHost(r, "removed")
		editHostSpec(key, func(h *infrav1.PhysicalHost) { h.Spec.Inspection = nil })

		host := reconcileUntil(r, key, inState(infrav1.StateAvailable))
		Expect(host.OnboardingPhase()).To(Equal(infrav1.InspectionPhaseFailed))
		Expect(conditions.Get(host, infrav1.HardwareInventoriedCondition)).To(BeNil())
		Expect(bmc.ForcePowerOffCalled).To(BeTrue())
	})

	It("keeps the run through a BMC outage, and the report still gets in", func() {
		r := newReconciler()
		key := bootedHost(r, "outage")
		token := runCredentials(key).token
		r.RedfishClientFactory = failingBMC(refusedConnection(fixtureOnboardingAddress))

		reconcile(r, key)
		host := getPhysicalHost(key)
		Expect(host.Status.State).To(Equal(infrav1.StateOnboarding))
		Expect(conditions.GetReason(host, infrav1.RedfishConnectionReadyCondition)).To(Equal(infrav1.BMCUnreachableReason))

		Expect(postReport(key, token)).To(Equal(http.StatusAccepted))
		reconcile(r, key)
		host = getPhysicalHost(key)
		Expect(host.Status.State).To(Equal(infrav1.StateOnboarding), "the host is forced off before it is Available")
		Expect(host.OnboardingPhase()).To(Equal(infrav1.InspectionPhaseComplete))

		By("refusing a second report signed with the run's token while the BMC is still down")
		second := `{"manufacturer":"Second"}`
		Expect(k8sClient.Create(ctx, &corev1.ConfigMap{
			ObjectMeta: metav1.ObjectMeta{Name: "second", Namespace: key.Namespace},
			Data:       map[string]string{inspectionResultDataKey: second},
		})).To(Succeed())
		binder, err := newCallbackBinder(host, runCredentials(key))
		Expect(err).NotTo(HaveOccurred())
		signed := host.DeepCopy()
		binder.setAnnotation(signed, InspectionResultAnnotation, "second", contentDigest(second))
		Expect(k8sClient.Patch(ctx, signed, client.MergeFrom(host))).To(Succeed())
		reconcile(r, key)
		host = getPhysicalHost(key)
		Expect(host.Status.InspectionReport.Manufacturer).To(Equal("Acme"))
		Expect(host.Annotations).NotTo(HaveKey(InspectionResultAnnotation))

		r.RedfishClientFactory = fixedBMC(bmc)
		host = reconcileUntil(r, key, inState(infrav1.StateAvailable))
		Expect(conditions.IsTrue(host, infrav1.HardwareInventoriedCondition)).To(BeTrue())
	})
})

var _ = Describe("enterCleaning", func() {
	It("records that the cleaning run dropped an inventoried report", func() {
		host := &infrav1.PhysicalHost{}
		host.Status.InspectionReport = &infrav1.InspectionReport{Manufacturer: "Acme"}
		setTrue(host, infrav1.HardwareInventoriedCondition, infrav1.InventoryCompleteReason)

		enterCleaning(host)

		Expect(host.Status.InspectionReport).To(BeNil())
		Expect(conditions.GetReason(host, infrav1.HardwareInventoriedCondition)).To(Equal(infrav1.ReportClearedReason))
	})

	It("adds no HardwareInventoried to a host that never had it", func() {
		host := &infrav1.PhysicalHost{}
		host.Status.InspectionReport = &infrav1.InspectionReport{Manufacturer: "Acme"}

		enterCleaning(host)

		Expect(conditions.Get(host, infrav1.HardwareInventoriedCondition)).To(BeNil())
	})
})
