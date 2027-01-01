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
	"strings"
	"testing"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/stmcginnis/gofish/schemas"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	ipamv1 "sigs.k8s.io/cluster-api/api/ipam/v1beta2"
	"sigs.k8s.io/cluster-api/util/conditions"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	infrav1 "github.com/beskar7/beskar7/api/v1beta2"
	internalredfish "github.com/beskar7/beskar7/internal/redfish"
)

// ipamCalls counts the requests for IPAM objects that go through a client.
type ipamCalls struct{ count int }

func (c *ipamCalls) wrap() client.Client {
	base, err := client.NewWithWatch(cfg, client.Options{Scheme: k8sClient.Scheme()})
	Expect(err).NotTo(HaveOccurred())
	seen := func(obj client.Object) {
		switch obj.(type) {
		case *ipamv1.IPAddressClaim, *ipamv1.IPAddress:
			c.count++
		}
	}
	return interceptor.NewClient(base, interceptor.Funcs{
		Get: func(ctx context.Context, cl client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
			seen(obj)
			return cl.Get(ctx, key, obj, opts...)
		},
		Create: func(ctx context.Context, cl client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
			seen(obj)
			return cl.Create(ctx, obj, opts...)
		},
		Patch: func(ctx context.Context, cl client.WithWatch, obj client.Object, p client.Patch, opts ...client.PatchOption) error {
			seen(obj)
			return cl.Patch(ctx, obj, p, opts...)
		},
		Delete: func(ctx context.Context, cl client.WithWatch, obj client.Object, opts ...client.DeleteOption) error {
			seen(obj)
			return cl.Delete(ctx, obj, opts...)
		},
	})
}

var _ = Describe("IP addresses of spec.networkData", func() {
	const (
		machineName = "ip-machine"
		hostName    = "ip-host"
		clusterName = "ip-cluster"
		poolName    = "rack-1"
	)

	var (
		ns       *corev1.Namespace
		b7m      *infrav1.Beskar7Machine
		mockRf   *internalredfish.MockClient
		factory  internalredfish.RedfishClientFactory
		recorder *captureRecorder
	)

	networkData := func(names ...string) *infrav1.MachineNetworkData {
		nd := &infrav1.MachineNetworkData{Template: "network: {version: 2}\n"}
		for _, name := range names {
			nd.Addresses = append(nd.Addresses, infrav1.MachineNetworkAddress{
				Name:    name,
				PoolRef: ipamv1.IPPoolReference{APIGroup: "ipam.cluster.x-k8s.io", Kind: "InClusterIPPool", Name: poolName},
			})
		}
		return nd
	}

	// newMachine creates the Beskar7Machine with its owner and its finalizer.
	newMachine := func(nd *infrav1.MachineNetworkData, providerID string) {
		capiMachine := &clusterv1.Machine{
			ObjectMeta: metav1.ObjectMeta{
				Name: machineName, Namespace: ns.Name, Labels: map[string]string{clusterv1.ClusterNameLabel: clusterName},
			},
			Spec: clusterv1.MachineSpec{
				ClusterName: clusterName,
				InfrastructureRef: clusterv1.ContractVersionedObjectReference{
					APIGroup: infrav1.GroupVersion.Group, Kind: "Beskar7Machine", Name: machineName,
				},
				Bootstrap: clusterv1.Bootstrap{DataSecretName: ptr.To("ip-bootstrap")},
			},
		}
		Expect(k8sClient.Create(ctx, capiMachine)).To(Succeed())
		b7m = &infrav1.Beskar7Machine{
			ObjectMeta: metav1.ObjectMeta{
				Name: machineName, Namespace: ns.Name,
				Finalizers: []string{Beskar7MachineFinalizer},
				Labels:     map[string]string{clusterv1.ClusterNameLabel: clusterName},
				OwnerReferences: []metav1.OwnerReference{{
					APIVersion: clusterv1.GroupVersion.String(), Kind: "Machine", Name: capiMachine.Name, UID: capiMachine.UID,
				}},
			},
			Spec: minimalImageSpec(),
		}
		b7m.Spec.NetworkData = nd
		b7m.Spec.ProviderID = providerID
		Expect(k8sClient.Create(ctx, b7m)).To(Succeed())
	}

	newHost := func(state string, claimed bool) *infrav1.PhysicalHost {
		host := claimedPhysicalHost(ns.Name, hostName, machineName)
		if !claimed {
			host.Spec.ConsumerRef = nil
		}
		Expect(k8sClient.Create(ctx, host)).To(Succeed())
		host.Status.State = state
		host.Status.Ready = state == infrav1.StateReady
		Expect(k8sClient.Status().Update(ctx, host)).To(Succeed())
		return host
	}

	reconcilerWith := func(c client.Client) *Beskar7MachineReconciler {
		return &Beskar7MachineReconciler{
			Client: c, APIReader: c, Scheme: k8sClient.Scheme(), Recorder: recorder,
			Log: ctrl.Log.WithName("ip-addresses"), RedfishClientFactory: factory,
		}
	}
	reconcileWith := func(c client.Client) (ctrl.Result, error) {
		return reconcilerWith(c).Reconcile(ctx, ctrl.Request{NamespacedName: client.ObjectKeyFromObject(b7m)})
	}
	// reconcile runs passes until the Paused condition is recorded, then one more.
	reconcile := func() (ctrl.Result, error) {
		_, err := reconcileWith(k8sClient)
		Expect(err).NotTo(HaveOccurred())
		return reconcileWith(k8sClient)
	}

	infraReady := func() *metav1.Condition {
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(b7m), b7m)).To(Succeed())
		cond := conditions.Get(b7m, infrav1.InfrastructureReadyCondition)
		Expect(cond).NotTo(BeNil())
		Expect(cond.Status).To(Equal(metav1.ConditionFalse))
		return cond
	}

	getClaim := func(address string) *ipamv1.IPAddressClaim {
		claim := &ipamv1.IPAddressClaim{}
		Expect(k8sClient.Get(ctx, client.ObjectKey{Namespace: ns.Name, Name: machineName + "-" + address}, claim)).To(Succeed())
		return claim
	}
	claimGone := func(address string) bool {
		key := client.ObjectKey{Namespace: ns.Name, Name: machineName + "-" + address}
		return apierrors.IsNotFound(k8sClient.Get(ctx, key, &ipamv1.IPAddressClaim{}))
	}

	// newClaim creates a claim the way the controller does, for the specs about the release.
	newClaim := func(address string, owner *infrav1.Beskar7Machine) *ipamv1.IPAddressClaim {
		claim := &ipamv1.IPAddressClaim{
			ObjectMeta: metav1.ObjectMeta{
				Name: machineName + "-" + address, Namespace: ns.Name,
				OwnerReferences: []metav1.OwnerReference{*metav1.NewControllerRef(owner, infrav1.GroupVersion.WithKind("Beskar7Machine"))},
			},
			Spec: ipamv1.IPAddressClaimSpec{ClusterName: clusterName, PoolRef: networkData("x").Addresses[0].PoolRef},
		}
		Expect(k8sClient.Create(ctx, claim)).To(Succeed())
		return claim
	}

	// bind stands in for the IPAM provider.
	bind := func(address, ip string, prefix int32) {
		claim := getClaim(address)
		Expect(k8sClient.Create(ctx, &ipamv1.IPAddress{
			ObjectMeta: metav1.ObjectMeta{Name: claim.Name, Namespace: ns.Name},
			Spec: ipamv1.IPAddressSpec{
				ClaimRef: ipamv1.IPAddressClaimReference{Name: claim.Name}, PoolRef: claim.Spec.PoolRef,
				Address: ip, Prefix: ptr.To(prefix),
			},
		})).To(Succeed())
		claim.Status.AddressRef.Name = claim.Name
		Expect(k8sClient.Status().Update(ctx, claim)).To(Succeed())
	}

	deleteMachine := func() {
		Expect(k8sClient.Delete(ctx, b7m)).To(Succeed())
		_, err := reconcileWith(k8sClient) // records the Paused condition
		Expect(err).NotTo(HaveOccurred())
	}
	machineGone := func() bool {
		return apierrors.IsNotFound(k8sClient.Get(ctx, client.ObjectKeyFromObject(b7m), &infrav1.Beskar7Machine{}))
	}
	consumer := func() *corev1.ObjectReference {
		return getPhysicalHost(client.ObjectKey{Namespace: ns.Name, Name: hostName}).Spec.ConsumerRef
	}
	expectKept := func(address string) {
		claim := getClaim(address)
		Expect(claim.DeletionTimestamp).To(BeNil())
		Expect(claim.OwnerReferences).To(BeEmpty(), "Kubernetes deletes a claim together with its owner")
		Expect(claim.Labels).To(HaveKeyWithValue(KeptIPAddressLabel, "true"))
		Expect(claim.Labels).To(HaveKeyWithValue("clusterctl.cluster.x-k8s.io/move-hierarchy", ""), "nothing else makes clusterctl move it")
		Expect(claim.Annotations).To(HaveKeyWithValue(IPAddressHostAnnotation, ns.Name+"/"+hostName))
	}

	BeforeEach(func() {
		ns = &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{GenerateName: "ip-addresses-"}}
		Expect(k8sClient.Create(ctx, ns)).To(Succeed())
		Expect(k8sClient.Create(ctx, bmcCredentialsSecret(ns.Name))).To(Succeed())
		Expect(k8sClient.Create(ctx, &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: "ip-bootstrap", Namespace: ns.Name}, Data: map[string][]byte{"value": []byte("#cloud-config\n")},
		})).To(Succeed())
		Expect(k8sClient.Create(ctx, &clusterv1.Cluster{
			ObjectMeta: metav1.ObjectMeta{Name: clusterName, Namespace: ns.Name}, Spec: clusterv1.ClusterSpec{Paused: ptr.To(false)},
		})).To(Succeed())

		recorder = &captureRecorder{}
		mockRf = internalredfish.NewMockClient()
		mockRf.PowerState = schemas.OnPowerState
		factory = func(context.Context, string, string, string, bool, []byte) (internalredfish.Client, error) {
			return mockRf, nil
		}

		DeferCleanup(func() {
			m := &infrav1.Beskar7Machine{}
			if err := k8sClient.Get(ctx, client.ObjectKeyFromObject(b7m), m); err == nil {
				base := m.DeepCopy()
				m.Finalizers = nil
				Expect(k8sClient.Patch(ctx, m, client.MergeFrom(base))).To(Succeed())
			}
			Expect(k8sClient.Delete(ctx, ns)).To(Succeed())
		})
	})

	Context("before a host is claimed", func() {
		It("claims one address per entry, and no host until all of them are bound", func() {
			newHost(infrav1.StateAvailable, false)
			newMachine(networkData("node", "storage"), "")

			result, err := reconcile()
			Expect(err).NotTo(HaveOccurred())
			Expect(result.RequeueAfter).To(Equal(ipAddressPollInterval))
			for _, address := range []string{"node", "storage"} {
				claim := getClaim(address)
				Expect(metav1.IsControlledBy(claim, b7m)).To(BeTrue(), "clusterctl move and garbage collection follow the owner")
				Expect(claim.Spec.ClusterName).To(Equal(clusterName), "the IPAM provider needs it to see a paused Cluster")
				Expect(claim.Labels).To(HaveKeyWithValue(clusterv1.ClusterNameLabel, clusterName))
				Expect(claim.Spec.PoolRef).To(Equal(networkData("x").Addresses[0].PoolRef))
			}

			By("one address bound and the pool empty")
			bind("node", "192.0.2.10", 24)
			storage := getClaim("storage")
			conditions.Set(storage, metav1.Condition{
				Type: ipamv1.IPAddressClaimReadyCondition, Status: metav1.ConditionFalse, Reason: ipamv1.IPAddressClaimReadyPoolExhaustedReason,
			})
			Expect(k8sClient.Status().Update(ctx, storage)).To(Succeed())
			result, err = reconcile()
			Expect(err).NotTo(HaveOccurred())
			Expect(result.RequeueAfter).To(Equal(ipAddressPollInterval))
			cond := infraReady()
			Expect(cond.Reason).To(Equal(infrav1.WaitingForIPAddressReason))
			Expect(cond.Message).To(Equal("1 of 2 IP addresses are not ready: IPAddressClaim ip-machine-storage is not bound (PoolExhausted)"))
			Expect(isTerminallyFailed(b7m)).To(BeFalse(), "an address can be freed")
			Expect(consumer()).To(BeNil(), "an empty pool must not hold hardware")

			By("the second address bound too")
			bind("storage", "2001:db8::10", 64)
			_, err = reconcile()
			Expect(err).NotTo(HaveOccurred())
			cond = infraReady()
			Expect(cond.Reason).To(Equal(infrav1.WaitingForNetworkDataReason))
			Expect(cond.Message).To(ContainSubstring("node=192.0.2.10/24, storage=2001:db8::10/64"))
			Expect(consumer()).To(BeNil(), "until the template is rendered, a host would install without its network")
		})

		It("shows the reason of an IPAM provider that only sets the v1beta1 conditions", func() {
			newMachine(networkData("node"), "")
			claim := newClaim("node", b7m)
			//nolint:staticcheck // the deprecated conditions are what the spec is about
			claim.SetV1Beta1Conditions(clusterv1.Conditions{{
				Type: clusterv1.ReadyV1Beta1Condition, Status: corev1.ConditionFalse, Reason: "PoolNotReady", LastTransitionTime: metav1.Now(),
			}})
			Expect(k8sClient.Status().Update(ctx, claim)).To(Succeed())

			_, err := reconcile()
			Expect(err).NotTo(HaveOccurred())
			Expect(infraReady().Message).To(ContainSubstring("is not bound (PoolNotReady)"))
		})

		It("does not use a claim that belongs to another machine", func() {
			newMachine(networkData("node"), "")
			other := b7m.DeepCopy()
			other.UID = "11111111-2222-3333-4444-555555555555"
			before := newClaim("node", other)
			bind("node", "192.0.2.10", 24)

			_, err := reconcile()
			Expect(err).NotTo(HaveOccurred())
			cond := infraReady()
			Expect(cond.Reason).To(Equal(infrav1.WaitingForIPAddressReason))
			Expect(cond.Message).To(ContainSubstring("belongs to something else"))
			Expect(getClaim("node").OwnerReferences).To(Equal(before.OwnerReferences))
		})

		It("names the host when the claim was kept from an earlier machine of that name", func() {
			newMachine(networkData("node"), "")
			claim := newClaim("node", b7m)
			claim.OwnerReferences = nil
			claim.Labels = map[string]string{KeptIPAddressLabel: "true"}
			claim.Annotations = map[string]string{IPAddressHostAnnotation: "racks/old-host"}
			Expect(k8sClient.Update(ctx, claim)).To(Succeed())

			_, err := reconcile()
			Expect(err).NotTo(HaveOccurred())
			Expect(infraReady().Message).To(ContainSubstring(
				"IPAddressClaim ip-machine-node was kept for host racks/old-host, which may still be on: delete the claim once it is off"))
		})

		It("does not use a claim that is being deleted", func() {
			newMachine(networkData("node"), "")
			newClaim("node", b7m)
			bind("node", "192.0.2.10", 24)
			claim := getClaim("node")
			claim.Finalizers = []string{"example.com/hold"}
			Expect(k8sClient.Update(ctx, claim)).To(Succeed())
			Expect(k8sClient.Delete(ctx, claim)).To(Succeed())
			DeferCleanup(func() {
				claim := getClaim("node")
				claim.Finalizers = nil
				Expect(k8sClient.Update(ctx, claim)).To(Succeed())
			})

			_, err := reconcile()
			Expect(err).NotTo(HaveOccurred())
			Expect(infraReady().Message).To(ContainSubstring("is being deleted"))
		})

		It("does not use an IPAddress that names another claim, or holds more than an address", func() {
			newMachine(networkData("node"), "")
			newClaim("node", b7m)
			bind("node", "fe80::1%eth0", 64)

			_, err := reconcile()
			Expect(err).NotTo(HaveOccurred())
			Expect(infraReady().Message).To(ContainSubstring("has an IPAddress that is not valid"))

			address := &ipamv1.IPAddress{}
			Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(getClaim("node")), address)).To(Succeed())
			address.Spec.Address, address.Spec.ClaimRef.Name = "192.0.2.10", "another-claim"
			Expect(k8sClient.Update(ctx, address)).To(Succeed())
			_, err = reconcile()
			Expect(err).NotTo(HaveOccurred())
			Expect(infraReady().Message).To(ContainSubstring("names an IPAddress of another claim"))
		})

		It("reports an API error on the machine, and retries", func() {
			newHost(infrav1.StateAvailable, false)
			newMachine(networkData("node"), "")
			_, err := reconcileWith(k8sClient)
			Expect(err).NotTo(HaveOccurred())
			base, err := client.NewWithWatch(cfg, client.Options{Scheme: k8sClient.Scheme()})
			Expect(err).NotTo(HaveOccurred())

			_, err = reconcileWith(failGetOf(base, &ipamv1.IPAddressClaim{}))
			Expect(err).To(HaveOccurred())
			cond := infraReady()
			Expect(cond.Reason).To(Equal(infrav1.WaitingForIPAddressReason))
			Expect(cond.Message).To(ContainSubstring("reading IPAddressClaim ip-machine-node"))
			Expect(isTerminallyFailed(b7m)).To(BeFalse())
			Expect(consumer()).To(BeNil())
		})

		It("fails the machine on a template that breaks the rules, without an address or a host", func() {
			newHost(infrav1.StateAvailable, false)
			nd := networkData("node")
			nd.Template = "{{range 1000000000000000}}{{end}}"
			newMachine(nd, "")

			result, err := reconcile()
			Expect(err).NotTo(HaveOccurred())
			Expect(result.IsZero()).To(BeTrue())
			cond := infraReady()
			Expect(cond.Reason).To(Equal(infrav1.InvalidNetworkDataReason))
			Expect(cond.Message).To(ContainSubstring("range is only allowed over .NICs"))
			Expect(isTerminallyFailed(b7m)).To(BeTrue())
			Expect(claimGone("node")).To(BeTrue())
			Expect(consumer()).To(BeNil())
		})
	})

	It("never asks the IPAM API about a machine without networkData", func() {
		newHost(infrav1.StateInspecting, true)
		newMachine(nil, "")
		calls := &ipamCalls{}
		c := calls.wrap()
		for range 3 {
			_, err := reconcileWith(c)
			Expect(err).NotTo(HaveOccurred())
		}
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(b7m), b7m)).To(Succeed())
		Expect(conditions.IsTrue(b7m, infrav1.PhysicalHostAssociatedCondition)).To(BeTrue(), "it goes on to its host as before")

		deleteMachine()
		_, err := reconcileWith(c)
		Expect(err).NotTo(HaveOccurred())
		Expect(machineGone()).To(BeTrue())
		Expect(calls.count).To(BeZero())
	})

	It("does not touch a provisioned machine whose claim is lost, or whose template is no longer allowed", func() {
		newHost(infrav1.StateReady, true)
		nd := networkData("node")
		nd.Template = "{{call .Machine.Name}}"
		newMachine(nd, providerID("placeholder", hostName))
		base := b7m.DeepCopy()
		b7m.Spec.ProviderID = providerID(ns.Name, hostName)
		Expect(k8sClient.Patch(ctx, b7m, client.MergeFrom(base))).To(Succeed())
		calls := &ipamCalls{}
		c := calls.wrap()

		for range 3 {
			_, err := reconcileWith(c)
			Expect(err).NotTo(HaveOccurred())
		}
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(b7m), b7m)).To(Succeed())
		Expect(b7m.Status.Ready).To(BeTrue())
		Expect(isTerminallyFailed(b7m)).To(BeFalse())
		Expect(calls.count).To(BeZero())
		Expect(claimGone("node")).To(BeTrue(), "a new claim could get a different address")
	})

	Context("when the machine is deleted", func() {
		// provisioned sets up a machine whose OS runs on the host, with two addresses.
		provisioned := func(state string) {
			newHost(state, true)
			newMachine(networkData("node", "storage"), providerID(ns.Name, hostName))
			newClaim("node", b7m)
			newClaim("storage", b7m)
		}

		It("gives the addresses back only once the host is off", func() {
			provisioned(infrav1.StateReady)
			mockRf.IgnoreGracefulShutdown = true
			deleteMachine()

			result, err := reconcileWith(k8sClient)
			Expect(err).NotTo(HaveOccurred())
			Expect(result.RequeueAfter).To(Equal(releasePowerPollInterval))
			Expect(getClaim("node").DeletionTimestamp).To(BeNil(), "the old OS still uses the address")

			mockRf.PowerState = schemas.OffPowerState
			_, err = reconcileWith(k8sClient)
			Expect(err).NotTo(HaveOccurred())
			Expect(claimGone("node")).To(BeTrue())
			Expect(claimGone("storage")).To(BeTrue())
			Expect(consumer()).To(BeNil())
			Expect(machineGone()).To(BeTrue())
			Expect(recorder.events).To(BeEmpty())
		})

		It("gives the addresses back when a host in the middle of a run accepts the forced power-off", func() {
			provisioned(infrav1.StateDeploying)
			deleteMachine()

			_, err := reconcileWith(k8sClient)
			Expect(err).NotTo(HaveOccurred())
			Expect(mockRf.ForcePowerOffCalled).To(BeTrue())
			Expect(claimGone("node")).To(BeTrue())
			Expect(machineGone()).To(BeTrue())
		})

		It("gives the addresses back when no host was ever claimed", func() {
			newMachine(networkData("node"), "")
			newClaim("node", b7m)
			deleteMachine()

			_, err := reconcileWith(k8sClient)
			Expect(err).NotTo(HaveOccurred())
			Expect(claimGone("node")).To(BeTrue())
			Expect(machineGone()).To(BeTrue())
		})

		It("gives the addresses back when the host never got them, although its BMC does not answer", func() {
			newHost(infrav1.StateInspecting, true)
			newMachine(networkData("node"), "")
			newClaim("node", b7m)
			factory = failingBMC(errors.New("connection refused"))
			deleteMachine()

			_, err := reconcileWith(k8sClient)
			Expect(err).NotTo(HaveOccurred())
			Expect(claimGone("node")).To(BeTrue(), "it still runs the inspector, without the machine's network data")
			Expect(machineGone()).To(BeTrue())
			Expect(recorder.events).To(BeEmpty())
		})

		It("keeps the addresses when a first boot that never finished can still power the host on", func() {
			provisioned(infrav1.StateDeploying)
			host := getPhysicalHost(client.ObjectKey{Namespace: ns.Name, Name: hostName})
			setFalse(host, infrav1.InstalledOSBootedCondition, infrav1.BootingInstalledOSReason, bootingInstalledOSMessage)
			Expect(k8sClient.Status().Update(ctx, host)).To(Succeed())
			deleteMachine()
			reconciler := reconcilerWith(k8sClient)
			reconciler.firstBootWaits.Store(b7m.UID, time.Now().Add(-releaseShutdownGrace-releaseForceOffWindow))

			_, err := reconciler.Reconcile(ctx, ctrl.Request{NamespacedName: client.ObjectKeyFromObject(b7m)})

			Expect(err).NotTo(HaveOccurred())
			Expect(mockRf.ForcePowerOffCalled).To(BeTrue())
			Expect(consumer()).To(BeNil())
			Expect(machineGone()).To(BeTrue())
			expectKept("node")
		})

		It("keeps the addresses until the release of the host is saved, because until then the host can be powered on", func() {
			provisioned(infrav1.StateDeploying)
			deleteMachine()
			base, err := client.NewWithWatch(cfg, client.Options{Scheme: k8sClient.Scheme()})
			Expect(err).NotTo(HaveOccurred())
			changed := interceptor.NewClient(base, interceptor.Funcs{
				Patch: func(ctx context.Context, cl client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
					if _, ok := obj.(*infrav1.PhysicalHost); ok {
						return apierrors.NewConflict(infrav1.GroupVersion.WithResource("physicalhosts").GroupResource(), obj.GetName(),
							errors.New("the host changed"))
					}
					return cl.Patch(ctx, obj, patch, opts...)
				},
			})

			result, err := reconcileWith(changed)
			Expect(err).NotTo(HaveOccurred())
			Expect(result.RequeueAfter).To(Equal(requeueShortly))
			Expect(mockRf.ForcePowerOffCalled).To(BeTrue())
			Expect(consumer()).NotTo(BeNil())
			Expect(getClaim("node").DeletionTimestamp).To(BeNil())
			Expect(getClaim("node").OwnerReferences).NotTo(BeEmpty())

			_, err = reconcileWith(k8sClient)
			Expect(err).NotTo(HaveOccurred())
			Expect(machineGone()).To(BeTrue())
			Expect(claimGone("node")).To(BeTrue())
			Expect(claimGone("storage")).To(BeTrue())
		})

		DescribeTable("keeps the addresses when the host may still be on",
			func(state string, breakIt func()) {
				provisioned(state)
				breakIt()
				deleteMachine()

				_, err := reconcileWith(k8sClient)
				Expect(err).NotTo(HaveOccurred())
				Expect(machineGone()).To(BeTrue(), "a dead BMC must not hold a deletion up")
				Expect(consumer()).To(BeNil())
				expectKept("node")
				expectKept("storage")
				Expect(recorder.events).To(HaveLen(2))
				for i, address := range []string{"node", "storage"} {
					event := recorder.events[i]
					Expect(event.Regarding).To(Equal("*v1beta2.PhysicalHost/"+hostName), "the machine is about to disappear")
					Expect(event.Related).To(Equal("*v1beta2.IPAddressClaim/"+machineName+"-"+address),
						"the recorder folds events on the same objects into one")
					Expect(event.EventType).To(Equal(corev1.EventTypeWarning))
					Expect(event.Reason).To(Equal("IPAddressKept"))
					Expect(event.Note).To(ContainSubstring(ns.Name + "/" + machineName + "-" + address))
				}
			},
			Entry("the BMC does not answer", infrav1.StateReady, func() { factory = failingBMC(errors.New("connection refused")) }),
			Entry("the BMC refuses the shutdown", infrav1.StateReady, func() { mockRf.ShouldFail["SetPowerState"] = errors.New("BMC busy") }),
			Entry("the BMC refuses the forced power-off in the middle of a run", infrav1.StateDeploying,
				func() { mockRf.ShouldFail["ForcePowerOff"] = errors.New("BMC busy") }),
			Entry("the machine is force-released", infrav1.StateReady, func() {
				base := b7m.DeepCopy()
				b7m.Annotations = map[string]string{ForceReleaseAnnotation: "true"}
				Expect(k8sClient.Patch(ctx, b7m, client.MergeFrom(base))).To(Succeed())
			}),
		)

		DescribeTable("keeps the addresses when the controller stops waiting for the host to shut down",
			func(stop func()) {
				provisioned(infrav1.StateReady)
				mockRf.IgnoreGracefulShutdown = true
				deleteMachine()
				result, err := reconcileWith(k8sClient)
				Expect(err).NotTo(HaveOccurred())
				Expect(result.RequeueAfter).To(Equal(releasePowerPollInterval))
				stop()

				_, err = reconcileWith(k8sClient)
				Expect(err).NotTo(HaveOccurred())
				Expect(machineGone()).To(BeTrue())
				expectKept("node")
			},
			Entry("because the time is up and the BMC still does not answer", func() {
				factory = failingBMC(refusedConnection("https://mock-redfish.example.invalid:8443"))
				Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(b7m), b7m)).To(Succeed())
				base := b7m.DeepCopy()
				setReleasePowerOffRequestedAt(b7m, metav1.Now().Add(-releaseShutdownGrace-releaseForceOffWindow))
				Expect(k8sClient.Patch(ctx, b7m, client.MergeFrom(base))).To(Succeed())
			}),
			Entry("because the BMC credentials are gone", func() {
				Expect(k8sClient.Delete(ctx, bmcCredentialsSecret(ns.Name))).To(Succeed())
			}),
		)

		It("releases the machine in a cluster without the IPAM API", func() {
			newMachine(networkData("node"), "")
			deleteMachine()
			base, err := client.NewWithWatch(cfg, client.Options{Scheme: k8sClient.Scheme()})
			Expect(err).NotTo(HaveOccurred())
			withoutIPAM := interceptor.NewClient(base, interceptor.Funcs{
				Get: func(ctx context.Context, cl client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
					if _, ok := obj.(*ipamv1.IPAddressClaim); ok {
						return &meta.NoKindMatchError{GroupKind: ipamv1.GroupVersion.WithKind("IPAddressClaim").GroupKind()}
					}
					return cl.Get(ctx, key, obj, opts...)
				},
			})

			_, err = reconcileWith(withoutIPAM)
			Expect(err).NotTo(HaveOccurred())
			Expect(machineGone()).To(BeTrue(), "there is no claim to wait for")
		})

		It("keeps the addresses of a provisioned machine whose host object is gone, and says so on the claim", func() {
			newMachine(networkData("node"), providerID(ns.Name, hostName))
			newClaim("node", b7m)
			deleteMachine()

			_, err := reconcileWith(k8sClient)
			Expect(err).NotTo(HaveOccurred())
			Expect(machineGone()).To(BeTrue())
			expectKept("node")
			Expect(recorder.events).To(HaveLen(1))
			Expect(recorder.events[0].Regarding).To(Equal("*v1beta2.IPAddressClaim/" + machineName + "-node"))
			Expect(recorder.events[0].Note).To(ContainSubstring("host " + ns.Name + "/" + hostName + " may still be on"))
		})

		Context("and it holds another host than the one that got its addresses", func() {
			const goneHost = "gone-host"
			expectKeptForGoneHost := func() {
				claim := getClaim("node")
				Expect(claim.DeletionTimestamp).To(BeNil())
				Expect(claim.OwnerReferences).To(BeEmpty())
				Expect(claim.Annotations).To(HaveKeyWithValue(IPAddressHostAnnotation, ns.Name+"/"+goneHost))
				Expect(recorder.events).To(HaveLen(1))
				Expect(recorder.events[0].Regarding).To(Equal("*v1beta2.IPAddressClaim/"+machineName+"-node"),
					"the host that is released has nothing to do with it")
				Expect(recorder.events[0].Note).To(ContainSubstring("host " + ns.Name + "/" + goneHost + " may still be on"))
			}
			// annotateClaim records the host the way rendering the network data does.
			annotateClaim := func(host string) {
				claim := getClaim("node")
				claim.Annotations = map[string]string{IPAddressHostAnnotation: ns.Name + "/" + host}
				Expect(k8sClient.Update(ctx, claim)).To(Succeed())
			}

			It("keeps the addresses of a provisioned machine, although the host it holds is off", func() {
				newHost(infrav1.StateInUse, true)
				newMachine(networkData("node"), providerID(ns.Name, goneHost))
				newClaim("node", b7m)
				mockRf.PowerState = schemas.OffPowerState
				deleteMachine()

				_, err := reconcileWith(k8sClient)
				Expect(err).NotTo(HaveOccurred())
				Expect(machineGone()).To(BeTrue())
				Expect(consumer()).To(BeNil())
				expectKeptForGoneHost()
			})

			It("keeps the addresses of a machine that failed before it had a providerID", func() {
				newHost(infrav1.StateInUse, true)
				newMachine(networkData("node"), "")
				newClaim("node", b7m)
				annotateClaim(goneHost)
				mockRf.PowerState = schemas.OffPowerState
				deleteMachine()

				_, err := reconcileWith(k8sClient)
				Expect(err).NotTo(HaveOccurred())
				expectKeptForGoneHost()
			})

			It("keeps the addresses of a machine that failed before it had a providerID, and holds no host at all", func() {
				newMachine(networkData("node"), "")
				newClaim("node", b7m)
				annotateClaim(goneHost)
				deleteMachine()

				_, err := reconcileWith(k8sClient)
				Expect(err).NotTo(HaveOccurred())
				Expect(machineGone()).To(BeTrue())
				expectKeptForGoneHost()
			})

			It("gives the addresses back when the host on the claim is the one that is off", func() {
				newHost(infrav1.StateReady, true)
				newMachine(networkData("node"), "")
				newClaim("node", b7m)
				annotateClaim(hostName)
				deleteMachine()

				_, err := reconcileWith(k8sClient)
				Expect(err).NotTo(HaveOccurred())
				Expect(claimGone("node")).To(BeTrue())
			})
		})

		It("keeps the finalizer while a claim cannot be made to stay", func() {
			provisioned(infrav1.StateReady)
			factory = failingBMC(errors.New("connection refused"))
			deleteMachine()
			base, err := client.NewWithWatch(cfg, client.Options{Scheme: k8sClient.Scheme()})
			Expect(err).NotTo(HaveOccurred())
			failing := interceptor.NewClient(base, interceptor.Funcs{
				Patch: func(ctx context.Context, cl client.WithWatch, obj client.Object, p client.Patch, opts ...client.PatchOption) error {
					if obj.GetName() == machineName+"-storage" {
						return apierrors.NewServiceUnavailable("api server unavailable")
					}
					return cl.Patch(ctx, obj, p, opts...)
				},
			})

			_, err = reconcileWith(failing)
			Expect(err).To(MatchError(ContainSubstring("keeping IPAddressClaim ip-machine-storage")))
			Expect(machineGone()).To(BeFalse())
			cond := infraReady()
			Expect(cond.Reason).To(Equal(infrav1.ReleaseIPAddressFailedReason))
			Expect(cond.Message).To(ContainSubstring("keeping IPAddressClaim ip-machine-storage"), "else nothing says why the machine stays")

			_, err = reconcileWith(k8sClient)
			Expect(err).NotTo(HaveOccurred())
			Expect(machineGone()).To(BeTrue())
			expectKept("node")
			expectKept("storage")
			Expect(recorder.events).To(HaveLen(2), "one event per claim, not one per pass")
		})

		It("gives an address back after a failed attempt, although the host is released by then", func() {
			provisioned(infrav1.StateDeploying)
			deleteMachine()
			base, err := client.NewWithWatch(cfg, client.Options{Scheme: k8sClient.Scheme()})
			Expect(err).NotTo(HaveOccurred())
			failing := interceptor.NewClient(base, interceptor.Funcs{
				Delete: func(ctx context.Context, cl client.WithWatch, obj client.Object, opts ...client.DeleteOption) error {
					return apierrors.NewServiceUnavailable("api server unavailable")
				},
			})

			_, err = reconcileWith(failing)
			Expect(err).To(MatchError(ContainSubstring("deleting IPAddressClaim ip-machine-node")))
			Expect(machineGone()).To(BeFalse())
			Expect(consumer()).To(BeNil())
			Expect(getClaim("node").DeletionTimestamp).To(BeNil())

			_, err = reconcileWith(k8sClient)
			Expect(err).NotTo(HaveOccurred())
			Expect(machineGone()).To(BeTrue())
			Expect(claimGone("node")).To(BeTrue(), "the host was off when it was released")
			Expect(claimGone("storage")).To(BeTrue())
			Expect(recorder.events).To(BeEmpty())
		})

		It("leaves another machine's claim alone", func() {
			newMachine(networkData("node"), "")
			other := b7m.DeepCopy()
			other.UID = "11111111-2222-3333-4444-555555555555"
			newClaim("node", other)
			deleteMachine()

			_, err := reconcileWith(k8sClient)
			Expect(err).NotTo(HaveOccurred())
			Expect(machineGone()).To(BeTrue())
			Expect(getClaim("node").OwnerReferences).To(HaveLen(1))
		})

		DescribeTable("leaves the claims to clusterctl on the source side of a move",
			func(withHost bool) {
				if withHost {
					newHost(infrav1.StateReady, true)
				}
				newMachine(networkData("node"), providerID(ns.Name, hostName))
				claim := newClaim("node", b7m)
				base := b7m.DeepCopy()
				b7m.Annotations = map[string]string{clusterctlDeleteForMoveAnnotation: ""}
				Expect(k8sClient.Patch(ctx, b7m, client.MergeFrom(base))).To(Succeed())
				deleteMachine()

				_, err := reconcileWith(k8sClient)
				Expect(err).NotTo(HaveOccurred())
				Expect(machineGone()).To(BeTrue())
				Expect(getClaim("node").ResourceVersion).To(Equal(claim.ResourceVersion))
				Expect(recorder.events).To(BeEmpty())
			},
			Entry("with its host still there", true),
			Entry("with its host moved already", false),
		)
	})

	Context("in the API", func() {
		It("is immutable on a machine, but not on a template", func() {
			newMachine(networkData("node"), "")
			b7m.Spec.NetworkData.Template += "# changed\n"
			Expect(k8sClient.Update(ctx, b7m)).To(MatchError(ContainSubstring("networkData is immutable")))
			b7m.Spec.NetworkData = nil
			Expect(k8sClient.Update(ctx, b7m)).To(MatchError(ContainSubstring("networkData cannot be added or removed")))

			without := &infrav1.Beskar7Machine{ObjectMeta: metav1.ObjectMeta{Name: "without", Namespace: ns.Name}, Spec: minimalImageSpec()}
			Expect(k8sClient.Create(ctx, without)).To(Succeed())
			without.Spec.NetworkData = networkData("node")
			Expect(k8sClient.Update(ctx, without)).To(MatchError(ContainSubstring("networkData cannot be added or removed")))

			tmpl := &infrav1.Beskar7MachineTemplate{ObjectMeta: metav1.ObjectMeta{Name: "template", Namespace: ns.Name}}
			tmpl.Spec.Template.Spec = minimalImageSpec()
			Expect(k8sClient.Create(ctx, tmpl)).To(Succeed())
			for _, nd := range []*infrav1.MachineNetworkData{networkData("node"), networkData("node", "storage"), nil} {
				tmpl.Spec.Template.Spec.NetworkData = nd
				Expect(k8sClient.Update(ctx, tmpl)).To(Succeed(), "Cluster API dry-runs a changed template")
			}
		})

		It("refuses an address name that a template cannot use, a name twice, and a template that is too long", func() {
			create := func(nd *infrav1.MachineNetworkData) error {
				m := &infrav1.Beskar7Machine{ObjectMeta: metav1.ObjectMeta{GenerateName: "invalid-", Namespace: ns.Name}, Spec: minimalImageSpec()}
				m.Spec.NetworkData = nd
				return k8sClient.Create(ctx, m)
			}
			for _, name := range []string{"my-node", "Node", "1node", ""} {
				Expect(create(networkData(name))).To(MatchError(ContainSubstring("spec.networkData.addresses[0].name")), "name %q", name)
			}
			Expect(create(networkData("node", "node"))).To(MatchError(ContainSubstring("Duplicate value")))
			long := networkData()
			long.Template = strings.Repeat("a", maxNetworkDataTemplateBytes+1)
			Expect(create(long)).To(MatchError(ContainSubstring("spec.networkData.template")))
		})
	})
})

func TestIPAddressPrefix(t *testing.T) {
	tests := []struct {
		name string
		spec ipamv1.IPAddressSpec
		want string // empty means not valid
	}{
		{"IPv4", ipamv1.IPAddressSpec{Address: "192.0.2.10", Prefix: ptr.To[int32](24), Gateway: "192.0.2.1"}, "192.0.2.10/24"},
		{"IPv6 without a gateway", ipamv1.IPAddressSpec{Address: "2001:db8::10", Prefix: ptr.To[int32](64)}, "2001:db8::10/64"},
		{"no prefix", ipamv1.IPAddressSpec{Address: "192.0.2.10"}, ""},
		{"a prefix longer than the address", ipamv1.IPAddressSpec{Address: "192.0.2.10", Prefix: ptr.To[int32](64)}, ""},
		{"not an address", ipamv1.IPAddressSpec{Address: "node\"\n", Prefix: ptr.To[int32](24)}, ""},
		{"text in the zone", ipamv1.IPAddressSpec{Address: "fe80::1%\"\nx: y", Prefix: ptr.To[int32](64)}, ""},
		{"text in the zone of the gateway",
			ipamv1.IPAddressSpec{Address: "2001:db8::10", Prefix: ptr.To[int32](64), Gateway: "fe80::1%\"\nx: y"}, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			prefix, ok := ipAddressPrefix(&tt.spec)
			got := ""
			if ok {
				got = prefix.String()
			}
			if got != tt.want {
				t.Fatalf("ipAddressPrefix() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestCheckNetworkDataMessages(t *testing.T) {
	machine := func(name, template string) *infrav1.Beskar7Machine {
		return &infrav1.Beskar7Machine{
			ObjectMeta: metav1.ObjectMeta{Name: name},
			Spec: infrav1.Beskar7MachineSpec{NetworkData: &infrav1.MachineNetworkData{
				Addresses: []infrav1.MachineNetworkAddress{{Name: "node"}}, Template: template,
			}},
		}
	}
	if err := checkNetworkData(machine(strings.Repeat("a", 248), "a")); err != nil {
		t.Errorf("a claim name of 253 characters was refused: %v", err)
	}
	if err := checkNetworkData(machine(strings.Repeat("a", 249), "a")); err == nil {
		t.Error("a claim name of 254 characters was accepted, and the API server would refuse it on every pass")
	}
	err := checkNetworkData(machine("m", "{{"+strings.Repeat("é", 4000)+"}}"))
	if err == nil {
		t.Fatal("an unknown function was accepted")
	}
	if got := len(err.Error()); got > maxInvalidNetworkDataMessage+len("...") {
		t.Errorf("the message is %d bytes long; it repeats the template", got)
	}
}
