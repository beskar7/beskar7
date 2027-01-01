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

	infrav1 "github.com/beskar7/beskar7/api/v1beta2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
)

func TestPhysicalHostPCILabelPredicate(t *testing.T) {
	report := pciLabelTestReport(pciLabelTestGPU("0000:17:00.0", pciTestDeviceID))
	changedReport := pciLabelTestReport(pciLabelTestGPU(
		"0000:17:00.0", pciTestDeviceID,
	))
	changedReport.PCIDevices = append(
		changedReport.PCIDevices,
		pciLabelTestGPU("0000:18:00.0", pciLabelTestSecondDeviceID),
	)
	errorReport := report.DeepCopy()
	errorReport.PCIDevicesError = "entry 1: bad"
	manufacturerReport := report.DeepCopy()
	manufacturerReport.Manufacturer = "other"

	hostWith := func(h *infrav1.PhysicalHost, labels, annotations map[string]string) *infrav1.PhysicalHost {
		copyHost := h.DeepCopy()
		copyHost.Labels = labels
		copyHost.Annotations = annotations
		return copyHost
	}
	uninspected := pciLabelTestHost(pciLabelTestHostName, nil)
	inspected := pciLabelTestHost(pciLabelTestHostName, report)

	cases := []struct {
		name      string
		objectOld client.Object
		objectNew client.Object
		want      bool
	}{
		{
			name:      "inspection report appears",
			objectOld: uninspected,
			objectNew: inspected,
			want:      true,
		},
		{
			name:      "inspection report disappears",
			objectOld: inspected,
			objectNew: uninspected,
			want:      true,
		},
		{
			name:      "PCI devices change",
			objectOld: inspected,
			objectNew: pciLabelTestHost(pciLabelTestHostName, changedReport),
			want:      true,
		},
		{
			name:      "PCI devices error changes",
			objectOld: inspected,
			objectNew: pciLabelTestHost(pciLabelTestHostName, errorReport),
			want:      true,
		},
		{
			name:      "prefix label added",
			objectOld: inspected,
			objectNew: hostWith(inspected, map[string]string{pciLabelTestKey(pciLabelTestH100Name): "1"}, nil),
			want:      true,
		},
		{
			name:      "prefix label removed",
			objectOld: hostWith(inspected, map[string]string{pciLabelTestKey(pciLabelTestH100Name): "1"}, nil),
			objectNew: inspected,
			want:      true,
		},
		{
			name:      "prefix label value changes",
			objectOld: hostWith(inspected, map[string]string{pciLabelTestKey(pciLabelTestH100Name): "1"}, nil),
			objectNew: hostWith(inspected, map[string]string{pciLabelTestKey(pciLabelTestH100Name): "2"}, nil),
			want:      true,
		},
		{
			name:      "unrelated label changes",
			objectOld: hostWith(inspected, map[string]string{pciLabelTestUnrelatedLabel: "a"}, nil),
			objectNew: hostWith(inspected, map[string]string{pciLabelTestUnrelatedLabel: "b"}, nil),
			want:      false,
		},
		{
			name:      "unrelated inspection report field changes",
			objectOld: inspected,
			objectNew: pciLabelTestHost(pciLabelTestHostName, manufacturerReport),
			want:      false,
		},
		{
			name:      "no relevant changes",
			objectOld: inspected,
			objectNew: inspected.DeepCopy(),
			want:      false,
		},
		{
			name:      "host is paused",
			objectOld: inspected,
			objectNew: hostWith(inspected, nil, map[string]string{clusterv1.PausedAnnotation: "true"}),
			want:      true,
		},
		{
			name:      "host is unpaused",
			objectOld: hostWith(inspected, nil, map[string]string{clusterv1.PausedAnnotation: "true"}),
			objectNew: inspected,
			want:      true,
		},
	}

	p := physicalHostPCILabelPredicate()
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			g := NewWithT(t)
			got := p.Update(event.UpdateEvent{ObjectOld: tc.objectOld, ObjectNew: tc.objectNew})
			g.Expect(got).To(Equal(tc.want))
		})
	}

	t.Run("create", func(t *testing.T) {
		g := NewWithT(t)
		g.Expect(p.Create(event.CreateEvent{Object: inspected})).To(BeTrue())
		g.Expect(p.Create(event.CreateEvent{Object: uninspected})).To(BeFalse())
	})
}

func TestPCILabelConfigMapPredicate(t *testing.T) {
	g := NewWithT(t)
	p := pciLabelConfigMapPredicate(pciLabelTestConfigMapKey())

	data := map[string]string{"10de-2331": pciLabelTestH100Name}
	changedData := map[string]string{"10de-2331": "nvidia-h200"}
	otherName := pciLabelTestConfigMap(data)
	otherName.Name = pciLabelTestOtherConfigMapName
	otherNamespace := pciLabelTestConfigMap(data)
	otherNamespace.Namespace = "other-ns"

	g.Expect(p.Create(event.CreateEvent{Object: pciLabelTestConfigMap(data)})).To(BeTrue())
	g.Expect(p.Create(event.CreateEvent{Object: otherName})).To(BeFalse())
	g.Expect(p.Create(event.CreateEvent{Object: otherNamespace})).To(BeFalse())

	g.Expect(p.Delete(event.DeleteEvent{Object: pciLabelTestConfigMap(data)})).To(BeTrue())
	g.Expect(p.Delete(event.DeleteEvent{Object: otherName})).To(BeFalse())

	g.Expect(p.Update(event.UpdateEvent{
		ObjectOld: pciLabelTestConfigMap(data),
		ObjectNew: pciLabelTestConfigMap(changedData),
	})).To(BeTrue())

	updatedSame := pciLabelTestConfigMap(data)
	updatedSame.Labels = map[string]string{"changed": "yes"}
	g.Expect(p.Update(event.UpdateEvent{
		ObjectOld: pciLabelTestConfigMap(data),
		ObjectNew: updatedSame,
	})).To(BeFalse())

	otherUpdated := pciLabelTestConfigMap(changedData)
	otherUpdated.Name = pciLabelTestOtherConfigMapName
	g.Expect(p.Update(event.UpdateEvent{
		ObjectOld: otherName,
		ObjectNew: otherUpdated,
	})).To(BeFalse())
}

func TestConfigMapToPhysicalHosts_ListsOnlyInspectedHosts(t *testing.T) {
	g := NewWithT(t)
	inspected := pciLabelTestHost("inspected", pciLabelTestReport(
		pciLabelTestGPU("0000:17:00.0", pciTestDeviceID),
	))
	emptyReport := pciLabelTestHost("empty-report", &infrav1.InspectionReport{})
	uninspected := pciLabelTestHost("uninspected", nil)
	otherNamespace := pciLabelTestHost("other-ns-host", pciLabelTestReport(
		pciLabelTestGPU("0000:17:00.0", pciTestDeviceID),
	))
	otherNamespace.Namespace = "other-ns"

	c := fake.NewClientBuilder().
		WithScheme(newSchemeForTest(t)).
		WithObjects(inspected, emptyReport, uninspected, otherNamespace).
		Build()
	r := pciLabelTestReconciler(c, &captureRecorder{})

	got := r.ConfigMapToPhysicalHosts(context.Background(), pciLabelTestConfigMap(nil))
	g.Expect(got).To(ConsistOf(
		reconcile.Request{NamespacedName: types.NamespacedName{Namespace: pciLabelTestNamespace, Name: "inspected"}},
		reconcile.Request{NamespacedName: types.NamespacedName{Namespace: pciLabelTestNamespace, Name: "empty-report"}},
		reconcile.Request{NamespacedName: types.NamespacedName{Namespace: "other-ns", Name: "other-ns-host"}},
	))

	g.Expect(r.ConfigMapToPhysicalHosts(context.Background(), &corev1.Secret{})).To(BeEmpty())
}
