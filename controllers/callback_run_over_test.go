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
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	infrav1 "github.com/beskar7/beskar7/api/v1beta2"
	"github.com/beskar7/beskar7/internal/auth"
)

// A token whose run is over is kept for a few minutes so the inspector can
// retry /provisioned and /provision-failed. It opened every bearer route for
// that time, so a host whose machine had timed out could still post its report,
// fetch the bootstrap data and install a node nobody was waiting for (#369).
var _ = Describe("The token of a run that is over opens only the two outcome routes", func() {
	const (
		hostName    = "run-over-host"
		machineName = "run-over-machine"
	)

	var (
		ns      string
		key     client.ObjectKey
		machine *infrav1.Beskar7Machine
		r       *Beskar7MachineReconciler
		server  *httptest.Server
		token   string
	)

	BeforeEach(func() {
		testNs := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{GenerateName: "run-over-"}}
		Expect(k8sClient.Create(ctx, testNs)).To(Succeed())
		DeferCleanup(func() { Expect(k8sClient.Delete(ctx, testNs)).To(Succeed()) })
		ns = testNs.Name

		log := ctrl.Log.WithName("run-over")
		r = &Beskar7MachineReconciler{
			Client: k8sClient, Scheme: k8sClient.Scheme(), Log: log,
			RedfishClientFactory: reachableBMC(),
		}
		claims := claimReader{Reader: k8sClient}
		outcome, run := newBearerTokenVerifier(claims, log), newRunTokenVerifier(claims, log)
		mux := http.NewServeMux()
		mux.Handle("POST /api/v1/inspection/{namespace}/{hostName}",
			auth.RequireBearer(log, newInspectionTokenVerifier(claims, log), &InspectionHandler{Client: k8sClient, Log: log}))
		mux.Handle("GET /api/v1/bootstrap/{namespace}/{hostName}",
			auth.RequireBearer(log, run, &BootstrapHandler{Client: k8sClient, Log: log}))
		mux.Handle("GET /api/v1/network-data/{namespace}/{hostName}",
			auth.RequireBearer(log, run, &NetworkDataHandler{Client: k8sClient, Log: log}))
		mux.Handle("POST /api/v1/provisioned/{namespace}/{hostName}",
			auth.RequireBearer(log, outcome, &ProvisionedHandler{Client: k8sClient, Log: log}))
		mux.Handle("POST /api/v1/provision-failed/{namespace}/{hostName}",
			auth.RequireBearer(log, outcome, &ProvisionFailedHandler{Client: k8sClient, Log: log}))
		server = httptest.NewServer(mux)
		DeferCleanup(server.Close)
	})

	// claimed creates the machine and its host in state, with network data and fresh credentials.
	claimed := func(state string) {
		GinkgoHelper()
		machine, _ = consumerWithBootstrapData(ns, machineName, "RUN-OVER")
		if state == infrav1.StateError {
			key = interruptedDeployHost(ns, hostName, machineName, nil)
		} else {
			key = provisioningHost(ns, hostName, machineName, state, nil)
		}
		Expect(k8sClient.Create(ctx, &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{
				Name: "run-over-network", Namespace: ns,
				Annotations: map[string]string{NetworkDataHostAnnotation: hostName},
			},
			Data: map[string][]byte{networkDataSecretKey: []byte("network:\n  version: 2\n")},
		})).To(Succeed())
		host := getPhysicalHost(key)
		base := host.DeepCopy()
		host.Spec.NetworkDataSecretRef = "run-over-network"
		Expect(k8sClient.Patch(ctx, host, client.MergeFrom(base))).To(Succeed())
		token = ensureCredentials(r, machine, getPhysicalHost(key), time.Now()).token
	}
	call := func(method, route string) int {
		GinkgoHelper()
		code, _ := callbackRequest(method, server.URL+"/api/v1/"+route+"/"+key.Namespace+"/"+key.Name, token)
		return code
	}
	failMachine := func() {
		GinkgoHelper()
		r.markTerminalFailure(machine, DeploymentTimedOutReason, "too late")
		Expect(k8sClient.Status().Update(ctx, machine)).To(Succeed())
	}
	expectRunRoutesOpen := func() {
		GinkgoHelper()
		Expect(call(http.MethodGet, "bootstrap")).To(Equal(http.StatusOK))
		Expect(call(http.MethodGet, "network-data")).To(Equal(http.StatusOK))
		Expect(call(http.MethodPost, "inspection")).To(Equal(http.StatusAccepted))
	}
	expectOnlyOutcomeRoutes := func() {
		GinkgoHelper()
		Expect(call(http.MethodPost, "inspection")).To(Equal(http.StatusUnauthorized))
		Expect(call(http.MethodGet, "bootstrap")).To(Equal(http.StatusUnauthorized))
		Expect(call(http.MethodGet, "network-data")).To(Equal(http.StatusUnauthorized))
		Expect(call(http.MethodPost, "provisioned")).To(Equal(http.StatusAccepted))
		Expect(call(http.MethodPost, "provision-failed")).To(Equal(http.StatusAccepted))
	}

	It("leaves a run in progress unchanged", func() {
		claimed(infrav1.StateDeploying)
		expectRunRoutesOpen()
	})

	It("refuses the report, /bootstrap and /network-data once the failed machine's token is cut", func() {
		claimed(infrav1.StateDeploying)
		failMachine()
		Expect(r.limitBootstrapTokenAfterFailure(ctx, r.Log, machine, time.Now())).To(Succeed())
		expectOnlyOutcomeRoutes()
	})

	It("refuses them once the token is cut because the host is Ready", func() {
		claimed(infrav1.StateReady)
		_, err := r.handleReadyHost(ctx, r.Log, machine, getPhysicalHost(key))
		Expect(err).NotTo(HaveOccurred())
		expectOnlyOutcomeRoutes()
	})

	It("refuses them for a token that had less than the grace left, without extending it", func() {
		claimed(infrav1.StateDeploying)
		secret := getCredentialSecret(key)
		secret.Data[bootstrapTokenExpiresAtSecretKey] = credentialTime(time.Now().Add(2 * time.Minute))
		Expect(k8sClient.Update(ctx, secret)).To(Succeed())
		failMachine()
		Expect(r.limitBootstrapTokenAfterFailure(ctx, r.Log, machine, time.Now())).To(Succeed())

		Expect(getCredentialSecret(key).Data).To(
			HaveKeyWithValue(bootstrapTokenExpiresAtSecretKey, secret.Data[bootstrapTokenExpiresAtSecretKey]))
		expectOnlyOutcomeRoutes()
	})

	DescribeTable("does not serve a failed machine whose token is not cut yet", func(state string) {
		claimed(state)
		failMachine()
		Expect(call(http.MethodGet, "bootstrap")).To(Equal(http.StatusUnauthorized))
		Expect(call(http.MethodGet, "network-data")).To(Equal(http.StatusUnauthorized))
	},
		Entry("while its host is Deploying", infrav1.StateDeploying),
		// The accepted report gate alone would answer 404, which the inspector keeps polling.
		Entry("while its host is Inspecting", infrav1.StateInspecting),
	)

	It("waits, as the cut does, while the host is in an Error about its BMC", func() {
		claimed(infrav1.StateError)
		failMachine()
		Expect(r.limitBootstrapTokenAfterFailure(ctx, r.Log, machine, time.Now())).To(Succeed())
		Expect(call(http.MethodGet, "network-data")).To(Equal(http.StatusOK))
		Expect(call(http.MethodPost, "provisioned")).To(Equal(http.StatusAccepted))
	})

	It("answers 401 from /network-data when the machine is gone, never the 404 that means no network data", func() {
		claimed(infrav1.StateDeploying)
		Expect(k8sClient.Delete(ctx, machine)).To(Succeed())
		Expect(call(http.MethodGet, "network-data")).To(Equal(http.StatusUnauthorized))
	})

	It("does not carry over to a token an older controller minted next to the old mark", func() {
		claimed(infrav1.StateDeploying)
		secret := getCredentialSecret(key)
		secret.Data[runEndedTokenHashSecretKey] = []byte(auth.Hash("an-earlier-token"))
		Expect(k8sClient.Update(ctx, secret)).To(Succeed())
		expectRunRoutesOpen()
	})

	It("is dropped when a new token is minted", func() {
		claimed(infrav1.StateDeploying)
		failMachine()
		Expect(r.limitBootstrapTokenAfterFailure(ctx, r.Log, machine, time.Now())).To(Succeed())
		Expect(getCredentialSecret(key).Data).To(HaveKey(runEndedTokenHashSecretKey))

		machine.Status.Phase = ptr.To(infrav1.PhaseInspecting)
		Expect(k8sClient.Status().Update(ctx, machine)).To(Succeed())
		token = ensureCredentials(r, machine, getPhysicalHost(key), time.Now()).token
		Expect(getCredentialSecret(key).Data).NotTo(HaveKey(runEndedTokenHashSecretKey))
		expectRunRoutesOpen()
	})
})
