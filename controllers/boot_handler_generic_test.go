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
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"

	infrav1 "github.com/beskar7/beskar7/api/v1beta2"
)

const (
	genericBootOwnerMachine = "generic-owner-machine"
	// genericBootDottedOwnerMachine is an owner Machine name that is not a single DNS label.
	genericBootDottedOwnerMachine = "generic.owner.machine"
)

var _ = Describe("Boot GET handler, Generic layout (contract v5)", func() {
	var (
		testNs *corev1.Namespace
		server *httptest.Server
	)

	BeforeEach(func() {
		testNs = &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{GenerateName: "boot-generic-test-"}}
		Expect(k8sClient.Create(ctx, testNs)).To(Succeed())
		server = httptest.NewServer(buildBootMux(bootTestConfig()))
	})

	AfterEach(func() {
		server.Close()
		Expect(k8sClient.Delete(ctx, testNs)).To(Succeed())
	})

	// setOwner gives the machine an owner Machine of that name.
	setOwner := func(b7m *infrav1.Beskar7Machine, owner string) {
		fresh := &infrav1.Beskar7Machine{}
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(b7m), fresh)).To(Succeed())
		machine := &clusterv1.Machine{
			ObjectMeta: metav1.ObjectMeta{Name: owner, Namespace: b7m.Namespace},
			Spec: clusterv1.MachineSpec{
				ClusterName: "boot-generic-cluster",
				InfrastructureRef: clusterv1.ContractVersionedObjectReference{
					APIGroup: infrav1.GroupVersion.Group, Kind: "Beskar7Machine", Name: b7m.Name,
				},
				Bootstrap: clusterv1.Bootstrap{DataSecretName: new(string)},
			},
		}
		Expect(k8sClient.Create(ctx, machine)).To(Succeed())
		fresh.OwnerReferences = []metav1.OwnerReference{{
			APIVersion: clusterv1.GroupVersion.String(), Kind: "Machine", Name: machine.Name, UID: machine.UID,
		}}
		Expect(k8sClient.Update(ctx, fresh)).To(Succeed())
	}

	It("renders beskar7.layout=generic and the owner Machine's name right after beskar7.ca", func() {
		ph, b7m, _, nonce := bootTestFixtureWithLayout(testNs.Name, infrav1.TargetImageLayoutGeneric)
		setOwner(b7m, genericBootOwnerMachine)

		resp := doBoot(server.URL, testNs.Name, ph.Name, nonce)
		body := readBody(resp)
		Expect(resp.StatusCode).To(Equal(http.StatusOK))

		kernel := strings.Split(body, "\n")[1]
		fields := strings.Fields(kernel)
		caIdx := -1
		for i, f := range fields {
			if strings.HasPrefix(f, "beskar7.ca=") {
				caIdx = i
			}
		}
		Expect(caIdx).To(BeNumerically(">", 0))
		Expect(fields[caIdx+1:]).To(HaveExactElements(
			"beskar7.layout="+bootLayoutGeneric,
			"beskar7.hostname="+genericBootOwnerMachine,
			kernelParamLoglevel,
		))
	})

	It("renders no layout parameter for an explicit Kairos machine", func() {
		ph, _, _, nonce := bootTestFixtureWithLayout(testNs.Name, infrav1.TargetImageLayoutKairos)

		resp := doBoot(server.URL, testNs.Name, ph.Name, nonce)
		body := readBody(resp)
		Expect(resp.StatusCode).To(Equal(http.StatusOK))
		Expect(body).NotTo(ContainSubstring("beskar7.layout"))
		Expect(body).NotTo(ContainSubstring("beskar7.hostname"))
	})

	It("refuses a Generic machine without an owner Machine with the opaque failure", func() {
		ph, _, _, nonce := bootTestFixtureWithLayout(testNs.Name, infrav1.TargetImageLayoutGeneric)

		resp := doBoot(server.URL, testNs.Name, ph.Name, nonce)
		_ = readBody(resp)
		Expect(resp.StatusCode).To(Equal(http.StatusNotFound))
	})

	It("refuses a Generic machine whose owner Machine name is not a DNS label, rendering no hostname", func() {
		ph, b7m, _, nonce := bootTestFixtureWithLayout(testNs.Name, infrav1.TargetImageLayoutGeneric)
		setOwner(b7m, genericBootDottedOwnerMachine)

		resp := doBoot(server.URL, testNs.Name, ph.Name, nonce)
		body := readBody(resp)
		Expect(resp.StatusCode).To(Equal(http.StatusNotFound))
		Expect(body).NotTo(ContainSubstring(genericBootDottedOwnerMachine), "a dotted name must never reach the cmdline")
	})
})

func TestValidateMachineHostname(t *testing.T) {
	cases := map[string]bool{
		"machine-01":                        true,
		"md-0-abcde-x7k2p":                  true,
		"a":                                 true,
		"0":                                 true,
		strings.Repeat("a", 63):             true,
		strings.Repeat("a", 64):             false,
		"workers.rack-1":                    false,
		"a.b":                               false,
		"machine_01":                        false,
		"":                                  false,
		"Machine-01":                        false,
		"-leading":                          false,
		"trailing-":                         false,
		"machine-01 beskar7.token=injected": false,
		"machine\n01":                       false,
		"machine=01":                        false,
	}
	for hostname, valid := range cases {
		t.Run(hostname, func(t *testing.T) {
			err := validateMachineHostname(hostname)
			if valid && err != nil {
				t.Errorf("validateMachineHostname(%q) = %v, want nil", hostname, err)
			}
			if !valid && err == nil {
				t.Errorf("validateMachineHostname(%q) = nil, want an error", hostname)
			}
		})
	}
}
