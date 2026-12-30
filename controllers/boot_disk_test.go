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
	"net/http"
	"net/http/httptest"
	"strings"

	infrav1 "github.com/beskar7/beskar7/api/v1beta2"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

func diskModelOfLen(n int) string {
	return strings.Repeat("a", n)
}

var _ = Describe("bootDiskParams", func() {
	It("renders nothing without requirements", func() {
		Expect(bootDiskParams(nil)).To(BeEmpty())
	})

	It("renders only the fields that are set", func() {
		Expect(bootDiskParams(&infrav1.TargetDiskRequirements{Type: infrav1.DiskTypeSSD})).To(
			Equal(" beskar7.disk-type=SSD"))
	})

	DescribeTable("encodes the model",
		func(model, want string) {
			Expect(encodeDiskModel(model)).To(Equal(want))
		},
		Entry("letters, digits, plain symbols and wildcards", "Az09._-*", "Az09._-*"),
		Entry("spaces", "ACME SSD*", "ACME%20SSD*"),
		Entry("a percent sign", "100%20", "100%2520"),
		Entry("symbols", `a"b/c=d~`, "a%22b%2Fc%3Dd%7E"),
	)
})

var _ = Describe("validateBootDiskRequirements", func() {
	specWith := func(reqs infrav1.TargetDiskRequirements) *infrav1.Beskar7MachineSpec {
		return &infrav1.Beskar7MachineSpec{
			HardwareRequirements: &infrav1.HardwareRequirements{TargetDisk: &reqs},
		}
	}

	It("accepts a machine without requirements, and a valid one", func() {
		Expect(validateBootDiskRequirements(&infrav1.Beskar7MachineSpec{TargetDisk: "sda"})).To(Succeed())
		Expect(validateBootDiskRequirements(specWith(infrav1.TargetDiskRequirements{
			MinSizeGB: 400,
			MaxSizeGB: 400,
			Type:      infrav1.DiskTypeNVMe,
			Model:     diskModelOfLen(64),
		}))).To(Succeed())
	})

	DescribeTable("refuses what the CRD refuses",
		func(reqs infrav1.TargetDiskRequirements) {
			Expect(validateBootDiskRequirements(specWith(reqs))).NotTo(Succeed())
		},
		Entry("no field", infrav1.TargetDiskRequirements{}),
		Entry("a negative size", infrav1.TargetDiskRequirements{MinSizeGB: -1}),
		Entry("a minimum above the maximum", infrav1.TargetDiskRequirements{MinSizeGB: 2, MaxSizeGB: 1}),
		Entry("an unknown type", infrav1.TargetDiskRequirements{Type: "SSD beskar7.x=1"}),
		Entry("a long model", infrav1.TargetDiskRequirements{Model: diskModelOfLen(65)}),
		Entry("a newline in the model", infrav1.TargetDiskRequirements{Model: "a\nb"}),
		Entry("a model that is not ASCII", infrav1.TargetDiskRequirements{Model: "\u00e9"}),
	)

	It("refuses a pin together with the requirements", func() {
		spec := specWith(infrav1.TargetDiskRequirements{MinSizeGB: 400})
		spec.TargetDisk = "sda"
		Expect(validateBootDiskRequirements(spec)).NotTo(Succeed())
	})
})

var _ = Describe("Boot GET handler, target disk requirements (contract v5.4)", func() {
	It("renders the parameters in place of beskar7.disk", func() {
		testNs := &corev1.Namespace{
			ObjectMeta: metav1.ObjectMeta{GenerateName: "boot-disk-test-"},
		}
		Expect(k8sClient.Create(ctx, testNs)).To(Succeed())
		DeferCleanup(func() {
			Expect(k8sClient.Delete(ctx, testNs)).To(Succeed())
		})
		server := httptest.NewServer(buildBootMux(bootTestConfig()))
		DeferCleanup(server.Close)

		ph, b7m, _, nonce := bootTestFixture(testNs.Name)
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(b7m), b7m)).To(Succeed())
		b7m.Spec.TargetDisk = ""
		b7m.Spec.HardwareRequirements = largeNVMe("")
		Expect(k8sClient.Update(ctx, b7m)).To(Succeed())

		resp := doBoot(server.URL, testNs.Name, ph.Name, nonce)
		body := readBody(resp)
		Expect(resp.StatusCode).To(Equal(http.StatusOK))
		Expect(body).To(ContainSubstring(
			" beskar7.disk-min-gb=400 beskar7.disk-type=NVMe beskar7.disk-model=ACME%20SSD* "))
		Expect(body).NotTo(ContainSubstring("beskar7.disk="))
	})
})
