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

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	infrav1 "github.com/beskar7/beskar7/api/v1beta2"
)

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
