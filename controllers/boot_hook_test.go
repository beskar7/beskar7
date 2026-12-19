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
	"net/http"
	"net/http/httptest"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/cluster-api/util/conditions"
	"sigs.k8s.io/controller-runtime/pkg/client"

	infrav1 "github.com/beskar7/beskar7/api/v1beta2"
)

const (
	fixtureHookOwner      = "fabric-controller"
	fixtureOtherHookOwner = "dhcp"
)

// setBootHook adds the pre-boot hook of owner to the persisted host.
func setBootHook(key client.ObjectKey, owner string) {
	current := getPhysicalHost(key)
	hooked := current.DeepCopy()
	if hooked.Annotations == nil {
		hooked.Annotations = map[string]string{}
	}
	hooked.Annotations[infrav1.PreBootHookAnnotationPrefix+owner] = ""
	Expect(k8sClient.Patch(ctx, hooked, client.MergeFrom(current))).To(Succeed())
}

// removeBootHook removes the pre-boot hook of owner from the persisted host.
func removeBootHook(key client.ObjectKey, owner string) {
	current := getPhysicalHost(key)
	unhooked := current.DeepCopy()
	delete(unhooked.Annotations, infrav1.PreBootHookAnnotationPrefix+owner)
	Expect(k8sClient.Patch(ctx, unhooked, client.MergeFrom(current))).To(Succeed())
}

// bootNonce returns the boot nonce the host's Secret holds, or "" when it holds no valid one.
func bootNonce(key client.ObjectKey) string {
	creds := readBootstrapCredentials(getCredentialSecret(key))
	if !creds.nonceValid(time.Now()) {
		return ""
	}

	return creds.nonce
}

// expectBootRefuses checks that the real /boot handler answers nonce for the host with the opaque 404.
func expectBootRefuses(key client.ObjectKey, nonce string) {
	Expect(nonce).NotTo(BeEmpty(), "a nonce to ask /boot with")
	server := httptest.NewServer(buildBootMux(bootTestConfig()))
	defer server.Close()

	resp := doBoot(server.URL, key.Namespace, key.Name, nonce)
	defer func() {
		_ = resp.Body.Close()
	}()
	Expect(resp.StatusCode).To(Equal(http.StatusNotFound), "/boot served the held host")
}

// hookedHost returns a host in memory that carries the hooks of owners.
func hookedHost(owners ...string) *infrav1.PhysicalHost {
	host := &infrav1.PhysicalHost{ObjectMeta: metav1.ObjectMeta{Annotations: map[string]string{}}}
	for _, owner := range owners {
		host.Annotations[infrav1.PreBootHookAnnotationPrefix+owner] = ""
	}
	return host
}

var _ = Describe("Pre-boot hooks", func() {
	It("lists every hook owner, sorted, in the condition message", func() {
		host := &infrav1.PhysicalHost{}
		startBootHold(host, cleaningBootHold, []string{fixtureOtherHookOwner, fixtureHookOwner})

		since := conditions.Get(host, infrav1.InspectorBootedCondition).LastTransitionTime.UTC().Format(time.RFC3339)
		want := "Boot held by dhcp, fabric-controller since " + since
		Expect(conditions.GetMessage(host, infrav1.HostCleanedCondition)).To(Equal(want))
		Expect(conditions.GetReason(host, infrav1.HostCleanedCondition)).To(Equal(infrav1.WaitingForBootHookReason))
		Expect(conditions.GetReason(host, infrav1.InspectorBootedCondition)).To(Equal(infrav1.WaitingForBootHookReason))
		Expect(conditions.IsFalse(host, infrav1.InspectorBootedCondition)).To(BeTrue())
	})

	It("starts the hold on a fresh time when it holds a pending boot clock", func() {
		host := &infrav1.PhysicalHost{}
		startBootClock(host)
		c := conditions.Get(host, infrav1.InspectorBootedCondition)
		c.LastTransitionTime = metav1.NewTime(time.Now().Add(-time.Hour))
		conditions.Set(host, *c)

		startBootHold(host, cleaningBootHold, []string{fixtureHookOwner})

		held := conditions.Get(host, infrav1.InspectorBootedCondition)
		Expect(held.Reason).To(Equal(infrav1.WaitingForBootHookReason))
		Expect(held.LastTransitionTime.Time).To(BeTemporally("~", time.Now(), time.Minute))
	})

	It("keeps the start of the hold when the owners change", func() {
		host := &infrav1.PhysicalHost{}
		startBootHold(host, cleaningBootHold, []string{fixtureHookOwner})
		c := conditions.Get(host, infrav1.InspectorBootedCondition)
		c.LastTransitionTime = metav1.NewTime(time.Now().Add(-time.Hour))
		conditions.Set(host, *c)

		startBootHold(host, cleaningBootHold, []string{fixtureOtherHookOwner})

		held := conditions.Get(host, infrav1.InspectorBootedCondition)
		Expect(held.LastTransitionTime).To(Equal(c.LastTransitionTime))
	})

	It("starts a fresh boot clock when the hold ends", func() {
		host := &infrav1.PhysicalHost{}
		startBootHold(host, cleaningBootHold, []string{fixtureHookOwner})
		c := conditions.Get(host, infrav1.InspectorBootedCondition)
		c.LastTransitionTime = metav1.NewTime(time.Now().Add(-time.Hour))
		conditions.Set(host, *c)

		endBootHold(host, cleaningBootHold)

		Expect(bootPending(host)).NotTo(BeNil())
		Expect(bootPending(host).LastTransitionTime.Time).To(BeTemporally("~", time.Now(), time.Minute))
		Expect(conditions.GetReason(host, infrav1.HostCleanedCondition)).To(Equal(infrav1.CleaningPendingReason))
	})

	It("removes a held boot clock when the run ends before its boot", func() {
		host := &infrav1.PhysicalHost{}
		startBootHold(host, cleaningBootHold, []string{fixtureHookOwner})
		stopBootClock(host)
		Expect(conditions.Get(host, infrav1.InspectorBootedCondition)).To(BeNil())
	})

	It("counts a held onboarding run against the concurrency cap", func() {
		host := hookedHost(fixtureHookOwner)
		host.Status.State = infrav1.StateOnboarding
		Expect(holdsOnboardingSlot(host)).To(BeTrue(), "it boots as soon as the hook goes")
	})

	It("keeps counting a booted onboarding run that gets a hook against the cap", func() {
		host := hookedHost(fixtureHookOwner)
		host.Status.State = infrav1.StateOnboarding
		started := metav1.Now()
		host.EnsureInspectionStatus().StartedAt = &started
		Expect(holdsOnboardingSlot(host)).To(BeTrue())
	})

	It("claims a free host without hooks before a held one", func() {
		held := hookedHost(fixtureHookOwner)
		held.Name = "held"
		free := hookedHost()
		free.Name = "free"

		ordered := heldHostsLast([]infrav1.PhysicalHost{*held, *free})

		Expect([]string{ordered[0].Name, ordered[1].Name}).To(Equal([]string{"free", "held"}))
	})

	It("claims a held host when no other host is free", func() {
		held := hookedHost(fixtureHookOwner)
		held.Name = "held"
		Expect(heldHostsLast([]infrav1.PhysicalHost{*held})).To(HaveLen(1))
	})

	It("sees a hook the cache has not seen yet", func() {
		ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{GenerateName: "boot-hook-"}}
		Expect(k8sClient.Create(ctx, ns)).To(Succeed())
		DeferCleanup(func() { Expect(k8sClient.Delete(ctx, ns)).To(Succeed()) })
		host := onboardingHostSpec(ns.Name, "live-hook", "")
		host.Spec.Inspection = nil
		Expect(k8sClient.Create(ctx, host)).To(Succeed())
		cached := host.DeepCopy()

		setBootHook(client.ObjectKeyFromObject(host), fixtureHookOwner)

		owners, err := bootHoldOwners(ctx, k8sClient, cached)
		Expect(err).NotTo(HaveOccurred())
		Expect(owners).To(Equal([]string{fixtureHookOwner}))
	})
})
