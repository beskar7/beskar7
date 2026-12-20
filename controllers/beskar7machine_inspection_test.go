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
	"testing"
	"time"

	infrav1 "github.com/beskar7/beskar7/api/v1beta2"
	internalredfish "github.com/beskar7/beskar7/internal/redfish"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/stmcginnis/gofish/schemas"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/scheme"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/cluster-api/util/conditions"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
)

// A host that is powered off cannot be running the inspector. That state is
// reachable without anything being broken: when a host is re-claimed straight
// after a release, the power-on decision can be made from a reading taken while
// the previous consumer's shutdown is still in flight — the read returns On, the
// power-on is skipped, and the host powers itself off moments later. Measured on
// bare metal (2026-09-14): reads said On at 08:44:46-47, the serial console
// printed "reboot: Power down" at 08:44:49, and the machine then sat through the
// full 10-minute inspection timeout before being failed terminally.
var _ = Describe("Beskar7Machine inspection when the host is powered off", func() {
	const pastTheRecheckDelay = InspectionPowerRecheckDelay + time.Minute

	var (
		testNs *corev1.Namespace
		mockRf *internalredfish.MockClient
		r      *Beskar7MachineReconciler
		host   *infrav1.PhysicalHost
		b7m    *infrav1.Beskar7Machine
	)

	BeforeEach(func() {
		testNs = &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{GenerateName: "insp-power-"}}
		Expect(k8sClient.Create(ctx, testNs)).To(Succeed())

		Expect(k8sClient.Create(ctx, bmcCredentialsSecretNamed(testNs.Name, "bmc-creds"))).To(Succeed())

		mockRf = internalredfish.NewMockClient()
		r = &Beskar7MachineReconciler{
			Client: k8sClient,
			Scheme: k8sClient.Scheme(),
			Log:    ctrl.Log.WithName("insp-power-test"),
			RedfishClientFactory: func(_ context.Context, _, _, _ string, _ bool, _ []byte) (internalredfish.Client, error) {
				return mockRf, nil
			},
		}

		b7m = &infrav1.Beskar7Machine{
			ObjectMeta: metav1.ObjectMeta{Name: "insp-power-machine", Namespace: testNs.Name},
			Spec: infrav1.Beskar7MachineSpec{
				InspectionImageURL: "http://boot/inspect.ipxe",
				TargetImageURL:     "http://boot/kairos.raw",
				TargetImageDigest:  bootTestDigest,
			},
		}
		Expect(k8sClient.Create(ctx, b7m)).To(Succeed())

		host = &infrav1.PhysicalHost{
			ObjectMeta: metav1.ObjectMeta{Name: "insp-power-host", Namespace: testNs.Name},
			Spec: infrav1.PhysicalHostSpec{
				RedfishConnection: infrav1.RedfishConnection{
					Address:              "https://192.168.2.240",
					CredentialsSecretRef: "bmc-creds",
				},
				ConsumerRef: &corev1.ObjectReference{
					Kind: "Beskar7Machine", Name: b7m.Name, Namespace: testNs.Name,
					APIVersion: infrav1.GroupVersion.String(),
				},
			},
		}
		Expect(k8sClient.Create(ctx, host)).To(Succeed())
	})

	AfterEach(func() {
		Expect(k8sClient.Delete(ctx, testNs)).To(Succeed())
	})

	// inspecting puts the host in the state handleInspectingHost monitors, with
	// the inspection started `age` ago and the given cached power reading.
	inspecting := func(age time.Duration, observed schemas.PowerState) {
		stamp := metav1.NewTime(time.Now().Add(-age))
		host.Status.State = infrav1.StateInspecting
		host.Status.InspectionPhase = infrav1.InspectionPhasePending
		host.Status.InspectionTimestamp = &stamp
		host.Status.ObservedPowerState = string(observed)
		Expect(k8sClient.Status().Update(ctx, host)).To(Succeed())
	}

	It("powers the host back on instead of waiting out the inspection timeout", func() {
		inspecting(pastTheRecheckDelay, schemas.OffPowerState)
		mockRf.PowerState = schemas.OffPowerState

		result, err := r.handleInspectingHost(ctx, r.Log, b7m, host)
		Expect(err).NotTo(HaveOccurred())

		Expect(mockRf.SetPowerStateCalled).To(BeTrue(),
			"a host that is off cannot be running the inspector; it must be powered back on")
		Expect(mockRf.PowerState).To(Equal(schemas.OnPowerState))

		By("leaving the machine still inspecting rather than failing it")
		Expect(isTerminallyFailed(b7m)).To(BeFalse())
		Expect(result.RequeueAfter).NotTo(BeZero(), "it must keep monitoring")
	})

	It("does not touch a host that is running normally", func() {
		inspecting(pastTheRecheckDelay, schemas.OnPowerState)
		mockRf.PowerState = schemas.OnPowerState

		_, err := r.handleInspectingHost(ctx, r.Log, b7m, host)
		Expect(err).NotTo(HaveOccurred())
		Expect(mockRf.SetPowerStateCalled).To(BeFalse(),
			"the cached reading says the host is up, so nothing should be sent to the BMC")
		Expect(mockRf.GetPowerStateCalled).To(BeFalse())
	})

	It("trusts the BMC over a stale cached reading", func() {
		// The other reconciler maintains ObservedPowerState on its own cadence,
		// so it can still say Off just after a successful power-on. Confirming
		// over Redfish is what stops that becoming a spurious power cycle.
		inspecting(pastTheRecheckDelay, schemas.OffPowerState)
		mockRf.PowerState = schemas.OnPowerState

		_, err := r.handleInspectingHost(ctx, r.Log, b7m, host)
		Expect(err).NotTo(HaveOccurred())
		Expect(mockRf.GetPowerStateCalled).To(BeTrue(), "it should check before acting")
		Expect(mockRf.SetPowerStateCalled).To(BeFalse(), "the host is already on; nothing to correct")
	})

	It("gives a freshly started inspection time to settle before believing an Off", func() {
		inspecting(10*time.Second, schemas.OffPowerState)
		mockRf.PowerState = schemas.OffPowerState

		_, err := r.handleInspectingHost(ctx, r.Log, b7m, host)
		Expect(err).NotTo(HaveOccurred())
		Expect(mockRf.SetPowerStateCalled).To(BeFalse(),
			"a stale Off right after the power-on must not trigger a power cycle")
	})

	It("does not power a host back on during inspection while a hook is on it", func() {
		inspecting(pastTheRecheckDelay, schemas.OffPowerState)
		mockRf.PowerState = schemas.OffPowerState
		setBootHook(client.ObjectKeyFromObject(host), fixtureHookOwner)

		_, err := r.handleInspectingHost(ctx, r.Log, b7m, host)
		Expect(err).NotTo(HaveOccurred())
		Expect(mockRf.SetPowerStateCalled).To(BeFalse())
		Expect(isTerminallyFailed(b7m)).To(BeFalse())
	})

	Describe("a claimed host with a pre-boot hook", func() {
		claimed := func() {
			host.Status.State = infrav1.StateInUse
			Expect(k8sClient.Status().Update(ctx, host)).To(Succeed())
		}

		It("does not boot a claimed host for inspection while a pre-boot hook is on it", func() {
			claimed()
			setBootHook(client.ObjectKeyFromObject(host), fixtureHookOwner)

			_, err := r.handlePhysicalHostState(ctx, r.Log, b7m, host)
			Expect(err).NotTo(HaveOccurred())

			Expect(mockRf.SetBootSourcePXECalled).To(BeFalse())
			Expect(mockRf.SetPowerStateCalled).To(BeFalse())
			ready := conditions.Get(b7m, infrav1.InfrastructureReadyCondition)
			Expect(ready.Reason).To(Equal(infrav1.WaitingForBootHookReason))
			Expect(ready.Message).To(ContainSubstring(fixtureHookOwner))
		})

		It("boots the claimed host for inspection once the hook is removed", func() {
			claimed()
			key := client.ObjectKeyFromObject(host)
			setBootHook(key, fixtureHookOwner)
			_, err := r.handlePhysicalHostState(ctx, r.Log, b7m, host)
			Expect(err).NotTo(HaveOccurred())

			removeBootHook(key, fixtureHookOwner)
			Expect(k8sClient.Get(ctx, key, host)).To(Succeed())
			_, err = r.handlePhysicalHostState(ctx, r.Log, b7m, host)
			Expect(err).NotTo(HaveOccurred())

			Expect(mockRf.SetBootSourcePXECalled).To(BeTrue())
			reason := conditions.GetReason(b7m, infrav1.InfrastructureReadyCondition)
			Expect(reason).NotTo(Equal(infrav1.WaitingForBootHookReason))
		})

		// mintClaimNonce mints the claim's credentials as triggerInspection does and returns their nonce.
		mintClaimNonce := func() string {
			creds, err := r.ensureBootstrapCredentials(ctx, r.Log, b7m, host, time.Now())
			Expect(err).NotTo(HaveOccurred())

			return creds.nonce
		}

		// failSecretUpdates makes every Secret update of r fail, as an API server outage would.
		failSecretUpdates := func() {
			base, err := client.NewWithWatch(cfg, client.Options{Scheme: k8sClient.Scheme()})
			Expect(err).NotTo(HaveOccurred())
			r.Client = interceptor.NewClient(base, interceptor.Funcs{
				Update: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.UpdateOption) error {
					if _, ok := obj.(*corev1.Secret); ok {
						return errors.New("the API server is unavailable")
					}
					return c.Update(ctx, obj, opts...)
				},
			})
		}

		// restartedReconciler is r as a new manager process starts it, with no boot remembered.
		restartedReconciler := func() *Beskar7MachineReconciler {
			return &Beskar7MachineReconciler{
				Client:               k8sClient,
				Scheme:               k8sClient.Scheme(),
				Log:                  r.Log,
				RedfishClientFactory: r.RedfishClientFactory,
			}
		}

		// handle runs one pass of r over the host as the API server holds it now.
		handle := func(rec *Beskar7MachineReconciler) error {
			Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(host), host)).To(Succeed())
			_, err := rec.handlePhysicalHostState(ctx, rec.Log, b7m, host)

			return err
		}

		It("expires the claim's nonce when the power-on fails after the mint", func() {
			claimed()
			key := client.ObjectKeyFromObject(host)
			minted := mintClaimNonce()
			mockRf.PowerState = schemas.OffPowerState
			mockRf.ShouldFail["SetPowerState"] = errors.New("power-on refused")

			Expect(handle(r)).To(MatchError(ContainSubstring("power-on refused")))

			Expect(bootNonce(key)).To(BeEmpty())
			Expect(callbackTokenOf(key)).NotTo(BeEmpty(), "the claim's token must outlive a failed boot")
			expectBootRefuses(key, minted)

			By("minting a fresh nonce for the boot after a hold")
			delete(mockRf.ShouldFail, "SetPowerState")
			setBootHook(key, fixtureHookOwner)
			Expect(handle(r)).To(Succeed())
			Expect(mockRf.PowerState).To(Equal(schemas.OffPowerState))

			removeBootHook(key, fixtureHookOwner)
			Expect(handle(r)).To(Succeed())
			Expect(mockRf.PowerState).To(Equal(schemas.OnPowerState))
			Expect(bootNonce(key)).NotTo(BeEmpty())
			Expect(bootNonce(key)).NotTo(Equal(minted))
		})

		It("expires the claim's nonce when Reset fails after the mint", func() {
			claimed()
			key := client.ObjectKeyFromObject(host)
			minted := mintClaimNonce()
			mockRf.PowerState = schemas.OnPowerState
			mockRf.ShouldFail["Reset"] = errors.New("reset refused")

			Expect(handle(r)).To(MatchError(ContainSubstring("reset refused")))

			Expect(bootNonce(key)).To(BeEmpty())
			Expect(callbackTokenOf(key)).NotTo(BeEmpty())
			expectBootRefuses(key, minted)
		})

		It("keeps the claim's nonce when GetPowerState fails after the host was booted", func() {
			claimed()
			key := client.ObjectKeyFromObject(host)
			mockRf.PowerState = schemas.OffPowerState
			Expect(handle(r)).To(Succeed())
			Expect(mockRf.PowerState).To(Equal(schemas.OnPowerState))
			sent := bootNonce(key)
			Expect(sent).NotTo(BeEmpty())

			mockRf.ShouldFail["GetPowerState"] = errors.New("BMC busy")
			Expect(handle(r)).To(MatchError(ContainSubstring("BMC busy")))

			Expect(bootNonce(key)).To(Equal(sent), "the nonce of the boot already sent must survive")
		})

		It("keeps the claim's nonce when GetPowerState fails on the first pass after a restart", func() {
			claimed()
			key := client.ObjectKeyFromObject(host)
			mockRf.PowerState = schemas.OffPowerState
			Expect(handle(r)).To(Succeed())
			sent := bootNonce(key)
			Expect(sent).NotTo(BeEmpty())

			mockRf.ShouldFail["GetPowerState"] = errors.New("BMC busy")
			Expect(handle(restartedReconciler())).To(MatchError(ContainSubstring("BMC busy")))

			Expect(bootNonce(key)).To(Equal(sent), "the signed inspect request shows the boot was sent")
		})

		It("returns the BMC error when expiring the claim's nonce fails", func() {
			claimed()
			key := client.ObjectKeyFromObject(host)
			minted := mintClaimNonce()
			failSecretUpdates()
			mockRf.PowerState = schemas.OffPowerState
			mockRf.ShouldFail["SetPowerState"] = errors.New("power-on refused")

			Expect(handle(r)).To(MatchError(ContainSubstring("power-on refused")))

			Expect(bootNonce(key)).To(Equal(minted), "the expiry was refused")
		})

		It("expires a live claim nonce while a hook holds a host this claim has not booted", func() {
			claimed()
			key := client.ObjectKeyFromObject(host)
			minted := mintClaimNonce()
			failSecretUpdates()
			mockRf.PowerState = schemas.OffPowerState
			mockRf.ShouldFail["SetPowerState"] = errors.New("power-on refused")
			Expect(handle(r)).To(HaveOccurred())
			Expect(bootNonce(key)).To(Equal(minted), "the expiry after the failed boot was refused")

			r.Client = k8sClient
			setBootHook(key, fixtureHookOwner)
			Expect(handle(r)).To(Succeed())

			Expect(conditions.GetReason(b7m, infrav1.InfrastructureReadyCondition)).To(Equal(infrav1.WaitingForBootHookReason))
			Expect(bootNonce(key)).To(BeEmpty())
			expectBootRefuses(key, minted)
		})

		It("keeps the nonce of a boot already sent when a hook comes after a restart", func() {
			claimed()
			key := client.ObjectKeyFromObject(host)
			mockRf.PowerState = schemas.OffPowerState
			Expect(handle(r)).To(Succeed())
			sent := bootNonce(key)
			Expect(sent).NotTo(BeEmpty())

			setBootHook(key, fixtureHookOwner)
			Expect(handle(restartedReconciler())).To(Succeed())

			Expect(conditions.GetReason(b7m, infrav1.InfrastructureReadyCondition)).To(Equal(infrav1.WaitingForBootHookReason))
			Expect(bootNonce(key)).To(Equal(sent), "the signed inspect request shows the boot was sent")
		})
	})

	It("still fails the machine when the host never comes up at all", func() {
		// The power-on is a recovery attempt, not a replacement for the timeout.
		inspecting(r.inspectionTimeout()+time.Minute, schemas.OffPowerState)
		mockRf.PowerState = schemas.OffPowerState

		_, err := r.handleInspectingHost(ctx, r.Log, b7m, host)
		Expect(err).NotTo(HaveOccurred())
		Expect(mockRf.SetPowerStateCalled).To(BeTrue(), "it should still try to recover the host")
		Expect(isTerminallyFailed(b7m)).To(BeTrue(), "but the timeout is still the backstop")
	})
})

func TestInspectionTimeoutResolver(t *testing.T) {
	cases := []struct {
		name string
		set  time.Duration
		want time.Duration
	}{
		{
			name: "zero falls back to the default",
			set:  0,
			want: DefaultInspectionTimeout,
		},
		{
			name: "negative falls back to the default",
			set:  -5 * time.Minute,
			want: DefaultInspectionTimeout,
		},
		{
			name: "positive value is honored",
			set:  30 * time.Minute,
			want: 30 * time.Minute,
		},
		{
			name: "small positive value is honored",
			set:  1 * time.Second,
			want: 1 * time.Second,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := &Beskar7MachineReconciler{InspectionTimeout: tc.set}
			if got := r.inspectionTimeout(); got != tc.want {
				t.Errorf("inspectionTimeout() with InspectionTimeout=%v = %v, want %v", tc.set, got, tc.want)
			}
		})
	}
}

var _ = Describe("Claim-time hardware matching (hardwareRequirements.matchAt: Claim)", func() {
	// 8 cores, 32 GB, 500 GB: meets claimReqs.
	goodReport := func() *infrav1.InspectionReport {
		return &infrav1.InspectionReport{
			CPUs:   []infrav1.CPUInfo{{ID: "0", Cores: 8}},
			Memory: []infrav1.MemoryInfo{{ID: "DIMM0", Capacity: "32GB"}},
			Disks:  []infrav1.DiskInfo{{Name: "sda", SizeGB: 500}},
		}
	}
	// 2 cores: misses the CPU minimum.
	shortReport := func() *infrav1.InspectionReport {
		r := goodReport()
		r.CPUs = []infrav1.CPUInfo{{ID: "0", Cores: 2}}
		return r
	}
	claimReqs := func(at infrav1.HardwareMatchPoint) *infrav1.HardwareRequirements {
		return &infrav1.HardwareRequirements{MatchAt: at, MinCPUCores: 4, MinMemoryGB: 16, MinDiskGB: 100}
	}

	host := func(name, zone string, report *infrav1.InspectionReport) *infrav1.PhysicalHost {
		h := &infrav1.PhysicalHost{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "default"},
			Spec: infrav1.PhysicalHostSpec{
				RedfishConnection: infrav1.RedfishConnection{Address: "https://192.0.2.10", CredentialsSecretRef: "irrelevant"},
			},
			Status: infrav1.PhysicalHostStatus{State: infrav1.StateAvailable, InspectionReport: report},
		}
		if zone != "" {
			h.Labels = map[string]string{zoneLabelKey: zone}
		}
		return h
	}
	newClientWith := func(hosts ...*infrav1.PhysicalHost) client.Client {
		b := fake.NewClientBuilder().WithScheme(scheme.Scheme).
			WithIndex(&infrav1.PhysicalHost{}, PhysicalHostStateIndex, func(o client.Object) []string {
				return []string{string(o.(*infrav1.PhysicalHost).Status.State)}
			})
		for _, h := range hosts {
			b = b.WithStatusSubresource(h)
		}
		c := b.Build()
		for _, h := range hosts {
			status := h.Status.DeepCopy()
			Expect(c.Create(context.Background(), h)).To(Succeed())
			h.Status = *status
			Expect(c.Status().Update(context.Background(), h)).To(Succeed())
		}
		return c
	}
	machineWith := func(reqs *infrav1.HardwareRequirements) *infrav1.Beskar7Machine {
		return &infrav1.Beskar7Machine{
			ObjectMeta: metav1.ObjectMeta{Name: "hw-machine", Namespace: "default", Finalizers: []string{Beskar7MachineFinalizer}},
			Spec: infrav1.Beskar7MachineSpec{
				InspectionImageURL:   "http://boot/inspect.ipxe",
				TargetImageURL:       "http://boot/kairos.tar.gz",
				TargetImageDigest:    bootTestDigest,
				HardwareRequirements: reqs,
			},
		}
	}
	reconcilerFor := func(c client.Client) *Beskar7MachineReconciler {
		return &Beskar7MachineReconciler{Client: c, Scheme: scheme.Scheme, Log: ctrl.Log.WithName("hw-test")}
	}
	consumerOf := func(c client.Client, name string) bool {
		h := &infrav1.PhysicalHost{}
		Expect(c.Get(context.Background(), types.NamespacedName{Name: name, Namespace: "default"}, h)).To(Succeed())
		return h.Spec.ConsumerRef != nil
	}
	inZone := func(zone string) labels.Selector { return labels.SelectorFromSet(labels.Set{zoneLabelKey: zone}) }

	Describe("checkHardwareRequirements", func() {
		It("passes a report that meets every minimum, and a nil requirement", func() {
			s, errs := checkHardwareRequirements(claimReqs(""), goodReport())
			Expect(s).To(BeNil())
			Expect(errs).To(BeEmpty())
			s, _ = checkHardwareRequirements(nil, nil)
			Expect(s).To(BeNil())
		})

		It("reports the first miss in CPU, memory, disk order with the established messages", func() {
			r := goodReport()
			r.CPUs = []infrav1.CPUInfo{{ID: "0", Cores: 1}, {ID: "1", Cores: 1}}
			s, _ := checkHardwareRequirements(claimReqs(""), r)
			Expect(s.message()).To(Equal("insufficient CPU cores: found 2, required 4"))

			r = goodReport()
			r.Memory = []infrav1.MemoryInfo{{ID: "DIMM0", Capacity: "8GB"}}
			s, _ = checkHardwareRequirements(claimReqs(""), r)
			Expect(s.message()).To(Equal("insufficient memory: found 8 GB, required 16 GB"))

			r = goodReport()
			r.Disks = []infrav1.DiskInfo{{Name: "sda", SizeGB: 40}, {Name: "sdb", SizeGB: 40}}
			s, _ = checkHardwareRequirements(claimReqs(""), r)
			Expect(s.message()).To(Equal("insufficient disk space: found 80 GB, required 100 GB"))
		})

		It("sums the disks, so no single disk has to meet minDiskGB", func() {
			r := goodReport()
			r.Disks = []infrav1.DiskInfo{{Name: "sda", SizeGB: 60}, {Name: "sdb", SizeGB: 60}}
			s, _ := checkHardwareRequirements(claimReqs(""), r)
			Expect(s).To(BeNil())
		})

		It("counts an unparsable memory entry as zero and returns the error", func() {
			r := goodReport()
			r.Memory = []infrav1.MemoryInfo{{ID: "DIMM0", Capacity: "garbage"}}
			s, errs := checkHardwareRequirements(claimReqs(""), r)
			Expect(s).NotTo(BeNil())
			Expect(errs).To(HaveLen(1))
		})
	})

	It("skips a host with no report and a host whose report falls short, and claims one that passes", func() {
		// Names sort so both unsuitable hosts list before the match.
		c := newClientWith(host("a-no-report", "", nil), host("b-short", "", shortReport()), host("c-ok", "", goodReport()))
		r := reconcilerFor(c)

		got, result, err := r.findAndClaimOrGetAssociatedHost(context.Background(), r.Log, machineWith(claimReqs(infrav1.HardwareMatchAtClaim)), nil)
		Expect(err).NotTo(HaveOccurred())
		Expect(got).NotTo(BeNil())
		Expect(got.Name).To(Equal("c-ok"))
		Expect(result.RequeueAfter).To(Equal(5 * time.Second))
		Expect(consumerOf(c, "a-no-report")).To(BeFalse())
		Expect(consumerOf(c, "b-short")).To(BeFalse())
	})

	It("waits non-terminally with NoMatchingPhysicalHost, naming the constraint and the skip counts", func() {
		c := newClientWith(host("a-no-report", "", nil), host("b-short", "", shortReport()))
		r := reconcilerFor(c)
		b7m := machineWith(claimReqs(infrav1.HardwareMatchAtClaim))

		result, err := r.reconcileNormal(context.Background(), r.Log, b7m, &clusterv1.Machine{Spec: clusterv1.MachineSpec{ClusterName: "fake-cluster"}})
		Expect(err).NotTo(HaveOccurred())
		Expect(result.RequeueAfter).To(Equal(time.Minute))
		Expect(isTerminallyFailed(b7m)).To(BeFalse(), "a claim-time miss must not be terminal")

		cond := conditions.Get(b7m, infrav1.PhysicalHostAssociatedCondition)
		Expect(cond).NotTo(BeNil())
		Expect(cond.Status).To(Equal(metav1.ConditionFalse))
		Expect(cond.Reason).To(Equal(infrav1.NoMatchingPhysicalHostReason))
		Expect(cond.Message).To(ContainSubstring("matchAt: Claim"))
		Expect(cond.Message).To(ContainSubstring("minCPUCores=4"))
		Expect(cond.Message).To(ContainSubstring("1 Available PhysicalHost(s) skipped because they have no inspection report"))
		Expect(cond.Message).To(ContainSubstring("1 Available PhysicalHost(s) skipped because their inspection report does not meet hardwareRequirements"))
		Expect(consumerOf(c, "a-no-report")).To(BeFalse())
		Expect(consumerOf(c, "b-short")).To(BeFalse())
	})

	// onRegistrationHost is an Available host with policy OnRegistration after an onboarding run that ended in phase;
	// an empty phase means no run yet.
	onRegistrationHost := func(name string, phase infrav1.InspectionPhase) *infrav1.PhysicalHost {
		h := host(name, "", nil)
		h.Spec.Inspection = &infrav1.InspectionSpec{
			ImageURL: "http://boot/inspector",
			Policy:   infrav1.OnboardingPolicyOnRegistration,
		}
		if phase == "" {
			return h
		}
		h.Status.Inspection = &infrav1.InspectionStatus{Phase: phase, RunID: "run-1"}
		if phase == infrav1.InspectionPhaseComplete {
			h.Status.InspectionReport = goodReport()
			setTrue(h, infrav1.HardwareInventoriedCondition, infrav1.InventoryCompleteReason)
			return h
		}
		setFalse(h, infrav1.HardwareInventoriedCondition, infrav1.OnboardingTimedOutReason, "no report")
		return h
	}

	waitMessage := func(c client.Client) string {
		r := reconcilerFor(c)
		b7m := machineWith(nil)
		_, err := r.reconcileNormal(context.Background(), r.Log, b7m, &clusterv1.Machine{Spec: clusterv1.MachineSpec{ClusterName: "fake-cluster"}})
		Expect(err).NotTo(HaveOccurred())
		cond := conditions.Get(b7m, infrav1.PhysicalHostAssociatedCondition)
		Expect(cond.Reason).To(Equal(infrav1.WaitingForPhysicalHostReason))
		return cond.Message
	}

	It("does not claim a host due for onboarding, and names it in the wait", func() {
		c := newClientWith(onRegistrationHost("a-due", ""))

		Expect(waitMessage(c)).To(ContainSubstring("1 Available PhysicalHost(s) skipped because they wait for their onboarding run"))
		Expect(consumerOf(c, "a-due")).To(BeFalse())
	})

	It("does not claim a host whose onboarding run timed out, and names it in the wait", func() {
		c := newClientWith(onRegistrationHost("a-timed-out", infrav1.InspectionPhaseTimeout))

		Expect(waitMessage(c)).To(ContainSubstring("1 Available PhysicalHost(s) skipped because their onboarding run did not report"))
		Expect(consumerOf(c, "a-timed-out")).To(BeFalse())
	})

	It("claims a host with policy OnRegistration once its onboarding run has applied its report", func() {
		c := newClientWith(onRegistrationHost("a-onboarded", infrav1.InspectionPhaseComplete))
		r := reconcilerFor(c)

		got, _, err := r.findAndClaimOrGetAssociatedHost(context.Background(), r.Log, machineWith(nil), nil)
		Expect(err).NotTo(HaveOccurred())
		Expect(got).NotTo(BeNil())
		Expect(got.Name).To(Equal("a-onboarded"))
		Expect(consumerOf(c, "a-onboarded")).To(BeTrue())
	})

	It("names the hardware constraint even when the inventory is empty", func() {
		r := reconcilerFor(newClientWith())
		b7m := machineWith(claimReqs(infrav1.HardwareMatchAtClaim))

		_, err := r.reconcileNormal(context.Background(), r.Log, b7m, &clusterv1.Machine{Spec: clusterv1.MachineSpec{ClusterName: "fake-cluster"}})
		Expect(err).NotTo(HaveOccurred())
		cond := conditions.Get(b7m, infrav1.PhysicalHostAssociatedCondition)
		Expect(cond.Reason).To(Equal(infrav1.NoMatchingPhysicalHostReason))
		Expect(cond.Message).To(ContainSubstring("minMemoryGB=16"))
	})

	It("applies the failure domain and the hardware filter together", func() {
		c := newClientWith(
			host("a-rack-2-ok", "rack-2", goodReport()),
			host("b-rack-1-no-report", "rack-1", nil),
			host("c-rack-1-short", "rack-1", shortReport()),
			host("d-rack-1-ok", "rack-1", goodReport()),
		)
		r := reconcilerFor(c)

		got, _, err := r.findAndClaimOrGetAssociatedHost(context.Background(), r.Log, machineWith(claimReqs(infrav1.HardwareMatchAtClaim)), inZone("rack-1"))
		Expect(err).NotTo(HaveOccurred())
		Expect(got).NotTo(BeNil())
		Expect(got.Name).To(Equal("d-rack-1-ok"))
		Expect(consumerOf(c, "a-rack-2-ok")).To(BeFalse(), "a suitable host outside the failure domain is never claimed")
		Expect(consumerOf(c, "b-rack-1-no-report")).To(BeFalse())
		Expect(consumerOf(c, "c-rack-1-short")).To(BeFalse())
	})

	It("claims nothing when the only suitable host is outside the failure domain, and names both constraints", func() {
		c := newClientWith(host("a-rack-2-ok", "rack-2", goodReport()), host("b-rack-1-short", "rack-1", shortReport()))
		r := reconcilerFor(c)
		b7m := machineWith(claimReqs(infrav1.HardwareMatchAtClaim))
		machine := &clusterv1.Machine{Spec: clusterv1.MachineSpec{ClusterName: "fake-cluster", FailureDomain: "rack-1"}}

		result, err := r.reconcileNormal(context.Background(), r.Log, b7m, machine)
		Expect(err).NotTo(HaveOccurred())
		Expect(result.RequeueAfter).To(Equal(time.Minute))
		cond := conditions.Get(b7m, infrav1.PhysicalHostAssociatedCondition)
		Expect(cond.Reason).To(Equal(infrav1.NoMatchingPhysicalHostReason))
		Expect(cond.Message).To(ContainSubstring(zoneLabelKey + "=rack-1"))
		Expect(cond.Message).To(ContainSubstring("minCPUCores=4"))
		Expect(consumerOf(c, "a-rack-2-ok")).To(BeFalse())
		Expect(consumerOf(c, "b-rack-1-short")).To(BeFalse())
	})

	It("keeps today's behaviour for the default (Inspection) and for an unset matchAt", func() {
		for _, at := range []infrav1.HardwareMatchPoint{infrav1.HardwareMatchAtInspection, ""} {
			c := newClientWith(host("a-no-report", "", nil), host("b-short", "", shortReport()))
			r := reconcilerFor(c)

			got, _, err := r.findAndClaimOrGetAssociatedHost(context.Background(), r.Log, machineWith(claimReqs(at)), nil)
			Expect(err).NotTo(HaveOccurred())
			Expect(got).NotTo(BeNil(), "matchAt %q must not filter at claim", at)
			Expect(got.Name).To(Equal("a-no-report"))
		}

		By("waiting with the unconstrained reason when nothing is available")
		r := reconcilerFor(newClientWith())
		b7m := machineWith(claimReqs(infrav1.HardwareMatchAtInspection))
		_, err := r.reconcileNormal(context.Background(), r.Log, b7m, &clusterv1.Machine{Spec: clusterv1.MachineSpec{ClusterName: "fake-cluster"}})
		Expect(err).NotTo(HaveOccurred())
		Expect(conditions.Get(b7m, infrav1.PhysicalHostAssociatedCondition).Reason).To(Equal(infrav1.WaitingForPhysicalHostReason))
	})

	It("does not filter on Claim when no minimum is set", func() {
		c := newClientWith(host("a-no-report", "", nil))
		r := reconcilerFor(c)

		got, _, err := r.findAndClaimOrGetAssociatedHost(context.Background(), r.Log,
			machineWith(&infrav1.HardwareRequirements{MatchAt: infrav1.HardwareMatchAtClaim}), nil)
		Expect(err).NotTo(HaveOccurred())
		Expect(got).NotTo(BeNil())
	})

	It("still fails terminally when the claim run's own report misses, whatever matchAt says", func() {
		// The report that passed at claim is replaced by the claim run's fresh
		// one, which falls short: hardware can change between runs.
		r := reconcilerFor(newClientWith())
		b7m := machineWith(claimReqs(infrav1.HardwareMatchAtClaim))
		h := host("a-ok-then-short", "", shortReport())

		result, err := r.validateInspectionReport(context.Background(), r.Log, b7m, h)
		Expect(err).NotTo(HaveOccurred())
		Expect(result).To(Equal(ctrl.Result{}))
		Expect(isTerminallyFailed(b7m)).To(BeTrue())
		cond := conditions.Get(b7m, infrav1.InfrastructureReadyCondition)
		Expect(cond.Reason).To(Equal(infrav1.HardwareRequirementsNotMetReason))
		Expect(cond.Message).To(Equal("insufficient CPU cores: found 2, required 4"))
	})

	Describe("the matchAt API field", func() {
		newObj := func(name string, at infrav1.HardwareMatchPoint) *infrav1.Beskar7Machine {
			m := machineWith(&infrav1.HardwareRequirements{MatchAt: at, MinCPUCores: 2})
			m.Name = name
			m.Finalizers = nil
			return m
		}

		It("defaults to Inspection on the API server and keeps an explicit Claim", func() {
			def := newObj("hw-matchat-default", "")
			Expect(k8sClient.Create(ctx, def)).To(Succeed())
			DeferCleanup(func() { Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, def))).To(Succeed()) })
			Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(def), def)).To(Succeed())
			Expect(def.Spec.HardwareRequirements.MatchAt).To(Equal(infrav1.HardwareMatchAtInspection))

			explicit := newObj("hw-matchat-claim", infrav1.HardwareMatchAtClaim)
			Expect(k8sClient.Create(ctx, explicit)).To(Succeed())
			DeferCleanup(func() { Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, explicit))).To(Succeed()) })
			Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(explicit), explicit)).To(Succeed())
			Expect(explicit.Spec.HardwareRequirements.MatchAt).To(Equal(infrav1.HardwareMatchAtClaim))
		})

		It("rejects a value other than Inspection or Claim", func() {
			bad := newObj("hw-matchat-bad", "Sometimes")
			err := k8sClient.Create(ctx, bad)
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("matchAt"))
		})
	})
})

// TestParseMemoryCapacityGB exercises parseMemoryCapacityGB with the full range of
// BMC-reported formats.  See the helper's doc comment for the GB-vs-GiB convention:
// SI suffixes (GB/MB/TB) → powers of 1000; IEC suffixes (GiB/MiB/TiB) → powers of
// 1024; result is always truncated decimal GB (÷1e9) to match MinMemoryGB semantics.
func TestParseMemoryCapacityGB(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		in      string
		wantGB  int
		wantErr bool
	}{
		// --- happy-path SI decimal ---
		{
			name:   "32GB no space",
			in:     "32GB",
			wantGB: 32, // 32×10^9 / 10^9 = 32
		},
		{
			name:   "32 GB with space",
			in:     "32 GB",
			wantGB: 32,
		},
		{
			name:   "32768MB — converts to 32 decimal GB",
			in:     "32768MB",
			wantGB: 32, // 32768×10^6 / 10^9 = 32.768, truncated → 32
		},
		{
			name:   "32768 MB with space",
			in:     "32768 MB",
			wantGB: 32,
		},
		{
			name:   "1TB decimal",
			in:     "1TB",
			wantGB: 1000, // 1×10^12 / 10^9 = 1000
		},

		// --- happy-path IEC binary ---
		// 32 GiB = 32×2^30 = 34_359_738_368 bytes → ÷10^9 = 34 (truncated)
		{
			name:   "32GiB no space",
			in:     "32GiB",
			wantGB: 34,
		},
		{
			name:   "32 GiB with space",
			in:     "32 GiB",
			wantGB: 34,
		},
		// 32768 MiB = 32768×2^20 = 34_359_738_368 bytes → same as 32 GiB → 34
		{
			name:   "32768MiB — same bytes as 32GiB",
			in:     "32768MiB",
			wantGB: 34,
		},
		{
			name:   "32768 MiB with space",
			in:     "32768 MiB",
			wantGB: 34,
		},
		// 1 TiB = 2^40 = 1_099_511_627_776 bytes → ÷10^9 = 1099
		{
			name:   "1TiB binary",
			in:     "1TiB",
			wantGB: 1099,
		},

		// --- error cases ---
		{
			name:    "bare integer without unit",
			in:      "32",
			wantErr: true,
		},
		{
			name:    "empty string",
			in:      "",
			wantErr: true,
		},
		{
			name:    "non-numeric string",
			in:      "abc",
			wantErr: true,
		},
		{
			name:    "only whitespace",
			in:      "   ",
			wantErr: true,
		},
		{
			// "32PB" → strip trailing B → "32P"; 'P' is not in the allowlist (GB/GiB/MB/MiB/TB/TiB).
			name:    "unknown unit PB — not in allowlist",
			in:      "32 PB",
			wantErr: true,
		},
	}

	for _, tc := range tests {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := parseMemoryCapacityGB(tc.in)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("parseMemoryCapacityGB(%q) = %d, nil; want error", tc.in, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("parseMemoryCapacityGB(%q) unexpected error: %v", tc.in, err)
			}
			if got != tc.wantGB {
				t.Errorf("parseMemoryCapacityGB(%q) = %d; want %d", tc.in, got, tc.wantGB)
			}
		})
	}
}
