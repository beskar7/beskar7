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
	"testing"
	"time"

	"github.com/go-logr/logr"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/cluster-api/util/conditions"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	infrav1 "github.com/beskar7/beskar7/api/v1beta2"
)

func newBootHoldUnitReconciler(t *testing.T, host *infrav1.PhysicalHost) (*PhysicalHostReconciler, client.Client) {
	t.Helper()
	scheme := runtime.NewScheme()
	if err := infrav1.AddToScheme(scheme); err != nil {
		t.Fatalf("add infrav1 scheme: %v", err)
	}
	c := fake.NewClientBuilder().
		WithScheme(scheme).
		WithStatusSubresource(&infrav1.PhysicalHost{}).
		WithObjects(host).
		Build()
	return &PhysicalHostReconciler{Client: c, Scheme: scheme}, c
}

func TestBootHoldWaitClearsOnboardingHoldAfterBMCOutage(t *testing.T) {
	host := &infrav1.PhysicalHost{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "host-outage-onboarding",
			Namespace: "default",
		},
	}
	// Hold started before BMC outage, then outage removed InspectorBooted while
	// HardwareInventoried and status.inspection.message retained the hold message.
	startBootHold(host, onboardingBootHold, []string{fixtureHookOwner})
	host.EnsureInspectionStatus().Message = conditions.GetMessage(host, infrav1.HardwareInventoriedCondition)
	stopBootClock(host)

	r, c := newBootHoldUnitReconciler(t, host)
	wait, err := r.bootHoldWait(context.Background(), hostRunPass{Host: host, Logger: logr.Discard()}, onboardingBootHold)
	if err != nil {
		t.Fatalf("bootHoldWait returned error: %v", err)
	}
	if wait != requeueShortly {
		t.Fatalf("expected requeueShortly (%v), got %v", requeueShortly, wait)
	}

	var saved infrav1.PhysicalHost
	if err := c.Get(context.Background(), client.ObjectKeyFromObject(host), &saved); err != nil {
		t.Fatalf("get saved host: %v", err)
	}
	if got := conditions.GetReason(&saved, infrav1.HardwareInventoriedCondition); got != infrav1.OnboardingInProgressReason {
		t.Fatalf("expected HardwareInventoried reason %q, got %q", infrav1.OnboardingInProgressReason, got)
	}
	if got := conditions.GetMessage(&saved, infrav1.HardwareInventoriedCondition); got != onboardingPendingMessage {
		t.Fatalf("expected HardwareInventoried message %q, got %q", onboardingPendingMessage, got)
	}
	if got := saved.EnsureInspectionStatus().Message; got != onboardingPendingMessage {
		t.Fatalf("expected status.inspection.message %q, got %q", onboardingPendingMessage, got)
	}
	if bootPending(&saved) == nil {
		t.Fatal("expected InspectorBooted boot clock to be started when hold ends")
	}
}

func TestBootHoldWaitClearsCleaningHoldAfterBMCOutage(t *testing.T) {
	host := &infrav1.PhysicalHost{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "host-outage-cleaning",
			Namespace: "default",
		},
	}
	startBootHold(host, cleaningBootHold, []string{fixtureHookOwner})
	stopBootClock(host)

	r, c := newBootHoldUnitReconciler(t, host)
	wait, err := r.bootHoldWait(context.Background(), hostRunPass{Host: host, Logger: logr.Discard()}, cleaningBootHold)
	if err != nil {
		t.Fatalf("bootHoldWait returned error: %v", err)
	}
	if wait != requeueShortly {
		t.Fatalf("expected requeueShortly (%v), got %v", requeueShortly, wait)
	}

	var saved infrav1.PhysicalHost
	if err := c.Get(context.Background(), client.ObjectKeyFromObject(host), &saved); err != nil {
		t.Fatalf("get saved host: %v", err)
	}
	if got := conditions.GetReason(&saved, infrav1.HostCleanedCondition); got != infrav1.CleaningPendingReason {
		t.Fatalf("expected HostCleaned reason %q, got %q", infrav1.CleaningPendingReason, got)
	}
	if got := conditions.GetMessage(&saved, infrav1.HostCleanedCondition); got != cleaningPendingMessage {
		t.Fatalf("expected HostCleaned message %q, got %q", cleaningPendingMessage, got)
	}
}

func TestBootHoldWaitRestartsHoldWithFreshTimeWhenKeyRemainsAfterBMCOutage(t *testing.T) {
	host := &infrav1.PhysicalHost{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "host-outage-still-held",
			Namespace: "default",
			Annotations: map[string]string{
				infrav1.PreBootHookAnnotationPrefix + fixtureHookOwner: "",
			},
		},
	}
	startBootHold(host, onboardingBootHold, []string{fixtureHookOwner})
	// Simulate an older hold before outage removed InspectorBooted.
	oldTime := metav1.NewTime(time.Now().Add(-2 * time.Hour))
	cond := conditions.Get(host, infrav1.HardwareInventoriedCondition)
	cond.LastTransitionTime = oldTime
	conditions.Set(host, *cond)
	stopBootClock(host)

	holdNoRetire := onboardingBootHold
	holdNoRetire.RetireCredentials = nil

	r, c := newBootHoldUnitReconciler(t, host)
	wait, err := r.bootHoldWait(context.Background(), hostRunPass{Host: host, Logger: logr.Discard()}, holdNoRetire)
	if err != nil {
		t.Fatalf("bootHoldWait returned error: %v", err)
	}
	if wait != bootHookRequeue {
		t.Fatalf("expected bootHookRequeue (%v), got %v", bootHookRequeue, wait)
	}

	var saved infrav1.PhysicalHost
	if err := c.Get(context.Background(), client.ObjectKeyFromObject(host), &saved); err != nil {
		t.Fatalf("get saved host: %v", err)
	}
	booted := conditions.Get(&saved, infrav1.InspectorBootedCondition)
	if booted == nil || booted.Reason != infrav1.WaitingForBootHookReason {
		t.Fatalf("expected InspectorBooted to be restarted with WaitingForBootHook, got %+v", booted)
	}
	if time.Since(booted.LastTransitionTime.Time) > time.Minute {
		t.Fatalf("expected fresh hold timestamp, got %v", booted.LastTransitionTime.Time)
	}
}
