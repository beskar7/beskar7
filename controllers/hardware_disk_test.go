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

	infrav1 "github.com/beskar7/beskar7/api/v1beta2"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/cluster-api/util/conditions"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const (
	diskTestSmallName    = "/dev/sda"
	diskTestLargeName    = "/dev/nvme0n1"
	diskTestLargeModel   = "ACME SSD 9000 1.92TB"
	diskTestContract     = "v5.4"
	diskTestOldContract  = "v5.3"
	diskTestMachineName  = "disk-machine"
	diskTestModelPattern = "ACME SSD*"
)

// largeNVMe asks for the large disk of diskTestReport.
func largeNVMe(at infrav1.HardwareMatchPoint) *infrav1.HardwareRequirements {
	return &infrav1.HardwareRequirements{
		MatchAt: at,
		TargetDisk: &infrav1.TargetDiskRequirements{
			MinSizeGB: 400,
			Type:      infrav1.DiskTypeNVMe,
			Model:     diskTestModelPattern,
		},
	}
}

// diskTestReport is a report of a host with a small SATA SSD and a large NVMe drive.
func diskTestReport(contract, targetDisk string) InspectionReportRequest {
	return InspectionReportRequest{
		Manufacturer:    "Acme",
		ContractVersion: contract,
		TargetDisk:      targetDisk,
		Disks: []DiskData{
			smallDiskData(),
			{
				Name:   diskTestLargeName,
				Model:  diskTestLargeModel,
				SizeGB: 1920,
				Type:   string(infrav1.DiskTypeNVMe),
			},
		},
	}
}

func smallDiskData() DiskData {
	return DiskData{
		Name:   diskTestSmallName,
		Model:  "ACME SATA 240GB",
		SizeGB: 240,
		Type:   string(infrav1.DiskTypeSSD),
	}
}

var _ = Describe("Target disk requirements after inspection", func() {
	var ns *corev1.Namespace

	BeforeEach(func() {
		ns = &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{GenerateName: "target-disk-"}}
		Expect(k8sClient.Create(ctx, ns)).To(Succeed())
		Expect(k8sClient.Create(ctx, bmcCredentialsSecret(ns.Name))).To(Succeed())
	})

	AfterEach(func() {
		Expect(k8sClient.Delete(ctx, ns)).To(Succeed())
	})

	// validate posts report, lets the machine check it, and returns the machine and the settled host.
	validate := func(report InspectionReportRequest) (*infrav1.Beskar7Machine, *infrav1.PhysicalHost) {
		key := provisioningHost(ns.Name, "disk-host", diskTestMachineName, infrav1.StateInspecting, nil)
		handler := &InspectionHandler{
			Client: k8sClient,
			Log:    ctrl.Log.WithName("target-disk-report"),
		}
		Expect(handler.processInspectionReport(ctx, handler.Log, key.Namespace, key.Name,
			ensureCallbackCredentials(key), report)).To(Succeed())

		r := &PhysicalHostReconciler{
			Client:               k8sClient,
			Scheme:               k8sClient.Scheme(),
			Log:                  ctrl.Log.WithName("target-disk-host"),
			RedfishClientFactory: reachableBMC(),
		}
		machine := validateOnMachine(settlePhysicalHost(r, key), largeNVMe(""))

		return machine, settlePhysicalHost(r, key)
	}

	It("accepts a report whose target disk meets the requirements", func() {
		machine, host := validate(diskTestReport(diskTestContract, diskTestLargeName))

		Expect(isTerminallyFailed(machine)).To(BeFalse())
		Expect(host.Status.State).To(Equal(infrav1.StateDeploying))
	})

	It("accepts the right disk from an older inspector", func() {
		machine, host := validate(diskTestReport(diskTestOldContract, diskTestLargeName))

		Expect(isTerminallyFailed(machine)).To(BeFalse())
		Expect(host.Status.State).To(Equal(infrav1.StateDeploying))
	})

	onlySmallDisk := func(contract string) InspectionReportRequest {
		report := diskTestReport(contract, diskTestSmallName)
		report.Disks = []DiskData{smallDiskData()}
		return report
	}

	DescribeTable("fails the machine for good and never lets the host deploy",
		func(report InspectionReportRequest, reason, message string) {
			machine, host := validate(report)

			Expect(isTerminallyFailed(machine)).To(BeTrue())
			cond := conditions.Get(machine, infrav1.InfrastructureReadyCondition)
			Expect(cond.Reason).To(Equal(reason))
			Expect(cond.Message).To(ContainSubstring(message))
			// /bootstrap answers only once the host is Deploying, so the disk is not touched.
			Expect(host.Status.State).To(Equal(infrav1.StateInspecting))
			Expect(inspectionAccepted(host)).To(BeFalse())
		},
		Entry("the target disk misses although another disk fits",
			diskTestReport(diskTestContract, diskTestSmallName), infrav1.HardwareRequirementsNotMetReason,
			`the inspector picked /dev/sda (240 GB, type "SSD", model "ACME SATA 240GB")`),
		Entry("no target disk is reported",
			diskTestReport(diskTestContract, ""), infrav1.HardwareRequirementsNotMetReason, noTargetDiskReported),
		Entry("the target disk is not one of the reported disks",
			diskTestReport(diskTestContract, "/dev/sdz"), infrav1.HardwareRequirementsNotMetReason,
			`the reported target disk "/dev/sdz" is not in the reported disks`),
		Entry("an older inspector missed a disk that fits",
			diskTestReport(diskTestOldContract, diskTestSmallName), infrav1.InspectorContractUnsupportedReason,
			`needs an inspector at contract v5.4 or later; the inspection report declared "v5.3"`),
		Entry("an inspector that declares no contract missed a disk that fits",
			diskTestReport("", diskTestSmallName), infrav1.InspectorContractUnsupportedReason, `declared ""`),
		Entry("an older inspector on a host where no disk fits",
			onlySmallDisk(diskTestOldContract), infrav1.HardwareRequirementsNotMetReason,
			`target disk does not meet targetDisk[minSizeGB=400 type=NVMe model="ACME SSD*"]`),
	)
})

var _ = Describe("Target disk requirements with matchAt: Claim", func() {
	var ns *corev1.Namespace

	BeforeEach(func() {
		ns = &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{GenerateName: "target-disk-claim-"}}
		Expect(k8sClient.Create(ctx, ns)).To(Succeed())
		Expect(k8sClient.Create(ctx, bmcCredentialsSecret(ns.Name))).To(Succeed())
	})

	AfterEach(func() {
		Expect(k8sClient.Delete(ctx, ns)).To(Succeed())
	})

	createHost := func(name string, report InspectionReportRequest) {
		host := claimedPhysicalHost(ns.Name, name, "")
		host.Spec.ConsumerRef = nil
		Expect(k8sClient.Create(ctx, host)).To(Succeed())

		stored := &infrav1.InspectionReport{
			Timestamp:  metav1.Now(),
			TargetDisk: report.TargetDisk,
		}
		for _, disk := range report.Disks {
			stored.Disks = append(stored.Disks, infrav1.DiskInfo{
				Name:   disk.Name,
				Model:  disk.Model,
				SizeGB: disk.SizeGB,
				Type:   disk.Type,
			})
		}
		host.Status.State = infrav1.StateAvailable
		host.Status.InspectionReport = stored
		Expect(k8sClient.Status().Update(ctx, host)).To(Succeed())
	}

	// claimer returns a machine asking for the large disk, and a reconciler that lists hosts by state.
	claimer := func() (*Beskar7MachineReconciler, *infrav1.Beskar7Machine) {
		view := &staleHostView{namespace: ns.Name}
		view.catchUp()
		r := &Beskar7MachineReconciler{
			Client:    view.client(),
			Scheme:    k8sClient.Scheme(),
			Log:       ctrl.Log.WithName("target-disk-claim"),
			APIReader: k8sClient,
		}

		machine := testPoolMachine(diskTestMachineName, ns.Name, "")
		machine.Finalizers = []string{Beskar7MachineFinalizer}
		machine.Spec.HardwareRequirements = largeNVMe(infrav1.HardwareMatchAtClaim)
		Expect(k8sClient.Create(ctx, machine)).To(Succeed())

		return r, machine
	}

	smallOnly := InspectionReportRequest{
		TargetDisk: diskTestSmallName,
		Disks:      []DiskData{smallDiskData()},
	}

	It("claims a host with a disk that fits, whatever its stored targetDisk is", func() {
		createHost("a-small-only", smallOnly)
		createHost("b-both", diskTestReport(diskTestContract, diskTestSmallName))
		r, machine := claimer()

		host, _, err := r.findAndClaimOrGetAssociatedHost(ctx, r.Log, machine, nil)

		Expect(err).NotTo(HaveOccurred())
		Expect(host).NotTo(BeNil())
		Expect(host.Name).To(Equal("b-both"))
	})

	It("waits, naming the disk requirement, when no host has a disk that fits", func() {
		createHost("a-small-only", smallOnly)
		r, machine := claimer()

		result, err := r.reconcileNormal(ctx, r.Log, machine,
			&clusterv1.Machine{Spec: clusterv1.MachineSpec{ClusterName: "fake-cluster"}})

		Expect(err).NotTo(HaveOccurred())
		Expect(result.RequeueAfter).To(Equal(time.Minute))
		Expect(isTerminallyFailed(machine)).To(BeFalse())
		cond := conditions.Get(machine, infrav1.PhysicalHostAssociatedCondition)
		Expect(cond.Reason).To(Equal(infrav1.NoMatchingPhysicalHostReason))
		Expect(cond.Message).To(ContainSubstring(`targetDisk[minSizeGB=400 type=NVMe model="ACME SSD*"]`))
		Expect(cond.Message).To(ContainSubstring(
			"1 Available PhysicalHost(s) skipped because their inspection report does not meet hardwareRequirements"))
	})
})

var _ = Describe("Target disk admission rules", func() {
	machineWith := func(reqs infrav1.TargetDiskRequirements) *infrav1.Beskar7Machine {
		m := testPoolMachine("crd-disk-machine", "default", "")
		m.Spec.HardwareRequirements = &infrav1.HardwareRequirements{TargetDisk: &reqs}
		return m
	}

	DescribeTable("accepts",
		func(reqs infrav1.TargetDiskRequirements) {
			Expect(k8sClient.Create(ctx, machineWith(reqs), client.DryRunAll)).To(Succeed())
		},
		Entry("a minimum alone", infrav1.TargetDiskRequirements{MinSizeGB: 400}),
		Entry("a maximum alone", infrav1.TargetDiskRequirements{MaxSizeGB: 2000}),
		Entry("equal sizes", infrav1.TargetDiskRequirements{MinSizeGB: 480, MaxSizeGB: 480}),
		Entry("a type alone", infrav1.TargetDiskRequirements{Type: infrav1.DiskTypeHDD}),
		Entry("a model alone", infrav1.TargetDiskRequirements{Model: diskTestModelPattern}),
	)

	DescribeTable("refuses",
		func(reqs infrav1.TargetDiskRequirements, message string) {
			err := k8sClient.Create(ctx, machineWith(reqs), client.DryRunAll)
			Expect(apierrors.IsInvalid(err)).To(BeTrue(), "got %v", err)
			Expect(err).To(MatchError(ContainSubstring(message)))
		},
		Entry("an empty requirement", infrav1.TargetDiskRequirements{},
			"set at least one of minSizeGB, maxSizeGB, type and model"),
		Entry("a minimum above the maximum", infrav1.TargetDiskRequirements{MinSizeGB: 2, MaxSizeGB: 1},
			"minSizeGB cannot be above maxSizeGB"),
		Entry("a negative size", infrav1.TargetDiskRequirements{MinSizeGB: -1}, "minSizeGB"),
		Entry("an unknown type", infrav1.TargetDiskRequirements{Type: "nvme"}, "type"),
		Entry("a model that is not ASCII", infrav1.TargetDiskRequirements{Model: "ACM\u00c9"}, "model"),
		Entry("a model of 65 characters", infrav1.TargetDiskRequirements{Model: diskModelOfLen(65)}, "model"),
	)

	It("refuses a pin together with the requirements, in a machine and in a template", func() {
		const message = "targetDisk and hardwareRequirements.targetDisk cannot be used together"
		machine := machineWith(infrav1.TargetDiskRequirements{MinSizeGB: 400})
		machine.Spec.TargetDisk = diskTestSmallName
		Expect(k8sClient.Create(ctx, machine, client.DryRunAll)).To(MatchError(ContainSubstring(message)))

		tmpl := &infrav1.Beskar7MachineTemplate{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "crd-disk-template",
				Namespace: "default",
			},
			Spec: infrav1.Beskar7MachineTemplateSpec{
				Template: infrav1.Beskar7MachineTemplateResource{
					Spec: machine.Spec,
				},
			},
		}
		Expect(k8sClient.Create(ctx, tmpl, client.DryRunAll)).To(MatchError(ContainSubstring(message)))
	})

	It("still accepts a pin next to the other requirements", func() {
		machine := testPoolMachine("crd-disk-machine", "default", "")
		machine.Spec.TargetDisk = diskTestSmallName
		machine.Spec.HardwareRequirements = &infrav1.HardwareRequirements{MinDiskGB: 100}
		Expect(k8sClient.Create(ctx, machine, client.DryRunAll)).To(Succeed())
	})
})
