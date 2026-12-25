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
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	ctrl "sigs.k8s.io/controller-runtime"

	infrav1 "github.com/beskar7/beskar7/api/v1beta2"
	internalmetrics "github.com/beskar7/beskar7/internal/metrics"
)

var _ = Describe("Provisioning time metric", func() {
	const (
		success = internalmetrics.ProvisioningOutcomeSuccess
		failed  = internalmetrics.ProvisioningOutcomeFailed

		hostName = "metric-host"
	)

	var (
		ns      string
		r       *Beskar7MachineReconciler
		b7m     *infrav1.Beskar7Machine
		machine *clusterv1.Machine
	)

	// runs returns how often a provisioning run was recorded in the spec's own namespace.
	runs := func(outcome internalmetrics.ProvisioningOutcome) uint64 {
		GinkgoHelper()
		m := &dto.Metric{}
		h := internalmetrics.Beskar7MachineProvisioningDuration.WithLabelValues(string(outcome), ns)
		Expect(h.(prometheus.Metric).Write(m)).To(Succeed())
		return m.GetHistogram().GetSampleCount()
	}
	reconcileTwice := func() {
		GinkgoHelper()
		for range 2 {
			_, err := r.reconcileNormal(ctx, r.Log, b7m, machine)
			Expect(err).NotTo(HaveOccurred())
			if isTerminallyFailed(b7m) {
				return // Reconcile never runs reconcileNormal on a failed machine.
			}
		}
	}
	// deployTimesOut claims a host whose deployment has already run too long.
	deployTimesOut := func() {
		GinkgoHelper()
		host := getPhysicalHost(provisioningHost(ns, hostName, b7m.Name, infrav1.StateDeploying, nil))
		host.Status.DeployingTimestamp = ptr.To(metav1.NewTime(time.Now().Add(-time.Hour)))
		Expect(k8sClient.Status().Update(ctx, host)).To(Succeed())
		r.DeploymentTimeout = time.Minute
	}

	BeforeEach(func() {
		testNs := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{GenerateName: "provisioning-metric-"}}
		Expect(k8sClient.Create(ctx, testNs)).To(Succeed())
		DeferCleanup(func() { Expect(k8sClient.Delete(ctx, testNs)).To(Succeed()) })
		ns = testNs.Name
		r = &Beskar7MachineReconciler{
			Client: k8sClient, Scheme: k8sClient.Scheme(),
			Log:                  ctrl.Log.WithName("provisioning-metric"),
			RedfishClientFactory: reachableBMC(),
		}
		b7m, machine = consumerWithBootstrapData(ns, "metric-machine", "METRIC")
		b7m.Finalizers = []string{Beskar7MachineFinalizer}
	})

	It("records a run once when the machine becomes Ready", func() {
		provisioningHost(ns, hostName, b7m.Name, infrav1.StateReady, nil)
		reconcileTwice()
		Expect(b7m.Status.Ready).To(BeTrue())
		Expect(runs(success)).To(BeEquivalentTo(1))
	})

	It("records a run that failed before the machine was ever Ready", func() {
		deployTimesOut()
		reconcileTwice()
		Expect(isTerminallyFailed(b7m)).To(BeTrue())
		Expect(runs(failed)).To(BeEquivalentTo(1))
	})

	It("does not record a machine that is Ready again after clusterctl move", func() {
		provisioningHost(ns, hostName, b7m.Name, infrav1.StateReady, nil)
		b7m.Spec.ProviderID = providerID(ns, hostName)
		reconcileTwice()
		Expect(b7m.Status.Ready).To(BeTrue())
		Expect(runs(success)).To(BeZero())
	})

	It("does not record a provisioned machine that fails later", func() {
		deployTimesOut()
		b7m.Spec.ProviderID = providerID(ns, hostName)
		reconcileTwice()
		Expect(isTerminallyFailed(b7m)).To(BeTrue())
		Expect(runs(failed)).To(BeZero())
	})
})
