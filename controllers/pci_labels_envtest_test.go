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
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/config"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"

	infrav1 "github.com/beskar7/beskar7/api/v1beta2"
)

const (
	pciLabelEnvConfigMapName = "capb7-pci-device-names"
	pciLabelEventually       = 10 * time.Second
	pciLabelConsistently     = 2 * time.Second
	pciLabelPoll             = 100 * time.Millisecond
)

func pciLabelEnvHost(name string, report *infrav1.InspectionReport) *infrav1.PhysicalHost {
	return &infrav1.PhysicalHost{
		ObjectMeta: metav1.ObjectMeta{
			Name:   name,
			Labels: map[string]string{"team": "gpu"},
		},
		Spec: infrav1.PhysicalHostSpec{
			RedfishConnection: infrav1.RedfishConnection{
				Address:              "https://192.0.2.10",
				CredentialsSecretRef: "bmc-creds",
			},
		},
		Status: infrav1.PhysicalHostStatus{InspectionReport: report},
	}
}

func pciLabelEnvReport() *infrav1.InspectionReport {
	return &infrav1.InspectionReport{
		Timestamp: metav1.Now(),
		PCIDevices: []infrav1.PCIDevice{
			recordedPCIDevice("0000:17:00.0", goldenNVIDIAVendorID, "2331", pciTest3DClassCode),
			recordedPCIDevice("0000:17:00.1", goldenNVIDIAVendorID, "2330", pciTest3DClassCode),
			recordedPCIDevice("0000:18:00.0", goldenNVIDIAVendorID, "1eb8", pciLabelTestAcceleratorClass),
			recordedPCIDevice("0000:19:00.0", pciTestMellanoxVendorID, pciTestVFDeviceID, pciTestEthernetClassCode),
			recordedPCIDevice("0000:1a:00.0", goldenNVIDIAVendorID, "9999", pciTest3DClassCode),
		},
	}
}

var _ = Describe("PhysicalHost PCI labels", func() {
	It("recomputes labels from inspection reports and the ConfigMap", func() {
		ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{GenerateName: "pci-labels-"}}
		Expect(k8sClient.Create(ctx, ns)).To(Succeed())
		DeferCleanup(func() {
			Expect(k8sClient.Delete(ctx, ns)).To(Succeed())
		})

		skipNameValidation := true
		mgr, err := ctrl.NewManager(cfg, ctrl.Options{
			Scheme:                 k8sClient.Scheme(),
			Metrics:                metricsserver.Options{BindAddress: "0"},
			HealthProbeBindAddress: "0",
			Controller:             config.Controller{SkipNameValidation: &skipNameValidation},
		})
		Expect(err).NotTo(HaveOccurred())
		Expect((&PhysicalHostPCILabelReconciler{
			Client:   mgr.GetClient(),
			Log:      ctrl.Log.WithName("pci-labels-envtest"),
			Recorder: mgr.GetEventRecorder("beskar7-pci-label-controller"),
			LabelConfigMap: client.ObjectKey{
				Namespace: ns.Name,
				Name:      pciLabelEnvConfigMapName,
			},
		}).SetupWithManager(mgr)).To(Succeed())

		mgrCtx, stopManager := context.WithCancel(ctx)
		DeferCleanup(stopManager)
		go func() {
			defer GinkgoRecover()
			Expect(mgr.Start(mgrCtx)).To(Succeed())
		}()
		Expect(mgr.GetCache().WaitForCacheSync(mgrCtx)).To(BeTrue())

		configMap := &corev1.ConfigMap{
			ObjectMeta: metav1.ObjectMeta{
				Namespace: ns.Name,
				Name:      pciLabelEnvConfigMapName,
			},
			Data: map[string]string{
				"10de-2331":    pciLabelTestH100Name,
				"10de-2330":    pciLabelTestH100Name,
				"10de-1eb8":    "nvidia-t4",
				"15b3-101e":    pciLabelTestH100Name,
				"not-a-pci-id": "ignored",
			},
		}
		Expect(k8sClient.Create(ctx, configMap)).To(Succeed())

		host := pciLabelEnvHost("inspected", nil)
		host.Namespace = ns.Name
		host.Labels[pciLabelTestKey("nvidia-stale")] = "1"
		Expect(k8sClient.Create(ctx, host)).To(Succeed())

		uninspected := pciLabelEnvHost("uninspected", nil)
		uninspected.Namespace = ns.Name
		Expect(k8sClient.Create(ctx, uninspected)).To(Succeed())

		host.Status.InspectionReport = pciLabelEnvReport()
		Expect(k8sClient.Status().Update(ctx, host)).To(Succeed())

		hostKey := client.ObjectKeyFromObject(host)
		Eventually(func(g Gomega) {
			current := &infrav1.PhysicalHost{}
			g.Expect(k8sClient.Get(ctx, hostKey, current)).To(Succeed())
			g.Expect(current.Labels).To(Equal(map[string]string{
				"team":                                "gpu",
				pciLabelTestKey(pciLabelTestH100Name): "2",
				pciLabelTestKey("nvidia-t4"):          "1",
			}))
		}, pciLabelEventually, pciLabelPoll).Should(Succeed())

		uninspectedKey := client.ObjectKeyFromObject(uninspected)
		Eventually(func(g Gomega) {
			current := &infrav1.PhysicalHost{}
			g.Expect(k8sClient.Get(ctx, uninspectedKey, current)).To(Succeed())
			g.Expect(current.Labels).To(Equal(map[string]string{"team": "gpu"}))
		}, pciLabelEventually, pciLabelPoll).Should(Succeed())

		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(configMap), configMap)).To(Succeed())
		configMap.Data = map[string]string{
			"10de-2331": "nvidia-h200",
			"10de-2330": pciLabelTestH100Name,
		}
		Expect(k8sClient.Update(ctx, configMap)).To(Succeed())

		Eventually(func(g Gomega) {
			current := &infrav1.PhysicalHost{}
			g.Expect(k8sClient.Get(ctx, hostKey, current)).To(Succeed())
			g.Expect(current.Labels).To(Equal(map[string]string{
				"team":                                "gpu",
				pciLabelTestKey(pciLabelTestH100Name): "1",
				pciLabelTestKey("nvidia-h200"):        "1",
			}))
		}, pciLabelEventually, pciLabelPoll).Should(Succeed())
		Eventually(func(g Gomega) {
			current := &infrav1.PhysicalHost{}
			g.Expect(k8sClient.Get(ctx, uninspectedKey, current)).To(Succeed())
			g.Expect(current.Labels).To(Equal(map[string]string{"team": "gpu"}))
		}, pciLabelEventually, pciLabelPoll).Should(Succeed())

		Expect(k8sClient.Get(ctx, hostKey, host)).To(Succeed())
		host.Annotations = map[string]string{clusterv1.PausedAnnotation: "true"}
		Expect(k8sClient.Update(ctx, host)).To(Succeed())

		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(configMap), configMap)).To(Succeed())
		configMap.Data = map[string]string{"10de-2331": "nvidia-h300"}
		Expect(k8sClient.Update(ctx, configMap)).To(Succeed())

		Consistently(func(g Gomega) {
			current := &infrav1.PhysicalHost{}
			g.Expect(k8sClient.Get(ctx, hostKey, current)).To(Succeed())
			g.Expect(current.Labels).To(Equal(map[string]string{
				"team":                                "gpu",
				pciLabelTestKey(pciLabelTestH100Name): "1",
				pciLabelTestKey("nvidia-h200"):        "1",
			}))
		}, pciLabelConsistently, pciLabelPoll).Should(Succeed())

		Expect(k8sClient.Get(ctx, hostKey, host)).To(Succeed())
		host.Annotations = nil
		Expect(k8sClient.Update(ctx, host)).To(Succeed())

		Eventually(func(g Gomega) {
			current := &infrav1.PhysicalHost{}
			g.Expect(k8sClient.Get(ctx, hostKey, current)).To(Succeed())
			g.Expect(current.Labels).To(Equal(map[string]string{
				"team":                         "gpu",
				pciLabelTestKey("nvidia-h300"): "1",
			}))
		}, pciLabelEventually, pciLabelPoll).Should(Succeed())

		Expect(k8sClient.Delete(ctx, configMap)).To(Succeed())
		Eventually(func(g Gomega) {
			current := &infrav1.PhysicalHost{}
			g.Expect(k8sClient.Get(ctx, hostKey, current)).To(Succeed())
			g.Expect(current.Labels).To(Equal(map[string]string{"team": "gpu"}))
		}, pciLabelEventually, pciLabelPoll).Should(Succeed())
	})
})
