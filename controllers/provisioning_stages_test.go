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
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	. "github.com/onsi/gomega/gstruct"
	"github.com/onsi/gomega/types"
	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	infrav1 "github.com/beskar7/beskar7/api/v1beta2"
	internalmetrics "github.com/beskar7/beskar7/internal/metrics"
)

var _ = Describe("Provisioning failure and stage metrics", func() {
	const (
		pending    = internalmetrics.ProvisioningStagePending
		inspection = internalmetrics.ProvisioningStageInspection
		deployment = internalmetrics.ProvisioningStageDeployment
		success    = internalmetrics.ProvisioningOutcomeSuccess
		failed     = internalmetrics.ProvisioningOutcomeFailed

		pendingFor    = 40 * time.Minute
		inspectionFor = 5 * time.Minute
		deploymentFor = 15 * time.Minute
	)

	type observation struct {
		stage   internalmetrics.ProvisioningStage
		outcome internalmetrics.ProvisioningOutcome
	}

	var (
		ns      string
		r       *Beskar7MachineReconciler
		b7m     *infrav1.Beskar7Machine
		machine *clusterv1.Machine
	)

	// observed returns every stage recorded in the spec's own namespace. Reading a
	// label set creates it empty, so one without observations is left out.
	observed := func() map[observation]time.Duration {
		GinkgoHelper()
		out := map[observation]time.Duration{}
		for _, stage := range []internalmetrics.ProvisioningStage{pending, inspection, deployment} {
			for _, outcome := range []internalmetrics.ProvisioningOutcome{success, failed} {
				m := &dto.Metric{}
				h := internalmetrics.Beskar7MachineProvisioningStageDuration.WithLabelValues(string(stage), string(outcome), ns)
				Expect(h.(prometheus.Metric).Write(m)).To(Succeed())
				if n := m.GetHistogram().GetSampleCount(); n > 0 {
					Expect(n).To(BeEquivalentTo(1), "%s/%s must be recorded once", stage, outcome)
					out[observation{stage, outcome}] = time.Duration(m.GetHistogram().GetSampleSum() * float64(time.Second))
				}
			}
		}
		return out
	}
	// runs returns how often the whole provisioning time was recorded.
	runs := func(outcome internalmetrics.ProvisioningOutcome) uint64 {
		GinkgoHelper()
		m := &dto.Metric{}
		h := internalmetrics.Beskar7MachineProvisioningDuration.WithLabelValues(string(outcome), ns)
		Expect(h.(prometheus.Metric).Write(m)).To(Succeed())
		return m.GetHistogram().GetSampleCount()
	}
	about := func(d time.Duration) types.GomegaMatcher { return BeNumerically("~", d, 15*time.Second) }
	failures := func(reason string) float64 {
		GinkgoHelper()
		m := &dto.Metric{}
		Expect(internalmetrics.Beskar7MachineTerminalFailuresTotal.WithLabelValues(reason, ns).Write(m)).To(Succeed())
		return m.GetCounter().GetValue()
	}
	ago := func(d time.Duration) *metav1.Time { return ptr.To(metav1.NewTime(time.Now().Add(-d))) }

	// hostInRun claims a host for the machine, in state, with the run's times.
	hostInRun := func(state string, inspecting, deploying *metav1.Time) {
		GinkgoHelper()
		host := getPhysicalHost(provisioningHost(ns, "stage-host", b7m.Name, state, nil))
		host.Status.InspectionTimestamp, host.Status.DeployingTimestamp = inspecting, deploying
		Expect(k8sClient.Status().Update(ctx, host)).To(Succeed())
	}
	reconcileOnce := func() {
		GinkgoHelper()
		_, err := r.reconcileNormal(ctx, r.Log, b7m, machine)
		Expect(err).NotTo(HaveOccurred())
	}

	BeforeEach(func() {
		testNs := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{GenerateName: "stage-metrics-"}}
		Expect(k8sClient.Create(ctx, testNs)).To(Succeed())
		DeferCleanup(func() { Expect(k8sClient.Delete(ctx, testNs)).To(Succeed()) })
		ns = testNs.Name
		r = &Beskar7MachineReconciler{
			Client: k8sClient, Scheme: k8sClient.Scheme(),
			Log:                  ctrl.Log.WithName("stage-metrics"),
			RedfishClientFactory: reachableBMC(),
		}
		b7m, machine = consumerWithBootstrapData(ns, "stage-machine", "STAGES")
		b7m.Finalizers = []string{Beskar7MachineFinalizer}
		b7m.CreationTimestamp = *ago(pendingFor + inspectionFor + deploymentFor)
	})

	It("splits a successful run into its three stages, once", func() {
		hostInRun(infrav1.StateReady, ago(inspectionFor+deploymentFor), ago(deploymentFor))

		reconcileOnce()
		Expect(b7m.Status.Ready).To(BeTrue())
		reconcileOnce()

		Expect(runs(success)).To(BeEquivalentTo(1))
		Expect(observed()).To(MatchAllKeys(Keys{
			observation{pending, success}:    about(pendingFor),
			observation{inspection, success}: about(inspectionFor),
			observation{deployment, success}: about(deploymentFor),
		}))
	})

	It("records nothing while the run is still going", func() {
		hostInRun(infrav1.StateDeploying, ago(2*time.Minute), ago(time.Minute))
		reconcileOnce()
		Expect(b7m.Status.Ready).To(BeFalse())
		Expect(observed()).To(BeEmpty())
	})

	It("fails the deployment stage of a run that timed out deploying", func() {
		r.DeploymentTimeout = time.Minute
		hostInRun(infrav1.StateDeploying, ago(inspectionFor+deploymentFor), ago(deploymentFor))
		reconcileOnce()

		Expect(observed()).To(MatchAllKeys(Keys{
			observation{pending, success}:    about(pendingFor),
			observation{inspection, success}: about(inspectionFor),
			observation{deployment, failed}:  about(deploymentFor),
		}))
		Expect(failures(DeploymentTimedOutReason)).To(Equal(1.0))
		Expect(runs(failed)).To(BeEquivalentTo(1))
	})

	It("fails the inspection stage of a run that timed out inspecting", func() {
		r.InspectionTimeout = time.Minute
		hostInRun(infrav1.StateInspecting, ago(inspectionFor+deploymentFor), nil)
		reconcileOnce()

		Expect(observed()).To(MatchAllKeys(Keys{
			observation{pending, success}:   about(pendingFor),
			observation{inspection, failed}: about(inspectionFor + deploymentFor),
		}))
		Expect(failures(infrav1.InspectionTimedOutReason)).To(Equal(1.0))
	})

	It("places a bootstrap failure in the stage the run was in", func() {
		hostInRun(infrav1.StateDeploying, ago(inspectionFor+deploymentFor), ago(deploymentFor))
		Expect(k8sClient.Delete(ctx, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{
			Name: *machine.Spec.Bootstrap.DataSecretName, Namespace: ns,
		}})).To(Succeed())
		reconcileOnce()

		Expect(observed()).To(HaveKey(observation{deployment, failed}))
		Expect(failures(infrav1.BootstrapDataUnavailableReason)).To(Equal(1.0))
	})

	It("fails the pending stage of a run that never held a host", func() {
		b7m.Spec.HostSelector = &metav1.LabelSelector{MatchExpressions: []metav1.LabelSelectorRequirement{
			{Key: "rack", Operator: "Near", Values: []string{"r1"}},
		}}
		reconcileOnce()

		Expect(observed()).To(MatchAllKeys(Keys{
			observation{pending, failed}: about(pendingFor + inspectionFor + deploymentFor),
		}))
		Expect(failures(infrav1.InvalidHostSelectorReason)).To(Equal(1.0))
	})

	It("counts a provisioned machine's failure, but not as a provisioning run", func() {
		hostInRun(infrav1.StateDeploying, ago(inspectionFor+deploymentFor), ago(deploymentFor))
		host := getPhysicalHost(client.ObjectKey{Namespace: ns, Name: "stage-host"})
		b7m.Spec.ProviderID = providerID(host.Namespace, host.Name)
		r.DeploymentTimeout = time.Minute
		reconcileOnce()

		Expect(isTerminallyFailed(b7m)).To(BeTrue())
		Expect(failures(DeploymentTimedOutReason)).To(Equal(1.0))
		Expect(observed()).To(BeEmpty())
		Expect(runs(failed)).To(BeZero())
	})

	It("does not record a machine that is Ready again after clusterctl move", func() {
		hostInRun(infrav1.StateReady, nil, nil)
		b7m.Spec.ProviderID = providerID(ns, "stage-host")
		reconcileOnce()
		Expect(b7m.Status.Ready).To(BeTrue())
		Expect(observed()).To(BeEmpty())
		Expect(runs(success)).To(BeZero())
	})

	It("never records a negative duration when the clocks disagree", func() {
		now := time.Now()
		host := &infrav1.PhysicalHost{Status: infrav1.PhysicalHostStatus{InspectionTimestamp: ago(time.Hour)}}
		for _, s := range provisioningStages(metav1.NewTime(now), host, now) {
			Expect(s.duration).To(BeNumerically(">=", 0), string(s.stage))
		}
	})
})
