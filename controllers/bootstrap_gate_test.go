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
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/tools/events"
	"sigs.k8s.io/cluster-api/util/conditions"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	infrav1 "github.com/beskar7/beskar7/api/v1beta2"
	"github.com/beskar7/beskar7/internal/auth"
)

var _ = Describe("Bootstrap GET handler, accepted report gate (contract §4.3)", func() {
	const (
		hostName        = "accept-gate-host"
		bootstrapMarker = "accept-gate-marker"
		// reportedCores is what postInspectionReport reports.
		reportedCores = 8
	)

	var (
		ns             *corev1.Namespace
		hostReconciler *PhysicalHostReconciler
		key            client.ObjectKey
		token          string
	)

	BeforeEach(func() {
		ns = &corev1.Namespace{
			ObjectMeta: metav1.ObjectMeta{GenerateName: "bootstrap-accept-"},
		}
		Expect(k8sClient.Create(ctx, ns)).To(Succeed())
		Expect(k8sClient.Create(ctx, bmcCredentialsSecret(ns.Name))).To(Succeed())

		hostReconciler = &PhysicalHostReconciler{
			Client:               k8sClient,
			Scheme:               k8sClient.Scheme(),
			Log:                  ctrl.Log.WithName("bootstrap-accept-host"),
			Recorder:             events.NewFakeRecorder(10),
			RedfishClientFactory: reachableBMC(),
		}

		machine, _ := consumerWithBootstrapData(ns.Name, "accept-gate-machine", bootstrapMarker)
		key = provisioningHost(ns.Name, hostName, machine.Name, infrav1.StateInspecting, nil)

		var err error
		token, _, err = auth.MintToken()
		Expect(err).NotTo(HaveOccurred())
		nonce, _, err := auth.MintToken()
		Expect(err).NotTo(HaveOccurred())

		data := boundCredentialData(machine.Name, token, 30*time.Minute, nonce, 10*time.Minute)
		data[bootstrapConsumerUIDSecretKey] = []byte(machine.UID)
		putCredentialSecret(key, data)
	})

	AfterEach(func() {
		Expect(k8sClient.Delete(ctx, ns)).To(Succeed())
	})

	fetch := func() *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/bootstrap/"+key.Namespace+"/"+key.Name, nil)
		req.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		buildBootstrapMux().ServeHTTP(w, req)

		return w
	}

	expectRefused := func() {
		w := fetch()
		Expect(w.Code).To(Equal(http.StatusNotFound), "the inspector polls on a 404 and does not write the disk")
		Expect(w.Body.String()).NotTo(ContainSubstring(bootstrapMarker))
	}

	// inspect posts the report and lets the host read it.
	inspect := func() *infrav1.PhysicalHost {
		postInspectionReport(key)
		inspected := settlePhysicalHost(hostReconciler, key)
		Expect(inspected.Status.State).To(Equal(infrav1.StateInspecting))
		Expect(inspected.Status.InspectionPhase).To(Equal(infrav1.InspectionPhaseComplete))

		return inspected
	}

	It("returns 404 while the host is Inspecting, even with this run's report in", func() {
		expectRefused()

		inspect()
		expectRefused()
	})

	It("returns 200 once the machine has accepted the report and the host is Deploying", func() {
		validateOnMachine(inspect(), &infrav1.HardwareRequirements{MinCPUCores: reportedCores})
		Expect(settlePhysicalHost(hostReconciler, key).Status.State).To(Equal(infrav1.StateDeploying))

		w := fetch()
		Expect(w.Code).To(Equal(http.StatusOK))
		Expect(w.Body.String()).To(ContainSubstring(bootstrapMarker))
	})

	It("never serves a host whose report misses hardwareRequirements", func() {
		machine := validateOnMachine(inspect(), &infrav1.HardwareRequirements{MinCPUCores: reportedCores + 1})
		Expect(conditions.GetReason(machine, infrav1.InfrastructureReadyCondition)).
			To(Equal(infrav1.HardwareRequirementsNotMetReason))

		Expect(settlePhysicalHost(hostReconciler, key).Status.State).To(Equal(infrav1.StateInspecting))
		expectRefused()
	})
})
