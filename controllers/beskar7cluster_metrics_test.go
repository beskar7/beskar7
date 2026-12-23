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
	"errors"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	infrav1 "github.com/beskar7/beskar7/api/v1beta2"
	internalmetrics "github.com/beskar7/beskar7/internal/metrics"
)

var _ = Describe("Beskar7Cluster reconciliation metrics", func() {
	var (
		ctx context.Context
		ns  string
		req ctrl.Request
	)

	unavailable := errors.New("the API server is unavailable")

	reconcileWith := func(c client.Client) error {
		r := &Beskar7ClusterReconciler{Client: c, Scheme: k8sClient.Scheme()}
		_, err := r.Reconcile(ctx, req)
		return err
	}
	failing := func(funcs interceptor.Funcs) client.Client {
		base, err := client.NewWithWatch(cfg, client.Options{Scheme: k8sClient.Scheme()})
		Expect(err).NotTo(HaveOccurred())
		return interceptor.NewClient(base, funcs)
	}
	value := func(c prometheus.Counter) float64 {
		m := &dto.Metric{}
		Expect(c.Write(m)).To(Succeed())
		return m.GetCounter().GetValue()
	}
	reconciles := func(outcome string) float64 {
		return value(internalmetrics.ControllerReconciliationTotal.WithLabelValues("beskar7cluster", outcome, ns))
	}
	errorCount := func(errorType string) float64 {
		return value(internalmetrics.ControllerErrorsTotal.WithLabelValues("beskar7cluster", errorType, ns))
	}
	expectCountedAsError := func(c client.Client) {
		GinkgoHelper()
		successes := reconciles("success")
		Expect(reconcileWith(c)).To(MatchError(ContainSubstring(unavailable.Error())))
		Expect(reconciles("error")).To(Equal(1.0))
		Expect(reconciles("success")).To(Equal(successes), "a failed reconcile must not count as a success")
		Expect(errorCount("unknown")).To(Equal(1.0))
		Expect(errorCount("")).To(BeZero(), "error_type must not be empty")
	}

	BeforeEach(func() {
		ctx = context.Background()
		testNs := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{GenerateName: "b7cluster-metrics-"}}
		Expect(k8sClient.Create(ctx, testNs)).To(Succeed())
		DeferCleanup(func() { Expect(k8sClient.Delete(ctx, testNs)).To(Succeed()) })
		ns = testNs.Name

		owner := &clusterv1.Cluster{
			ObjectMeta: metav1.ObjectMeta{Name: "metrics", Namespace: ns},
			Spec: clusterv1.ClusterSpec{InfrastructureRef: clusterv1.ContractVersionedObjectReference{
				APIGroup: infrav1.GroupVersion.Group, Kind: "Beskar7Cluster", Name: "metrics",
			}},
		}
		Expect(k8sClient.Create(ctx, owner)).To(Succeed())
		b7cluster := &infrav1.Beskar7Cluster{ObjectMeta: metav1.ObjectMeta{
			Name: "metrics", Namespace: ns,
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: clusterv1.GroupVersion.String(), Kind: "Cluster", Name: owner.Name, UID: owner.UID,
			}},
		}}
		Expect(k8sClient.Create(ctx, b7cluster)).To(Succeed())
		req = ctrl.Request{NamespacedName: client.ObjectKeyFromObject(b7cluster)}
	})

	It("counts a failed pause check as an error", func() {
		expectCountedAsError(failing(interceptor.Funcs{
			SubResourcePatch: func(context.Context, client.Client, string, client.Object, client.Patch, ...client.SubResourcePatchOption) error {
				return unavailable
			},
		}))
	})

	It("counts a failed final patch as an error", func() {
		By("recording the Paused condition, so the next pass gets to the finalizer")
		Expect(reconcileWith(k8sClient)).To(Succeed())
		expectCountedAsError(failing(interceptor.Funcs{
			Patch: func(context.Context, client.WithWatch, client.Object, client.Patch, ...client.PatchOption) error {
				return unavailable
			},
		}))
	})

	It("counts failed failure domain discovery as an error", func() {
		By("recording the Paused condition and the finalizer")
		Expect(reconcileWith(k8sClient)).To(Succeed())
		Expect(reconcileWith(k8sClient)).To(Succeed())
		expectCountedAsError(failing(interceptor.Funcs{
			List: func(ctx context.Context, c client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
				if _, isHosts := list.(*infrav1.PhysicalHostList); isHosts {
					return unavailable
				}
				return c.List(ctx, list, opts...)
			},
		}))
	})

	It("counts a pass that returns no error as a success", func() {
		Expect(reconcileWith(k8sClient)).To(Succeed())
		Expect(reconciles("success")).To(Equal(1.0))
		Expect(reconciles("error")).To(BeZero())
	})

	It("counts a deleted Beskar7Cluster as not_found", func() {
		req.Name = "gone"
		Expect(reconcileWith(k8sClient)).To(Succeed())
		Expect(reconciles("not_found")).To(Equal(1.0))
		Expect(reconciles("success")).To(BeZero())
	})
})
