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
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/tools/events"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	infrav1 "github.com/beskar7/beskar7/api/v1beta2"
	internalredfish "github.com/beskar7/beskar7/internal/redfish"
)

// namespaceListClient lists PhysicalHosts in one namespace, or returns a fixed list that plays a cache behind writes.
type namespaceListClient struct {
	client.Client
	namespace string
	stale     *infrav1.PhysicalHostList
}

func (c *namespaceListClient) List(ctx context.Context, list client.ObjectList, opts ...client.ListOption) error {
	if hosts, ok := list.(*infrav1.PhysicalHostList); ok && c.stale != nil {
		c.stale.DeepCopyInto(hosts)
		return nil
	}
	return c.Client.List(ctx, list, append(opts, client.InNamespace(c.namespace))...)
}

// policyHostSpec returns an unclaimed host with spec.inspection set to policy and no request.
func policyHostSpec(namespace, name string, policy infrav1.OnboardingPolicy) *infrav1.PhysicalHost {
	host := onboardingHostSpec(namespace, name, "")
	host.Spec.Inspection.Policy = policy
	return host
}

var _ = Describe("Onboarding policy and the onboarding cap (spec.inspection.policy)", func() {
	var (
		ns      *corev1.Namespace
		bmc     *internalredfish.MockClient
		listing *namespaceListClient
	)

	BeforeEach(func() {
		ns = &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{GenerateName: "onboarding-policy-"}}
		Expect(k8sClient.Create(ctx, ns)).To(Succeed())
		Expect(k8sClient.Create(ctx, bmcCredentialsSecret(ns.Name))).To(Succeed())
		bmc = internalredfish.NewMockClient()
		listing = &namespaceListClient{Client: k8sClient, namespace: ns.Name}
	})

	AfterEach(func() {
		Expect(k8sClient.Delete(ctx, ns)).To(Succeed())
	})

	newReconciler := func(maxRuns int) *PhysicalHostReconciler {
		return &PhysicalHostReconciler{
			Client:               listing,
			Scheme:               k8sClient.Scheme(),
			Log:                  ctrl.Log.WithName("onboarding-policy"),
			Recorder:             events.NewFakeRecorder(100),
			RedfishClientFactory: fixedBMC(bmc),
			CleaningTimeout:      time.Minute,
			OnboardingTimeout:    time.Minute,

			MaxConcurrentHostInspections: maxRuns,
		}
	}

	reconcile := func(r *PhysicalHostReconciler, key client.ObjectKey) {
		_, err := r.Reconcile(ctx, ctrl.Request{NamespacedName: key})
		Expect(err).NotTo(HaveOccurred())
	}

	reconcileTimes := func(r *PhysicalHostReconciler, key client.ObjectKey, times int) *infrav1.PhysicalHost {
		for range times {
			reconcile(r, key)
		}
		return getPhysicalHost(key)
	}

	reconcileUntil := func(r *PhysicalHostReconciler, key client.ObjectKey, state string) *infrav1.PhysicalHost {
		for range 8 {
			reconcile(r, key)
			if host := getPhysicalHost(key); host.Status.State == state {
				return host
			}
		}
		Fail("the PhysicalHost did not reach " + state + " within 8 reconciles")
		return nil
	}

	createHost := func(host *infrav1.PhysicalHost) client.ObjectKey {
		Expect(k8sClient.Create(ctx, host)).To(Succeed())
		return client.ObjectKeyFromObject(host)
	}

	It("starts a run for an OnRegistration host once it is Available", func() {
		r := newReconciler(0)
		key := createHost(policyHostSpec(ns.Name, "on-registration", infrav1.OnboardingPolicyOnRegistration))

		host := reconcileUntil(r, key, infrav1.StateOnboarding)
		Expect(host.InspectionRunID()).NotTo(BeEmpty())
		Expect(host.OnboardingPhase()).To(Equal(infrav1.InspectionPhasePending))
		Expect(host.ObservedInspectionRequest()).To(BeEmpty())
	})

	It("does not start a run for an OnDemand host without a request", func() {
		r := newReconciler(0)
		key := createHost(policyHostSpec(ns.Name, "on-demand", infrav1.OnboardingPolicyOnDemand))

		host := reconcileTimes(r, key, 4)
		Expect(host.Status.State).To(Equal(infrav1.StateAvailable))
		Expect(host.InspectionRunID()).To(BeEmpty())
		Expect(bmc.SetBootSourcePXECalled).To(BeFalse())
	})

	It("does not start a second run after a run timed out", func() {
		r := newReconciler(0)
		r.OnboardingTimeout = time.Millisecond
		key := createHost(policyHostSpec(ns.Name, "timed-out", infrav1.OnboardingPolicyOnRegistration))
		runID := reconcileUntil(r, key, infrav1.StateOnboarding).InspectionRunID()
		host := reconcileUntil(r, key, infrav1.StateAvailable)
		Expect(host.OnboardingPhase()).To(Equal(infrav1.InspectionPhaseTimeout))

		host = reconcileTimes(r, key, 4)
		Expect(host.Status.State).To(Equal(infrav1.StateAvailable))
		Expect(host.InspectionRunID()).To(Equal(runID))
		Expect(host.OnboardingPhase()).To(Equal(infrav1.InspectionPhaseTimeout))
	})

	It("holds new runs at the cap and starts them when a slot frees", func() {
		r := newReconciler(2)
		first := createHost(policyHostSpec(ns.Name, "cap-first", infrav1.OnboardingPolicyOnRegistration))
		second := createHost(policyHostSpec(ns.Name, "cap-second", infrav1.OnboardingPolicyOnRegistration))
		waiting := createHost(onboardingHostSpec(ns.Name, "cap-waiting", "1"))
		reconcileUntil(r, first, infrav1.StateOnboarding)
		reconcileUntil(r, second, infrav1.StateOnboarding)

		host := reconcileTimes(r, waiting, 3)
		Expect(host.Status.State).To(Equal(infrav1.StateAvailable))
		Expect(host.InspectionRunID()).To(BeEmpty())
		Expect(host.ObservedInspectionRequest()).To(BeEmpty(), "a request held at the cap is not used up")
		Expect(host.Status.Inspection.Message).To(Equal("Waiting for a free onboarding slot (2/2 running)"))

		r.OnboardingTimeout = time.Millisecond
		reconcileUntil(r, first, infrav1.StateAvailable)

		host = reconcileUntil(r, waiting, infrav1.StateOnboarding)
		Expect(host.ObservedInspectionRequest()).To(Equal("1"))
	})

	It("holds the cap when the cache has not seen the runs it just started", func() {
		r := newReconciler(1)
		first := createHost(policyHostSpec(ns.Name, "lag-first", infrav1.OnboardingPolicyOnDemand))
		second := createHost(policyHostSpec(ns.Name, "lag-second", infrav1.OnboardingPolicyOnDemand))
		reconcileUntil(r, first, infrav1.StateAvailable)
		reconcileUntil(r, second, infrav1.StateAvailable)

		By("freezing the listed hosts while both are still Available")
		listing.stale = &infrav1.PhysicalHostList{}
		Expect(k8sClient.List(ctx, listing.stale, client.InNamespace(ns.Name))).To(Succeed())
		for _, key := range []client.ObjectKey{first, second} {
			editHostSpec(key, func(h *infrav1.PhysicalHost) {
				h.Spec.Inspection.Policy = infrav1.OnboardingPolicyOnRegistration
			})
		}

		Expect(reconcileTimes(r, first, 1).Status.State).To(Equal(infrav1.StateOnboarding))
		host := reconcileTimes(r, second, 2)
		Expect(host.Status.State).To(Equal(infrav1.StateAvailable))
		Expect(host.Status.Inspection.Message).To(Equal("Waiting for a free onboarding slot (1/1 running)"))
	})
})
