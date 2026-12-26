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
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	infrav1 "github.com/beskar7/beskar7/api/v1beta2"
	"github.com/beskar7/beskar7/internal/auth"
)

const (
	contractV45 = "v4.5"
	contractV5  = "v5"
	contractV53 = "v5.3"

	ociTestImageURL = "oci://registry.example.invalid:5000/images/kairos:v1"
)

func TestRecordableContractVersion(t *testing.T) {
	cases := map[string]string{
		"v4":           "v4",
		contractV45:    contractV45,
		contractV5:     contractV5,
		"v5.0.1":       "v5.0.1",
		"":             "",
		"4.5":          "",
		"V5":           "",
		"v5-rc1":       "",
		"v5.0.0.0":     "",
		"v12345":       "",
		"v5 injected":  "",
		"vfive":        "",
		"v5.":          "",
		"v5.0.1.dirty": "",
	}
	for in, want := range cases {
		t.Run(in, func(t *testing.T) {
			NewWithT(t).Expect(recordableContractVersion(in)).To(Equal(want))
		})
	}
}

func TestInspectorRequirement_MetBy(t *testing.T) {
	generic := infrav1.Beskar7MachineSpec{TargetImageLayout: infrav1.TargetImageLayoutGeneric}
	oci := infrav1.Beskar7MachineSpec{TargetImageURL: ociTestImageURL}
	ociGeneric := infrav1.Beskar7MachineSpec{
		TargetImageURL:    ociTestImageURL,
		TargetImageLayout: infrav1.TargetImageLayoutGeneric,
	}
	cases := map[string]struct {
		version string
		generic bool
		oci     bool
	}{
		"not declared": {},
		"unparsable":   {version: "five"},
		"v4.5":         {version: contractV45},
		"v4.9":         {version: "v4.9"},
		"v5":           {version: contractV5, generic: true},
		"v5.1":         {version: contractV51, generic: true},
		"v5.1.9":       {version: "v5.1.9", generic: true},
		"v5.2":         {version: contractV52, generic: true},
		"v5.2.9":       {version: "v5.2.9", generic: true},
		"v5.3":         {version: contractV53, generic: true, oci: true},
		"v5.3.1":       {version: "v5.3.1", generic: true, oci: true},
		"v5.10":        {version: "v5.10", generic: true, oci: true},
		"v6":           {version: "v6", generic: true, oci: true},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			g := NewWithT(t)
			report := &infrav1.InspectionReport{ContractVersion: tc.version}
			g.Expect(requirementMet(t, &generic, report)).To(Equal(tc.generic), "Generic")
			g.Expect(requirementMet(t, &oci, report)).To(Equal(tc.oci), "oci")
			g.Expect(requirementMet(t, &ociGeneric, report)).To(Equal(tc.oci), "oci with Generic")
		})
	}

	g := NewWithT(t)
	g.Expect(requirementMet(t, &generic, nil)).To(BeFalse(), "no report")
	_, needed := inspectorRequirementOf(&infrav1.Beskar7MachineSpec{TargetImageURL: goldenBootTargetImageURL})
	g.Expect(needed).To(BeFalse(), "a Kairos machine on an http image takes any inspector")
}

// requirementMet resolves the requirement of spec, which must have one, against report.
func requirementMet(t *testing.T, spec *infrav1.Beskar7MachineSpec, report *infrav1.InspectionReport) bool {
	t.Helper()
	requirement, needed := inspectorRequirementOf(spec)
	NewWithT(t).Expect(needed).To(BeTrue())
	return requirement.metBy(report)
}

func TestInspectorContractAllowsBootstrap_NeedsThisRunsReport(t *testing.T) {
	g := NewWithT(t)
	spec := &infrav1.Beskar7MachineSpec{TargetImageLayout: infrav1.TargetImageLayoutGeneric}
	host := &infrav1.PhysicalHost{}
	host.Status.InspectionReport = &infrav1.InspectionReport{ContractVersion: contractV5}

	host.Status.InspectionPhase = infrav1.InspectionPhaseBooting
	g.Expect(inspectorContractAllowsBootstrap(spec, host)).
		To(BeFalse(), "a report from before this run's boot must not open /bootstrap")

	host.Status.InspectionPhase = infrav1.InspectionPhaseComplete
	g.Expect(inspectorContractAllowsBootstrap(spec, host)).To(BeTrue())

	host.Status.InspectionReport.ContractVersion = contractV45
	g.Expect(inspectorContractAllowsBootstrap(spec, host)).To(BeFalse())
}

func TestBuildInspectionReport_RecordsOnlyAWellFormedContractVersion(t *testing.T) {
	g := NewWithT(t)
	g.Expect(buildInspectionReport(InspectionReportRequest{ContractVersion: contractV5}).ContractVersion).To(Equal(contractV5))
	g.Expect(buildInspectionReport(InspectionReportRequest{ContractVersion: "v5 bogus"}).ContractVersion).To(BeEmpty())
	g.Expect(buildInspectionReport(InspectionReportRequest{}).ContractVersion).To(BeEmpty())
}

func TestValidateInspectionReport_FailsAGenericMachineOnAnOldInspector(t *testing.T) {
	for _, version := range []string{"", contractV45} {
		t.Run("contractVersion "+version, func(t *testing.T) {
			g := NewWithT(t)
			b7m, _ := layoutTestMachines(infrav1.TargetImageLayoutGeneric)
			host := &infrav1.PhysicalHost{ObjectMeta: metav1.ObjectMeta{Name: "contract-host", Namespace: b7m.Namespace}}
			host.Status.InspectionReport = &infrav1.InspectionReport{ContractVersion: version}
			r := &Beskar7MachineReconciler{}

			result, err := r.validateInspectionReport(t.Context(), ctrl.Log, b7m, host)
			g.Expect(err).NotTo(HaveOccurred())
			g.Expect(result.IsZero()).To(BeTrue())
			g.Expect(isTerminallyFailed(b7m)).To(BeTrue())
			g.Expect(b7m.Status.Conditions).To(ContainElement(HaveField("Reason", infrav1.InspectorContractUnsupportedReason)))
		})
	}
}

func TestValidateInspectionReport_FailsAnOCIMachineOnAnOldInspector(t *testing.T) {
	const wantMessage = "oci:// targetImageURL needs an inspector at contract v5.3"
	layouts := []infrav1.TargetImageLayout{
		infrav1.TargetImageLayoutKairos,
		infrav1.TargetImageLayoutGeneric,
	}
	for _, layout := range layouts {
		for _, version := range []string{"", contractV45, contractV5, contractV51, contractV52} {
			t.Run(string(layout)+" contractVersion "+version, func(t *testing.T) {
				g := NewWithT(t)
				b7m, _ := layoutTestMachines(layout)
				b7m.Spec.TargetImageURL = ociTestImageURL
				host := &infrav1.PhysicalHost{
					ObjectMeta: metav1.ObjectMeta{
						Name:      "oci-host",
						Namespace: b7m.Namespace,
					},
				}
				host.Status.InspectionReport = &infrav1.InspectionReport{ContractVersion: version}

				result, err := (&Beskar7MachineReconciler{}).validateInspectionReport(t.Context(), ctrl.Log, b7m, host)
				g.Expect(err).NotTo(HaveOccurred())
				g.Expect(result.IsZero()).To(BeTrue())
				g.Expect(isTerminallyFailed(b7m)).To(BeTrue())
				g.Expect(b7m.Status.Conditions).To(ContainElement(And(
					HaveField("Reason", infrav1.InspectorContractUnsupportedReason),
					HaveField("Message", ContainSubstring(wantMessage)),
				)))
			})
		}
	}
}

var _ = Describe("Bootstrap GET handler, Generic layout gate (contract v5 §4.3)", func() {
	const gateMarker = "generic-gate-marker"

	var (
		testNs *corev1.Namespace
		host   *infrav1.PhysicalHost
		b7m    *infrav1.Beskar7Machine
		token  string
	)

	BeforeEach(func() {
		testNs = &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{GenerateName: "bootstrap-gate-test-"}}
		Expect(k8sClient.Create(ctx, testNs)).To(Succeed())
		b7m, _ = consumerWithBootstrapData(testNs.Name, "gate-machine", gateMarker)

		host = &infrav1.PhysicalHost{
			ObjectMeta: metav1.ObjectMeta{Name: "gate-host", Namespace: testNs.Name},
			Spec: infrav1.PhysicalHostSpec{
				RedfishConnection: infrav1.RedfishConnection{Address: "https://192.0.2.40", CredentialsSecretRef: "irrelevant"},
				ConsumerRef: &corev1.ObjectReference{
					Kind: "Beskar7Machine", APIVersion: InfrastructureAPIVersion,
					Name: b7m.Name, Namespace: b7m.Namespace, UID: b7m.UID,
				},
			},
		}
		Expect(k8sClient.Create(ctx, host)).To(Succeed())
		startDeploying(client.ObjectKeyFromObject(host))

		var err error
		token, _, err = auth.MintToken()
		Expect(err).NotTo(HaveOccurred())
		putCredentialSecret(client.ObjectKeyFromObject(host), boundCredentialData(b7m.Name, token, 30*time.Minute, "", 0))
	})

	AfterEach(func() {
		Expect(k8sClient.Delete(ctx, testNs)).To(Succeed())
	})

	// setLayout recreates the machine with layout and points the host's claim at the new object.
	setLayout := func(layout infrav1.TargetImageLayout) {
		b7m = recreateWithLayout(client.ObjectKeyFromObject(b7m), layout)
		fresh := &infrav1.PhysicalHost{}
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(host), fresh)).To(Succeed())
		fresh.Spec.ConsumerRef.UID = b7m.UID
		Expect(k8sClient.Update(ctx, fresh)).To(Succeed())
	}

	setReport := func(phase infrav1.InspectionPhase, version string) {
		fresh := &infrav1.PhysicalHost{}
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(host), fresh)).To(Succeed())
		fresh.Status.InspectionPhase = phase
		fresh.Status.InspectionReport = &infrav1.InspectionReport{Timestamp: metav1.Now(), ContractVersion: version}
		Expect(k8sClient.Status().Update(ctx, fresh)).To(Succeed())
	}

	serve := func() *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/bootstrap/"+host.Namespace+"/"+host.Name, nil)
		req.Header.Set("Authorization", "Bearer "+token)
		req.SetPathValue("namespace", host.Namespace)
		req.SetPathValue("hostName", host.Name)
		w := httptest.NewRecorder()
		(&BootstrapHandler{Client: k8sClient, Log: ctrl.Log.WithName("bootstrap-gate")}).ServeHTTP(w, req)
		return w
	}

	It("does not ask a Kairos machine for a v5 report", func() {
		w := serve()
		Expect(w.Code).To(Equal(http.StatusOK))
		Expect(w.Body.String()).To(ContainSubstring(gateMarker))
	})

	It("holds a Generic machine until the host has a report", func() {
		setLayout(infrav1.TargetImageLayoutGeneric)
		Expect(serve().Code).To(Equal(http.StatusNotFound))
	})

	It("never serves a Generic machine to an inspector that declared less than v5", func() {
		setLayout(infrav1.TargetImageLayoutGeneric)
		setReport(infrav1.InspectionPhaseComplete, contractV45)
		Expect(serve().Code).To(Equal(http.StatusNotFound))
	})

	It("does not take a v5 report from before this run's boot", func() {
		setLayout(infrav1.TargetImageLayoutGeneric)
		setReport(infrav1.InspectionPhaseBooting, contractV5)
		Expect(serve().Code).To(Equal(http.StatusNotFound))
	})

	It("serves a Generic machine once this run's report declared v5", func() {
		setLayout(infrav1.TargetImageLayoutGeneric)
		setReport(infrav1.InspectionPhaseComplete, contractV5)
		w := serve()
		Expect(w.Code).To(Equal(http.StatusOK))
		Expect(w.Body.String()).To(ContainSubstring(gateMarker))
	})

	// setOCIImage points the machine at an OCI image, which targetImageURL allows in place.
	setOCIImage := func() {
		fresh := &infrav1.Beskar7Machine{}
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(b7m), fresh)).To(Succeed())
		fresh.Spec.TargetImageURL = ociTestImageURL
		Expect(k8sClient.Update(ctx, fresh)).To(Succeed())
	}

	It("holds an OCI machine until the host has a report", func() {
		setOCIImage()
		Expect(serve().Code).To(Equal(http.StatusNotFound))
	})

	It("never serves an OCI machine to an inspector that declared less than v5.3", func() {
		setOCIImage()
		setReport(infrav1.InspectionPhaseComplete, contractV52)
		Expect(serve().Code).To(Equal(http.StatusNotFound))
	})

	It("serves an OCI machine once this run's report declared v5.3", func() {
		setOCIImage()
		setReport(infrav1.InspectionPhaseComplete, contractV53)
		w := serve()
		Expect(w.Code).To(Equal(http.StatusOK))
		Expect(w.Body.String()).To(ContainSubstring(gateMarker))
	})
})
