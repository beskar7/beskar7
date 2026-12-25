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
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/stmcginnis/gofish/schemas"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/tools/events"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/cluster-api/util/conditions"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	infrav1 "github.com/beskar7/beskar7/api/v1beta2"
	"github.com/beskar7/beskar7/internal/auth"
	internalredfish "github.com/beskar7/beskar7/internal/redfish"
)

const (
	contractV51 = "v5.1"
	contractV52 = "v5.2"

	firstBootHookOwner = "network-switch"
	firstBootMachine   = "first-boot-machine"
)

func TestReportContractAtLeast(t *testing.T) {
	cases := map[string]bool{
		"v5.2":     true,
		"v5.2.1":   true,
		"v5.10":    true,
		"v6":       true,
		contractV5: false,
		"v5.1":     false,
		"v5.1.9":   false,
		"v4.9":     false,
		"":         false,
		"five":     false,
		"v5.2-rc1": false,
	}
	for in, want := range cases {
		t.Run(in, func(t *testing.T) {
			report := &infrav1.InspectionReport{ContractVersion: in}
			NewWithT(t).Expect(reportContractAtLeast(report, powerOffHandoffMinContract)).To(Equal(want))
		})
	}
}

func TestReportHandsOffFirstBoot(t *testing.T) {
	cases := map[string]struct {
		report *infrav1.InspectionReport
		want   bool
	}{
		"no report":                  {},
		"report without the version": {report: &infrav1.InspectionReport{}},
		"v5.1":                       {report: &infrav1.InspectionReport{ContractVersion: contractV51}},
		"v5.2":                       {report: &infrav1.InspectionReport{ContractVersion: contractV52}, want: true},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			NewWithT(t).Expect(reportHandsOffFirstBoot(tc.report)).To(Equal(tc.want))
		})
	}
}

// firstBootBMC is a mock BMC that can be taken down between passes.
type firstBootBMC struct {
	mock *internalredfish.MockClient
	down atomic.Bool
}

func (b *firstBootBMC) factory() internalredfish.RedfishClientFactory {
	return func(_ context.Context, address, _, _ string, _ bool, _ []byte) (internalredfish.Client, error) {
		if b.down.Load() {
			return nil, refusedConnectionTo(address, "/redfish/v1/")
		}
		return b.mock, nil
	}
}

var _ = Describe("The first boot of the installed OS", func() {
	var (
		ns             *corev1.Namespace
		bmc            *firstBootBMC
		hostReconciler *PhysicalHostReconciler
	)

	BeforeEach(func() {
		ns = &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{GenerateName: "first-boot-"}}
		Expect(k8sClient.Create(ctx, ns)).To(Succeed())
		Expect(k8sClient.Create(ctx, bmcCredentialsSecret(ns.Name))).To(Succeed())
		bmc = &firstBootBMC{mock: internalredfish.NewMockClient()}
		bmc.mock.PowerState = schemas.OnPowerState
		hostReconciler = &PhysicalHostReconciler{
			Client:               k8sClient,
			Scheme:               k8sClient.Scheme(),
			Log:                  ctrl.Log.WithName("first-boot-host"),
			Recorder:             events.NewFakeRecorder(100),
			RedfishClientFactory: bmc.factory(),
		}
	})

	AfterEach(func() {
		Expect(k8sClient.Delete(ctx, ns)).To(Succeed())
	})

	// reportedHost is a Deploying host whose inspector declared contractVersion and has posted /provisioned.
	reportedHost := func(name, contractVersion string) client.ObjectKey {
		key := provisioningHost(ns.Name, name, firstBootMachine, infrav1.StateDeploying,
			map[string]string{ProvisionedRequestAnnotation: "provisioned"})
		host := getPhysicalHost(key)
		host.Status.InspectionReport = &infrav1.InspectionReport{
			Timestamp:       metav1.Now(),
			ContractVersion: contractVersion,
		}
		Expect(k8sClient.Status().Update(ctx, host)).To(Succeed())

		return key
	}

	reconcileHost := func(key client.ObjectKey) (ctrl.Result, error) {
		return hostReconciler.Reconcile(ctx, ctrl.Request{NamespacedName: key})
	}

	reconcileOK := func(key client.ObjectKey) (ctrl.Result, *infrav1.PhysicalHost) {
		result, err := reconcileHost(key)
		Expect(err).NotTo(HaveOccurred())

		return result, getPhysicalHost(key)
	}

	// backdateFirstBoot moves the start of the wait back by age and sets its reason.
	backdateFirstBoot := func(key client.ObjectKey, reason string, age time.Duration) {
		host := getPhysicalHost(key)
		cond := conditions.Get(host, infrav1.InstalledOSBootedCondition)
		Expect(cond).NotTo(BeNil())
		cond.Reason = reason
		cond.LastTransitionTime = metav1.NewTime(time.Now().Add(-age))
		conditions.Set(host, *cond)
		Expect(k8sClient.Status().Update(ctx, host)).To(Succeed())
	}

	expectWaiting := func(host *infrav1.PhysicalHost, reason string) {
		Expect(host.Status.State).To(Equal(infrav1.StateDeploying))
		Expect(conditions.IsFalse(host, infrav1.InstalledOSBootedCondition)).To(BeTrue())
		Expect(conditions.GetReason(host, infrav1.InstalledOSBootedCondition)).To(Equal(reason))
	}

	expectBooted := func(host *infrav1.PhysicalHost) {
		Expect(host.Status.State).To(Equal(infrav1.StateReady))
		Expect(host.Status.Ready).To(BeTrue())
		Expect(conditions.IsTrue(host, infrav1.InstalledOSBootedCondition)).To(BeTrue())
		Expect(bmc.mock.ClearBootSourceOverrideCalled).To(BeTrue())
		Expect(bmc.mock.PowerState).To(Equal(schemas.OnPowerState))
	}

	It("moves a host whose inspector reports a contract below v5.2 to Ready on the report", func() {
		key := reportedHost("old-inspector", contractV51)

		_, host := reconcileOK(key)
		Expect(host.Status.State).To(Equal(infrav1.StateReady))
		Expect(conditions.Get(host, infrav1.InstalledOSBootedCondition)).To(BeNil())
		Expect(bmc.mock.SetPowerStateCalled).To(BeFalse())
	})

	It("keeps the host Deploying and waits for power off after the provisioned report", func() {
		key := reportedHost("waits-for-off", contractV52)

		result, host := reconcileOK(key)
		expectWaiting(host, infrav1.WaitingForPowerOffReason)
		Expect(host.Annotations).To(HaveKey(ProvisionedRequestAnnotation))
		Expect(result.RequeueAfter).To(BeNumerically(">", 0))
		Expect(result.RequeueAfter).To(BeNumerically("<=", firstBootPowerOffPoll))
		Expect(bmc.mock.ForcePowerOffCalled).To(BeFalse())
		Expect(bmc.mock.SetPowerStateCalled).To(BeFalse())

		bmc.mock.PowerState = schemas.OffPowerState
		_, host = reconcileOK(key)
		expectWaiting(host, infrav1.BootingInstalledOSReason)
		Expect(bmc.mock.PowerState).To(Equal(schemas.OnPowerState))

		_, host = reconcileOK(key)
		expectBooted(host)

		_, host = reconcileOK(key)
		Expect(host.Annotations).NotTo(HaveKey(ProvisionedRequestAnnotation))
	})

	It("forces the host off when it is still on 5 minutes after the report", func() {
		key := reportedHost("forced-off", contractV52)
		reconcileOK(key)
		backdateFirstBoot(key, infrav1.WaitingForPowerOffReason, firstBootPowerOffWait+time.Minute)

		_, host := reconcileOK(key)
		Expect(bmc.mock.ForcePowerOffCalled).To(BeTrue())
		expectWaiting(host, infrav1.WaitingForPowerOffReason)

		reconcileOK(key)
		_, host = reconcileOK(key)
		expectBooted(host)
	})

	It("holds the first boot while a pre-boot hook is present", func() {
		key := reportedHost("held", contractV52)
		setBootHook(key, firstBootHookOwner)
		bmc.mock.PowerState = schemas.OffPowerState
		reconcileOK(key)

		result, host := reconcileOK(key)
		expectWaiting(host, infrav1.WaitingForBootHookReason)
		Expect(conditions.GetMessage(host, infrav1.InstalledOSBootedCondition)).To(ContainSubstring(firstBootHookOwner))
		Expect(result.RequeueAfter).To(Equal(bootHookRequeue))
		Expect(bmc.mock.SetPowerStateCalled).To(BeFalse())
		Expect(bmc.mock.ClearBootSourceOverrideCalled).To(BeFalse())
	})

	It("clears the boot override and powers the host on once the hook is removed", func() {
		key := reportedHost("hook-removed", contractV52)
		setBootHook(key, firstBootHookOwner)
		bmc.mock.PowerState = schemas.OffPowerState
		reconcileOK(key)
		reconcileOK(key)

		removeBootHook(key, firstBootHookOwner)
		reconcileOK(key)
		_, host := reconcileOK(key)
		expectBooted(host)
	})

	It("moves the host to Ready only after the power-on", func() {
		key := reportedHost("power-on-fails", contractV52)
		bmc.mock.PowerState = schemas.OffPowerState
		bmc.mock.ShouldFail["SetPowerState"] = errors.New("BMC refused the power-on")
		reconcileOK(key)

		_, err := reconcileHost(key)
		Expect(err).To(HaveOccurred())
		expectWaiting(getPhysicalHost(key), infrav1.BootingInstalledOSReason)

		delete(bmc.mock.ShouldFail, "SetPowerState")
		_, host := reconcileOK(key)
		expectBooted(host)
	})

	It("does not force off a host it already powered on after a restart", func() {
		key := reportedHost("restarted", contractV52)
		reconcileOK(key)
		backdateFirstBoot(key, infrav1.BootingInstalledOSReason, firstBootPowerOffWait+time.Minute)

		_, host := reconcileOK(key)
		Expect(bmc.mock.ForcePowerOffCalled).To(BeFalse())
		Expect(host.Status.State).To(Equal(infrav1.StateReady))
	})

	It("does not touch the BMC in the pass that applies the report", func() {
		key := reportedHost("applying-pass", contractV52)
		bmc.mock.PowerState = schemas.OffPowerState

		result, host := reconcileOK(key)
		expectWaiting(host, infrav1.WaitingForPowerOffReason)
		Expect(result.RequeueAfter).To(Equal(requeueShortly))
		Expect(bmc.mock.ClearBootSourceOverrideCalled).To(BeFalse())
		Expect(bmc.mock.SetPowerStateCalled).To(BeFalse())
	})

	It("does not power on a released host read from a cache that has not seen the release", func() {
		key := reportedHost("stale-release", contractV52)
		bmc.mock.PowerState = schemas.OffPowerState
		view := &staleHostView{namespace: ns.Name}
		view.catchUp()
		releasePhysicalHost(key)

		lagging := &PhysicalHostReconciler{
			Client:               view.client(),
			APIReader:            k8sClient,
			Scheme:               k8sClient.Scheme(),
			Log:                  ctrl.Log.WithName("first-boot-lagging"),
			Recorder:             events.NewFakeRecorder(100),
			RedfishClientFactory: bmc.factory(),
		}
		// The pass may fail to write status from its stale copy; it must not reach the BMC either way.
		_, _ = lagging.Reconcile(ctx, ctrl.Request{NamespacedName: key})
		Expect(bmc.mock.ClearBootSourceOverrideCalled).To(BeFalse())
		Expect(bmc.mock.SetPowerStateCalled).To(BeFalse())
	})

	It("powers the host on, with a warning, when the BMC refuses to clear the boot override", func() {
		recorder := events.NewFakeRecorder(100)
		hostReconciler.Recorder = recorder
		key := reportedHost("override-refused", contractV52)
		bmc.mock.PowerState = schemas.OffPowerState
		bmc.mock.ShouldFail["ClearBootSourceOverride"] = fmt.Errorf("%w: %w", internalredfish.ErrBootOverrideClearRefused,
			&schemas.Error{HTTPReturnedStatusCode: http.StatusInternalServerError})
		reconcileOK(key)

		_, host := reconcileOK(key)
		expectWaiting(host, infrav1.BootingInstalledOSReason)
		Expect(bmc.mock.PowerState).To(Equal(schemas.OnPowerState))
		Expect(recorder.Events).To(Receive(ContainSubstring(eventBootOverrideNotCleared)))

		_, host = reconcileOK(key)
		expectBooted(host)
		Expect(bmc.mock.ForcePowerOffCalled).To(BeFalse())
	})

	noAnswer := refusedConnectionTo("https://bmc.example.com", "/redfish/v1/Systems/1")

	// clearFails leaves a host that was seen off with an override clear that failed without a refusal.
	clearFails := func(key client.ObjectKey, cause error) {
		bmc.mock.ShouldFail["ClearBootSourceOverride"] = cause
		_, err := reconcileHost(key)
		Expect(err).To(HaveOccurred())
		host := getPhysicalHost(key)
		expectWaiting(host, infrav1.ClearingBootOverrideReason)
		Expect(conditions.GetMessage(host, infrav1.InstalledOSBootedCondition)).To(Equal(clearingBootOverrideMessage))
		Expect(bmc.mock.SetPowerStateCalled).To(BeFalse())
	}

	DescribeTable("retries the clear, without the power-on, when it fails without a refusal",
		func(name string, cause error) {
			key := reportedHost(name, contractV52)
			bmc.mock.PowerState = schemas.OffPowerState
			reconcileOK(key)
			clearFails(key, cause)
			clearFails(key, cause)

			delete(bmc.mock.ShouldFail, "ClearBootSourceOverride")
			reconcileOK(key)
			_, host := reconcileOK(key)
			expectBooted(host)
		},
		Entry("rejected credentials", "clear-401", &schemas.Error{HTTPReturnedStatusCode: http.StatusUnauthorized}),
		Entry("too many requests", "clear-429", &schemas.Error{HTTPReturnedStatusCode: http.StatusTooManyRequests}),
		Entry("a failed system lookup", "clear-lookup", errors.New("failed to get system to clear boot source override")),
	)

	It("retries the clear, and shows no hold, when it fails after the hold", func() {
		key := reportedHost("clear-fails-after-hold", contractV52)
		setBootHook(key, firstBootHookOwner)
		bmc.mock.PowerState = schemas.OffPowerState
		reconcileOK(key)
		reconcileOK(key)
		expectWaiting(getPhysicalHost(key), infrav1.WaitingForBootHookReason)

		removeBootHook(key, firstBootHookOwner)
		clearFails(key, noAnswer)

		delete(bmc.mock.ShouldFail, "ClearBootSourceOverride")
		reconcileOK(key)
		_, host := reconcileOK(key)
		expectBooted(host)
	})

	It("does not force off a host that is on again after it was seen off", func() {
		key := reportedHost("powered-on-by-hand", contractV52)
		bmc.mock.PowerState = schemas.OffPowerState
		reconcileOK(key)
		clearFails(key, noAnswer)

		delete(bmc.mock.ShouldFail, "ClearBootSourceOverride")
		bmc.mock.PowerState = schemas.OnPowerState
		backdateFirstBoot(key, infrav1.ClearingBootOverrideReason, firstBootPowerOffWait+time.Minute)
		reconcileOK(key)
		_, host := reconcileOK(key)
		expectBooted(host)
		Expect(bmc.mock.ForcePowerOffCalled).To(BeFalse())
	})

	It("holds the first boot for a hook that is set while the clear is retried", func() {
		key := reportedHost("hook-during-retry", contractV52)
		bmc.mock.PowerState = schemas.OffPowerState
		reconcileOK(key)
		clearFails(key, noAnswer)

		delete(bmc.mock.ShouldFail, "ClearBootSourceOverride")
		setBootHook(key, firstBootHookOwner)
		_, host := reconcileOK(key)
		expectWaiting(host, infrav1.WaitingForBootHookReason)
		Expect(bmc.mock.SetPowerStateCalled).To(BeFalse())
	})

	It("holds the first boot for a hook that is set between two refused power-ons", func() {
		key := reportedHost("hook-between-power-ons", contractV52)
		bmc.mock.PowerState = schemas.OffPowerState
		bmc.mock.ShouldFail["SetPowerState"] = errors.New("power-on refused")
		reconcileOK(key)
		for range 2 {
			_, err := reconcileHost(key)
			Expect(err).To(HaveOccurred())
			expectWaiting(getPhysicalHost(key), infrav1.BootingInstalledOSReason)
		}

		delete(bmc.mock.ShouldFail, "SetPowerState")
		setBootHook(key, firstBootHookOwner)
		_, host := reconcileOK(key)
		expectWaiting(host, infrav1.WaitingForBootHookReason)
		Expect(bmc.mock.PowerState).To(Equal(schemas.OffPowerState))

		removeBootHook(key, firstBootHookOwner)
		reconcileOK(key)
		_, host = reconcileOK(key)
		expectBooted(host)
		Expect(bmc.mock.ForcePowerOffCalled).To(BeFalse())
	})

	It("moves a host that is already on to Ready although a hook was set after the power-on", func() {
		key := reportedHost("hook-after-power-on", contractV52)
		bmc.mock.PowerState = schemas.OffPowerState
		reconcileOK(key)
		_, host := reconcileOK(key)
		expectWaiting(host, infrav1.BootingInstalledOSReason)

		setBootHook(key, firstBootHookOwner)
		_, host = reconcileOK(key)
		expectBooted(host)
	})

	It("shows a held first boot on the machine as WaitingForBootHook", func() {
		key := reportedHost("held-on-machine", contractV52)
		setBootHook(key, firstBootHookOwner)
		bmc.mock.PowerState = schemas.OffPowerState
		reconcileOK(key)
		_, host := reconcileOK(key)
		expectWaiting(host, infrav1.WaitingForBootHookReason)

		machine := &infrav1.Beskar7Machine{ObjectMeta: metav1.ObjectMeta{Name: firstBootMachine, Namespace: ns.Name}}
		machineReconciler := &Beskar7MachineReconciler{
			Client: k8sClient,
			Scheme: k8sClient.Scheme(),
			Log:    ctrl.Log.WithName("first-boot-held-machine"),
		}
		_, err := machineReconciler.handleDeployingHost(ctx, machineReconciler.Log, machine, host)
		Expect(err).NotTo(HaveOccurred())
		Expect(conditions.GetReason(machine, infrav1.InfrastructureReadyCondition)).
			To(Equal(infrav1.WaitingForBootHookReason))
		Expect(conditions.GetMessage(machine, infrav1.InfrastructureReadyCondition)).To(ContainSubstring(firstBootHookOwner))
	})

	It("does not time out the deployment while the first boot waits", func() {
		key := reportedHost("no-deploy-timeout", contractV52)
		_, host := reconcileOK(key)
		expectWaiting(host, infrav1.WaitingForPowerOffReason)

		machine := &infrav1.Beskar7Machine{ObjectMeta: metav1.ObjectMeta{Name: firstBootMachine, Namespace: ns.Name}}
		machineReconciler := &Beskar7MachineReconciler{
			Client:            k8sClient,
			Scheme:            k8sClient.Scheme(),
			Log:               ctrl.Log.WithName("first-boot-machine"),
			DeploymentTimeout: time.Second,
		}
		result, err := machineReconciler.handleDeployingHost(ctx, machineReconciler.Log, machine, host)
		Expect(err).NotTo(HaveOccurred())
		Expect(isTerminallyFailed(machine)).To(BeFalse())
		Expect(result.RequeueAfter).To(BeNumerically(">", 0))
		Expect(conditions.GetReason(machine, infrav1.InfrastructureReadyCondition)).
			To(Equal(infrav1.PhysicalHostNotReadyReason))
		Expect(conditions.GetMessage(machine, infrav1.InfrastructureReadyCondition)).To(ContainSubstring("first boot"))
		Expect(ptr.Deref(machine.Status.Phase, "")).To(Equal(infrav1.PhaseProvisioning))
	})

	It("keeps the host Deploying when the BMC fails after the report", func() {
		key := reportedHost("bmc-down", contractV52)
		bmc.down.Store(true)
		reconcileOK(key)

		_, host := reconcileOK(key)
		expectWaiting(host, infrav1.WaitingForPowerOffReason)
		Expect(conditions.GetReason(host, infrav1.RedfishConnectionReadyCondition)).To(Equal(infrav1.BMCUnreachableReason))
	})

	It("ignores a provision-failed report once the provisioned report is applied", func() {
		key := reportedHost("late-failure", contractV52)
		reconcileOK(key)
		bindCallbackAnnotation(key, ProvisionFailedRequestAnnotation, provisionFailedReasonPrefix+"late", "")

		_, host := reconcileOK(key)
		expectWaiting(host, infrav1.WaitingForPowerOffReason)
		Expect(host.Status.ErrorMessage).To(BeEmpty())
		Expect(host.Annotations).NotTo(HaveKey(ProvisionFailedRequestAnnotation))
	})

	It("ignores a repeated provisioned report while the first boot waits", func() {
		key := reportedHost("repeated-report", contractV52)
		reconcileOK(key)
		backdateFirstBoot(key, infrav1.WaitingForPowerOffReason, time.Minute)
		started := conditions.Get(getPhysicalHost(key), infrav1.InstalledOSBootedCondition).LastTransitionTime

		reportProvisioned(key)
		_, host := reconcileOK(key)
		expectWaiting(host, infrav1.WaitingForPowerOffReason)
		Expect(conditions.Get(host, infrav1.InstalledOSBootedCondition).LastTransitionTime.Time).
			To(BeTemporally("==", started.Time))
	})

	It("cuts the bearer token when the provisioned report is applied", func() {
		key := reportedHost("token-cut", contractV52)
		before := readBootstrapCredentials(getCredentialSecret(key))
		Expect(before.tokenExpiresAt).To(BeTemporally(">", time.Now().Add(auth.TokenReadyGrace+time.Minute)))

		reconcileOK(key)
		after := readBootstrapCredentials(getCredentialSecret(key))
		Expect(after.token).To(Equal(before.token))
		Expect(after.tokenExpiresAt).To(BeTemporally("~", time.Now().Add(auth.TokenReadyGrace), 30*time.Second))
	})

	It("forgets the first boot when the host is released", func() {
		key := reportedHost("released", contractV52)
		reconcileOK(key)
		releasePhysicalHost(key)

		_, host := reconcileOK(key)
		Expect(conditions.Get(host, infrav1.InstalledOSBootedCondition)).To(BeNil())
	})
})

var _ = Describe("Boot GET handler after the provisioned report", func() {
	var (
		testNs *corev1.Namespace
		server *httptest.Server
	)

	BeforeEach(func() {
		testNs = &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{GenerateName: "boot-after-report-"}}
		Expect(k8sClient.Create(ctx, testNs)).To(Succeed())
		server = httptest.NewServer(buildBootMux(bootTestConfig()))
	})

	AfterEach(func() {
		server.Close()
		Expect(k8sClient.Delete(ctx, testNs)).To(Succeed())
	})

	It("refuses /boot for a host whose provisioned report is applied", func() {
		ph, _, _, nonce := bootTestFixture(testNs.Name)
		ph.Status.State = infrav1.StateDeploying
		setFalse(ph, infrav1.InstalledOSBootedCondition, infrav1.WaitingForPowerOffReason, waitingForPowerOffMessage)
		Expect(k8sClient.Status().Update(ctx, ph)).To(Succeed())

		resp := doBoot(server.URL, testNs.Name, ph.Name, nonce)
		readBody(resp)
		Expect(resp.StatusCode).To(Equal(bootHandlerOpaqueFailureStatus))
	})

	It("refuses /boot for a host with a bound provisioned annotation not yet applied", func() {
		ph, _, _, nonce := bootTestFixture(testNs.Name)
		bindCallbackAnnotation(client.ObjectKeyFromObject(ph), ProvisionedRequestAnnotation, "provisioned", "")

		resp := doBoot(server.URL, testNs.Name, ph.Name, nonce)
		readBody(resp)
		Expect(resp.StatusCode).To(Equal(bootHandlerOpaqueFailureStatus))
	})

	It("still serves /boot when the provisioned annotation is not bound", func() {
		ph, _, _, nonce := bootTestFixture(testNs.Name)
		current := ph.DeepCopy()
		ph.Annotations = map[string]string{ProvisionedRequestAnnotation: "provisioned"}
		Expect(k8sClient.Patch(ctx, ph, client.MergeFrom(current))).To(Succeed())

		resp := doBoot(server.URL, testNs.Name, ph.Name, nonce)
		Expect(readBody(resp)).To(ContainSubstring("beskar7.handoff=power-off beskar7.ca="))
		Expect(resp.StatusCode).To(Equal(http.StatusOK))
	})
})
