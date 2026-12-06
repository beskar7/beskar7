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

	. "github.com/onsi/gomega"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/cluster-api/util/conditions"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	infrav1 "github.com/beskar7/beskar7/api/v1beta2"
)

const (
	layoutTestMachine   = "layout-machine"
	layoutTestB7Cluster = "layout-b7cluster"
)

func TestUnsupportedBootstrapFormat(t *testing.T) {
	cases := map[string]struct {
		data map[string][]byte
		want string
	}{
		"no format key":       {data: map[string][]byte{bootstrapDataSecretKey: []byte("#cloud-config")}},
		"cloud-config":        {data: map[string][]byte{bootstrapFormatSecretKey: []byte(bootstrapFormatCloudConfig)}},
		"empty format":        {data: map[string][]byte{bootstrapFormatSecretKey: nil}},
		"ignition is refused": {data: map[string][]byte{bootstrapFormatSecretKey: []byte("ignition")}, want: "ignition"},
		"anything else":       {data: map[string][]byte{bootstrapFormatSecretKey: []byte("yaml")}, want: "yaml"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			NewWithT(t).Expect(unsupportedBootstrapFormat(tc.data)).To(Equal(tc.want))
		})
	}
}

func TestEffectiveTargetImageLayout(t *testing.T) {
	g := NewWithT(t)
	g.Expect((&infrav1.Beskar7MachineSpec{}).EffectiveTargetImageLayout()).To(Equal(infrav1.TargetImageLayoutKairos))
	g.Expect((&infrav1.Beskar7MachineSpec{TargetImageLayout: infrav1.TargetImageLayoutKairos}).EffectiveTargetImageLayout()).
		To(Equal(infrav1.TargetImageLayoutKairos))
	g.Expect((&infrav1.Beskar7MachineSpec{TargetImageLayout: infrav1.TargetImageLayoutGeneric}).EffectiveTargetImageLayout()).
		To(Equal(infrav1.TargetImageLayoutGeneric))
}

// layoutTestMachines returns a Beskar7Machine with layout and its owner Machine in nodeProviderIDTestCluster.
func layoutTestMachines(layout infrav1.TargetImageLayout) (*infrav1.Beskar7Machine, *clusterv1.Machine) {
	b7m := &infrav1.Beskar7Machine{
		ObjectMeta: metav1.ObjectMeta{Name: layoutTestMachine, Namespace: nodeProviderIDTestNamespace, UID: "layout-uid"},
		Spec:       infrav1.Beskar7MachineSpec{TargetImageLayout: layout},
	}
	machine := &clusterv1.Machine{
		ObjectMeta: metav1.ObjectMeta{Name: layoutTestMachine, Namespace: nodeProviderIDTestNamespace},
		Spec:       clusterv1.MachineSpec{ClusterName: nodeProviderIDTestCluster},
	}
	return b7m, machine
}

func TestEnsureGenericLayoutPrerequisites(t *testing.T) {
	cluster := clusterWith(beskar7ClusterRef(layoutTestB7Cluster), nil)
	cases := map[string]struct {
		layout     infrav1.TargetImageLayout
		providerID string
		flag       bool
		optedIn    bool
		heldHost   bool
		proceed    bool
	}{
		"unset layout is Kairos and never held":    {proceed: true},
		"Kairos is never held":                     {layout: infrav1.TargetImageLayoutKairos, proceed: true},
		"Generic without the manager flag":         {layout: infrav1.TargetImageLayoutGeneric, optedIn: true},
		"Generic without setNodeProviderID":        {layout: infrav1.TargetImageLayoutGeneric, flag: true},
		"Generic with both opt-ins":                {layout: infrav1.TargetImageLayoutGeneric, flag: true, optedIn: true, proceed: true},
		"Generic already provisioned carries on":   {layout: infrav1.TargetImageLayoutGeneric, providerID: "b7://npid/host", proceed: true},
		"Generic holding a host carries on":        {layout: infrav1.TargetImageLayoutGeneric, heldHost: true, proceed: true},
		"Generic without opt-ins and without host": {layout: infrav1.TargetImageLayoutGeneric},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			g := NewWithT(t)
			b7m, machine := layoutTestMachines(tc.layout)
			b7m.Spec.ProviderID = tc.providerID
			objs := []client.Object{cluster.DeepCopy(), beskar7ClusterWith(layoutTestB7Cluster, tc.optedIn)}
			if tc.heldHost {
				host := &infrav1.PhysicalHost{ObjectMeta: metav1.ObjectMeta{Name: "layout-host", Namespace: nodeProviderIDTestNamespace}}
				host.Spec.ConsumerRef = &corev1.ObjectReference{
					Kind: "Beskar7Machine", APIVersion: InfrastructureAPIVersion,
					Name: b7m.Name, Namespace: b7m.Namespace, UID: b7m.UID,
				}
				objs = append(objs, host)
			}
			r := &Beskar7MachineReconciler{
				Client:                fake.NewClientBuilder().WithScheme(nodeProviderIDScheme(t)).WithObjects(objs...).Build(),
				NodeProviderIDEnabled: tc.flag,
			}

			result, proceed, err := r.ensureGenericLayoutPrerequisites(context.Background(), ctrl.Log, b7m, machine)
			g.Expect(err).NotTo(HaveOccurred())
			g.Expect(proceed).To(Equal(tc.proceed))
			reason := conditions.GetReason(b7m, infrav1.InfrastructureReadyCondition)
			if tc.proceed {
				g.Expect(result.IsZero()).To(BeTrue())
				g.Expect(reason).NotTo(Equal(infrav1.NodeProviderIDRequiredReason))
				return
			}
			g.Expect(result.RequeueAfter).To(Equal(nodeProviderIDRequiredRequeue))
			g.Expect(reason).To(Equal(infrav1.NodeProviderIDRequiredReason))
		})
	}
}

func TestEnsureGenericLayoutPrerequisites_ClearsTheWaitOnceOptedIn(t *testing.T) {
	g := NewWithT(t)
	b7m, machine := layoutTestMachines(infrav1.TargetImageLayoutGeneric)
	r := &Beskar7MachineReconciler{
		Client: fake.NewClientBuilder().WithScheme(nodeProviderIDScheme(t)).
			WithObjects(clusterWith(beskar7ClusterRef(layoutTestB7Cluster), nil), beskar7ClusterWith(layoutTestB7Cluster, true)).Build(),
	}

	_, proceed, err := r.ensureGenericLayoutPrerequisites(context.Background(), ctrl.Log, b7m, machine)
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(proceed).To(BeFalse())
	g.Expect(conditions.GetReason(b7m, infrav1.InfrastructureReadyCondition)).To(Equal(infrav1.NodeProviderIDRequiredReason))

	r.NodeProviderIDEnabled = true
	_, proceed, err = r.ensureGenericLayoutPrerequisites(context.Background(), ctrl.Log, b7m, machine)
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(proceed).To(BeTrue())
	g.Expect(conditions.Has(b7m, infrav1.InfrastructureReadyCondition)).To(BeFalse())
}

func TestEnsureBootstrapDataReady_RefusesAFormatNoLayoutPlaces(t *testing.T) {
	const dataSecret = "layout-bootstrap-data"
	cases := map[string]struct {
		format   string
		terminal bool
	}{
		"no format key":       {},
		"cloud-config":        {format: bootstrapFormatCloudConfig},
		"ignition is refused": {format: "ignition", terminal: true},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			g := NewWithT(t)
			b7m, machine := layoutTestMachines(infrav1.TargetImageLayoutGeneric)
			machine.Spec.Bootstrap.DataSecretName = ptr.To(dataSecret)
			data := map[string][]byte{bootstrapDataSecretKey: []byte("#cloud-config\n")}
			if tc.format != "" {
				data[bootstrapFormatSecretKey] = []byte(tc.format)
			}
			secret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: dataSecret, Namespace: b7m.Namespace}, Data: data}
			r := &Beskar7MachineReconciler{Client: fake.NewClientBuilder().WithScheme(nodeProviderIDScheme(t)).WithObjects(secret).Build()}

			result, err := r.ensureBootstrapDataReady(context.Background(), ctrl.Log, b7m, machine)
			g.Expect(err).NotTo(HaveOccurred())
			g.Expect(result.IsZero()).To(BeTrue())
			g.Expect(isTerminallyFailed(b7m)).To(Equal(tc.terminal))
			wantReason := infrav1.BootstrapDataReadyReason
			if tc.terminal {
				wantReason = infrav1.BootstrapFormatUnsupportedReason
			}
			g.Expect(conditions.GetReason(b7m, infrav1.BootstrapDataReadyCondition)).To(Equal(wantReason))
		})
	}
}
