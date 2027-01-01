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
	"testing"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/events"
	"sigs.k8s.io/cluster-api/util/conditions"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	infrav1 "github.com/beskar7/beskar7/api/v1beta2"
	internalredfish "github.com/beskar7/beskar7/internal/redfish"
)

// staleMachineClient lists the Beskar7Machines of a cache that still shows
// machine as it was.
type staleMachineClient struct {
	client.Client
	machine infrav1.Beskar7Machine
}

func (c *staleMachineClient) List(ctx context.Context, list client.ObjectList, opts ...client.ListOption) error {
	if machines, ok := list.(*infrav1.Beskar7MachineList); ok {
		machines.Items = []infrav1.Beskar7Machine{*c.machine.DeepCopy()}
		return nil
	}
	return c.Client.List(ctx, list, opts...)
}

var _ = Describe("A PhysicalHost that lost the claim of a provisioned machine (#587)", func() {
	const (
		hostName    = "host-a"
		machineName = "machine-a"
	)
	var (
		ns      string
		key     client.ObjectKey
		bmc     *internalredfish.MockClient
		r       *PhysicalHostReconciler
		machine *infrav1.Beskar7Machine
	)

	// releaseMachine deletes the machine, finalizer included, as its reconciler
	// does once it holds no host.
	releaseMachine := func() {
		GinkgoHelper()
		Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, machine))).To(Succeed())
		patch := client.RawPatch(types.MergePatchType, []byte(`{"metadata":{"finalizers":null}}`))
		Expect(client.IgnoreNotFound(k8sClient.Patch(ctx, machine.DeepCopy(), patch))).To(Succeed())
	}

	BeforeEach(func() {
		nsObj := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{GenerateName: "lost-claim-"}}
		Expect(k8sClient.Create(ctx, nsObj)).To(Succeed())
		DeferCleanup(func() { Expect(k8sClient.Delete(ctx, nsObj)).To(Succeed()) })
		ns = nsObj.Name
		key = client.ObjectKey{Namespace: ns, Name: hostName}
		Expect(k8sClient.Create(ctx, bmcCredentialsSecret(ns))).To(Succeed())

		bmc = internalredfish.NewMockClient()
		r = &PhysicalHostReconciler{
			Client: k8sClient, Scheme: k8sClient.Scheme(), Log: ctrl.Log.WithName("lost-claim-test"),
			Recorder: events.NewFakeRecorder(100), RedfishClientFactory: fixedBMC(bmc),
			BootstrapURLBase: "https://example.com:8082",
			CleaningImageURL: fixtureCleaningImageURL, CleaningTimeout: time.Minute,
		}

		spec := minimalImageSpec()
		spec.ProviderID = providerID(ns, hostName)
		machine = &infrav1.Beskar7Machine{
			ObjectMeta: metav1.ObjectMeta{Name: machineName, Namespace: ns, Finalizers: []string{Beskar7MachineFinalizer}},
			Spec:       spec,
		}
		Expect(k8sClient.Create(ctx, machine)).To(Succeed())
		DeferCleanup(func() { releaseMachine() })
	})

	// recreatedHost creates the host of machine from a manifest without its claim.
	recreatedHost := func(mutate func(*infrav1.PhysicalHost)) {
		host := claimedPhysicalHost(ns, hostName, machineName)
		host.Spec.ConsumerRef = nil
		if mutate != nil {
			mutate(host)
		}
		Expect(k8sClient.Create(ctx, host)).To(Succeed())
	}
	reconcile := func(passes int) {
		GinkgoHelper()
		for range passes {
			_, err := r.Reconcile(ctx, ctrl.Request{NamespacedName: key})
			Expect(err).NotTo(HaveOccurred())
		}
	}
	expectHeld := func() {
		GinkgoHelper()
		host := getPhysicalHost(key)
		Expect(host.Status.State).To(BeEmpty(), "only an Available host can be claimed")
		available := conditions.Get(host, infrav1.HostAvailableCondition)
		Expect(available).NotTo(BeNil())
		Expect(available.Status).To(Equal(metav1.ConditionFalse))
		Expect(available.Reason).To(Equal(infrav1.HostClaimLostReason))
		Expect(available.Message).To(ContainSubstring(ns + "/" + machineName))
		Expect(bmc.ResetCalled || bmc.SetPowerStateCalled || bmc.ForcePowerOffCalled || bmc.SetBootSourcePXECalled).
			To(BeFalse(), "the node still runs on it")
	}
	DescribeTable("neither frees nor boots the host until the machine is deleted",
		func(mutate func(*infrav1.PhysicalHost), wantState string) {
			recreatedHost(mutate)
			reconcile(5)
			expectHeld()

			releaseMachine()
			reconcile(2)
			Expect(getPhysicalHost(key).Status.State).To(Equal(wantState))
		},
		Entry("with cleaning off", nil, infrav1.StateAvailable),
		Entry("with cleaning on", func(h *infrav1.PhysicalHost) {
			h.Spec.Cleaning = &infrav1.CleaningSpec{Mode: infrav1.CleaningModeMetadata}
		}, infrav1.StateCleaning),
		Entry("with onboarding on registration", func(h *infrav1.PhysicalHost) {
			h.Spec.Inspection = policyHostSpec(ns, hostName, infrav1.OnboardingPolicyOnRegistration).Spec.Inspection
		}, infrav1.StateOnboarding),
	)

	It("is Ready again once its consumerRef is back", func() {
		recreatedHost(nil)
		reconcile(3)
		expectHeld()

		host := getPhysicalHost(key)
		host.Spec.ConsumerRef = claimedPhysicalHost(ns, hostName, machineName).Spec.ConsumerRef
		Expect(k8sClient.Update(ctx, host)).To(Succeed())
		reconcile(1)
		host = getPhysicalHost(key)
		Expect(host.Status.State).To(Equal(infrav1.StateReady))
		Expect(conditions.GetReason(host, infrav1.HostAvailableCondition)).To(Equal(infrav1.HostClaimedReason))
	})

	It("holds a Ready host whose consumerRef is removed by hand", func() {
		host := claimedPhysicalHost(ns, hostName, machineName)
		Expect(k8sClient.Create(ctx, host)).To(Succeed())
		reconcile(3)
		Expect(getPhysicalHost(key).Status.State).To(Equal(infrav1.StateReady))

		releasePhysicalHost(key)
		reconcile(2)
		expectHeld()
	})

	It("frees a host its machine released, also when the cache does not show the deletion yet", func() {
		r.APIReader = k8sClient
		r.Client = &staleMachineClient{Client: k8sClient, machine: *machine.DeepCopy()}
		Expect(k8sClient.Create(ctx, claimedPhysicalHost(ns, hostName, machineName))).To(Succeed())
		reconcile(3)
		Expect(getPhysicalHost(key).Status.State).To(Equal(infrav1.StateReady))

		Expect(k8sClient.Delete(ctx, machine)).To(Succeed())
		releasePhysicalHost(key)
		reconcile(1)
		Expect(getPhysicalHost(key).Status.State).To(Equal(infrav1.StateAvailable))
	})
})

// A providerID is free text to whoever may create a Beskar7Machine, so one in
// another namespace holds a host only through a pool that lets it claim the host.
func TestLostClaimOfAPoolHost(t *testing.T) {
	ctx := context.Background()
	named := func(namespace, poolRef string) *infrav1.Beskar7Machine {
		m := testPoolMachine(poolTestMachine, namespace, poolRef)
		m.Spec.ProviderID = providerID(poolTestHostNamespace, poolTestHost)
		return m
	}
	for name, tt := range map[string]struct {
		machines []client.Object
		unlabel  bool
		poolOf   string // the pool's host namespace, when not the host's
		poolsOff bool
		wantNS   string
	}{
		"a machine the pool grants": {
			machines: []client.Object{named(poolTestTenantNamespace, poolTestPool)}, wantNS: poolTestTenantNamespace,
		},
		"a machine in a namespace the pool does not grant": {
			machines: []client.Object{named(poolTestOtherNamespace, poolTestPool)},
		},
		"a granted machine behind one that is not": {
			machines: []client.Object{named(poolTestOtherNamespace, poolTestPool), named(poolTestTenantNamespace, poolTestPool)},
			wantNS:   poolTestTenantNamespace,
		},
		"a machine without a poolRef": {machines: []client.Object{named(poolTestTenantNamespace, "")}},
		"a host outside the pool": {
			machines: []client.Object{named(poolTestTenantNamespace, poolTestPool)}, unlabel: true,
		},
		"a pool that does not take hosts from this namespace": {
			machines: []client.Object{named(poolTestTenantNamespace, poolTestPool)}, poolOf: poolTestOtherNamespace,
		},
		"host pools turned off": {
			machines: []client.Object{named(poolTestTenantNamespace, poolTestPool)}, poolsOff: true,
		},
		"a machine that runs on another host": {
			machines: []client.Object{testPoolMachine(poolTestMachine, poolTestTenantNamespace, poolTestPool)},
		},
	} {
		t.Run(name, func(t *testing.T) {
			host := testPoolHost(poolTestHost, poolTestHostNamespace, poolTestPool)
			if tt.unlabel {
				host.Labels = nil
			}
			pool := testPool(poolTestPool, poolTestTenant)
			if tt.poolOf != "" {
				pool.Spec.HostNamespaces = []string{tt.poolOf}
			}
			objs := append(poolTestNamespaces(), pool, host)
			r := &PhysicalHostReconciler{Client: newPoolTestClient(t, append(objs, tt.machines...)...), HostPools: !tt.poolsOff}

			held, err := r.holdHostWithLostClaim(ctx, ctrl.Log, host)
			if err != nil {
				t.Fatal(err)
			}
			if held != (tt.wantNS != "") {
				t.Fatalf("held = %t, want %t", held, tt.wantNS != "")
			}
			if !held {
				if host.Status.State != infrav1.StateAvailable {
					t.Fatalf("state = %q, want it unchanged", host.Status.State)
				}
				return
			}
			want := "Beskar7Machine " + tt.wantNS + "/" + poolTestMachine + " runs on this host, but spec.consumerRef is not set; set it again, or delete the machine"
			if got := conditions.GetMessage(host, infrav1.HostAvailableCondition); got != want {
				t.Fatalf("HostAvailable message = %q, want %q", got, want)
			}
		})
	}
}
