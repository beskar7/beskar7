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
	"strings"
	"time"

	infrav1 "github.com/beskar7/beskar7/api/v1beta2"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// layoutImmutableMessage is the message of the Beskar7Machine targetImageLayout transition rule.
const layoutImmutableMessage = "targetImageLayout is immutable"

var _ = Describe("targetImageLayout admission rules", func() {
	// createMachine stores a Beskar7Machine with the given layout and removes it after the spec.
	createMachine := func(name string, layout infrav1.TargetImageLayout) *infrav1.Beskar7Machine {
		m := testPoolMachine(name, "default", "")
		m.Spec.TargetImageLayout = layout
		Expect(k8sClient.Create(ctx, m)).To(Succeed())
		DeferCleanup(func() { Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, m))).To(Succeed()) })
		return m
	}
	// setLayout updates the stored machine to layout and returns the API server's answer.
	setLayout := func(m *infrav1.Beskar7Machine, layout infrav1.TargetImageLayout) error {
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(m), m)).To(Succeed())
		m.Spec.TargetImageLayout = layout
		return k8sClient.Update(ctx, m)
	}

	It("lets an unset layout be set to Kairos and back, since both mean Kairos", func() {
		m := createMachine("crd-layout-unset", "")
		Expect(setLayout(m, infrav1.TargetImageLayoutKairos)).To(Succeed())
		Expect(setLayout(m, "")).To(Succeed())
	})

	It("refuses a change between Kairos and Generic, either way", func() {
		kairos := createMachine("crd-layout-kairos", "")
		Expect(setLayout(kairos, infrav1.TargetImageLayoutGeneric)).To(MatchError(ContainSubstring(layoutImmutableMessage)))

		generic := createMachine("crd-layout-generic", infrav1.TargetImageLayoutGeneric)
		Expect(setLayout(generic, infrav1.TargetImageLayoutKairos)).To(MatchError(ContainSubstring(layoutImmutableMessage)))
		Expect(setLayout(generic, "")).To(MatchError(ContainSubstring(layoutImmutableMessage)))
	})

	It("lets a template change the layout, so ClusterClass can rotate it", func() {
		tmpl := &infrav1.Beskar7MachineTemplate{
			ObjectMeta: metav1.ObjectMeta{Name: "crd-layout-template", Namespace: "default"},
			Spec: infrav1.Beskar7MachineTemplateSpec{
				Template: infrav1.Beskar7MachineTemplateResource{Spec: testPoolMachine("unused", "default", "").Spec},
			},
		}
		Expect(k8sClient.Create(ctx, tmpl)).To(Succeed())
		DeferCleanup(func() { Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, tmpl))).To(Succeed()) })

		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(tmpl), tmpl)).To(Succeed())
		tmpl.Spec.Template.Spec.TargetImageLayout = infrav1.TargetImageLayoutGeneric
		Expect(k8sClient.Update(ctx, tmpl.DeepCopy(), client.DryRunAll)).To(Succeed())
		Expect(k8sClient.Update(ctx, tmpl)).To(Succeed())
	})
})

var _ = Describe("PhysicalHostPool admission rules", func() {
	It("keeps poolRef from being added, changed or removed", func() {
		withPool := testPoolMachine("crd-pool-machine", "default", poolTestPool)
		Expect(k8sClient.Create(ctx, withPool)).To(Succeed())
		DeferCleanup(func() { Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, withPool))).To(Succeed()) })

		withPool.Spec.PoolRef = poolTestGPUPool
		Expect(k8sClient.Update(ctx, withPool)).To(MatchError(ContainSubstring("poolRef is immutable")))

		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(withPool), withPool)).To(Succeed())
		withPool.Spec.PoolRef = ""
		Expect(k8sClient.Update(ctx, withPool)).To(MatchError(ContainSubstring("poolRef cannot be added or removed")))

		without := testPoolMachine("crd-nopool-machine", "default", "")
		Expect(k8sClient.Create(ctx, without)).To(Succeed())
		DeferCleanup(func() { Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, without))).To(Succeed()) })
		without.Spec.PoolRef = poolTestPool
		Expect(k8sClient.Update(ctx, without)).To(MatchError(ContainSubstring("poolRef cannot be added or removed")))
	})

	It("lets a template add, change and remove poolRef, so ClusterClass can rotate it", func() {
		tmpl := &infrav1.Beskar7MachineTemplate{
			ObjectMeta: metav1.ObjectMeta{Name: "crd-pool-template", Namespace: "default"},
			Spec: infrav1.Beskar7MachineTemplateSpec{
				Template: infrav1.Beskar7MachineTemplateResource{
					Spec: testPoolMachine("unused", "default", poolTestPool).Spec,
				},
			},
		}
		Expect(k8sClient.Create(ctx, tmpl)).To(Succeed())
		DeferCleanup(func() { Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, tmpl))).To(Succeed()) })

		// Cluster API dry-runs the changed template on the existing object before it rotates it.
		for _, pool := range []string{poolTestGPUPool, "", poolTestPool} {
			Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(tmpl), tmpl)).To(Succeed())
			tmpl.Spec.Template.Spec.PoolRef = pool
			Expect(k8sClient.Update(ctx, tmpl.DeepCopy(), client.DryRunAll)).To(Succeed(), "dry-run poolRef %q", pool)
			Expect(k8sClient.Update(ctx, tmpl)).To(Succeed(), "poolRef %q", pool)
		}
	})

	It("shows 0 for a status count that a merge patch never wrote", func() {
		pool := testPool("crd-zero-counts", "")
		Expect(k8sClient.Create(ctx, pool)).To(Succeed())
		DeferCleanup(func() { Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, pool))).To(Succeed()) })

		// Like updateStatus: only members changes, so the patch carries no available or claimed.
		base := pool.DeepCopy()
		pool.Status.Members = 2
		Expect(k8sClient.Status().Patch(ctx, pool, client.MergeFrom(base))).To(Succeed())

		got := &unstructured.Unstructured{}
		got.SetGroupVersionKind(infrav1.GroupVersion.WithKind("PhysicalHostPool"))
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(pool), got)).To(Succeed())
		for _, field := range []string{"members", "available", "claimed"} {
			_, found, err := unstructured.NestedInt64(got.Object, "status", field)
			Expect(err).NotTo(HaveOccurred())
			Expect(found).To(BeTrue(), "status.%s is missing", field)
		}
	})

	It("rejects a pool without namespaceSelector or with a name too long for a label key", func() {
		noSelector := testPool("crd-no-selector", "")
		noSelector.Spec.NamespaceSelector = nil
		Expect(k8sClient.Create(ctx, noSelector)).NotTo(Succeed())

		long := testPool(strings.Repeat("a", 64), "")
		Expect(k8sClient.Create(ctx, long)).To(MatchError(ContainSubstring("at most 63 characters")))

		ok := &infrav1.PhysicalHostPool{
			ObjectMeta: metav1.ObjectMeta{Name: "crd-ok"},
			Spec: infrav1.PhysicalHostPoolSpec{
				HostNamespaces:    []string{poolTestHostNamespace},
				NamespaceSelector: &metav1.LabelSelector{},
			},
		}
		Expect(k8sClient.Create(ctx, ok)).To(Succeed())
		Expect(k8sClient.Delete(ctx, ok)).To(Succeed())
	})
})

const onboardingTestImageURL = "https://boot-server/inspector"

var _ = Describe("PhysicalHost onboarding admission rules", func() {
	hostWith := func(name string, inspection *infrav1.InspectionSpec) *infrav1.PhysicalHost {
		return &infrav1.PhysicalHost{
			ObjectMeta: metav1.ObjectMeta{
				Name:      name,
				Namespace: "default",
			},
			Spec: infrav1.PhysicalHostSpec{
				RedfishConnection: infrav1.RedfishConnection{
					Address:              "https://192.168.100.1",
					CredentialsSecretRef: "irrelevant",
				},
				Inspection: inspection,
			},
		}
	}

	create := func(host *infrav1.PhysicalHost) error {
		err := k8sClient.Create(ctx, host)
		if err == nil {
			DeferCleanup(func() { Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, host))).To(Succeed()) })
		}
		return err
	}

	It("accepts spec.inspection", func() {
		host := hostWith("onboarding-accepted", &infrav1.InspectionSpec{
			ImageURL: onboardingTestImageURL,
			Request:  "run-1",
		})

		Expect(create(host)).To(Succeed())

		got := &infrav1.PhysicalHost{}
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(host), got)).To(Succeed())
		Expect(got.Spec.Inspection).To(Equal(host.Spec.Inspection))
	})

	DescribeTable("rejects a bad imageURL",
		func(imageURL string) {
			host := hostWith("onboarding-bad-url", &infrav1.InspectionSpec{ImageURL: imageURL})

			err := create(host)

			Expect(apierrors.IsInvalid(err)).To(BeTrue(), "got %v", err)
			Expect(err).To(MatchError(ContainSubstring("spec.inspection.imageURL")))
		},
		Entry("missing", ""),
		Entry("not http", "ftp://x"),
		Entry("with whitespace", "https://boot-server/in spector"),
	)

	It("rejects a request over 253 characters", func() {
		host := hostWith("onboarding-long-request", &infrav1.InspectionSpec{
			ImageURL: onboardingTestImageURL,
			Request:  strings.Repeat("r", 254),
		})

		err := create(host)

		Expect(apierrors.IsInvalid(err)).To(BeTrue(), "got %v", err)
		Expect(err).To(MatchError(ContainSubstring("spec.inspection.request")))
	})

	It("keeps status.inspection and the contract v4.5 report fields on a status write", func() {
		host := hostWith("onboarding-status", &infrav1.InspectionSpec{ImageURL: onboardingTestImageURL})
		Expect(create(host)).To(Succeed())
		now := metav1.NewTime(time.Now().Truncate(time.Second))
		host.Status.Inspection = &infrav1.InspectionStatus{
			Phase:           infrav1.InspectionPhaseComplete,
			ObservedRequest: "run-1",
			StartedAt:       &now,
			CompletedAt:     &now,
			Message:         "report applied",
		}
		host.Status.InspectionReport = &infrav1.InspectionReport{
			Timestamp:       now,
			ContractVersion: "v4.5",
			SystemUUID:      "4c4c4544-0042-3510-8051-b4c04f4e3232",
			BootMACAddress:  "aa:bb:cc:dd:ee:01",
			TargetDisk:      "sda",
		}

		Expect(k8sClient.Status().Update(ctx, host)).To(Succeed())

		got := &infrav1.PhysicalHost{}
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(host), got)).To(Succeed())
		Expect(got.Status.Inspection).To(Equal(host.Status.Inspection))
		Expect(got.Status.InspectionReport).To(Equal(host.Status.InspectionReport))
	})
})
