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
	"encoding/json"
	"time"

	infrav1 "github.com/beskar7/beskar7/api/v1beta2"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/events"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const (
	// physicalHostCRDName is the PhysicalHost CRD, whose status schema these specs relax.
	physicalHostCRDName = "physicalhosts.infrastructure.cluster.x-k8s.io"
	// nonConformingContractVersion is a value an older manager stored that the status pattern refuses.
	nonConformingContractVersion = "v5.0.0-rc.1"
)

// Before the status pattern on contractVersion, a manager stored whatever the
// report declared. Such a value must not make the status patch fail.
var _ = Describe("A contractVersion stored before its status pattern", func() {
	var (
		ns             *corev1.Namespace
		hostReconciler *PhysicalHostReconciler
	)

	BeforeEach(func() {
		ns = &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{GenerateName: "contract-version-"}}
		Expect(k8sClient.Create(ctx, ns)).To(Succeed())
		Expect(k8sClient.Create(ctx, bmcCredentialsSecret(ns.Name))).To(Succeed())
		hostReconciler = &PhysicalHostReconciler{
			Client: k8sClient, Scheme: k8sClient.Scheme(),
			Log:                  ctrl.Log.WithName("contract-version-host"),
			Recorder:             events.NewFakeRecorder(10),
			RedfishClientFactory: reachableBMC(),
		}
	})

	AfterEach(func() {
		Expect(k8sClient.Delete(ctx, ns)).To(Succeed())
	})

	// withRelaxedContractVersion drops the contractVersion pattern and length cap for the duration of fn.
	withRelaxedContractVersion := func(fn func()) {
		key := types.NamespacedName{Name: physicalHostCRDName}
		contractVersionSchema := func(crd *apiextensionsv1.CustomResourceDefinition) *apiextensionsv1.JSONSchemaProps {
			report := crd.Spec.Versions[0].Schema.OpenAPIV3Schema.Properties["status"].Properties["inspectionReport"]
			field := report.Properties["contractVersion"]
			return &field
		}
		setContractVersionSchema := func(crd *apiextensionsv1.CustomResourceDefinition, field apiextensionsv1.JSONSchemaProps) {
			status := crd.Spec.Versions[0].Schema.OpenAPIV3Schema.Properties["status"]
			report := status.Properties["inspectionReport"]
			report.Properties["contractVersion"] = field
			status.Properties["inspectionReport"] = report
			crd.Spec.Versions[0].Schema.OpenAPIV3Schema.Properties["status"] = status
		}

		crd := &apiextensionsv1.CustomResourceDefinition{}
		Expect(k8sClient.Get(ctx, key, crd)).To(Succeed())
		strict := *contractVersionSchema(crd).DeepCopy()
		loose := *strict.DeepCopy()
		loose.Pattern = ""
		loose.MaxLength = nil
		setContractVersionSchema(crd, loose)
		Expect(k8sClient.Update(ctx, crd)).To(Succeed())

		defer func() {
			restored := &apiextensionsv1.CustomResourceDefinition{}
			Expect(k8sClient.Get(ctx, key, restored)).To(Succeed())
			setContractVersionSchema(restored, strict)
			Expect(k8sClient.Update(ctx, restored)).To(Succeed())
		}()

		fn()
	}

	// strictSchemaServed waits until the API server refuses a non-conforming contractVersion again.
	strictSchemaServed := func(key client.ObjectKey) {
		Eventually(func() error {
			probe := getPhysicalHost(key)
			probe.Status.InspectionReport.ContractVersion = nonConformingContractVersion + "-probe"
			return k8sClient.Status().Update(ctx, probe, client.DryRunAll)
		}, 10*time.Second, 100*time.Millisecond).Should(HaveOccurred())
	}

	It("is applied from the report ConfigMap and recorded as empty", func() {
		key := provisioningHost(ns.Name, "rc-report-host", "rc-report-machine", infrav1.StateInspecting, nil)
		ensureCallbackCredentials(key)

		raw, err := json.Marshal(&infrav1.InspectionReport{
			Timestamp:       metav1.Now(),
			Manufacturer:    "Acme",
			Model:           "Old-Manager-1",
			ContractVersion: nonConformingContractVersion,
		})
		Expect(err).NotTo(HaveOccurred())
		cm := &corev1.ConfigMap{
			ObjectMeta: metav1.ObjectMeta{Name: inspectionResultConfigMapName(key.Name), Namespace: key.Namespace},
			Data:       map[string]string{inspectionResultDataKey: string(raw)},
		}
		Expect(k8sClient.Create(ctx, cm)).To(Succeed())
		bindCallbackAnnotation(key, InspectionResultAnnotation, cm.Name, contentDigest(string(raw)))

		applied := settlePhysicalHost(hostReconciler, key)
		Expect(applied.Status.InspectionReport).NotTo(BeNil(), "the report must not be lost to a rejected status patch")
		Expect(applied.Status.InspectionReport.Model).To(Equal("Old-Manager-1"))
		Expect(applied.Status.InspectionReport.ContractVersion).To(BeEmpty())
		Expect(applied.Status.InspectionPhase).To(Equal(infrav1.InspectionPhaseComplete))
	})

	It("is cleared on the next reconcile, which still patches status", func() {
		key := provisioningHost(ns.Name, "rc-stored-host", "rc-stored-machine", infrav1.StateInspecting, nil)

		withRelaxedContractVersion(func() {
			// The API server swaps in a CRD's schema asynchronously, so a rejected write is retried as-is.
			Eventually(func() error {
				host := getPhysicalHost(key)
				host.Status.InspectionReport = &infrav1.InspectionReport{
					Timestamp:       metav1.Now(),
					Manufacturer:    "Acme",
					ContractVersion: nonConformingContractVersion,
				}
				return k8sClient.Status().Update(ctx, host)
			}, 10*time.Second, 100*time.Millisecond).Should(Succeed())
		})
		strictSchemaServed(key)
		Expect(getPhysicalHost(key).Status.InspectionReport.ContractVersion).To(Equal(nonConformingContractVersion),
			"the stored report must carry the legacy value, or this proves nothing")

		_, err := hostReconciler.Reconcile(ctx, ctrl.Request{NamespacedName: key})
		Expect(err).NotTo(HaveOccurred(), "a legacy value must not wedge the reconciler")

		repaired := getPhysicalHost(key)
		Expect(repaired.Status.InspectionReport).NotTo(BeNil())
		Expect(repaired.Status.InspectionReport.Manufacturer).To(Equal("Acme"), "only contractVersion is touched")
		Expect(repaired.Status.InspectionReport.ContractVersion).To(BeEmpty())
	})

	It("is left alone when it conforms", func() {
		host := &infrav1.PhysicalHost{Status: infrav1.PhysicalHostStatus{
			InspectionReport: &infrav1.InspectionReport{ContractVersion: "v5"},
		}}
		Expect(repairLegacyContractVersion(host, ctrl.Log)).To(BeFalse())
		Expect(host.Status.InspectionReport.ContractVersion).To(Equal("v5"))

		Expect(repairLegacyContractVersion(&infrav1.PhysicalHost{}, ctrl.Log)).To(BeFalse(), "a host with no report")
	})
})
