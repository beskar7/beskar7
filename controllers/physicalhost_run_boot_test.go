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
	"errors"
	"net/http"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/stmcginnis/gofish/schemas"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/cluster-api/util/conditions"
	"sigs.k8s.io/controller-runtime/pkg/client"

	infrav1 "github.com/beskar7/beskar7/api/v1beta2"
)

// ageBootClock moves the persisted InspectorBooted transition time back by age.
func ageBootClock(key client.ObjectKey, age time.Duration) {
	current := getPhysicalHost(key)
	aged := current.DeepCopy()
	c := conditions.Get(aged, infrav1.InspectorBootedCondition)
	Expect(c).NotTo(BeNil(), "the run has no boot clock")
	c.LastTransitionTime = metav1.NewTime(time.Now().Add(-age))
	conditions.Set(aged, *c)
	Expect(k8sClient.Status().Patch(ctx, aged, client.MergeFrom(current))).To(Succeed())
}

// bootClock returns the persisted InspectorBooted transition time.
func bootClock(key client.ObjectKey) time.Time {
	c := conditions.Get(getPhysicalHost(key), infrav1.InspectorBootedCondition)
	Expect(c).NotTo(BeNil(), "the run has no boot clock")
	return c.LastTransitionTime.Time
}

var _ = Describe("The boot clock of a run", func() {
	unavailable := &schemas.Error{HTTPReturnedStatusCode: http.StatusServiceUnavailable}

	It("keeps the transition time and the message across failed attempts, whatever the error", func() {
		host := &infrav1.PhysicalHost{}
		startBootClock(host)
		started := conditions.Get(host, infrav1.InspectorBootedCondition).LastTransitionTime

		Expect(bootTimedOut(host, unavailable, time.Hour)).To(BeFalse())
		first := *conditions.Get(host, infrav1.InspectorBootedCondition)
		gatewayTimeout := &schemas.Error{HTTPReturnedStatusCode: http.StatusGatewayTimeout}
		Expect(bootTimedOut(host, gatewayTimeout, time.Hour)).To(BeFalse())
		second := *conditions.Get(host, infrav1.InspectorBootedCondition)

		Expect(first.LastTransitionTime).To(Equal(started))
		Expect(second).To(Equal(first))
		Expect(second.Message).To(Equal(bootRefusedMessage))
	})

	It("reports a timeout once the run has been booting longer than the timeout", func() {
		host := &infrav1.PhysicalHost{}
		startBootClock(host)
		c := conditions.Get(host, infrav1.InspectorBootedCondition)
		c.LastTransitionTime = metav1.NewTime(time.Now().Add(-2 * time.Minute))
		conditions.Set(host, *c)

		Expect(bootTimedOut(host, unavailable, time.Minute)).To(BeTrue())
	})

	It("starts the clock at the first failed attempt of a run that has none", func() {
		host := &infrav1.PhysicalHost{}

		Expect(bootTimedOut(host, unavailable, time.Minute)).To(BeFalse())
		Expect(conditions.GetReason(host, infrav1.InspectorBootedCondition)).To(Equal(infrav1.BootPendingReason))
	})

	It("describes a non-transient error the same way on every attempt", func() {
		Expect(describeBootFailure(errors.New("POST https://bmc/1: refused"))).To(Equal("BMC error"))
		Expect(describeBootFailure(&schemas.Error{HTTPReturnedStatusCode: http.StatusBadRequest})).To(Equal("HTTP 400"))
	})

	It("removes a pending clock when the run ends before its boot, and keeps a booted or timed-out one", func() {
		pending := &infrav1.PhysicalHost{}
		startBootClock(pending)
		stopBootClock(pending)
		Expect(conditions.Get(pending, infrav1.InspectorBootedCondition)).To(BeNil())

		booted := &infrav1.PhysicalHost{}
		markInspectorBooted(booted)
		stopBootClock(booted)
		Expect(conditions.IsTrue(booted, infrav1.InspectorBootedCondition)).To(BeTrue())

		timedOut := &infrav1.PhysicalHost{}
		endBootClock(timedOut, unavailable, time.Minute)
		stopBootClock(timedOut)
		Expect(conditions.GetReason(timedOut, infrav1.InspectorBootedCondition)).To(Equal(infrav1.BootTimedOutReason))
	})

	It("removes the condition from a claimed host only", func() {
		claimed := &infrav1.PhysicalHost{}
		markInspectorBooted(claimed)
		claimed.Spec.ConsumerRef = &corev1.ObjectReference{Name: "m"}
		forgetBootOnClaim(claimed)
		Expect(conditions.Get(claimed, infrav1.InspectorBootedCondition)).To(BeNil())

		unclaimed := &infrav1.PhysicalHost{}
		markInspectorBooted(unclaimed)
		forgetBootOnClaim(unclaimed)
		Expect(conditions.IsTrue(unclaimed, infrav1.InspectorBootedCondition)).To(BeTrue())
	})
})
