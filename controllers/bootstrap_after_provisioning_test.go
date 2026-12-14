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

// A provisioned machine no longer needs its bootstrap data, so a change to that
// Secret must not fail a serving node, which a MachineHealthCheck would then remediate.
var _ = Describe("A provisioned Beskar7Machine whose bootstrap data changes", func() {
	const (
		machineName    = "provisioned-bootstrap-machine"
		hostName       = "provisioned-bootstrap-host"
		clusterName    = "provisioned-bootstrap-cluster"
		dataSecretName = "provisioned-bootstrap-data"
	)

	var (
		ns         *corev1.Namespace
		machineKey client.ObjectKey
		secretKey  client.ObjectKey
		r          *Beskar7MachineReconciler
	)

	BeforeEach(func() {
		ns = &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{GenerateName: "provisioned-bootstrap-"}}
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
				Name: machineName, Namespace: ns.Name,
				Labels: map[string]string{clusterv1.ClusterNameLabel: clusterName},
			},
			Spec: clusterv1.MachineSpec{
				ClusterName: clusterName,
				InfrastructureRef: clusterv1.ContractVersionedObjectReference{
					APIGroup: infrav1.GroupVersion.Group, Kind: "Beskar7Machine", Name: machineName,
				},
				Bootstrap: clusterv1.Bootstrap{DataSecretName: ptr.To(dataSecretName)},
			},
		}
		Expect(k8sClient.Create(ctx, capiMachine)).To(Succeed())
		Expect(k8sClient.Create(ctx, &infrav1.Beskar7Machine{
			ObjectMeta: metav1.ObjectMeta{
				Name: machineName, Namespace: ns.Name,
				Labels: map[string]string{clusterv1.ClusterNameLabel: clusterName},
				OwnerReferences: []metav1.OwnerReference{{
					APIVersion: clusterv1.GroupVersion.String(), Kind: "Machine",
					Name: capiMachine.Name, UID: capiMachine.UID,
				}},
			},
			Spec: infrav1.Beskar7MachineSpec{
				InspectionImageURL: "https://boot.example.com/inspect",
				TargetImageURL:     "https://boot.example.com/image.raw",
				TargetImageDigest:  bootTestDigest,
			},
		})).To(Succeed())

		machineKey = client.ObjectKey{Namespace: ns.Name, Name: machineName}
		secretKey = client.ObjectKey{Namespace: ns.Name, Name: dataSecretName}
		r = &Beskar7MachineReconciler{
			Client: k8sClient, Scheme: k8sClient.Scheme(),
			Log:                  ctrl.Log.WithName("provisioned-bootstrap"),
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
	// provision reconciles the machine against a Ready host until it is provisioned.
	provision := func() {
		provisioningHost(ns.Name, hostName, machineName, infrav1.StateReady, nil)
		for range 4 {
			reconcileMachine()
			if getMachine().Spec.ProviderID != "" {
				break
			}
		}
		Expect(getMachine().Spec.ProviderID).NotTo(BeEmpty(), "the fixture must reach a provisioned machine")
		Expect(ptr.Deref(getMachine().Status.Phase, "")).To(Equal(infrav1.PhaseProvisioned))
	}
	expectStillServing := func() {
		for range 2 {
			reconcileMachine()
		}
		machine := getMachine()
		Expect(isTerminallyFailed(machine)).To(BeFalse(), "a serving node must not fail on a bootstrap Secret change")
		Expect(ptr.Deref(machine.Status.Phase, "")).To(Equal(infrav1.PhaseProvisioned))
		Expect(conditions.IsTrue(machine, infrav1.InfrastructureReadyCondition)).To(BeTrue())
	}

	It("keeps serving when the Secret is deleted", func() {
		provision()
		Expect(k8sClient.Delete(ctx, &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: secretKey.Name, Namespace: secretKey.Namespace},
		})).To(Succeed())
		expectStillServing()
	})

	It("keeps serving a Generic machine when the Secret's format changes to one the config drive cannot place", func() {
		recreateWithLayout(machineKey, infrav1.TargetImageLayoutGeneric)
		provision()
		secret := &corev1.Secret{}
		Expect(k8sClient.Get(ctx, secretKey, secret)).To(Succeed())
		secret.Data[bootstrapFormatSecretKey] = []byte("ignition")
		Expect(k8sClient.Update(ctx, secret)).To(Succeed())
		expectStillServing()
	})
})
