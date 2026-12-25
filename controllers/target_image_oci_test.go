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
	"strings"
	"testing"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	infrav1 "github.com/beskar7/beskar7/api/v1beta2"
)

const ociTestDigestURL = "https://images.example.invalid/SHA256SUMS"

// ociImageURLCases are targetImageURL values and whether both the CRD and /boot must take them.
var ociImageURLCases = map[string]bool{
	"oci://ghcr.io/acme/vm-images:noble-24.04":        true,
	"oci://ghcr.io/acme/vm-images":                    true,
	"oci://192.0.2.10:5000/kairos:v1":                 true,
	"oci://registry/a/b__c/d-e.f:latest":              true,
	"oci://registry:65535/repo:v1":                    true,
	"oci://registry:65536/repo:v1":                    false,
	"oci://registry:70000/repo:v1":                    false,
	"oci://registry:99999/repo:v1":                    false,
	"oci://registry:123456/repo:v1":                   false,
	"oci://registry/repo:" + strings.Repeat("t", 128): true,
	"oci://registry/repo:" + strings.Repeat("t", 129): false,
	"oci://":                 false,
	"oci://registry":         false,
	"oci://registry/":        false,
	"oci:///repo":            false,
	"oci://registry/Repo":    false,
	"oci://registry/../repo": false,
	"oci://registry/repo@sha256:" + strings.Repeat("a", 64):    false,
	"oci://registry/repo:v1@sha256:" + strings.Repeat("a", 64): false,
	"oci://user:secret@registry/repo":                          false,
	"oci://registry/repo?x=y":                                  false,
	"oci://registry/repo:v1 beskar7.token=injected":            false,
	"oci://registry/repo:v1\nbeskar7.token=injected":           false,
	"OCI://registry/repo:v1":                                   false,
	"docker://registry/repo:v1":                                false,
}

func TestValidateTargetImageURL(t *testing.T) {
	for imageURL, valid := range ociImageURLCases {
		t.Run(imageURL, func(t *testing.T) {
			err := validateTargetImageURL(&infrav1.Beskar7MachineSpec{TargetImageURL: imageURL})
			NewWithT(t).Expect(err == nil).To(Equal(valid), "got %v", err)
		})
	}
	NewWithT(t).Expect(validateTargetImageURL(&infrav1.Beskar7MachineSpec{TargetImageURL: goldenBootTargetImageURL})).
		To(Succeed())
}

func TestValidateBootURL_RefusesOCI(t *testing.T) {
	NewWithT(t).Expect(validateBootURL("InspectionImageURL", ociTestImageURL)).NotTo(Succeed())
}

var _ = Describe("oci:// targetImageURL admission rules", func() {
	machineWith := func(mutate func(*infrav1.Beskar7MachineSpec)) *infrav1.Beskar7Machine {
		m := testPoolMachine("crd-oci-image", "default", "")
		mutate(&m.Spec)
		return m
	}

	It("takes exactly the references /boot renders", func() {
		for imageURL, valid := range ociImageURLCases {
			err := k8sClient.Create(ctx, machineWith(func(s *infrav1.Beskar7MachineSpec) {
				s.TargetImageURL = imageURL
			}), client.DryRunAll)
			if valid {
				Expect(err).NotTo(HaveOccurred(), "targetImageURL %q", imageURL)
				continue
			}
			Expect(apierrors.IsInvalid(err)).To(BeTrue(), "targetImageURL %q: got %v", imageURL, err)
		}
	})

	It("refuses targetImageDigestURL, on a machine and in a template", func() {
		const message = "targetImageDigestURL cannot be used with an oci:// targetImageURL"
		m := machineWith(func(s *infrav1.Beskar7MachineSpec) {
			s.TargetImageURL = ociTestImageURL
			s.TargetImageDigest = ""
			s.TargetImageDigestURL = ociTestDigestURL
		})
		tmpl := &infrav1.Beskar7MachineTemplate{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "crd-oci-template",
				Namespace: "default",
			},
			Spec: infrav1.Beskar7MachineTemplateSpec{
				Template: infrav1.Beskar7MachineTemplateResource{
					Spec: m.Spec,
				},
			},
		}
		Expect(k8sClient.Create(ctx, m, client.DryRunAll)).To(MatchError(ContainSubstring(message)))
		Expect(k8sClient.Create(ctx, tmpl, client.DryRunAll)).To(MatchError(ContainSubstring(message)))
	})

	It("refuses oci:// for inspectionImageURL", func() {
		m := machineWith(func(s *infrav1.Beskar7MachineSpec) { s.InspectionImageURL = ociTestImageURL })
		Expect(k8sClient.Create(ctx, m, client.DryRunAll)).
			To(MatchError(ContainSubstring("spec.inspectionImageURL")))
	})
})

var _ = Describe("Boot GET handler, oci:// target image (contract v5.3)", func() {
	It("renders the reference and the manifest digest unchanged", func() {
		testNs := &corev1.Namespace{
			ObjectMeta: metav1.ObjectMeta{GenerateName: "boot-oci-test-"},
		}
		Expect(k8sClient.Create(ctx, testNs)).To(Succeed())
		DeferCleanup(func() { Expect(k8sClient.Delete(ctx, testNs)).To(Succeed()) })
		server := httptest.NewServer(buildBootMux(bootTestConfig()))
		DeferCleanup(server.Close)

		ph, b7m, _, nonce := bootTestFixture(testNs.Name)
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(b7m), b7m)).To(Succeed())
		b7m.Spec.TargetImageURL = ociTestImageURL
		Expect(k8sClient.Update(ctx, b7m)).To(Succeed())

		resp := doBoot(server.URL, testNs.Name, ph.Name, nonce)
		body := readBody(resp)
		Expect(resp.StatusCode).To(Equal(http.StatusOK))
		Expect(strings.Fields(body)).To(ContainElements(
			"beskar7.target="+ociTestImageURL,
			"beskar7.target-digest="+b7m.Spec.TargetImageDigest,
		))
	})
})
