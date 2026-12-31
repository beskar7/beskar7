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
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/cluster-api/util/conditions"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/config"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"

	infrav1 "github.com/beskar7/beskar7/api/v1beta2"
	internalredfish "github.com/beskar7/beskar7/internal/redfish"
)

// These specs run the Beskar7Machine controller in a manager: the claim lists hosts through a cache index, and the
// host watch is what brings a waiting machine back.
var _ = Describe("A provisioned Beskar7Machine whose PhysicalHost is gone", func() {
	const (
		machineName = "missing-host-machine"
		hostName    = "missing-host"
		spareName   = "spare-host"
	)

	var (
		ns         *corev1.Namespace
		machineKey client.ObjectKey
		hostKey    client.ObjectKey
		spareKey   client.ObjectKey
		reconciler *Beskar7MachineReconciler
	)

	createHost := func(host *infrav1.PhysicalHost, state string) {
		Expect(k8sClient.Create(ctx, host)).To(Succeed())
		host.Status.State = state
		host.Status.Ready = true
		Expect(k8sClient.Status().Update(ctx, host)).To(Succeed())
	}

	associated := func(g Gomega) *metav1.Condition {
		m := &infrav1.Beskar7Machine{}
		g.Expect(k8sClient.Get(ctx, machineKey, m)).To(Succeed())
		cond := conditions.Get(m, infrav1.PhysicalHostAssociatedCondition)
		g.Expect(cond).NotTo(BeNil())
		return cond
	}

	expectAssociated := func() {
		GinkgoHelper()
		Eventually(func(g Gomega) {
			g.Expect(associated(g).Status).To(Equal(metav1.ConditionTrue))
		}).WithTimeout(10 * time.Second).Should(Succeed())
	}

	expectWaitingForHost := func() {
		GinkgoHelper()
		Eventually(func(g Gomega) {
			cond := associated(g)
			g.Expect(cond.Status).To(Equal(metav1.ConditionFalse))
			g.Expect(cond.Reason).To(Equal(infrav1.WaitingForPhysicalHostReason))
			g.Expect(cond.Message).To(ContainSubstring(providerID(ns.Name, hostName)))
		}).WithTimeout(10 * time.Second).Should(Succeed())
	}

	expectSpareFree := func() {
		GinkgoHelper()
		Consistently(func(g Gomega) {
			g.Expect(getPhysicalHost(spareKey).Spec.ConsumerRef).To(BeNil(),
				"a provisioned machine must not claim a second host")
		}).WithTimeout(2 * time.Second).Should(Succeed())
	}

	BeforeEach(func() {
		ns = &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{GenerateName: "missing-host-"}}
		Expect(k8sClient.Create(ctx, ns)).To(Succeed())
		Expect(k8sClient.Create(ctx, bmcCredentialsSecret(ns.Name))).To(Succeed())
		machineKey = client.ObjectKey{Namespace: ns.Name, Name: machineName}
		hostKey = client.ObjectKey{Namespace: ns.Name, Name: hostName}
		spareKey = client.ObjectKey{Namespace: ns.Name, Name: spareName}

		mgr, err := ctrl.NewManager(cfg, ctrl.Options{
			Scheme:                 k8sClient.Scheme(),
			Metrics:                metricsserver.Options{BindAddress: "0"},
			HealthProbeBindAddress: "0",
			Controller:             config.Controller{SkipNameValidation: ptr.To(true)},
		})
		Expect(err).NotTo(HaveOccurred())
		reconciler = &Beskar7MachineReconciler{
			Client: mgr.GetClient(), Scheme: mgr.GetScheme(), Log: ctrl.Log.WithName("missing-host"),
			RedfishClientFactory: func(context.Context, string, string, string, bool, []byte) (internalredfish.Client, error) {
				return internalredfish.NewMockClient(), nil
			},
		}
		Expect(reconciler.SetupWithManager(mgr)).To(Succeed())
		mgrCtx, stop := context.WithCancel(ctx)
		stopped := make(chan struct{})
		go func() {
			defer GinkgoRecover()
			defer close(stopped)
			Expect(mgr.Start(mgrCtx)).To(Succeed())
		}()
		DeferCleanup(func() {
			stop()
			Eventually(stopped).WithTimeout(30 * time.Second).Should(BeClosed())
			m := &infrav1.Beskar7Machine{}
			Expect(k8sClient.Get(ctx, machineKey, m)).To(Succeed())
			base := m.DeepCopy()
			m.Finalizers = nil
			Expect(k8sClient.Patch(ctx, m, client.MergeFrom(base))).To(Succeed())
			Expect(k8sClient.Delete(ctx, ns)).To(Succeed())
		})
		Expect(mgr.GetCache().WaitForCacheSync(mgrCtx)).To(BeTrue())

		createHost(claimedPhysicalHost(ns.Name, hostName, machineName), infrav1.StateReady)

		cluster := &clusterv1.Cluster{
			ObjectMeta: metav1.ObjectMeta{Name: "missing-host-cluster", Namespace: ns.Name},
			Spec:       clusterv1.ClusterSpec{Paused: ptr.To(false)},
		}
		Expect(k8sClient.Create(ctx, cluster)).To(Succeed())
		capiMachine := &clusterv1.Machine{
			ObjectMeta: metav1.ObjectMeta{
				Name: machineName, Namespace: ns.Name,
				Labels: map[string]string{clusterv1.ClusterNameLabel: cluster.Name},
			},
			Spec: clusterv1.MachineSpec{
				ClusterName: cluster.Name,
				InfrastructureRef: clusterv1.ContractVersionedObjectReference{
					APIGroup: infrav1.GroupVersion.Group, Kind: "Beskar7Machine", Name: machineName,
				},
				Bootstrap: clusterv1.Bootstrap{DataSecretName: ptr.To("missing-host-bootstrap")},
			},
		}
		Expect(k8sClient.Create(ctx, capiMachine)).To(Succeed())
		spec := minimalImageSpec()
		spec.ProviderID = providerID(ns.Name, hostName)
		Expect(k8sClient.Create(ctx, &infrav1.Beskar7Machine{
			ObjectMeta: metav1.ObjectMeta{
				Name: machineName, Namespace: ns.Name,
				Finalizers: []string{Beskar7MachineFinalizer},
				Labels:     map[string]string{clusterv1.ClusterNameLabel: cluster.Name},
				OwnerReferences: []metav1.OwnerReference{{
					APIVersion: clusterv1.GroupVersion.String(), Kind: "Machine",
					Name: capiMachine.Name, UID: capiMachine.UID,
				}},
			},
			Spec: spec,
		})).To(Succeed())
		expectAssociated()

		spare := claimedPhysicalHost(ns.Name, spareName, "")
		spare.Spec.ConsumerRef = nil
		createHost(spare, infrav1.StateAvailable)
	})

	It("waits for that host, leaves an Available one alone, and recovers when the host is back", func() {
		Expect(k8sClient.Delete(ctx, getPhysicalHost(hostKey))).To(Succeed())

		expectWaitingForHost()
		expectSpareFree()

		createHost(claimedPhysicalHost(ns.Name, hostName, machineName), infrav1.StateReady)
		expectAssociated()
		expectSpareFree()
	})

	It("does not take a host of the same name for its own when another machine claimed it", func() {
		Expect(k8sClient.Delete(ctx, getPhysicalHost(hostKey))).To(Succeed())
		expectWaitingForHost()

		createHost(claimedPhysicalHost(ns.Name, hostName, "another-machine"), infrav1.StateReady)

		// Asked directly: that host does not wake this machine.
		m := &infrav1.Beskar7Machine{}
		Eventually(func(g Gomega) {
			g.Expect(reconciler.Get(ctx, machineKey, m)).To(Succeed())
			cached := &infrav1.PhysicalHost{}
			g.Expect(reconciler.Get(ctx, hostKey, cached)).To(Succeed())
			g.Expect(cached.Spec.ConsumerRef.Name).To(Equal("another-machine"))
		}).WithTimeout(10 * time.Second).Should(Succeed())
		host, _, err := reconciler.findAndClaimOrGetAssociatedHost(ctx, reconciler.Log, m, nil)
		Expect(err).To(MatchError(errProviderIDHostMissing))
		Expect(host).To(BeNil())
		expectSpareFree()
	})
})
