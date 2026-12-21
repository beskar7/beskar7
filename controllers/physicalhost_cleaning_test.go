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
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	dto "github.com/prometheus/client_model/go"
	"github.com/stmcginnis/gofish/schemas"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/tools/events"
	"sigs.k8s.io/cluster-api/util/conditions"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	infrav1 "github.com/beskar7/beskar7/api/v1beta2"
	"github.com/beskar7/beskar7/internal/auth"
	internalmetrics "github.com/beskar7/beskar7/internal/metrics"
	internalredfish "github.com/beskar7/beskar7/internal/redfish"
)

const fixtureCleaningImageURL = "https://images.example.invalid/inspector"

// fixedBMC returns a factory that always hands out mock, so a spec can read
// what the controller did to the BMC.
func fixedBMC(mock *internalredfish.MockClient) internalredfish.RedfishClientFactory {
	return func(_ context.Context, _, _, _ string, _ bool, _ []byte) (internalredfish.Client, error) {
		return mock, nil
	}
}

// bindCleaningReport sets a cleaning report annotation on the host, bound to
// its cleaning credentials as the cleaning handlers bind it.
func bindCleaningReport(key client.ObjectKey, annotation, value string) {
	current := getPhysicalHost(key)
	binder, err := newCallbackBinder(current, readBootstrapCredentials(getCredentialSecret(key)))
	Expect(err).NotTo(HaveOccurred())
	reported := current.DeepCopy()
	binder.setAnnotation(reported, annotation, value, "")
	Expect(k8sClient.Patch(ctx, reported, client.MergeFrom(current))).To(Succeed())
}

var _ = Describe("Cleaning a released PhysicalHost (spec.cleaning.mode Metadata)", func() {
	var (
		ns  *corev1.Namespace
		bmc *internalredfish.MockClient
	)

	BeforeEach(func() {
		ns = &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{GenerateName: "cleaning-"}}
		Expect(k8sClient.Create(ctx, ns)).To(Succeed())
		Expect(k8sClient.Create(ctx, bmcCredentialsSecret(ns.Name))).To(Succeed())
		bmc = internalredfish.NewMockClient()
	})

	AfterEach(func() {
		Expect(k8sClient.Delete(ctx, ns)).To(Succeed())
	})

	newReconciler := func() *PhysicalHostReconciler {
		return &PhysicalHostReconciler{
			Client: k8sClient, Scheme: k8sClient.Scheme(),
			Log:                  ctrl.Log.WithName("cleaning-host"),
			Recorder:             events.NewFakeRecorder(100),
			RedfishClientFactory: fixedBMC(bmc),
			CleaningImageURL:     fixtureCleaningImageURL,
			CleaningTimeout:      time.Minute,
		}
	}

	reconcile := func(r *PhysicalHostReconciler, key client.ObjectKey) ctrl.Result {
		result, err := r.Reconcile(ctx, ctrl.Request{NamespacedName: key})
		Expect(err).NotTo(HaveOccurred())
		return result
	}

	// releasedHost creates a host that served a claim with the given cleaning
	// mode, claim credentials included, and releases it as Beskar7Machine
	// deletion does.
	releasedHost := func(name string, mode infrav1.CleaningMode) client.ObjectKey {
		key := provisioningHost(ns.Name, name, name+"-machine", infrav1.StateReady, nil)
		current := getPhysicalHost(key)
		withMode := current.DeepCopy()
		withMode.Spec.Cleaning = &infrav1.CleaningSpec{Mode: mode}
		Expect(k8sClient.Patch(ctx, withMode, client.MergeFrom(current))).To(Succeed())
		ensureCallbackCredentials(key)
		releasePhysicalHost(key)
		return key
	}

	// startCleaning runs the pass that starts a cleaning run, which saves the run and boots nothing.
	startCleaning := func(r *PhysicalHostReconciler, key client.ObjectKey) {
		bmc.SetBootSourcePXECalled = false
		Expect(reconcile(r, key).RequeueAfter).To(Equal(requeueShortly))
		host := getPhysicalHost(key)
		Expect(host.Status.State).To(Equal(infrav1.StateCleaning))
		Expect(host.CleaningStartedAt()).To(BeNil())
		Expect(conditions.GetReason(host, infrav1.InspectorBootedCondition)).To(Equal(infrav1.BootPendingReason))
		Expect(bmc.SetBootSourcePXECalled).To(BeFalse())
	}

	// bootedHost is a released host taken through the passes that start and boot its cleaning run.
	bootedHost := func(r *PhysicalHostReconciler, name string) client.ObjectKey {
		key := releasedHost(name, infrav1.CleaningModeMetadata)
		startCleaning(r, key)
		reconcile(r, key)
		Expect(getPhysicalHost(key).CleaningStartedAt()).NotTo(BeNil())
		return key
	}

	It("boots the inspector in clean mode instead of making the host Available", func() {
		r := newReconciler()
		key := releasedHost("clean-boot", infrav1.CleaningModeMetadata)
		claimToken := callbackTokenOf(key)

		startCleaning(r, key)
		result := reconcile(r, key)

		host := getPhysicalHost(key)
		Expect(host.Status.State).To(Equal(infrav1.StateCleaning))
		Expect(host.Status.Ready).To(BeFalse())
		Expect(host.CleaningStartedAt()).NotTo(BeNil())
		Expect(conditions.GetReason(host, infrav1.HostCleanedCondition)).To(Equal(infrav1.CleaningInProgressReason))
		Expect(conditions.GetReason(host, infrav1.HostAvailableCondition)).To(Equal(infrav1.HostCleaningReason))
		Expect(result.RequeueAfter).To(BeNumerically(">", 0))

		Expect(bmc.SetBootSourcePXECalled).To(BeTrue())
		Expect(bmc.PowerState).To(Equal(schemas.OnPowerState))

		creds := readBootstrapCredentials(getCredentialSecret(key))
		Expect(creds.forCleaning()).To(BeTrue())
		Expect(creds.consumer).To(BeEmpty())
		Expect(creds.cleaningImage).To(Equal(fixtureCleaningImageURL))
		Expect(creds.token).NotTo(Equal(claimToken), "the released claim's token must not survive into the cleaning run")
		Expect(creds.tokenExpiresAt).To(BeTemporally("~", time.Now().Add(auth.CleaningTokenLifetime), time.Minute))
		Expect(creds.nonceExpiresAt).To(BeTemporally("~", time.Now().Add(r.CleaningTimeout), 10*time.Second))
		Expect(host.Status.Bootstrap.TokenHash).To(Equal(auth.Hash(creds.token)))
	})

	It("restarts a host that is still on, so the PXE override takes effect", func() {
		bmc.PowerState = schemas.OnPowerState
		bootedHost(newReconciler(), "clean-restart")
		Expect(bmc.ResetCalled).To(BeTrue())
	})

	// The boot's Secret write queues the host while the pass runs, so the next
	// pass may read it from a cache that has not seen the boot (2026-11-30 CI
	// flake: a second boot re-minted the credentials a /cleaned report was
	// bound to, and the host stayed Cleaning).
	It("boots the run once when the next pass reads the host from a cache that has not seen the boot", func() {
		key := releasedHost("clean-lagging", infrav1.CleaningModeMetadata)
		startCleaning(newReconciler(), key)
		view := &staleHostView{namespace: ns.Name}
		view.catchUp()
		reconcile(newReconciler(), key)
		booted := getPhysicalHost(key)
		Expect(booted.CleaningStartedAt()).NotTo(BeNil())
		runToken := callbackTokenOf(key)

		bmc = internalredfish.NewMockClient()
		lagging := newReconciler()
		lagging.Client = view.client()
		lagging.APIReader = k8sClient
		result, err := lagging.Reconcile(ctx, ctrl.Request{NamespacedName: key})

		Expect(callbackTokenOf(key)).To(Equal(runToken), "the run's credentials were minted again")
		Expect(bmc.SetBootSourcePXECalled).To(BeFalse())
		Expect(bmc.SetPowerStateCalled).To(BeFalse())
		Expect(bmc.ResetCalled).To(BeFalse())
		Expect(err).NotTo(HaveOccurred())
		Expect(result.RequeueAfter).To(BeNumerically(">", 0))
		Expect(getPhysicalHost(key).ResourceVersion).To(Equal(booted.ResourceVersion), "the lagging pass wrote the host")

		By("watching the booted run once the cache has caught up")
		view.catchUp()
		reconcile(lagging, key)
		host := getPhysicalHost(key)
		Expect(host.Status.State).To(Equal(infrav1.StateCleaning))
		Expect(host.CleaningStartedAt().Equal(booted.CleaningStartedAt())).To(BeTrue())
		Expect(callbackTokenOf(key)).To(Equal(runToken))
		Expect(bmc.SetBootSourcePXECalled).To(BeFalse())
	})

	It("makes the host Available after a bound /cleaned report, powered off and without credentials", func() {
		r := newReconciler()
		key := bootedHost(r, "clean-done")
		bindCleaningReport(key, CleanedRequestAnnotation, cleanedRequestValue)

		reconcile(r, key)

		host := getPhysicalHost(key)
		Expect(host.Status.State).To(Equal(infrav1.StateAvailable))
		Expect(host.Status.Ready).To(BeTrue())
		Expect(host.CleaningStartedAt()).To(BeNil())
		Expect(conditions.IsTrue(host, infrav1.HostCleanedCondition)).To(BeTrue())
		Expect(conditions.IsTrue(host, infrav1.HostAvailableCondition)).To(BeTrue())
		Expect(host.Annotations).NotTo(HaveKey(CleanedRequestAnnotation))
		Expect(bmc.PowerState).To(Equal(schemas.OffPowerState))
		Expect(bmc.ClearBootSourceOverrideCalled).To(BeTrue())

		creds := readBootstrapCredentials(getCredentialSecret(key))
		Expect(creds.token).To(BeEmpty())
		Expect(creds.nonce).To(BeEmpty())
		Expect(creds.purpose).To(BeEmpty())
		Expect(host.Status.Bootstrap.TokenHash).To(BeEmpty())
	})

	It("removes HostCleaned when the wiped host is claimed again", func() {
		r := newReconciler()
		key := bootedHost(r, "clean-reclaim")
		bindCleaningReport(key, CleanedRequestAnnotation, cleanedRequestValue)
		reconcile(r, key)
		Expect(conditions.IsTrue(getPhysicalHost(key), infrav1.HostCleanedCondition)).To(BeTrue())

		current := getPhysicalHost(key)
		claimed := current.DeepCopy()
		claimed.Spec.ConsumerRef = claimedPhysicalHost(ns.Name, key.Name, "next-machine").Spec.ConsumerRef
		Expect(k8sClient.Patch(ctx, claimed, client.MergeFrom(current))).To(Succeed())
		reconcile(r, key)

		Expect(conditions.Has(getPhysicalHost(key), infrav1.HostCleanedCondition)).To(BeFalse())
	})

	It("ignores a /cleaned report bound to the released claim's credentials", func() {
		r := newReconciler()
		key := releasedHost("clean-forged", infrav1.CleaningModeMetadata)
		claimCreds := readBootstrapCredentials(getCredentialSecret(key))
		startCleaning(r, key)
		reconcile(r, key)

		current := getPhysicalHost(key)
		binder, err := newCallbackBinder(current, claimCreds)
		Expect(err).NotTo(HaveOccurred())
		forged := current.DeepCopy()
		binder.setAnnotation(forged, CleanedRequestAnnotation, cleanedRequestValue, "")
		Expect(k8sClient.Patch(ctx, forged, client.MergeFrom(current))).To(Succeed())

		reconcile(r, key)

		host := getPhysicalHost(key)
		Expect(host.Status.State).To(Equal(infrav1.StateCleaning))
		Expect(conditions.IsTrue(host, infrav1.HostCleanedCondition)).To(BeFalse())
		Expect(host.Annotations).NotTo(HaveKey(CleanedRequestAnnotation))
	})

	// failRun reports /clean-failed for a booted host and applies it.
	failRun := func(r *PhysicalHostReconciler, key client.ObjectKey) {
		bindCleaningReport(key, CleanFailedRequestAnnotation,
			sanitizeReportedReason("no disks found", cleanFailedReasonPrefix))
		reconcile(r, key)
		Expect(getPhysicalHost(key).Status.State).To(Equal(infrav1.StateError))
	}

	// setCleaningRequest sets spec.cleaning.request on the host.
	setCleaningRequest := func(key client.ObjectKey, request string) {
		current := getPhysicalHost(key)
		changed := current.DeepCopy()
		changed.Spec.Cleaning.Request = request
		Expect(k8sClient.Patch(ctx, changed, client.MergeFrom(current))).To(Succeed())
	}

	It("holds the host in Error after /clean-failed, until spec.cleaning.request changes", func() {
		r := newReconciler()
		key := bootedHost(r, "clean-failed")
		bindCleaningReport(key, CleanFailedRequestAnnotation, sanitizeReportedReason("no disks found", cleanFailedReasonPrefix))

		reconcile(r, key)
		failed := getPhysicalHost(key)
		Expect(failed.Status.State).To(Equal(infrav1.StateError))
		Expect(failed.Status.ErrorMessage).To(Equal(cleanFailedReasonPrefix + "no disks found"))
		Expect(conditions.GetReason(failed, infrav1.HostCleanedCondition)).To(Equal(infrav1.CleaningFailedReason))
		Expect(readBootstrapCredentials(getCredentialSecret(key)).token).To(BeEmpty(), "a failed run's token is retired")

		By("reconciling again with the BMC answering: the host stays held")
		reconcile(r, key)
		Expect(getPhysicalHost(key).Status.State).To(Equal(infrav1.StateError))

		By("asking for a retry")
		setCleaningRequest(key, "retry-1")
		reconcile(r, key)
		reconcile(r, key)
		retried := getPhysicalHost(key)
		Expect(retried.Status.State).To(Equal(infrav1.StateCleaning))
		Expect(retried.CleaningStartedAt()).NotTo(BeNil())
		Expect(retried.ObservedCleaningRequest()).To(Equal("retry-1"))

		By("failing again: the same request value does not retry a second time")
		failRun(r, key)
		reconcile(r, key)
		Expect(getPhysicalHost(key).Status.State).To(Equal(infrav1.StateError))
	})

	It("records a request set before the failure, so it never retries the failure on its own", func() {
		r := newReconciler()
		key := bootedHost(r, "clean-early-request")

		By("changing the request while the run is still Cleaning")
		setCleaningRequest(key, "early")
		reconcile(r, key)
		running := getPhysicalHost(key)
		Expect(running.Status.State).To(Equal(infrav1.StateCleaning))
		Expect(running.ObservedCleaningRequest()).To(Equal("early"))

		By("failing the run: the host stays held")
		failRun(r, key)
		reconcile(r, key)
		Expect(getPhysicalHost(key).Status.State).To(Equal(infrav1.StateError))
	})

	It("does not retry when the request is cleared", func() {
		r := newReconciler()
		key := bootedHost(r, "clean-cleared-request")
		setCleaningRequest(key, "before")
		reconcile(r, key)
		failRun(r, key)

		setCleaningRequest(key, "")
		reconcile(r, key)
		host := getPhysicalHost(key)
		Expect(host.Status.State).To(Equal(infrav1.StateError))
		Expect(host.ObservedCleaningRequest()).To(BeEmpty())
	})

	Describe("ignored requests", func() {
		It("emits CleaningRequestIgnored with the state when the request changes during a run", func() {
			r := newReconciler()
			recorder := &captureRecorder{}
			r.Recorder = recorder
			key := bootedHost(r, "clean-ignored-event")

			setCleaningRequest(key, "early")
			reconcile(r, key)
			reconcile(r, key)

			ignored := recorder.withReason(eventCleaningRequestIgnored)
			Expect(ignored).To(HaveLen(1), "one event per request change")
			Expect(ignored[0].EventType).To(Equal(corev1.EventTypeWarning))
			Expect(ignored[0].Action).To(Equal(eventActionClean))
			Expect(ignored[0].Note).To(Equal(`Ignored spec.cleaning.request "early": ` +
				"the host is not held after a failed cleaning run (state Cleaning)"))
		})

		It("emits no CleaningRequestIgnored when the request retries a held host", func() {
			r := newReconciler()
			recorder := &captureRecorder{}
			r.Recorder = recorder
			key := bootedHost(r, "clean-retry-no-event")
			failRun(r, key)

			setCleaningRequest(key, "retry-1")
			reconcile(r, key)

			Expect(getPhysicalHost(key).Status.State).To(Equal(infrav1.StateCleaning))
			Expect(recorder.withReason(eventCleaningRequestIgnored)).To(BeEmpty())
		})

		It("emits no CleaningRequestIgnored when the request is cleared", func() {
			r := newReconciler()
			key := bootedHost(r, "clean-cleared-no-event")
			setCleaningRequest(key, "before")
			reconcile(r, key)
			failRun(r, key)
			recorder := &captureRecorder{}
			r.Recorder = recorder

			setCleaningRequest(key, "")
			reconcile(r, key)

			Expect(getPhysicalHost(key).ObservedCleaningRequest()).To(BeEmpty())
			Expect(recorder.withReason(eventCleaningRequestIgnored)).To(BeEmpty())
		})
	})

	It("holds the host in Error when the run does not report in time", func() {
		r := newReconciler()
		key := bootedHost(r, "clean-timeout")
		current := getPhysicalHost(key)
		late := current.DeepCopy()
		past := metav1.NewTime(time.Now().Add(-2 * time.Minute))
		late.SetCleaningStartedAt(&past)
		Expect(k8sClient.Status().Patch(ctx, late, client.MergeFrom(current))).To(Succeed())

		reconcile(r, key)

		host := getPhysicalHost(key)
		Expect(host.Status.State).To(Equal(infrav1.StateError))
		Expect(conditions.GetReason(host, infrav1.HostCleanedCondition)).To(Equal(infrav1.CleaningTimedOutReason))
		Expect(bmc.ForcePowerOffCalled).To(BeTrue())
	})

	Describe("boot timeout", func() {
		reconcileFailing := func(r *PhysicalHostReconciler, key client.ObjectKey) {
			_, err := r.Reconcile(ctx, ctrl.Request{NamespacedName: key})
			Expect(err).To(HaveOccurred(), "the workqueue retries a refused cleaning boot")
		}

		It("sets InspectorBooted True once the cleaning boot goes through", func() {
			key := bootedHost(newReconciler(), "clean-boot-clock")
			Expect(conditions.IsTrue(getPhysicalHost(key), infrav1.InspectorBootedCondition)).To(BeTrue())
		})

		It("keeps retrying a refused cleaning boot within the cleaning timeout", func() {
			bmc.ShouldFail["SetBootSourcePXE"] = errors.New("boot override refused")
			r := newReconciler()
			key := releasedHost("clean-boot-retry", infrav1.CleaningModeMetadata)
			startCleaning(r, key)

			reconcileFailing(r, key)
			started := bootClock(key)
			reconcileFailing(r, key)

			host := getPhysicalHost(key)
			Expect(host.Status.State).To(Equal(infrav1.StateCleaning))
			Expect(host.CleaningStartedAt()).To(BeNil())
			Expect(conditions.GetReason(host, infrav1.InspectorBootedCondition)).To(Equal(infrav1.BootPendingReason))
			Expect(bootClock(key)).To(Equal(started))
		})

		It("retries a cleaning boot refused with a transient error at the flat BMC retry interval", func() {
			bmc.ShouldFail["SetBootSourcePXE"] = &schemas.Error{HTTPReturnedStatusCode: http.StatusServiceUnavailable}
			r := newReconciler()
			key := releasedHost("clean-boot-transient", infrav1.CleaningModeMetadata)
			startCleaning(r, key)

			Expect(reconcile(r, key).RequeueAfter).To(Equal(r.transientRetryInterval()),
				"a transient error must not reach the workqueue's rate limiter")
			host := getPhysicalHost(key)
			Expect(host.Status.State).To(Equal(infrav1.StateCleaning))
			Expect(host.CleaningStartedAt()).To(BeNil())
			Expect(conditions.GetReason(host, infrav1.InspectorBootedCondition)).To(Equal(infrav1.BootPendingReason))
			Expect(conditions.GetReason(host, infrav1.RedfishConnectionReadyCondition)).To(Equal(infrav1.BMCUnreachableReason))

			By("holding the host in Error once the cleaning timeout has passed")
			ageBootClock(key, 2*time.Minute)
			reconcile(r, key)
			host = getPhysicalHost(key)
			Expect(host.Status.State).To(Equal(infrav1.StateError))
			Expect(conditions.GetReason(host, infrav1.HostCleanedCondition)).To(Equal(infrav1.CleaningTimedOutReason))
			Expect(conditions.GetReason(host, infrav1.InspectorBootedCondition)).To(Equal(infrav1.BootTimedOutReason))
		})

		It("holds the host in Error when the BMC keeps refusing the cleaning boot past the cleaning timeout", func() {
			bmc.ShouldFail["SetBootSourcePXE"] = errors.New("boot override refused")
			r := newReconciler()
			key := releasedHost("clean-boot-refused", infrav1.CleaningModeMetadata)
			startCleaning(r, key)
			reconcileFailing(r, key)
			ageBootClock(key, 2*time.Minute)

			reconcile(r, key)

			host := getPhysicalHost(key)
			Expect(host.Status.State).To(Equal(infrav1.StateError))
			Expect(conditions.GetReason(host, infrav1.HostCleanedCondition)).To(Equal(infrav1.CleaningTimedOutReason))
			Expect(conditions.GetMessage(host, infrav1.HostCleanedCondition)).To(ContainSubstring("refused the boot"))
			Expect(conditions.GetReason(host, infrav1.InspectorBootedCondition)).To(Equal(infrav1.BootTimedOutReason))
			Expect(readBootstrapCredentials(getCredentialSecret(key)).token).To(BeEmpty())

			By("booting the run a new request retries, one pass after it starts")
			delete(bmc.ShouldFail, "SetBootSourcePXE")
			setCleaningRequest(key, "retry-1")
			reconcile(r, key)
			reconcile(r, key)
			host = getPhysicalHost(key)
			Expect(host.Status.State).To(Equal(infrav1.StateCleaning))
			Expect(conditions.IsTrue(host, infrav1.InspectorBootedCondition)).To(BeTrue())
		})

		It("gives a cleaning run retried after a boot timeout the whole timeout again", func() {
			bmc.ShouldFail["SetBootSourcePXE"] = errors.New("boot override refused")
			r := newReconciler()
			key := releasedHost("clean-boot-retry-clock", infrav1.CleaningModeMetadata)
			startCleaning(r, key)
			reconcileFailing(r, key)
			ageBootClock(key, 2*time.Minute)
			reconcile(r, key)
			Expect(getPhysicalHost(key).Status.State).To(Equal(infrav1.StateError))

			setCleaningRequest(key, "retry-1")
			reconcile(r, key)
			host := getPhysicalHost(key)
			Expect(host.Status.State).To(Equal(infrav1.StateCleaning))
			Expect(conditions.GetReason(host, infrav1.InspectorBootedCondition)).To(Equal(infrav1.BootPendingReason))
			Expect(time.Since(bootClock(key))).To(BeNumerically("<", time.Minute), "the retry starts a fresh clock")

			reconcileFailing(r, key)
			reconcileFailing(r, key)

			host = getPhysicalHost(key)
			Expect(host.Status.State).To(Equal(infrav1.StateCleaning))
			Expect(conditions.GetReason(host, infrav1.InspectorBootedCondition)).To(Equal(infrav1.BootPendingReason))
		})

		// timedOutHost is a released host whose cleaning run timed out on refused boots and is held in Error.
		timedOutHost := func(r *PhysicalHostReconciler, name string) client.ObjectKey {
			bmc.ShouldFail["SetBootSourcePXE"] = errors.New("boot override refused")
			key := releasedHost(name, infrav1.CleaningModeMetadata)
			startCleaning(r, key)
			reconcileFailing(r, key)
			ageBootClock(key, 2*time.Minute)
			reconcile(r, key)
			Expect(getPhysicalHost(key).Status.State).To(Equal(infrav1.StateError))
			return key
		}

		It("gives a pool member wiped again after a boot timeout the whole timeout again", func() {
			r := newReconciler()
			r.HostPools = true
			key := timedOutHost(r, "clean-pool-retry-clock")

			By("releasing the held host without a wipe")
			editHostSpec(key, func(h *infrav1.PhysicalHost) {
				h.Spec.Cleaning = &infrav1.CleaningSpec{Mode: infrav1.CleaningModeDisabled}
			})
			reconcile(r, key)
			host := getPhysicalHost(key)
			Expect(host.Status.State).To(Equal(infrav1.StateAvailable))
			Expect(conditions.GetReason(host, infrav1.InspectorBootedCondition)).To(Equal(infrav1.BootTimedOutReason))

			By("wiping it as a pool member on a fresh clock")
			editHostSpec(key, func(h *infrav1.PhysicalHost) {
				h.Spec.Cleaning = &infrav1.CleaningSpec{Mode: infrav1.CleaningModeMetadata}
				h.Labels = map[string]string{poolLabelKey("shared"): ""}
			})
			startCleaning(r, key)
			Expect(time.Since(bootClock(key))).To(BeNumerically("<", time.Minute), "the new run starts a fresh clock")

			reconcileFailing(r, key)
			reconcileFailing(r, key)
			host = getPhysicalHost(key)
			Expect(host.Status.State).To(Equal(infrav1.StateCleaning))
			Expect(conditions.GetReason(host, infrav1.InspectorBootedCondition)).To(Equal(infrav1.BootPendingReason))
		})

		It("retries the cleaning run on the next pass when saving it fails", func() {
			r := newReconciler()
			key := timedOutHost(r, "clean-save-fails")
			base, err := client.NewWithWatch(cfg, client.Options{Scheme: k8sClient.Scheme()})
			Expect(err).NotTo(HaveOccurred())
			var saveFailed atomic.Bool
			r.Client = interceptor.NewClient(base, interceptor.Funcs{
				SubResourcePatch: func(ctx context.Context, c client.Client, subResource string, obj client.Object,
					patch client.Patch, opts ...client.SubResourcePatchOption) error {
					if saveFailed.CompareAndSwap(false, true) {
						return errors.New("the API server is unavailable")
					}
					return c.SubResource(subResource).Patch(ctx, obj, patch, opts...)
				},
			})

			By("leaving the host held when the new run cannot be saved")
			setCleaningRequest(key, "retry-1")
			_, err = r.Reconcile(ctx, ctrl.Request{NamespacedName: key})
			Expect(err).To(MatchError(ContainSubstring("save the new cleaning run")))
			host := getPhysicalHost(key)
			Expect(host.Status.State).To(Equal(infrav1.StateError))
			Expect(host.ObservedCleaningRequest()).NotTo(Equal("retry-1"))
			Expect(conditions.GetReason(host, infrav1.InspectorBootedCondition)).To(Equal(infrav1.BootTimedOutReason))

			By("starting the run on a fresh clock on the next pass")
			startCleaning(r, key)
			Expect(time.Since(bootClock(key))).To(BeNumerically("<", time.Minute), "the retry starts a fresh clock")
			reconcileFailing(r, key)
			Expect(getPhysicalHost(key).Status.State).To(Equal(infrav1.StateCleaning))
		})

		It("gives a cleaning run that waited out an unreachable BMC the whole timeout again", func() {
			bmc.ShouldFail["SetBootSourcePXE"] = errors.New("boot override refused")
			r := newReconciler()
			key := releasedHost("clean-boot-after-outage", infrav1.CleaningModeMetadata)
			startCleaning(r, key)
			reconcileFailing(r, key)
			ageBootClock(key, 2*time.Minute)

			By("removing the boot clock while the BMC does not answer")
			r.RedfishClientFactory = (&bmcGate{reachable: false}).factory()
			reconcile(r, key)
			Expect(conditions.Get(getPhysicalHost(key), infrav1.InspectorBootedCondition)).To(BeNil())

			By("retrying a boot the BMC refuses once it is back, on a fresh clock")
			r.RedfishClientFactory = fixedBMC(bmc)
			reconcileFailing(r, key)
			host := getPhysicalHost(key)
			Expect(host.Status.State).To(Equal(infrav1.StateCleaning))
			Expect(conditions.GetReason(host, infrav1.InspectorBootedCondition)).To(Equal(infrav1.BootPendingReason))
			Expect(bootClock(key)).To(BeTemporally("~", time.Now(), 30*time.Second))
		})
	})

	Describe("pre-boot hooks", func() {
		It("does not boot a cleaning run or mint its credentials while a pre-boot hook is on the host", func() {
			r := newReconciler()
			key := releasedHost("clean-hook-held", infrav1.CleaningModeMetadata)
			setBootHook(key, fixtureHookOwner)
			startCleaning(r, key)
			claimToken := callbackTokenOf(key)

			reconcile(r, key)

			host := getPhysicalHost(key)
			Expect(host.Status.State).To(Equal(infrav1.StateCleaning))
			Expect(host.CleaningStartedAt()).To(BeNil())
			Expect(conditions.GetReason(host, infrav1.HostCleanedCondition)).To(Equal(infrav1.WaitingForBootHookReason))
			Expect(conditions.GetMessage(host, infrav1.HostCleanedCondition)).To(ContainSubstring(fixtureHookOwner))
			reason := conditions.GetReason(host, infrav1.InspectorBootedCondition)
			Expect(reason).To(Equal(infrav1.WaitingForBootHookReason))
			Expect(callbackTokenOf(key)).To(Equal(claimToken), "a held run minted its credentials")
			Expect(bmc.SetBootSourcePXECalled).To(BeFalse())
			Expect(bmc.ResetCalled).To(BeFalse())
			Expect(bmc.PowerState).NotTo(Equal(schemas.OnPowerState))
		})

		It("boots the cleaning run once the last hook is removed, with a fresh boot clock", func() {
			r := newReconciler()
			key := releasedHost("clean-hook-released", infrav1.CleaningModeMetadata)
			setBootHook(key, fixtureHookOwner)
			setBootHook(key, fixtureOtherHookOwner)
			startCleaning(r, key)
			reconcile(r, key)
			ageBootClock(key, 2*r.CleaningTimeout)
			heldSince := bootClock(key)

			By("staying held while one hook is left")
			removeBootHook(key, fixtureOtherHookOwner)
			reconcile(r, key)
			Expect(bootClock(key)).To(Equal(heldSince))
			Expect(bmc.SetBootSourcePXECalled).To(BeFalse())

			By("saving a fresh boot clock when the last hook goes, and booting one pass later")
			removeBootHook(key, fixtureHookOwner)
			Expect(reconcile(r, key).RequeueAfter).To(Equal(requeueShortly))
			Expect(bmc.SetBootSourcePXECalled).To(BeFalse())
			Expect(conditions.GetReason(getPhysicalHost(key), infrav1.InspectorBootedCondition)).
				To(Equal(infrav1.BootPendingReason))
			Expect(bootClock(key)).To(BeTemporally("~", time.Now(), 30*time.Second))

			By("counting the cleaning timeout from the end of the hold")
			bmc.ShouldFail["SetBootSourcePXE"] = errors.New("boot override refused")
			_, err := r.Reconcile(ctx, ctrl.Request{NamespacedName: key})
			Expect(err).To(HaveOccurred())
			host := getPhysicalHost(key)
			Expect(host.Status.State).To(Equal(infrav1.StateCleaning))
			Expect(conditions.GetReason(host, infrav1.InspectorBootedCondition)).To(Equal(infrav1.BootPendingReason))
			Expect(bootClock(key)).To(BeTemporally("~", time.Now(), 30*time.Second))
			Expect(conditions.GetReason(host, infrav1.HostCleanedCondition)).To(Equal(infrav1.CleaningPendingReason))

			delete(bmc.ShouldFail, "SetBootSourcePXE")
			reconcile(r, key)
			Expect(getPhysicalHost(key).CleaningStartedAt()).NotTo(BeNil())
		})

		It("stops boot retries when a hook is added between two refused attempts", func() {
			bmc.ShouldFail["SetBootSourcePXE"] = errors.New("boot override refused")
			r := newReconciler()
			key := releasedHost("clean-hook-retry", infrav1.CleaningModeMetadata)
			startCleaning(r, key)
			_, err := r.Reconcile(ctx, ctrl.Request{NamespacedName: key})
			Expect(err).To(HaveOccurred())
			Expect(bmc.SetBootSourcePXECalled).To(BeTrue())
			ageBootClock(key, 2*time.Minute)

			setBootHook(key, fixtureHookOwner)
			bmc.SetBootSourcePXECalled = false
			Expect(reconcile(r, key).RequeueAfter).To(Equal(bootHookRequeue))

			Expect(bmc.SetBootSourcePXECalled).To(BeFalse())
			reason := conditions.GetReason(getPhysicalHost(key), infrav1.InspectorBootedCondition)
			Expect(reason).To(Equal(infrav1.WaitingForBootHookReason))
			Expect(bootClock(key)).To(BeTemporally("~", time.Now(), 30*time.Second), "the hold starts on a fresh time")
		})

		It("retires the cleaning credentials when a hook comes after a refused boot", func() {
			bmc.ShouldFail["SetBootSourcePXE"] = errors.New("boot override refused")
			r := newReconciler()
			key := releasedHost("clean-hook-retire", infrav1.CleaningModeMetadata)
			startCleaning(r, key)
			_, err := r.Reconcile(ctx, ctrl.Request{NamespacedName: key})
			Expect(err).To(HaveOccurred())
			Expect(readBootstrapCredentials(getCredentialSecret(key)).forCleaning()).To(BeTrue())
			held := bootNonce(key)
			Expect(held).NotTo(BeEmpty(), "the run minted no nonce before the hook")
			setBootHook(key, fixtureHookOwner)

			reconcile(r, key)

			expectBootRefuses(key, held)
			Expect(callbackTokenOf(key)).To(BeEmpty())
			Expect(getPhysicalHost(key).Status.Bootstrap.BootNonceHash).To(BeEmpty(), "the status mirror kept the nonce")
		})

		It("mints new cleaning credentials for the boot after the hold", func() {
			bmc.ShouldFail["SetBootSourcePXE"] = errors.New("boot override refused")
			r := newReconciler()
			key := releasedHost("clean-hook-remint", infrav1.CleaningModeMetadata)
			startCleaning(r, key)
			_, err := r.Reconcile(ctx, ctrl.Request{NamespacedName: key})
			Expect(err).To(HaveOccurred())
			held := bootNonce(key)
			setBootHook(key, fixtureHookOwner)
			reconcile(r, key)

			delete(bmc.ShouldFail, "SetBootSourcePXE")
			removeBootHook(key, fixtureHookOwner)
			reconcile(r, key)
			reconcile(r, key)

			Expect(getPhysicalHost(key).CleaningStartedAt()).NotTo(BeNil())
			Expect(bootNonce(key)).NotTo(BeEmpty())
			Expect(bootNonce(key)).NotTo(Equal(held))
		})

		It("clears the hold message when a hook is removed during a BMC outage", func() {
			r := newReconciler()
			gate := &bmcGate{reachable: true}
			r.RedfishClientFactory = gate.factory()
			key := releasedHost("clean-hook-outage", infrav1.CleaningModeMetadata)
			setBootHook(key, fixtureHookOwner)
			startCleaning(r, key)
			reconcile(r, key)
			Expect(conditions.GetReason(getPhysicalHost(key), infrav1.HostCleanedCondition)).To(Equal(infrav1.WaitingForBootHookReason))

			By("taking the BMC away so the outage clears InspectorBooted while HostCleaned stays held")
			gate.setReachable(false)
			reconcile(r, key)
			Expect(conditions.Get(getPhysicalHost(key), infrav1.InspectorBootedCondition)).To(BeNil())

			By("removing the hook during the outage and bringing the BMC back")
			removeBootHook(key, fixtureHookOwner)
			gate.setReachable(true)
			Expect(reconcile(r, key).RequeueAfter).To(Equal(requeueShortly))

			host := getPhysicalHost(key)
			Expect(conditions.GetReason(host, infrav1.HostCleanedCondition)).To(Equal(infrav1.CleaningPendingReason))
			Expect(conditions.GetMessage(host, infrav1.HostCleanedCondition)).To(Equal(cleaningPendingMessage))
			Expect(conditions.GetReason(host, infrav1.InspectorBootedCondition)).To(Equal(infrav1.BootPendingReason))
		})
	})

	It("makes the host Available without a wipe when the owner sets spec.cleaning.mode Disabled mid-run", func() {
		r := newReconciler()
		key := bootedHost(r, "clean-skip")
		current := getPhysicalHost(key)
		disabled := current.DeepCopy()
		disabled.Spec.Cleaning.Mode = infrav1.CleaningModeDisabled
		Expect(k8sClient.Patch(ctx, disabled, client.MergeFrom(current))).To(Succeed())

		reconcile(r, key)

		host := getPhysicalHost(key)
		Expect(host.Status.State).To(Equal(infrav1.StateAvailable))
		Expect(conditions.GetReason(host, infrav1.HostCleanedCondition)).To(Equal(infrav1.CleaningSkippedReason))
		Expect(readBootstrapCredentials(getCredentialSecret(key)).token).To(BeEmpty())
	})

	It("releases a host held after a failed run when the owner sets spec.cleaning.mode Disabled", func() {
		r := newReconciler()
		key := bootedHost(r, "clean-held-skip")
		failRun(r, key)
		recorder := events.NewFakeRecorder(100)
		r.Recorder = recorder
		current := getPhysicalHost(key)
		Expect(current.Status.State).To(Equal(infrav1.StateError))
		disabled := current.DeepCopy()
		disabled.Spec.Cleaning.Mode = infrav1.CleaningModeDisabled
		Expect(k8sClient.Patch(ctx, disabled, client.MergeFrom(current))).To(Succeed())
		reconcile(r, key)

		host := getPhysicalHost(key)
		Expect(host.Status.State).To(Equal(infrav1.StateAvailable))
		Expect(conditions.GetReason(host, infrav1.HostCleanedCondition)).To(Equal(infrav1.CleaningSkippedReason))
		runs := digestMetric(internalmetrics.PhysicalHostCleaningTotal, ns.Name, func(m *dto.Metric) float64 {
			return m.GetCounter().GetValue()
		})
		Expect(runs).To(HaveKeyWithValue(string(internalmetrics.CleaningOutcomeSkipped), 1.0))
		Expect(recorder.Events).To(Receive(ContainSubstring(eventCleaningSkipped)))
	})

	It("waits in Cleaning when the manager has no cleaning image", func() {
		r := newReconciler()
		r.CleaningImageURL = ""
		key := releasedHost("clean-unconfigured", infrav1.CleaningModeMetadata)
		startCleaning(r, key)

		reconcile(r, key)

		host := getPhysicalHost(key)
		Expect(host.Status.State).To(Equal(infrav1.StateCleaning))
		Expect(conditions.GetReason(host, infrav1.HostCleanedCondition)).To(Equal(infrav1.CleaningNotConfiguredReason))
		Expect(bmc.SetBootSourcePXECalled).To(BeFalse())
	})

	It("enters Cleaning even while the BMC is down at release", func() {
		r := newReconciler()
		r.RedfishClientFactory = (&bmcGate{reachable: false}).factory()
		r.TransientRetryInterval = time.Second
		key := releasedHost("clean-bmc-down", infrav1.CleaningModeMetadata)
		startCleaning(r, key)

		reconcile(r, key)
		host := getPhysicalHost(key)
		Expect(host.Status.State).To(Equal(infrav1.StateCleaning), "a BMC error must not overwrite Cleaning")
		Expect(conditions.GetReason(host, infrav1.HostCleanedCondition)).To(Equal(infrav1.CleaningPendingReason))
	})

	It("makes a host released with spec.cleaning.mode Disabled Available at once", func() {
		key := releasedHost("no-clean", infrav1.CleaningModeDisabled)
		reconcile(newReconciler(), key)
		host := getPhysicalHost(key)
		Expect(host.Status.State).To(Equal(infrav1.StateAvailable))
		Expect(conditions.Has(host, infrav1.HostCleanedCondition)).To(BeFalse())
		Expect(bmc.SetBootSourcePXECalled).To(BeFalse())
	})

	// clusterctl move recreates the host without status, so a host that was
	// Cleaning or held in Error arrives with no state.
	It("wipes an unclaimed host that has no state yet, as after clusterctl move", func() {
		host := claimedPhysicalHost(ns.Name, "clean-moved", "")
		host.Spec.ConsumerRef = nil
		host.Spec.Cleaning = &infrav1.CleaningSpec{Mode: infrav1.CleaningModeMetadata}
		host.Finalizers = []string{PhysicalHostFinalizer}
		Expect(k8sClient.Create(ctx, host)).To(Succeed())
		key := client.ObjectKeyFromObject(host)

		r := newReconciler()
		startCleaning(r, key)
		reconcile(r, key)

		moved := getPhysicalHost(key)
		Expect(moved.Status.State).To(Equal(infrav1.StateCleaning))
		Expect(conditions.GetReason(moved, infrav1.HostAvailableCondition)).To(Equal(infrav1.HostCleaningReason))
		Expect(bmc.SetBootSourcePXECalled).To(BeTrue())
	})

	// The claim run's inspector was the claimant's choice, so its report must not
	// steer the next claim (matchAt: Claim), whatever the host's labels are now.
	It("drops the inspection report at every wipe, in a pool or not", func() {
		withReport := func(key client.ObjectKey, pool string) {
			current := getPhysicalHost(key)
			labelled := current.DeepCopy()
			if pool != "" {
				labelled.Labels = map[string]string{poolLabelKey(pool): ""}
			}
			Expect(k8sClient.Patch(ctx, labelled, client.MergeFrom(current))).To(Succeed())
			current = getPhysicalHost(key)
			reported := current.DeepCopy()
			reported.Status.InspectionReport = &infrav1.InspectionReport{Timestamp: metav1.Now(), Manufacturer: "fixture"}
			Expect(k8sClient.Status().Patch(ctx, reported, client.MergeFrom(current))).To(Succeed())
		}
		r := newReconciler()
		member := releasedHost("clean-member", infrav1.CleaningModeMetadata)
		withReport(member, "shared")
		own := releasedHost("clean-own", infrav1.CleaningModeMetadata)
		withReport(own, "")

		reconcile(r, member)
		reconcile(r, own)

		Expect(getPhysicalHost(member).Status.InspectionReport).To(BeNil())
		Expect(getPhysicalHost(own).Status.InspectionReport).To(BeNil())
	})

	// onboardedReleasedHost is a released host with spec.inspection policy and request "1", whose earlier
	// onboarding run left runID, observedRequest and a report.
	onboardedReleasedHost := func(name string, policy infrav1.OnboardingPolicy) client.ObjectKey {
		key := releasedHost(name, infrav1.CleaningModeMetadata)
		editHostSpec(key, func(h *infrav1.PhysicalHost) {
			h.Spec.Inspection = &infrav1.InspectionSpec{ImageURL: fixtureOnboardingImageURL, Request: "1", Policy: policy}
		})
		current := getPhysicalHost(key)
		onboarded := current.DeepCopy()
		onboarded.Status.Inspection = &infrav1.InspectionStatus{
			Phase:           infrav1.InspectionPhaseComplete,
			ObservedRequest: "1",
			RunID:           "earlier-run",
		}
		onboarded.Status.InspectionReport = &infrav1.InspectionReport{Timestamp: metav1.Now(), Manufacturer: "fixture"}
		Expect(k8sClient.Status().Patch(ctx, onboarded, client.MergeFrom(current))).To(Succeed())
		return key
	}

	// cleanUntilAvailable takes a host whose cleaning run started through the run to Available.
	cleanUntilAvailable := func(r *PhysicalHostReconciler, key client.ObjectKey) *infrav1.PhysicalHost {
		reconcile(r, key)
		bindCleaningReport(key, CleanedRequestAnnotation, cleanedRequestValue)
		reconcile(r, key)
		host := getPhysicalHost(key)
		Expect(host.Status.State).To(Equal(infrav1.StateAvailable))
		return host
	}

	It("onboards an OnRegistration host again after a cleaning run", func() {
		r := newReconciler()
		key := onboardedReleasedHost("clean-reonboard", infrav1.OnboardingPolicyOnRegistration)

		reconcile(r, key)
		host := getPhysicalHost(key)
		Expect(host.Status.State).To(Equal(infrav1.StateCleaning))
		Expect(host.InspectionRunID()).To(BeEmpty(), "the cleaning run clears the run ID with the report")
		Expect(host.ObservedInspectionRequest()).To(Equal("1"))

		cleanUntilAvailable(r, key)
		reconcile(r, key)
		host = getPhysicalHost(key)
		Expect(host.Status.State).To(Equal(infrav1.StateOnboarding))
		Expect(host.InspectionRunID()).NotTo(BeEmpty())
		Expect(host.InspectionRunID()).NotTo(Equal("earlier-run"))
	})

	It("does not start a run for an OnDemand host with an old request after a cleaning run", func() {
		r := newReconciler()
		key := onboardedReleasedHost("clean-on-demand", infrav1.OnboardingPolicyOnDemand)

		startCleaning(r, key)
		cleanUntilAvailable(r, key)
		reconcile(r, key)
		reconcile(r, key)
		host := getPhysicalHost(key)
		Expect(host.Status.State).To(Equal(infrav1.StateAvailable))
		Expect(host.InspectionRunID()).To(BeEmpty())
		Expect(host.ObservedInspectionRequest()).To(Equal("1"))
	})

	// availableWithMetadata makes an Available host that was never wiped, then sets spec.cleaning.mode Metadata
	// and, for a non-empty pool, the pool's label.
	availableWithMetadata := func(r *PhysicalHostReconciler, name, pool string) client.ObjectKey {
		key := releasedHost(name, infrav1.CleaningModeDisabled)
		reconcile(r, key)
		Expect(getPhysicalHost(key).Status.State).To(Equal(infrav1.StateAvailable))
		bmc.SetBootSourcePXECalled = false

		current := getPhysicalHost(key)
		changed := current.DeepCopy()
		changed.Spec.Cleaning = &infrav1.CleaningSpec{Mode: infrav1.CleaningModeMetadata}
		if pool != "" {
			changed.Labels = map[string]string{poolLabelKey(pool): ""}
		}
		Expect(k8sClient.Patch(ctx, changed, client.MergeFrom(current))).To(Succeed())
		return key
	}

	// A pool claims only a host with HostCleaned=True, so an Available member that
	// was never wiped is wiped once instead of staying out of every pool.
	It("wipes an Available pool member once when spec.cleaning.mode becomes Metadata", func() {
		r := newReconciler()
		r.HostPools = true
		key := availableWithMetadata(r, "clean-later", "shared")
		startCleaning(r, key)
		reconcile(r, key)

		host := getPhysicalHost(key)
		Expect(host.Status.State).To(Equal(infrav1.StateCleaning))
		Expect(conditions.GetReason(host, infrav1.HostAvailableCondition)).To(Equal(infrav1.HostCleaningReason))
		Expect(bmc.SetBootSourcePXECalled).To(BeTrue())
	})

	// Outside a pool, Metadata set on an Available host waits for its next release,
	// as in v0.12.0, so an upgrade wipes nothing at once.
	It("leaves an Available host outside every pool alone when spec.cleaning.mode becomes Metadata", func() {
		r := newReconciler()
		key := availableWithMetadata(r, "clean-later-own", "")
		reconcile(r, key)

		host := getPhysicalHost(key)
		Expect(host.Status.State).To(Equal(infrav1.StateAvailable))
		Expect(bmc.SetBootSourcePXECalled).To(BeFalse())
	})

	// A host labelled before --enable-host-pools is on is not a pool member yet, so nothing wipes it.
	It("leaves an Available labelled host alone while host pools are off", func() {
		r := newReconciler()
		key := availableWithMetadata(r, "clean-later-pools-off", "shared")
		reconcile(r, key)

		host := getPhysicalHost(key)
		Expect(host.Status.State).To(Equal(infrav1.StateAvailable))
		Expect(bmc.SetBootSourcePXECalled).To(BeFalse())
	})

	It("leaves an Available host alone once it has been wiped", func() {
		r := newReconciler()
		key := bootedHost(r, "clean-done")
		bindCleaningReport(key, CleanedRequestAnnotation, cleanedRequestValue)
		reconcile(r, key)
		Expect(getPhysicalHost(key).Status.State).To(Equal(infrav1.StateAvailable))
		bmc.SetBootSourcePXECalled = false

		reconcile(r, key)

		host := getPhysicalHost(key)
		Expect(host.Status.State).To(Equal(infrav1.StateAvailable))
		Expect(conditions.IsTrue(host, infrav1.HostCleanedCondition)).To(BeTrue())
		Expect(bmc.SetBootSourcePXECalled).To(BeFalse())
	})

	Describe("BMC outage", func() {
		// unreachable makes r's BMC unreachable at the network level.
		unreachable := func(r *PhysicalHostReconciler) {
			r.RedfishClientFactory = (&bmcGate{reachable: false}).factory()
			r.TransientRetryInterval = time.Second
		}

		It("keeps a booted Cleaning host in its run", func() {
			r := newReconciler()
			key := bootedHost(r, "clean-booted-bmc-down")
			startedAt := getPhysicalHost(key).CleaningStartedAt()
			unreachable(r)

			reconcile(r, key)

			host := getPhysicalHost(key)
			Expect(host.Status.State).To(Equal(infrav1.StateCleaning))
			Expect(host.CleaningStartedAt().Equal(startedAt)).To(BeTrue(), "the run's clock is not reset")
			Expect(conditions.GetReason(host, infrav1.HostCleanedCondition)).To(Equal(infrav1.CleaningInProgressReason))
		})

		It("keeps a held host held, and still held once the BMC is back", func() {
			r := newReconciler()
			key := bootedHost(r, "clean-held-bmc-down")
			failRun(r, key)
			failedMessage := getPhysicalHost(key).Status.ErrorMessage
			unreachable(r)

			reconcile(r, key)

			host := getPhysicalHost(key)
			Expect(host.Status.State).To(Equal(infrav1.StateError))
			Expect(host.Status.ErrorMessage).To(Equal(failedMessage), "the BMC error does not replace the wipe failure")
			Expect(conditions.GetReason(host, infrav1.HostCleanedCondition)).To(Equal(infrav1.CleaningFailedReason))

			By("reaching the BMC again")
			r.RedfishClientFactory = fixedBMC(bmc)
			reconcile(r, key)
			Expect(getPhysicalHost(key).Status.State).To(Equal(infrav1.StateError))
		})
	})

	Describe("runs that must not start", func() {
		// optIn sets spec.cleaning on the host to Metadata with the given request.
		optIn := func(key client.ObjectKey, request string) {
			current := getPhysicalHost(key)
			changed := current.DeepCopy()
			changed.Spec.Cleaning = &infrav1.CleaningSpec{Mode: infrav1.CleaningModeMetadata, Request: request}
			Expect(k8sClient.Patch(ctx, changed, client.MergeFrom(current))).To(Succeed())
		}

		It("starts no run when mode and request change on a claimed host", func() {
			key := provisioningHost(ns.Name, "claimed-opt-in", "claimed-opt-in-machine", infrav1.StateReady, nil)
			optIn(key, "now")

			reconcile(newReconciler(), key)

			host := getPhysicalHost(key)
			Expect(host.Status.State).To(Equal(infrav1.StateReady))
			Expect(host.ObservedCleaningRequest()).To(Equal("now"))
			Expect(conditions.Has(host, infrav1.HostCleanedCondition)).To(BeFalse())
			Expect(bmc.SetBootSourcePXECalled).To(BeFalse())
		})

		It("emits CleaningRequestIgnored when the request changes on a claimed host", func() {
			key := provisioningHost(ns.Name, "claimed-request-event", "claimed-request-event-machine",
				infrav1.StateReady, nil)
			optIn(key, "now")
			r := newReconciler()
			recorder := &captureRecorder{}
			r.Recorder = recorder

			reconcile(r, key)

			ignored := recorder.withReason(eventCleaningRequestIgnored)
			Expect(ignored).To(HaveLen(1))
			Expect(ignored[0].EventType).To(Equal(corev1.EventTypeWarning))
			Expect(ignored[0].Note).To(Equal(`Ignored spec.cleaning.request "now": the host is claimed (state Ready)`))
		})

		It("starts no run when the request changes on a host held by a failed provisioning run", func() {
			report := sanitizeFailureReason("COS_OEM partition not found")
			key := provisioningHost(ns.Name, "provision-failed", "provision-failed-machine", infrav1.StateDeploying,
				map[string]string{ProvisionFailedRequestAnnotation: report})
			r := newReconciler()
			reconcile(r, key)
			Expect(getPhysicalHost(key).Status.State).To(Equal(infrav1.StateError))

			optIn(key, "retry")
			reconcile(r, key)

			host := getPhysicalHost(key)
			Expect(host.Status.State).To(Equal(infrav1.StateError))
			Expect(host.Status.ErrorMessage).To(Equal(report))
			Expect(host.ObservedCleaningRequest()).To(Equal("retry"))
			Expect(conditions.Has(host, infrav1.HostCleanedCondition)).To(BeFalse())
		})

		It("ignores a /cleaned report bound to an earlier cleaning run", func() {
			r := newReconciler()
			key := bootedHost(r, "clean-stale-run")
			firstRun := readBootstrapCredentials(getCredentialSecret(key))
			failRun(r, key)
			setCleaningRequest(key, "retry-1")
			reconcile(r, key)
			reconcile(r, key)
			Expect(getPhysicalHost(key).CleaningStartedAt()).NotTo(BeNil(), "the retry has booted")

			current := getPhysicalHost(key)
			binder, err := newCallbackBinder(current, firstRun)
			Expect(err).NotTo(HaveOccurred())
			stale := current.DeepCopy()
			binder.setAnnotation(stale, CleanedRequestAnnotation, cleanedRequestValue, "")
			Expect(k8sClient.Patch(ctx, stale, client.MergeFrom(current))).To(Succeed())

			reconcile(r, key)

			host := getPhysicalHost(key)
			Expect(host.Status.State).To(Equal(infrav1.StateCleaning))
			Expect(conditions.IsTrue(host, infrav1.HostCleanedCondition)).To(BeFalse())
		})
	})

	Describe("credential separation", func() {
		It("authenticates a cleaning token on the cleaning routes only", func() {
			r := newReconciler()
			key := bootedHost(r, "clean-auth")
			cleaningToken := callbackTokenOf(key)

			request := func(route string) *http.Request {
				req := httptest.NewRequest(http.MethodPost, "/api/v1/"+route+"/"+key.Namespace+"/"+key.Name, nil)
				req.SetPathValue("namespace", key.Namespace)
				req.SetPathValue("hostName", key.Name)
				return req
			}
			Expect(newCleaningTokenVerifier(k8sClient, ctrl.Log)(cleaningToken, request("cleaned"))).To(Succeed())
			Expect(newBearerTokenVerifier(claimReader{Reader: k8sClient}, ctrl.Log)(cleaningToken, request("provisioned"))).NotTo(Succeed())
			Expect(newBearerTokenVerifier(claimReader{Reader: k8sClient}, ctrl.Log)(cleaningToken, request("bootstrap"))).NotTo(Succeed())
			Expect(newCleaningTokenVerifier(k8sClient, ctrl.Log)("not-the-token", request("cleaned"))).NotTo(Succeed())
		})

		It("refuses a claim's token on the cleaning routes", func() {
			key := provisioningHost(ns.Name, "claimed-auth", "claimed-auth-machine", infrav1.StateDeploying, nil)
			token := ensureCallbackCredentials(key)
			req := httptest.NewRequest(http.MethodPost, "/api/v1/cleaned/"+key.Namespace+"/"+key.Name, nil)
			req.SetPathValue("namespace", key.Namespace)
			req.SetPathValue("hostName", key.Name)
			Expect(newCleaningTokenVerifier(k8sClient, ctrl.Log)(token, req)).NotTo(Succeed())
		})

		It("signals a /cleaned report through the handler", func() {
			r := newReconciler()
			key := bootedHost(r, "clean-handler")
			req := httptest.NewRequest(http.MethodPost, "/api/v1/cleaned/"+key.Namespace+"/"+key.Name, strings.NewReader(`{"status":"cleaned"}`))
			req.SetPathValue("namespace", key.Namespace)
			req.SetPathValue("hostName", key.Name)
			req.Header.Set("Authorization", "Bearer "+callbackTokenOf(key))
			w := httptest.NewRecorder()
			(&CleaningReportHandler{Client: k8sClient, Log: ctrl.Log}).ServeHTTP(w, req)
			Expect(w.Code).To(Equal(http.StatusAccepted))

			reconcile(r, key)
			Expect(getPhysicalHost(key).Status.State).To(Equal(infrav1.StateAvailable))
		})
	})
})

var _ = Describe("buildRunIPXEScript", func() {
	It("renders clean mode and none of a claim's parameters", func() {
		script := buildRunIPXEScript(runScriptParams{
			Mode:               bootModeClean,
			InspectionImageURL: "https://img.example/inspector",
			APIBase:            "https://beskar7.example:8082",
			Namespace:          "ns",
			HostName:           "host",
			Token:              "tok",
			CABase64:           "Q0E=",
			Bootif:             "01-52-54-00-12-34-56",
		})
		Expect(script).To(Equal("#!ipxe\n" +
			"kernel https://img.example/inspector/vmlinuz beskar7.api=https://beskar7.example:8082 beskar7.namespace=ns beskar7.host=host beskar7.token=tok beskar7.mode=clean beskar7.ca=Q0E= BOOTIF=01-52-54-00-12-34-56 loglevel=5\n" +
			"initrd https://img.example/inspector/initrd.img\n" +
			"boot\n"))
		for _, param := range []string{"beskar7.target", "beskar7.disk", "beskar7.provider-id", "console="} {
			Expect(script).NotTo(ContainSubstring(param))
		}
	})

	It("renders loglevel=5 and spec.inspector.console after BOOTIF, in order", func() {
		script := buildRunIPXEScript(runScriptParams{
			Mode:               bootModeClean,
			InspectionImageURL: "https://img.example/inspector",
			APIBase:            "https://beskar7.example:8082",
			Namespace:          "ns",
			HostName:           "host",
			Token:              "tok",
			CABase64:           "Q0E=",
			Bootif:             "01-52-54-00-12-34-56",
			Console:            []string{"tty0", "ttyS0,115200n8"},
		})
		Expect(script).To(ContainSubstring(
			"beskar7.ca=Q0E= BOOTIF=01-52-54-00-12-34-56 loglevel=5 console=tty0 console=ttyS0,115200n8\ninitrd "))
	})
})

func TestReleasedForCleaningAvailable(t *testing.T) {
	// availableHost is an unclaimed Available host with spec.cleaning.mode Metadata and the given pool labels.
	availableHost := func(pools ...string) *infrav1.PhysicalHost {
		host := &infrav1.PhysicalHost{
			ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{}},
			Spec:       infrav1.PhysicalHostSpec{Cleaning: &infrav1.CleaningSpec{Mode: infrav1.CleaningModeMetadata}},
			Status:     infrav1.PhysicalHostStatus{State: infrav1.StateAvailable},
		}
		for _, p := range pools {
			host.Labels[poolLabelKey(p)] = ""
		}
		return host
	}
	// claimMarked carries the HostClaimed marker of a claim whose status write failed.
	claimMarked := func(host *infrav1.PhysicalHost) *infrav1.PhysicalHost {
		setFalse(host, infrav1.HostAvailableCondition, infrav1.HostClaimedReason, "claimed")
		return host
	}
	wiped := func(host *infrav1.PhysicalHost) *infrav1.PhysicalHost {
		setTrue(host, infrav1.HostCleanedCondition, infrav1.HostCleanedReason)
		return host
	}

	tests := []struct {
		name         string
		host         *infrav1.PhysicalHost
		poolsEnabled bool
		want         bool
	}{
		{name: "unwiped pool member, pools on", host: availableHost("shared"), poolsEnabled: true, want: true},
		{name: "unwiped pool member, pools off", host: availableHost("shared"), want: false},
		{name: "wiped pool member, pools on", host: wiped(availableHost("shared")), poolsEnabled: true, want: false},
		{name: "host outside every pool", host: availableHost(), poolsEnabled: true, want: false},
		{name: "claim marker, outside every pool", host: claimMarked(availableHost()), poolsEnabled: true, want: true},
		{name: "claim marker, pools off", host: claimMarked(availableHost("shared")), want: true},
		{name: "claim marker on a wiped pool member", host: claimMarked(wiped(availableHost("shared"))),
			poolsEnabled: true, want: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := releasedForCleaning(tt.host, tt.poolsEnabled); got != tt.want {
				t.Fatalf("releasedForCleaning() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestMayBootCleaning(t *testing.T) {
	// unclaimed is an unclaimed host with spec.cleaning.mode Metadata in state.
	unclaimed := func(state string) *infrav1.PhysicalHost {
		return &infrav1.PhysicalHost{
			ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{poolLabelKey("shared"): ""}},
			Spec:       infrav1.PhysicalHostSpec{Cleaning: &infrav1.CleaningSpec{Mode: infrav1.CleaningModeMetadata}},
			Status:     infrav1.PhysicalHostStatus{State: state},
		}
	}
	booted := func(host *infrav1.PhysicalHost) *infrav1.PhysicalHost {
		now := metav1.Now()
		host.SetCleaningStartedAt(&now)
		return host
	}
	wiped := func(host *infrav1.PhysicalHost) *infrav1.PhysicalHost {
		setTrue(host, infrav1.HostCleanedCondition, infrav1.HostCleanedReason)
		return host
	}
	// held is a host in Error after a failed run, with spec.cleaning.request set to request.
	held := func(request string) *infrav1.PhysicalHost {
		host := unclaimed(infrav1.StateError)
		setFalse(host, infrav1.HostCleanedCondition, infrav1.CleaningFailedReason, "failed")
		host.Spec.Cleaning.Request = request
		host.SetObservedCleaningRequest("first")
		return host
	}
	claimed := func(host *infrav1.PhysicalHost) *infrav1.PhysicalHost {
		host.Spec.ConsumerRef = &corev1.ObjectReference{Name: "m"}
		return host
	}
	disabled := func(host *infrav1.PhysicalHost) *infrav1.PhysicalHost {
		host.Spec.Cleaning.Mode = infrav1.CleaningModeDisabled
		return host
	}
	deleting := func(host *infrav1.PhysicalHost) *infrav1.PhysicalHost {
		now := metav1.Now()
		host.DeletionTimestamp = &now
		return host
	}

	tests := []struct {
		name string
		host *infrav1.PhysicalHost
		want bool
	}{
		{name: "new host", host: unclaimed(infrav1.StateNone), want: true},
		{name: "released Ready host", host: unclaimed(infrav1.StateReady), want: true},
		{name: "Cleaning, not booted", host: unclaimed(infrav1.StateCleaning), want: true},
		{name: "Cleaning, booted", host: booted(unclaimed(infrav1.StateCleaning)), want: false},
		{name: "unwiped pool member", host: unclaimed(infrav1.StateAvailable), want: true},
		{name: "wiped pool member", host: wiped(unclaimed(infrav1.StateAvailable)), want: false},
		{name: "held, retry requested", host: held("second"), want: true},
		{name: "held, request already observed", host: held("first"), want: false},
		{name: "held, request cleared", host: held(""), want: false},
		{name: "claimed", host: claimed(unclaimed(infrav1.StateReady)), want: false},
		{name: "cleaning disabled", host: disabled(unclaimed(infrav1.StateCleaning)), want: false},
		{name: "being deleted", host: deleting(unclaimed(infrav1.StateCleaning)), want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := mayBootCleaning(tt.host, true); got != tt.want {
				t.Fatalf("mayBootCleaning() = %v, want %v", got, tt.want)
			}
		})
	}
}
