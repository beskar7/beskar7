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
	infrav1 "github.com/beskar7/beskar7/api/v1beta2"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/cluster-api/util/conditions"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

var _ = Describe("A Generic Beskar7Machine whose owner Machine name is not a DNS label", func() {
	const (
		b7MachineName  = "dotted-owner-b7m"
		hostName       = "dotted-owner-host"
		clusterName    = "dotted-owner-cluster"
		dataSecretName = "dotted-owner-bootstrap-data"
	)

	var (
		ns         *corev1.Namespace
		hostKey    client.ObjectKey
		machineKey client.ObjectKey
		r          *Beskar7MachineReconciler
	)

	BeforeEach(func() {
		ns = &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{GenerateName: "dotted-owner-"}}
		Expect(k8sClient.Create(ctx, ns)).To(Succeed())
		Expect(k8sClient.Create(ctx, bmcCredentialsSecret(ns.Name))).To(Succeed())
		Expect(k8sClient.Create(ctx, &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: dataSecretName, Namespace: ns.Name},
			Data:       map[string][]byte{bootstrapDataSecretKey: []byte("#cloud-config\n")},
		})).To(Succeed())

		Expect(k8sClient.Create(ctx, &clusterv1.Cluster{
			ObjectMeta: metav1.ObjectMeta{Name: clusterName, Namespace: ns.Name},
			Spec:       clusterv1.ClusterSpec{Paused: ptr.To(false)},
		})).To(Succeed())
		capiMachine := &clusterv1.Machine{
			ObjectMeta: metav1.ObjectMeta{
				Name: genericBootDottedOwnerMachine, Namespace: ns.Name,
				Labels: map[string]string{clusterv1.ClusterNameLabel: clusterName},
			},
			Spec: clusterv1.MachineSpec{
				ClusterName: clusterName,
				InfrastructureRef: clusterv1.ContractVersionedObjectReference{
					APIGroup: infrav1.GroupVersion.Group, Kind: "Beskar7Machine", Name: b7MachineName,
				},
				Bootstrap: clusterv1.Bootstrap{DataSecretName: ptr.To(dataSecretName)},
			},
		}
		Expect(k8sClient.Create(ctx, capiMachine)).To(Succeed())
		Expect(k8sClient.Create(ctx, &infrav1.Beskar7Machine{
			ObjectMeta: metav1.ObjectMeta{
				Name: b7MachineName, Namespace: ns.Name,
				Labels: map[string]string{clusterv1.ClusterNameLabel: clusterName},
				OwnerReferences: []metav1.OwnerReference{{
					APIVersion: clusterv1.GroupVersion.String(), Kind: "Machine",
					Name: capiMachine.Name, UID: capiMachine.UID,
				}},
			},
			Spec: infrav1.Beskar7MachineSpec{
				InspectionImageURL: "https://boot.example.com/inspect",
				TargetImageURL:     "https://boot.example.com/ubuntu.raw",
				TargetImageDigest:  bootTestDigest,
				TargetImageLayout:  infrav1.TargetImageLayoutGeneric,
			},
		})).To(Succeed())

		host := &infrav1.PhysicalHost{
			ObjectMeta: metav1.ObjectMeta{Name: hostName, Namespace: ns.Name},
			Spec: infrav1.PhysicalHostSpec{
				RedfishConnection: infrav1.RedfishConnection{Address: "https://192.0.2.60", CredentialsSecretRef: "bmc-credentials"},
			},
		}
		Expect(k8sClient.Create(ctx, host)).To(Succeed())
		host.Status.State = infrav1.StateAvailable
		host.Status.Ready = true
		Expect(k8sClient.Status().Update(ctx, host)).To(Succeed())

		hostKey = client.ObjectKeyFromObject(host)
		machineKey = client.ObjectKey{Namespace: ns.Name, Name: b7MachineName}
		r = &Beskar7MachineReconciler{
			Client: k8sClient, Scheme: k8sClient.Scheme(),
			Log:                  ctrl.Log.WithName("dotted-owner"),
			RedfishClientFactory: reachableBMC(),
		}
	})

	AfterEach(func() {
		Expect(k8sClient.Delete(ctx, ns)).To(Succeed())
	})

	getMachine := func() *infrav1.Beskar7Machine {
		machine := &infrav1.Beskar7Machine{}
		Expect(k8sClient.Get(ctx, machineKey, machine)).To(Succeed())
		return machine
	}
	reconcileMachine := func() {
		_, err := r.Reconcile(ctx, ctrl.Request{NamespacedName: machineKey})
		Expect(err).NotTo(HaveOccurred())
	}

	It("fails terminally through Reconcile, claims nothing, and stays failed on the next pass", func() {
		for range 3 {
			reconcileMachine()
			if isTerminallyFailed(getMachine()) {
				break
			}
		}
		failed := getMachine()
		Expect(isTerminallyFailed(failed)).To(BeTrue(), "the deferred patch must store Phase=Failed")
		Expect(conditions.GetReason(failed, infrav1.InfrastructureReadyCondition)).To(Equal(infrav1.InvalidMachineHostnameReason))
		Expect(getPhysicalHost(hostKey).Spec.ConsumerRef).To(BeNil(), "nothing may be claimed on the way to a terminal failure")

		reconcileMachine()
		Expect(isTerminallyFailed(getMachine())).To(BeTrue(), "the next pass skips the failed machine")
		Expect(getPhysicalHost(hostKey).Spec.ConsumerRef).To(BeNil())
	})
})
