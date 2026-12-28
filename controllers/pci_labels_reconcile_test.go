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
	"testing"

	infrav1 "github.com/beskar7/beskar7/api/v1beta2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
)

func TestReconcilePCILabels_AppliesCountsAndPreservesOtherLabels(t *testing.T) {
	g := NewWithT(t)
	host := pciLabelTestHost(pciLabelTestHostName, pciLabelTestReport(
		pciLabelTestGPU("0000:17:00.0", pciTestDeviceID),
		pciLabelTestGPU("0000:18:00.0", pciLabelTestSecondDeviceID),
		recordedPCIDevice("0000:17:00.1", goldenNVIDIAVendorID, "22ba", "040300"),
		recordedPCIDevice(pciTestVFAddress, pciTestMellanoxVendorID, pciTestVFDeviceID, pciTestEthernetClassCode),
	))
	host.Labels = map[string]string{
		pciLabelTestUnrelatedLabel:      pciLabelTestUnrelatedLabelValue,
		pciLabelTestOtherPrefixLabel:    pciLabelTestOtherPrefixLabelVal,
		poolLabelKey("pools"):           "",
		pciLabelTestKey("old-gpu-name"): "9",
	}
	cm := pciLabelTestConfigMap(map[string]string{
		"10de-2331": pciLabelTestH100Name,
		"10de-2330": pciLabelTestH100Name,
		"10de-22ba": "nvidia-audio",
		"15b3-101e": "mellanox-dpu",
	})
	c := fake.NewClientBuilder().WithScheme(newSchemeForTest(t)).WithObjects(host, cm).Build()
	rec := &captureRecorder{}
	r := pciLabelTestReconciler(c, rec)

	result, err := r.Reconcile(context.Background(), pciLabelTestRequest(pciLabelTestHostName))
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(result).To(Equal(ctrl.Result{}))

	got := getPCILabelTestHost(t, c, pciLabelTestHostName)
	g.Expect(got.Labels).To(Equal(map[string]string{
		pciLabelTestUnrelatedLabel:            pciLabelTestUnrelatedLabelValue,
		pciLabelTestOtherPrefixLabel:          pciLabelTestOtherPrefixLabelVal,
		poolLabelKey("pools"):                 "",
		pciLabelTestKey(pciLabelTestH100Name): "2",
	}))
	g.Expect(got.Status.InspectionReport).To(Equal(host.Status.InspectionReport))
	g.Expect(rec.withReason(eventPCILabelConfigMapInvalid)).To(BeEmpty())
}

func TestReconcilePCILabels_NoPatchWhenLabelsMatch(t *testing.T) {
	g := NewWithT(t)
	host := pciLabelTestHost(pciLabelTestHostName, pciLabelTestReport(
		pciLabelTestGPU("0000:17:00.0", pciTestDeviceID),
		pciLabelTestGPU("0000:18:00.0", pciLabelTestSecondDeviceID),
	))
	host.Labels = map[string]string{
		pciLabelTestUnrelatedLabel:            pciLabelTestUnrelatedLabelValue,
		pciLabelTestKey(pciLabelTestH100Name): "2",
	}
	cm := pciLabelTestConfigMap(map[string]string{
		"10de-2331": pciLabelTestH100Name,
		"10de-2330": pciLabelTestH100Name,
	})

	patches := 0
	c := fake.NewClientBuilder().
		WithScheme(newSchemeForTest(t)).
		WithObjects(host, cm).
		WithInterceptorFuncs(interceptor.Funcs{
			Patch: func(
				ctx context.Context,
				cl client.WithWatch,
				obj client.Object,
				patch client.Patch,
				opts ...client.PatchOption,
			) error {
				patches++
				return cl.Patch(ctx, obj, patch, opts...)
			},
		}).
		Build()
	r := pciLabelTestReconciler(c, &captureRecorder{})

	_, err := r.Reconcile(context.Background(), pciLabelTestRequest(pciLabelTestHostName))
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(patches).To(BeZero())
}

func TestReconcilePCILabels_ClearsStalePrefixLabels(t *testing.T) {
	cases := []struct {
		name   string
		report *infrav1.InspectionReport
		cm     *corev1.ConfigMap
	}{
		{
			name:   "no inspection report",
			report: nil,
			cm:     pciLabelTestConfigMap(map[string]string{"10de-2331": pciLabelTestH100Name}),
		},
		{
			name:   "empty inspection report",
			report: &infrav1.InspectionReport{},
			cm:     pciLabelTestConfigMap(map[string]string{"10de-2331": pciLabelTestH100Name}),
		},
		{
			name: "discarded PCI device list",
			report: &infrav1.InspectionReport{
				PCIDevices:      []infrav1.PCIDevice{pciLabelTestGPU("0000:17:00.0", pciTestDeviceID)},
				PCIDevicesError: "entry 1: bad",
			},
			cm: pciLabelTestConfigMap(map[string]string{"10de-2331": pciLabelTestH100Name}),
		},
		{
			name:   "missing ConfigMap",
			report: pciLabelTestReport(pciLabelTestGPU("0000:17:00.0", pciTestDeviceID)),
			cm:     nil,
		},
		{
			name:   "device no longer mapped",
			report: pciLabelTestReport(pciLabelTestGPU("0000:17:00.0", pciTestDeviceID)),
			cm:     pciLabelTestConfigMap(map[string]string{"1da3-1020": pciLabelTestGaudiName}),
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			g := NewWithT(t)
			host := pciLabelTestHost(pciLabelTestHostName, tc.report)
			host.Labels = map[string]string{
				pciLabelTestKey(pciLabelTestH100Name): "2",
				pciLabelTestKey("stale-other"):        "1",
				pciLabelTestUnrelatedLabel:            pciLabelTestUnrelatedLabelValue,
			}
			objects := []client.Object{host}
			if tc.cm != nil {
				objects = append(objects, tc.cm)
			}
			c := fake.NewClientBuilder().WithScheme(newSchemeForTest(t)).WithObjects(objects...).Build()
			r := pciLabelTestReconciler(c, &captureRecorder{})

			_, err := r.Reconcile(context.Background(), pciLabelTestRequest(pciLabelTestHostName))
			g.Expect(err).NotTo(HaveOccurred())

			got := getPCILabelTestHost(t, c, pciLabelTestHostName)
			g.Expect(got.Labels).To(Equal(map[string]string{
				pciLabelTestUnrelatedLabel: pciLabelTestUnrelatedLabelValue,
			}))
		})
	}
}

func TestReconcilePCILabels_FollowsConfigMapChange(t *testing.T) {
	g := NewWithT(t)
	host := pciLabelTestHost(pciLabelTestHostName, pciLabelTestReport(
		pciLabelTestGPU("0000:17:00.0", pciTestDeviceID),
	))
	cm := pciLabelTestConfigMap(map[string]string{"10de-2331": pciLabelTestH100Name})
	c := fake.NewClientBuilder().WithScheme(newSchemeForTest(t)).WithObjects(host, cm).Build()
	r := pciLabelTestReconciler(c, &captureRecorder{})

	_, err := r.Reconcile(context.Background(), pciLabelTestRequest(pciLabelTestHostName))
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(getPCILabelTestHost(t, c, pciLabelTestHostName).Labels).To(Equal(map[string]string{
		pciLabelTestKey(pciLabelTestH100Name): "1",
	}))

	current := &corev1.ConfigMap{}
	g.Expect(c.Get(context.Background(), pciLabelTestConfigMapKey(), current)).To(Succeed())
	current.Data = map[string]string{"10de-2331": "nvidia-h200"}
	g.Expect(c.Update(context.Background(), current)).To(Succeed())

	_, err = r.Reconcile(context.Background(), pciLabelTestRequest(pciLabelTestHostName))
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(getPCILabelTestHost(t, c, pciLabelTestHostName).Labels).To(Equal(map[string]string{
		pciLabelTestKey("nvidia-h200"): "1",
	}))
}

func TestReconcilePCILabels_ConfigMapReadErrorLeavesLabels(t *testing.T) {
	g := NewWithT(t)
	host := pciLabelTestHost(pciLabelTestHostName, pciLabelTestReport(
		pciLabelTestGPU("0000:17:00.0", pciTestDeviceID),
	))
	host.Labels = map[string]string{
		pciLabelTestKey(pciLabelTestH100Name): "1",
	}
	cm := pciLabelTestConfigMap(map[string]string{"10de-2331": pciLabelTestH100Name})
	base := fake.NewClientBuilder().WithScheme(newSchemeForTest(t)).WithObjects(host, cm).Build()
	c := interceptor.NewClient(base, interceptor.Funcs{
		Get: func(
			ctx context.Context,
			cl client.WithWatch,
			key client.ObjectKey,
			obj client.Object,
			opts ...client.GetOption,
		) error {
			if _, ok := obj.(*corev1.ConfigMap); ok {
				return errors.New("etcdserver: leader changed")
			}
			return cl.Get(ctx, key, obj, opts...)
		},
	})
	r := pciLabelTestReconciler(c, &captureRecorder{})

	_, err := r.Reconcile(context.Background(), pciLabelTestRequest(pciLabelTestHostName))
	g.Expect(err).To(HaveOccurred())

	got := getPCILabelTestHost(t, base, pciLabelTestHostName)
	g.Expect(got.Labels).To(Equal(map[string]string{
		pciLabelTestKey(pciLabelTestH100Name): "1",
	}))
}

func TestReconcilePCILabels_SkipsPausedHost(t *testing.T) {
	g := NewWithT(t)
	host := pciLabelTestHost(pciLabelTestHostName, pciLabelTestReport(
		pciLabelTestGPU("0000:17:00.0", pciTestDeviceID),
	))
	host.Annotations = map[string]string{clusterv1.PausedAnnotation: "true"}
	host.Labels = map[string]string{
		pciLabelTestKey("stale"): "1",
	}
	cm := pciLabelTestConfigMap(map[string]string{"10de-2331": pciLabelTestH100Name})
	c := fake.NewClientBuilder().WithScheme(newSchemeForTest(t)).WithObjects(host, cm).Build()
	r := pciLabelTestReconciler(c, &captureRecorder{})

	result, err := r.Reconcile(context.Background(), pciLabelTestRequest(pciLabelTestHostName))
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(result).To(Equal(ctrl.Result{}))

	got := getPCILabelTestHost(t, c, pciLabelTestHostName)
	g.Expect(got.Labels).To(Equal(map[string]string{
		pciLabelTestKey("stale"): "1",
	}))
}

func TestReconcilePCILabels_IgnoresMissingHost(t *testing.T) {
	g := NewWithT(t)
	c := fake.NewClientBuilder().WithScheme(newSchemeForTest(t)).Build()
	r := pciLabelTestReconciler(c, &captureRecorder{})

	result, err := r.Reconcile(context.Background(), pciLabelTestRequest(pciLabelTestHostName))
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(result).To(Equal(ctrl.Result{}))
}

func TestReconcilePCILabels_ReportsBadConfigMapEntriesOncePerVersion(t *testing.T) {
	g := NewWithT(t)
	hostA := pciLabelTestHost("host-a", pciLabelTestReport(pciLabelTestGPU("0000:17:00.0", pciTestDeviceID)))
	hostB := pciLabelTestHost("host-b", pciLabelTestReport(pciLabelTestGPU("0000:18:00.0", pciTestDeviceID)))
	cm := pciLabelTestConfigMap(map[string]string{
		"10de-2331": pciLabelTestH100Name,
		"10de-2330": "bad name",
		"bad-key":   "nvidia-l40s",
	})
	c := fake.NewClientBuilder().WithScheme(newSchemeForTest(t)).WithObjects(hostA, hostB, cm).Build()
	rec := &captureRecorder{}
	r := pciLabelTestReconciler(c, rec)
	ctx := context.Background()

	reconcileHost := func(name string) {
		_, err := r.Reconcile(ctx, pciLabelTestRequest(name))
		g.Expect(err).NotTo(HaveOccurred())
	}

	reconcileHost("host-a")
	recorded := rec.withReason(eventPCILabelConfigMapInvalid)
	g.Expect(recorded).To(HaveLen(1))
	g.Expect(recorded[0].EventType).To(Equal(corev1.EventTypeWarning))
	g.Expect(recorded[0].Note).To(ContainSubstring("10de-2330"))
	g.Expect(recorded[0].Note).To(ContainSubstring("bad-key"))

	reconcileHost("host-b")
	reconcileHost("host-a")
	g.Expect(rec.withReason(eventPCILabelConfigMapInvalid)).To(HaveLen(1))

	g.Expect(getPCILabelTestHost(t, c, "host-a").Labels).To(Equal(map[string]string{
		pciLabelTestKey(pciLabelTestH100Name): "1",
	}))
	g.Expect(getPCILabelTestHost(t, c, "host-b").Labels).To(Equal(map[string]string{
		pciLabelTestKey(pciLabelTestH100Name): "1",
	}))

	current := &corev1.ConfigMap{}
	g.Expect(c.Get(ctx, pciLabelTestConfigMapKey(), current)).To(Succeed())
	current.Data["10de-2330"] = "also bad"
	g.Expect(c.Update(ctx, current)).To(Succeed())

	reconcileHost("host-a")
	g.Expect(rec.withReason(eventPCILabelConfigMapInvalid)).To(HaveLen(2))
}

func TestReconcilePCILabels_EventNoteStaysUnderLimit(t *testing.T) {
	g := NewWithT(t)
	host := pciLabelTestHost(pciLabelTestHostName, pciLabelTestReport(
		pciLabelTestGPU("0000:17:00.0", pciTestDeviceID),
	))
	data := map[string]string{"10de-2331": pciLabelTestH100Name}
	for i := range 40 {
		data[fmt.Sprintf("bad-key-%02d", i)] = pciLabelTestH100Name
	}
	c := fake.NewClientBuilder().WithScheme(newSchemeForTest(t)).WithObjects(host, pciLabelTestConfigMap(data)).Build()
	rec := &captureRecorder{}
	r := pciLabelTestReconciler(c, rec)

	_, err := r.Reconcile(context.Background(), pciLabelTestRequest(pciLabelTestHostName))
	g.Expect(err).NotTo(HaveOccurred())

	recorded := rec.withReason(eventPCILabelConfigMapInvalid)
	g.Expect(recorded).To(HaveLen(1))
	note := recorded[0].Note
	g.Expect(len(note)).To(BeNumerically("<=", pciLabelEventNoteMaxBytes))
	g.Expect(note).To(ContainSubstring("Ignoring 40 invalid PCI label entries"))
	g.Expect(note).To(ContainSubstring("bad-key-00"))
	g.Expect(note).NotTo(ContainSubstring("bad-key-39"))
	g.Expect(note).To(ContainSubstring("35 more"))
	g.Expect(getPCILabelTestHost(t, c, pciLabelTestHostName).Labels).To(Equal(map[string]string{
		pciLabelTestKey(pciLabelTestH100Name): "1",
	}))
}

func TestReconcilePCILabels_BadMappingWithNilRecorder(t *testing.T) {
	g := NewWithT(t)
	host := pciLabelTestHost(pciLabelTestHostName, pciLabelTestReport(
		pciLabelTestGPU("0000:17:00.0", pciTestDeviceID),
	))
	cm := pciLabelTestConfigMap(map[string]string{
		"10de-2331": pciLabelTestH100Name,
		"bad-key":   "nvidia-h200",
	})
	c := fake.NewClientBuilder().WithScheme(newSchemeForTest(t)).WithObjects(host, cm).Build()
	r := pciLabelTestReconciler(c, nil)

	_, err := r.Reconcile(context.Background(), pciLabelTestRequest(pciLabelTestHostName))
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(getPCILabelTestHost(t, c, pciLabelTestHostName).Labels).To(Equal(map[string]string{
		pciLabelTestKey(pciLabelTestH100Name): "1",
	}))
}
