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
	"github.com/go-logr/logr"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/events"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
)

const (
	pciLabelTestNamespace           = "pci-label-ns"
	pciLabelTestHostName            = "gpu-host"
	pciLabelTestConfigMapNamespace  = "capb7-system"
	pciLabelTestConfigMapName       = "capb7-pci-device-names"
	pciLabelTestOtherConfigMapName  = "other-pci-device-names"
	pciLabelTestUnrelatedLabel      = "team"
	pciLabelTestUnrelatedLabelValue = "gpu"
	pciLabelTestOtherPrefixLabel    = "other.example.com/gpu"
	pciLabelTestOtherPrefixLabelVal = "keep"
)

func pciLabelTestConfigMap(data map[string]string) *corev1.ConfigMap {
	return &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: pciLabelTestConfigMapNamespace,
			Name:      pciLabelTestConfigMapName,
		},
		Data: data,
	}
}

func pciLabelTestConfigMapKey() types.NamespacedName {
	return types.NamespacedName{
		Namespace: pciLabelTestConfigMapNamespace,
		Name:      pciLabelTestConfigMapName,
	}
}

func pciLabelTestHost(name string, report *infrav1.InspectionReport) *infrav1.PhysicalHost {
	return &infrav1.PhysicalHost{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: pciLabelTestNamespace,
			Name:      name,
		},
		Status: infrav1.PhysicalHostStatus{InspectionReport: report},
	}
}

func pciLabelTestReport(devices ...infrav1.PCIDevice) *infrav1.InspectionReport {
	return &infrav1.InspectionReport{PCIDevices: devices}
}

func pciLabelTestGPU(address, deviceID string) infrav1.PCIDevice {
	return recordedPCIDevice(address, goldenNVIDIAVendorID, deviceID, pciTest3DClassCode)
}

func pciLabelTestReconciler(c client.Client, rec events.EventRecorder) *PhysicalHostPCILabelReconciler {
	return &PhysicalHostPCILabelReconciler{
		Client:         c,
		Log:            logr.Discard(),
		Recorder:       rec,
		LabelConfigMap: pciLabelTestConfigMapKey(),
	}
}

func pciLabelTestRequest(hostName string) reconcile.Request {
	return reconcile.Request{NamespacedName: types.NamespacedName{
		Namespace: pciLabelTestNamespace,
		Name:      hostName,
	}}
}

func getPCILabelTestHost(t *testing.T, c client.Client, name string) *infrav1.PhysicalHost {
	t.Helper()
	g := NewWithT(t)
	host := &infrav1.PhysicalHost{}
	key := types.NamespacedName{Namespace: pciLabelTestNamespace, Name: name}
	g.Expect(c.Get(context.Background(), key, host)).To(Succeed())
	return host
}
