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
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/cluster-api/util/conditions"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// twoGPUs asks for two NVIDIA 3D controllers.
func twoGPUs(at infrav1.HardwareMatchPoint) *infrav1.HardwareRequirements {
	return &infrav1.HardwareRequirements{
		MatchAt: at,
		PCIDevices: []infrav1.PCIDeviceRequirement{
			{
				VendorID:  goldenNVIDIAVendorID,
				ClassCode: golden3DClassPrefix,
				MinCount:  2,
			},
		},
	}
}

func recordedPCIDevice(address, vendorID, deviceID, classCode string) infrav1.PCIDevice {
	return infrav1.PCIDevice{
		Address:   address,
		VendorID:  vendorID,
		DeviceID:  deviceID,
		ClassCode: classCode,
	}
}

func recordedGPUs(addresses ...string) *infrav1.InspectionReport {
	report := &infrav1.InspectionReport{Timestamp: metav1.Now()}
	for _, address := range addresses {
		report.PCIDevices = append(report.PCIDevices,
			recordedPCIDevice(address, goldenNVIDIAVendorID, pciTestDeviceID, pciTest3DClassCode))
	}
	return report
}

var _ = Describe("checkPCIRequirements", func() {
	// Two GPUs, one of their audio functions, and a NIC.
	mixed := &infrav1.InspectionReport{PCIDevices: []infrav1.PCIDevice{
		recordedPCIDevice("0000:17:00.0", goldenNVIDIAVendorID, pciTestDeviceID, pciTest3DClassCode),
		recordedPCIDevice("0000:17:00.1", goldenNVIDIAVendorID, "22ba", "040300"),
		recordedPCIDevice("0000:98:00.0", goldenNVIDIAVendorID, pciTestDeviceID, pciTest3DClassCode),
		recordedPCIDevice(pciTestVFAddress, pciTestMellanoxVendorID, pciTestVFDeviceID, pciTestEthernetClassCode),
	}}

	DescribeTable("counts the devices that match every field set",
		func(req infrav1.PCIDeviceRequirement, want int32) {
			Expect(countPCIDevices(req, mixed.PCIDevices)).To(Equal(want))
		},
		Entry("vendor alone", infrav1.PCIDeviceRequirement{VendorID: goldenNVIDIAVendorID}, int32(3)),
		Entry("device alone", infrav1.PCIDeviceRequirement{DeviceID: pciTestVFDeviceID}, int32(1)),
		Entry("class", infrav1.PCIDeviceRequirement{ClassCode: "03"}, int32(2)),
		Entry("class and subclass", infrav1.PCIDeviceRequirement{ClassCode: "0302"}, int32(2)),
		Entry("full class code", infrav1.PCIDeviceRequirement{ClassCode: "030200"}, int32(2)),
		Entry("vendor and class", infrav1.PCIDeviceRequirement{VendorID: goldenNVIDIAVendorID, ClassCode: "04"}, int32(1)),
		Entry("vendor and another vendor's device",
			infrav1.PCIDeviceRequirement{VendorID: goldenNVIDIAVendorID, DeviceID: pciTestVFDeviceID}, int32(0)),
	)

	It("needs every entry met and names the first that is not", func() {
		reqs := twoGPUs("").PCIDevices
		Expect(checkPCIRequirements(reqs, mixed)).To(BeNil())

		reqs = append(reqs, infrav1.PCIDeviceRequirement{
			VendorID: pciTestMellanoxVendorID,
			DeviceID: pciTestVFDeviceID,
			MinCount: 2,
		})
		Expect(checkPCIRequirements(reqs, mixed).message()).To(Equal(
			"insufficient PCI devices with vendorID=15b3 deviceID=101e: found 1, required 2"))
	})

	It("says found 0 only when the report lists devices", func() {
		report := &infrav1.InspectionReport{PCIDevices: mixed.PCIDevices[3:]}
		Expect(checkPCIRequirements(twoGPUs("").PCIDevices, report).message()).To(ContainSubstring("found 0, required 2"))
	})

	DescribeTable("says the report lists no PCI devices, never found 0",
		func(report *infrav1.InspectionReport, want string) {
			Expect(checkPCIRequirements(twoGPUs("").PCIDevices, report).message()).To(Equal(want))
		},
		Entry("missing list", &infrav1.InspectionReport{},
			"insufficient PCI devices with vendorID=10de classCode=0302: report lists no PCI devices, required 2"),
		Entry("empty list", &infrav1.InspectionReport{PCIDevices: []infrav1.PCIDevice{}},
			"insufficient PCI devices with vendorID=10de classCode=0302: report lists no PCI devices, required 2"),
		Entry("discarded list",
			&infrav1.InspectionReport{PCIDevices: []infrav1.PCIDevice{}, PCIDevicesError: "entry 1: numaNode is missing"},
			"insufficient PCI devices with vendorID=10de classCode=0302: report lists no PCI devices "+
				"(the reported list was discarded: entry 1: numaNode is missing), required 2"),
	)

	It("asks nothing of a report without PCI requirements", func() {
		Expect(checkPCIRequirements(nil, &infrav1.InspectionReport{})).To(BeNil())
	})
})

var _ = Describe("PCI devices from the report to the machine", func() {
	var ns *corev1.Namespace

	BeforeEach(func() {
		ns = &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{GenerateName: "pci-devices-"}}
		Expect(k8sClient.Create(ctx, ns)).To(Succeed())
		Expect(k8sClient.Create(ctx, bmcCredentialsSecret(ns.Name))).To(Succeed())
	})

	AfterEach(func() {
		Expect(k8sClient.Delete(ctx, ns)).To(Succeed())
	})

	// inspect posts a report with devices through the handler, lets the host apply it, and returns the host and the
	// handler's log.
	inspect := func(devices []PCIDeviceData) (*infrav1.PhysicalHost, *logCaptureSink) {
		key := provisioningHost(ns.Name, "pci-host", "pci-machine", infrav1.StateInspecting, nil)
		sink := &logCaptureSink{}
		handler := &InspectionHandler{Client: k8sClient, Log: logWithSink(sink)}
		Expect(handler.processInspectionReport(ctx, handler.Log, key.Namespace, key.Name, ensureCallbackCredentials(key),
			InspectionReportRequest{Manufacturer: "Acme", PCIDevices: devices})).To(Succeed())
		r := &PhysicalHostReconciler{
			Client:               k8sClient,
			Scheme:               k8sClient.Scheme(),
			Log:                  ctrl.Log.WithName("pci-devices-host"),
			RedfishClientFactory: reachableBMC(),
		}
		host := settlePhysicalHost(r, key)
		Expect(host.Status.InspectionReport).NotTo(BeNil())
		Expect(host.Status.InspectionReport.Manufacturer).To(Equal("Acme"))
		return host, sink
	}

	// storedList reads pciDevices as the API server holds it, where missing and empty differ.
	storedList := func(host *infrav1.PhysicalHost) ([]any, bool) {
		stored := &unstructured.Unstructured{}
		stored.SetGroupVersionKind(infrav1.GroupVersion.WithKind("PhysicalHost"))
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(host), stored)).To(Succeed())
		list, found, err := unstructured.NestedSlice(stored.Object, "status", "inspectionReport", "pciDevices")
		Expect(err).NotTo(HaveOccurred())
		return list, found
	}

	failureMessage := func(machine *infrav1.Beskar7Machine) string {
		Expect(isTerminallyFailed(machine)).To(BeTrue())
		cond := conditions.Get(machine, infrav1.InfrastructureReadyCondition)
		Expect(cond.Reason).To(Equal(infrav1.HardwareRequirementsNotMetReason))
		return cond.Message
	}

	It("stores the list and passes a machine whose requirement it meets", func() {
		host, _ := inspect([]PCIDeviceData{reportedGPU(pciTestAddressNode0), reportedGPU(pciTestAddressNoNode)})

		Expect(host.Status.InspectionReport.PCIDevices).To(HaveLen(2))
		Expect(host.Status.InspectionReport.PCIDevices[0].Address).To(Equal(pciTestAddressNode0))
		Expect(isTerminallyFailed(validateOnMachine(host, twoGPUs("")))).To(BeFalse())
	})

	It("fails a machine whose requirement the list misses", func() {
		host, _ := inspect([]PCIDeviceData{reportedGPU(pciTestAddressNode0)})

		Expect(failureMessage(validateOnMachine(host, twoGPUs("")))).To(ContainSubstring("found 1, required 2"))
	})

	It("keeps a missing list missing", func() {
		host, _ := inspect(nil)

		_, found := storedList(host)
		Expect(found).To(BeFalse())
		Expect(failureMessage(validateOnMachine(host, twoGPUs("")))).To(ContainSubstring(noPCIDevicesReported))
	})

	It("keeps an empty list empty", func() {
		host, _ := inspect([]PCIDeviceData{})

		list, found := storedList(host)
		Expect(found).To(BeTrue())
		Expect(list).To(BeEmpty())
		Expect(host.Status.InspectionReport.PCIDevicesError).To(BeEmpty())
		Expect(failureMessage(validateOnMachine(host, twoGPUs("")))).To(ContainSubstring(noPCIDevicesReported))
	})

	It("takes a report with a bad list, stores the list as empty and says why", func() {
		bad := reportedGPU(pciTestAddressNoNode)
		bad.VendorID = "10DE"
		host, sink := inspect([]PCIDeviceData{reportedGPU(pciTestAddressNode0), bad})

		const reason = `entry 1: vendorID "10DE" is not 4 lower-case hex digits`
		Expect(sink.entries).To(ContainElement(ContainSubstring(reason)))
		list, found := storedList(host)
		Expect(found).To(BeTrue())
		Expect(list).To(BeEmpty())
		Expect(host.Status.InspectionReport.PCIDevicesError).To(Equal(reason))
		Expect(failureMessage(validateOnMachine(host, twoGPUs("")))).To(
			ContainSubstring("the reported list was discarded: " + reason))
	})

	Describe("with matchAt: Claim", func() {
		createHost := func(name string, report *infrav1.InspectionReport) {
			host := claimedPhysicalHost(ns.Name, name, "")
			host.Spec.ConsumerRef = nil
			Expect(k8sClient.Create(ctx, host)).To(Succeed())
			host.Status.State = infrav1.StateAvailable
			host.Status.InspectionReport = report
			Expect(k8sClient.Status().Update(ctx, host)).To(Succeed())
		}
		createMachine := func(reqs *infrav1.HardwareRequirements) *infrav1.Beskar7Machine {
			m := testPoolMachine("pci-claimer", ns.Name, "")
			m.Finalizers = []string{Beskar7MachineFinalizer}
			m.Spec.HardwareRequirements = reqs
			Expect(k8sClient.Create(ctx, m)).To(Succeed())
			return m
		}
		// reconciler lists hosts by state, which the uncached client cannot.
		reconciler := func() *Beskar7MachineReconciler {
			view := &staleHostView{namespace: ns.Name}
			view.catchUp()
			return &Beskar7MachineReconciler{
				Client:    view.client(),
				Scheme:    k8sClient.Scheme(),
				Log:       ctrl.Log.WithName("pci-devices-claim"),
				APIReader: k8sClient,
			}
		}

		It("claims only a host whose stored list meets a PCI-only requirement", func() {
			// Names sort so every unsuitable host lists before the match.
			createHost("a-no-list", &infrav1.InspectionReport{Timestamp: metav1.Now()})
			createHost("b-one-gpu", recordedGPUs(pciTestAddressNode0))
			createHost("c-two-gpus", recordedGPUs(pciTestAddressNode0, pciTestAddressNoNode))
			r := reconciler()
			machine := createMachine(twoGPUs(infrav1.HardwareMatchAtClaim))

			host, _, err := r.findAndClaimOrGetAssociatedHost(ctx, r.Log, machine, nil)

			Expect(err).NotTo(HaveOccurred())
			Expect(host).NotTo(BeNil())
			Expect(host.Name).To(Equal("c-two-gpus"))
		})

		It("waits, naming the PCI requirement, when no host meets it", func() {
			createHost("a-one-gpu", recordedGPUs(pciTestAddressNode0))
			createHost("b-no-list", &infrav1.InspectionReport{Timestamp: metav1.Now()})
			createHost("c-empty-list", &infrav1.InspectionReport{Timestamp: metav1.Now(), PCIDevices: []infrav1.PCIDevice{}})
			r := reconciler()
			machine := createMachine(twoGPUs(infrav1.HardwareMatchAtClaim))

			result, err := r.reconcileNormal(ctx, r.Log, machine,
				&clusterv1.Machine{Spec: clusterv1.MachineSpec{ClusterName: "fake-cluster"}})

			Expect(err).NotTo(HaveOccurred())
			Expect(result.RequeueAfter).To(Equal(time.Minute))
			Expect(isTerminallyFailed(machine)).To(BeFalse())
			cond := conditions.Get(machine, infrav1.PhysicalHostAssociatedCondition)
			Expect(cond.Reason).To(Equal(infrav1.NoMatchingPhysicalHostReason))
			Expect(cond.Message).To(ContainSubstring("pciDevices[vendorID=10de classCode=0302]>=2"))
			Expect(cond.Message).To(ContainSubstring(
				"1 Available PhysicalHost(s) skipped because their inspection report does not meet hardwareRequirements"))
			Expect(cond.Message).To(ContainSubstring(
				"2 Available PhysicalHost(s) skipped because their inspection report lists no PCI devices, inspect them again"))
			Expect(getPhysicalHost(client.ObjectKey{Namespace: ns.Name, Name: "a-one-gpu"}).Spec.ConsumerRef).To(BeNil())
		})
	})
})

var _ = Describe("PCI device admission rules", func() {
	machineWith := func(reqs ...infrav1.PCIDeviceRequirement) *infrav1.Beskar7Machine {
		m := testPoolMachine("crd-pci-machine", "default", "")
		m.Spec.HardwareRequirements = &infrav1.HardwareRequirements{PCIDevices: reqs}
		return m
	}

	DescribeTable("accepts",
		func(req infrav1.PCIDeviceRequirement) {
			req.MinCount = 1
			Expect(k8sClient.Create(ctx, machineWith(req), client.DryRunAll)).To(Succeed())
		},
		Entry("a vendor", infrav1.PCIDeviceRequirement{VendorID: "10de"}),
		Entry("a device", infrav1.PCIDeviceRequirement{DeviceID: "2331"}),
		Entry("a class", infrav1.PCIDeviceRequirement{ClassCode: "03"}),
		Entry("a class and subclass", infrav1.PCIDeviceRequirement{ClassCode: "0302"}),
		Entry("a full class code", infrav1.PCIDeviceRequirement{ClassCode: "030200"}),
	)

	DescribeTable("refuses",
		func(req infrav1.PCIDeviceRequirement, field string) {
			err := k8sClient.Create(ctx, machineWith(req), client.DryRunAll)
			Expect(apierrors.IsInvalid(err)).To(BeTrue(), "got %v", err)
			Expect(err).To(MatchError(ContainSubstring(field)))
		},
		Entry("an upper-case vendor", infrav1.PCIDeviceRequirement{VendorID: "10DE", MinCount: 1}, "vendorID"),
		Entry("a 0x vendor", infrav1.PCIDeviceRequirement{VendorID: "0x10de", MinCount: 1}, "vendorID"),
		Entry("a 0x device", infrav1.PCIDeviceRequirement{DeviceID: "0x2331", MinCount: 1}, "deviceID"),
		Entry("half a class", infrav1.PCIDeviceRequirement{ClassCode: "030", MinCount: 1}, "classCode"),
		Entry("no count", infrav1.PCIDeviceRequirement{VendorID: "10de"}, "minCount"),
		Entry("no ID and no class", infrav1.PCIDeviceRequirement{MinCount: 1},
			"set at least one of vendorID, deviceID and classCode"),
	)

	It("refuses more than 16 entries", func() {
		reqs := make([]infrav1.PCIDeviceRequirement, 17)
		for i := range reqs {
			reqs[i] = infrav1.PCIDeviceRequirement{VendorID: "10de", MinCount: 1}
		}
		Expect(apierrors.IsInvalid(k8sClient.Create(ctx, machineWith(reqs...), client.DryRunAll))).To(BeTrue())
	})

	It("applies the same rules to a template", func() {
		tmpl := &infrav1.Beskar7MachineTemplate{
			ObjectMeta: metav1.ObjectMeta{Name: "crd-pci-template", Namespace: "default"},
			Spec: infrav1.Beskar7MachineTemplateSpec{
				Template: infrav1.Beskar7MachineTemplateResource{
					Spec: machineWith(infrav1.PCIDeviceRequirement{MinCount: 1}).Spec,
				},
			},
		}
		Expect(k8sClient.Create(ctx, tmpl, client.DryRunAll)).To(MatchError(
			ContainSubstring("set at least one of vendorID, deviceID and classCode")))
	})
})
