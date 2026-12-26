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
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	infrav1 "github.com/beskar7/beskar7/api/v1beta2"
	"github.com/go-logr/logr"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
)

// goldenV45Fields are the optional report fields contract v4.5 added (§6).
var goldenV45Fields = []string{"contractVersion", "systemUUID", "bootMACAddress", "targetDisk"}

// goldenV51PCIDevicesField is the report field contract v5.1 added (§6).
const goldenV51PCIDevicesField = "pciDevices"

// §6.1 rules for pciDevices (v5.1).
const (
	pciMaxDevices      = 2048
	pciNUMANodeUnknown = -1
)

// pciDevices entries built by the decode cases, outside the golden report.
const (
	pciTestAddressNode0      = "0000:17:00.0"
	pciTestAddressNoNode     = "0000:98:00.0"
	pciTestDeviceID          = "2331"
	pciTest3DClassCode       = "030200"
	pciTestVFAddress         = "0000:ca:00.2"
	pciTestMellanoxVendorID  = "15b3"
	pciTestVFDeviceID        = "101e"
	pciTestEthernetClassCode = "020000"
)

var (
	pciAddressPattern   = regexp.MustCompile(`^[0-9a-f]{4,8}:[0-9a-f]{2}:[0-9a-f]{2}\.[0-7]$`)
	pciIDPattern        = regexp.MustCompile(`^[0-9a-f]{4}$`)
	pciClassCodePattern = regexp.MustCompile(`^[0-9a-f]{6}$`)
)

// goldenInspectionReportPath is the canonical contract fixture shared with the
// beskar7-inspector repo. The inspector emits this exact wire format and asserts
// it round-trips through its Rust serde types; this test asserts the same bytes
// decode losslessly into the controller's InspectionReportRequest and convert
// faithfully into the InspectionReport API type. If the two repos drift, one of
// these tests goes red. See test/contract/README.md (contract: v1).
const goldenInspectionReportPath = "../test/contract/golden_inspection_report.json"

// Expected aggregates for the golden host. These are the numbers the controller's
// hardware-requirements validation computes from the fixture; they are part of
// the contract because the inspector must emit capacity strings the controller
// can parse. Note the IEC convention: each "32GiB" DIMM is 32*2^30 bytes, which
// divided by 1e9 (decimal GB) truncates to 34 — so four DIMMs total 136 GB, not
// 128. parseMemoryCapacityGB documents this; the inspector author must expect it.
const (
	goldenTotalCPUCores  = 64   // 2 sockets * 32 cores
	goldenMemPerDIMMGB   = 34   // "32GiB" -> 34 decimal GB (32*2^30/1e9, truncated)
	goldenTotalMemoryGB  = 136  // 4 * 34
	goldenTotalDiskGB    = 1920 // 2 * 960
	goldenNumCPUSockets  = 2
	goldenNumDIMMs       = 4
	goldenNumDisks       = 2
	goldenNumNICs        = 3
	goldenFirstNICNumIPs = 2
	goldenNumPCIDevices  = 9
	goldenNumPCIBridges  = 2 // classCode prefix 06
	goldenBridgeClass    = "06"
	goldenNVIDIAVendorID = "10de"
	goldenNumNVIDIA3D    = 2 // vendorID 10de with classCode prefix 0302
	golden3DClassPrefix  = "0302"
)

func readGoldenReport(t *testing.T) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Clean(goldenInspectionReportPath))
	if err != nil {
		t.Fatalf("read golden inspection report at %s: %v", goldenInspectionReportPath, err)
	}
	return b
}

// TestInspectorReportContract is the anti-drift guardrail between Beskar7 and the
// beskar7-inspector. It exercises the full server-side path the inspector's POST
// body takes: decode -> buildInspectionReport -> hardware-sum validation.
func TestInspectorReportContract(t *testing.T) {
	golden := readGoldenReport(t)

	// 1. Lenient decode — exactly what controllers/inspection_handler.go does in
	//    production (json.Decoder without DisallowUnknownFields). Proves the
	//    fixture is accepted by the live handler.
	t.Run("decodes leniently (production parity)", func(t *testing.T) {
		req, err := decodeInspectionReport(bytes.NewReader(golden))
		if err != nil {
			t.Fatalf("lenient decode failed: %v", err)
		}
		if req.Manufacturer == "" || req.Model == "" || req.SerialNumber == "" {
			t.Errorf("system identity fields not populated: %+v", req)
		}
		if len(req.CPUs) != goldenNumCPUSockets {
			t.Errorf("CPUs: got %d, want %d", len(req.CPUs), goldenNumCPUSockets)
		}
		if len(req.Memory) != goldenNumDIMMs {
			t.Errorf("Memory: got %d, want %d", len(req.Memory), goldenNumDIMMs)
		}
		if len(req.Disks) != goldenNumDisks {
			t.Errorf("Disks: got %d, want %d", len(req.Disks), goldenNumDisks)
		}
		if len(req.NICs) != goldenNumNICs {
			t.Errorf("NICs: got %d, want %d", len(req.NICs), goldenNumNICs)
		}
		if len(req.NICs) > 0 && len(req.NICs[0].IPAddresses) != goldenFirstNICNumIPs {
			t.Errorf("first NIC IP count: got %d, want %d (ipAddresses must be a JSON array)",
				len(req.NICs[0].IPAddresses), goldenFirstNICNumIPs)
		}
		if req.BootModeDetected == "" || req.FirmwareVersion == "" {
			t.Errorf("bootModeDetected/firmwareVersion not populated: %+v", req)
		}
		if len(req.PCIDevices) != goldenNumPCIDevices {
			t.Errorf("pciDevices: got %v, want %d entries", req.PCIDevices, goldenNumPCIDevices)
		}
	})

	// 2. Strict decode — DisallowUnknownFields fails if the inspector emits a
	//    field the controller does not model. This is the forward-drift catch:
	//    a new key in the inspector's output that Beskar7 would silently drop in
	//    production turns this test red instead.
	t.Run("decodes strictly (no unknown fields)", func(t *testing.T) {
		dec := json.NewDecoder(bytes.NewReader(golden))
		dec.DisallowUnknownFields()
		var req InspectionReportRequest
		if err := dec.Decode(&req); err != nil {
			t.Fatalf("strict decode failed — the golden fixture carries a field "+
				"InspectionReportRequest does not model (schema drift): %v", err)
		}
	})

	// 2a. An inspector older than v4.5 sends none of the optional v4.5 fields,
	//     nor the v5.1 pciDevices; its report must still decode, strictly, with
	//     every other field intact.
	t.Run("decodes a report without the v4.5 fields (older inspector)", func(t *testing.T) {
		var obj map[string]any
		if err := json.Unmarshal(golden, &obj); err != nil {
			t.Fatalf("decode golden to map: %v", err)
		}
		for _, key := range append(slices.Clone(goldenV45Fields), goldenV51PCIDevicesField) {
			if _, ok := obj[key]; !ok {
				t.Fatalf("golden report lacks %q, so this case proves nothing", key)
			}
			delete(obj, key)
		}
		older, err := json.Marshal(obj)
		if err != nil {
			t.Fatalf("re-encode without the v4.5 fields: %v", err)
		}

		dec := json.NewDecoder(bytes.NewReader(older))
		dec.DisallowUnknownFields()
		var req InspectionReportRequest
		if err := dec.Decode(&req); err != nil {
			t.Fatalf("a pre-v4.5 report no longer decodes: %v", err)
		}
		if req.ContractVersion != "" || req.SystemUUID != "" || req.BootMACAddress != "" || req.TargetDisk != "" {
			t.Errorf("v4.5 fields set from a report that has none: %+v", req)
		}
		if req.PCIDevices != nil {
			t.Errorf("pciDevices set from a report that has none: %v", req.PCIDevices)
		}
		if len(req.Disks) != goldenNumDisks || len(req.NICs) != goldenNumNICs {
			t.Errorf("disks/NICs lost: got %d/%d, want %d/%d",
				len(req.Disks), len(req.NICs), goldenNumDisks, goldenNumNICs)
		}
	})

	// 2a'. Only an inspector older than v5.1 omits pciDevices; that must decode
	//      to nil, never to an empty list.
	t.Run("decodes a report without pciDevices as not reported", func(t *testing.T) {
		req := decodeGoldenWithPCIDevices(t, golden, nil)
		if req.PCIDevices != nil {
			t.Errorf("pciDevices set from a report that has none: %v", req.PCIDevices)
		}
		if len(req.Disks) != goldenNumDisks || len(req.NICs) != goldenNumNICs {
			t.Errorf("disks/NICs lost: got %d/%d, want %d/%d",
				len(req.Disks), len(req.NICs), goldenNumDisks, goldenNumNICs)
		}
	})

	// 2a''. An inspector that found no PCI devices or could not read them sends
	//       [], which must stay an empty list, distinct from an omitted field.
	t.Run("decodes an empty pciDevices as reported and empty", func(t *testing.T) {
		req := decodeGoldenWithPCIDevices(t, golden, []any{})
		if req.PCIDevices == nil {
			t.Fatal("an empty pciDevices decoded as not reported")
		}
		if len(req.PCIDevices) != 0 {
			t.Errorf("pciDevices: got %d entries, want 0", len(req.PCIDevices))
		}
		reEncoded, err := json.Marshal(req)
		if err != nil {
			t.Fatalf("re-encode: %v", err)
		}
		if !bytes.Contains(reEncoded, []byte(`"pciDevices":[]`)) {
			t.Errorf("an empty pciDevices did not survive re-encoding: %s", reEncoded)
		}
	})

	// 2a'''. numaNode is always sent, so a missing value must decode apart from
	//        node 0 for the controller to treat the list as invalid (§4.2).
	t.Run("decodes a missing numaNode apart from node 0", func(t *testing.T) {
		req := decodeGoldenWithPCIDevices(t, golden, []any{
			map[string]any{
				"address":   pciTestAddressNode0,
				"vendorID":  goldenNVIDIAVendorID,
				"deviceID":  pciTestDeviceID,
				"classCode": pciTest3DClassCode,
				"numaNode":  0,
			},
			map[string]any{
				"address":   pciTestAddressNoNode,
				"vendorID":  goldenNVIDIAVendorID,
				"deviceID":  pciTestDeviceID,
				"classCode": pciTest3DClassCode,
			},
		})
		if len(req.PCIDevices) != 2 {
			t.Fatalf("pciDevices: got %d entries, want 2", len(req.PCIDevices))
		}
		if n := req.PCIDevices[0].NUMANode; n == nil || *n != 0 {
			t.Errorf("%s: numaNode 0 decoded as %v", pciTestAddressNode0, n)
		}
		if n := req.PCIDevices[1].NUMANode; n != nil {
			t.Errorf("%s: a missing numaNode decoded as %d", pciTestAddressNoNode, *n)
		}
	})

	// 2a''''. The golden report has no SR-IOV virtual function, since the ramdisk
	//         creates none, but a VF the inspector does see must decode and keep
	//         its own entry.
	t.Run("decodes an SR-IOV virtual function entry", func(t *testing.T) {
		vf := map[string]any{
			"address":   pciTestVFAddress,
			"vendorID":  pciTestMellanoxVendorID,
			"deviceID":  pciTestVFDeviceID,
			"classCode": pciTestEthernetClassCode,
			"numaNode":  1,
		}
		req := decodeGoldenWithPCIDevices(t, golden, []any{vf})
		if len(req.PCIDevices) != 1 {
			t.Fatalf("pciDevices: got %d entries, want 1", len(req.PCIDevices))
		}
		got := req.PCIDevices[0]
		assertPCIDeviceFollowsRules(t, got)
		if got.Address != pciTestVFAddress || got.DeviceID != pciTestVFDeviceID {
			t.Errorf("virtual function not kept: %+v", got)
		}
	})

	// 2b. The fixture is what the inspector mirrors, so its v4.5 values must
	//     themselves follow the §6.1 rules.
	t.Run("v4.5 fields follow the §6.1 rules", func(t *testing.T) {
		var req InspectionReportRequest
		if err := json.Unmarshal(golden, &req); err != nil {
			t.Fatalf("decode failed: %v", err)
		}
		if !regexp.MustCompile(`^v[0-9]+(\.[0-9]+)?$`).MatchString(req.ContractVersion) {
			t.Errorf("contractVersion %q is not v<major>[.<minor>]", req.ContractVersion)
		}
		if !regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`).MatchString(req.SystemUUID) {
			t.Errorf("systemUUID %q is not the 36-character lower-case form", req.SystemUUID)
		}
		macFound := false
		for _, n := range req.NICs {
			macFound = macFound || n.MACAddress == req.BootMACAddress
		}
		if !macFound {
			t.Errorf("bootMACAddress %q matches no nics[].macAddress", req.BootMACAddress)
		}
		diskFound := false
		for _, d := range req.Disks {
			diskFound = diskFound || d.Name == req.TargetDisk
		}
		if !diskFound {
			t.Errorf("targetDisk %q matches no disks[].name", req.TargetDisk)
		}
	})

	// 2c. The fixture's v5.1 pciDevices must follow the §6.1 rules too.
	t.Run("v5.1 pciDevices follow the §6.1 rules", func(t *testing.T) {
		var req InspectionReportRequest
		if err := json.Unmarshal(golden, &req); err != nil {
			t.Fatalf("decode failed: %v", err)
		}
		if req.PCIDevices == nil {
			t.Fatalf("golden report lacks %q, so this case proves nothing", goldenV51PCIDevicesField)
		}
		devices := req.PCIDevices
		if len(devices) > pciMaxDevices {
			t.Errorf("pciDevices: %d entries, above the cap of %d", len(devices), pciMaxDevices)
		}
		for i, d := range devices {
			assertPCIDeviceFollowsRules(t, d)
			if i > 0 && devices[i-1].Address >= d.Address {
				t.Errorf("pciDevices addresses do not strictly increase: %q before %q", devices[i-1].Address, d.Address)
			}
		}
	})

	// 3. Round-trip — decode then re-encode, and compare the JSON object graphs.
	//    Catches the reverse drift: a struct field renamed or dropped so that a
	//    key present in the golden is no longer emitted. (omitempty means we rely
	//    on the fixture populating every modelled field with a non-zero value.)
	t.Run("round-trips losslessly", func(t *testing.T) {
		var req InspectionReportRequest
		if err := json.Unmarshal(golden, &req); err != nil {
			t.Fatalf("decode for round-trip failed: %v", err)
		}
		reEncoded, err := json.Marshal(req)
		if err != nil {
			t.Fatalf("re-encode failed: %v", err)
		}

		var goldenObj, rtObj map[string]any
		if err := json.Unmarshal(golden, &goldenObj); err != nil {
			t.Fatalf("decode golden to map: %v", err)
		}
		if err := json.Unmarshal(reEncoded, &rtObj); err != nil {
			t.Fatalf("decode round-trip to map: %v", err)
		}
		if !reflect.DeepEqual(goldenObj, rtObj) {
			t.Errorf("round-trip object graph differs from golden — a modelled field "+
				"was renamed, dropped, or retyped.\n golden: %s\n re-enc: %s", golden, reEncoded)
		}
	})

	// 4. Conversion fidelity — buildInspectionReport is the DTO -> API-type hop
	//    consumed by every downstream reconcile. Assert each collection and a few
	//    representative scalars survive the conversion.
	t.Run("buildInspectionReport conversion is faithful", func(t *testing.T) {
		var req InspectionReportRequest
		if err := json.Unmarshal(golden, &req); err != nil {
			t.Fatalf("decode failed: %v", err)
		}
		report := buildInspectionReport(req)

		if report.Manufacturer != req.Manufacturer ||
			report.Model != req.Model ||
			report.SerialNumber != req.SerialNumber ||
			report.BootModeDetected != req.BootModeDetected ||
			report.FirmwareVersion != req.FirmwareVersion {
			t.Errorf("scalar identity fields not carried through conversion: %+v", report)
		}
		if len(report.CPUs) != len(req.CPUs) ||
			len(report.Memory) != len(req.Memory) ||
			len(report.Disks) != len(req.Disks) ||
			len(report.NICs) != len(req.NICs) {
			t.Fatalf("collection lengths changed in conversion: cpus %d/%d mem %d/%d disk %d/%d nic %d/%d",
				len(report.CPUs), len(req.CPUs), len(report.Memory), len(req.Memory),
				len(report.Disks), len(req.Disks), len(report.NICs), len(req.NICs))
		}
		if report.CPUs[0].Cores != req.CPUs[0].Cores || report.CPUs[0].Threads != req.CPUs[0].Threads {
			t.Errorf("CPU core/thread counts not carried through: %+v", report.CPUs[0])
		}
		if report.Memory[0].Capacity != req.Memory[0].Capacity {
			t.Errorf("memory capacity string not carried through: %q != %q",
				report.Memory[0].Capacity, req.Memory[0].Capacity)
		}
		if report.Disks[0].SizeGB != req.Disks[0].SizeGB {
			t.Errorf("disk sizeGB not carried through: %d != %d", report.Disks[0].SizeGB, req.Disks[0].SizeGB)
		}
		if !reflect.DeepEqual(report.NICs[0].IPAddresses, req.NICs[0].IPAddresses) {
			t.Errorf("NIC IP list not carried through: %v != %v",
				report.NICs[0].IPAddresses, req.NICs[0].IPAddresses)
		}
		if report.ContractVersion != req.ContractVersion || report.SystemUUID != req.SystemUUID ||
			report.BootMACAddress != req.BootMACAddress || report.TargetDisk != req.TargetDisk {
			t.Errorf("v4.5 fields not carried through: %+v", report)
		}
		assertPCIDevicesCarried(t, report, req)
		assertPCIDevicesCarried(t, buildInspectionReport(decodeGoldenWithPCIDevices(t, golden, nil)),
			decodeGoldenWithPCIDevices(t, golden, nil))
		assertPCIDevicesCarried(t, buildInspectionReport(decodeGoldenWithPCIDevices(t, golden, []any{})),
			decodeGoldenWithPCIDevices(t, golden, []any{}))
	})

	// 5. Hardware-requirement aggregates — the controller validates by summing
	//    cpu.Cores, parseMemoryCapacityGB(capacity), and disk.SizeGB. Running the
	//    REAL parseMemoryCapacityGB over the fixture locks the memory-suffix
	//    contract (the field the inspector most easily gets wrong) and the IEC
	//    truncation semantics documented above.
	t.Run("hardware aggregates match documented totals", func(t *testing.T) {
		var req InspectionReportRequest
		if err := json.Unmarshal(golden, &req); err != nil {
			t.Fatalf("decode failed: %v", err)
		}
		report := buildInspectionReport(req)

		var totalCores int32
		for _, c := range report.CPUs {
			totalCores += c.Cores
		}
		if totalCores != goldenTotalCPUCores {
			t.Errorf("total CPU cores: got %d, want %d", totalCores, goldenTotalCPUCores)
		}

		totalMem := 0
		for _, m := range report.Memory {
			gb, err := parseMemoryCapacityGB(m.Capacity)
			if err != nil {
				t.Fatalf("parseMemoryCapacityGB(%q) failed — the inspector emitted a "+
					"capacity the controller cannot parse (contract violation): %v", m.Capacity, err)
			}
			if gb != goldenMemPerDIMMGB {
				t.Errorf("per-DIMM parse of %q: got %d GB, want %d GB", m.Capacity, gb, goldenMemPerDIMMGB)
			}
			totalMem += gb
		}
		if totalMem != goldenTotalMemoryGB {
			t.Errorf("total memory: got %d GB, want %d GB", totalMem, goldenTotalMemoryGB)
		}

		var totalDisk int32
		for _, d := range report.Disks {
			totalDisk += d.SizeGB
		}
		if totalDisk != goldenTotalDiskGB {
			t.Errorf("total disk: got %d GB, want %d GB", totalDisk, goldenTotalDiskGB)
		}

		var nvidia3D, bridges int
		for _, d := range report.PCIDevices {
			if strings.HasPrefix(d.ClassCode, goldenBridgeClass) {
				bridges++
			}
			if d.VendorID == goldenNVIDIAVendorID && strings.HasPrefix(d.ClassCode, golden3DClassPrefix) {
				nvidia3D++
			}
		}
		if nvidia3D != goldenNumNVIDIA3D {
			t.Errorf("PCI devices with vendorID %s and classCode %s*: got %d, want %d",
				goldenNVIDIAVendorID, golden3DClassPrefix, nvidia3D, goldenNumNVIDIA3D)
		}
		if bridges != goldenNumPCIBridges {
			t.Errorf("PCI bridges: got %d, want %d", bridges, goldenNumPCIBridges)
		}
	})
}

// decodeGoldenWithPCIDevices strictly decodes the golden report with pciDevices
// replaced by devices, or removed when devices is nil.
func decodeGoldenWithPCIDevices(t *testing.T, golden []byte, devices []any) InspectionReportRequest {
	t.Helper()
	var obj map[string]any
	if err := json.Unmarshal(golden, &obj); err != nil {
		t.Fatalf("decode golden to map: %v", err)
	}
	if _, ok := obj[goldenV51PCIDevicesField]; !ok {
		t.Fatalf("golden report lacks %q, so this case proves nothing", goldenV51PCIDevicesField)
	}
	delete(obj, goldenV51PCIDevicesField)
	if devices != nil {
		obj[goldenV51PCIDevicesField] = devices
	}
	b, err := json.Marshal(obj)
	if err != nil {
		t.Fatalf("re-encode: %v", err)
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	var req InspectionReportRequest
	if err := dec.Decode(&req); err != nil {
		t.Fatalf("strict decode: %v", err)
	}
	return req
}

// assertPCIDevicesCarried checks that report holds the pciDevices of req, a missing list apart from an empty one.
func assertPCIDevicesCarried(t *testing.T, report *infrav1.InspectionReport, req InspectionReportRequest) {
	t.Helper()
	if report.PCIDevicesError != "" {
		t.Errorf("pciDevices discarded: %s", report.PCIDevicesError)
	}
	if (report.PCIDevices == nil) != (req.PCIDevices == nil) {
		t.Fatalf("a missing and an empty pciDevices got mixed up: %#v != %#v", report.PCIDevices, req.PCIDevices)
	}
	if len(report.PCIDevices) != len(req.PCIDevices) {
		t.Fatalf("pciDevices: got %d entries, want %d", len(report.PCIDevices), len(req.PCIDevices))
	}
	for i, got := range report.PCIDevices {
		want := req.PCIDevices[i]
		if got.Address != want.Address || got.VendorID != want.VendorID || got.DeviceID != want.DeviceID ||
			got.ClassCode != want.ClassCode || got.NUMANode != *want.NUMANode {
			t.Errorf("pciDevices[%d] not carried through: %+v != %+v", i, got, want)
		}
	}
}

// assertPCIDeviceFollowsRules checks one pciDevices entry against §6.1 (v5.1).
func assertPCIDeviceFollowsRules(t *testing.T, d PCIDeviceData) {
	t.Helper()
	if !pciAddressPattern.MatchString(d.Address) {
		t.Errorf("address %q is not the lower-case domain:bus:device.function form", d.Address)
	}
	if !pciIDPattern.MatchString(d.VendorID) || !pciIDPattern.MatchString(d.DeviceID) {
		t.Errorf("%s: vendorID %q / deviceID %q are not 4 lower-case hex digits", d.Address, d.VendorID, d.DeviceID)
	}
	if !pciClassCodePattern.MatchString(d.ClassCode) {
		t.Errorf("%s: classCode %q is not 6 lower-case hex digits", d.Address, d.ClassCode)
	}
	if d.NUMANode == nil {
		t.Errorf("%s: numaNode is missing", d.Address)
		return
	}
	if *d.NUMANode < pciNUMANodeUnknown {
		t.Errorf("%s: numaNode %d is below %d", d.Address, *d.NUMANode, pciNUMANodeUnknown)
	}
}

// The tests below close the deploy-path (Phase 2) golden-fixture gap named in
// docs/inspector-contract.md §10 and designed in
// .claude/context/GA-P2-VALIDATION.md §1: unlike §6 (the inspection report,
// guarded by the tests above), the rendered /boot cmdline and the
// COS_OEM provider-id artifact previously had no byte-pinned fixture a second
// repo could mirror. They mirror the inspection report tests' conventions
// (plain *testing.T, golden files read from ../test/contract/).

const (
	// goldenBootCmdlinePath is the canonical byte-exact /boot render fixture,
	// shared with beskar7-inspector per test/contract/README.md's cross-repo
	// sync contract.
	goldenBootCmdlinePath = "../test/contract/golden_boot_cmdline.txt"

	// goldenInspectBootCmdlinePath is the byte-exact /boot render of an onboarding run.
	goldenInspectBootCmdlinePath = "../test/contract/golden_inspect_boot_cmdline.txt"

	// goldenProviderIDArtifactPath is the canonical descriptor of the
	// inspector-written /oem/beskar7/provider-id COS_OEM artifact.
	goldenProviderIDArtifactPath = "../test/contract/golden_provider_id_artifact.json"
)

// Fixed inputs for the golden /boot render (GA-P2-VALIDATION.md §1.3). These
// values are deliberately arbitrary-but-documented — the point of the golden
// test is that ANY drift in buildBootIPXEScript's param order, literal text,
// or the beskar7.provider-id slot fails loudly, not that these particular
// strings are meaningful.
const (
	goldenBootNamespace          = "contract-test"
	goldenBootHost               = "host-01"
	goldenBootToken              = "test-token-0123456789abcdef"
	goldenBootInspectionImageURL = "http://images.example.invalid"
	goldenBootAPIBase            = "https://beskar7.example.invalid:8082"
	goldenBootTargetImageURL     = "http://images.example.invalid/kairos.raw"
	goldenBootTargetDigest       = "sha256:" + goldenBootDigestHex
	goldenBootDigestHex          = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa" // 64 * 'a'
	goldenBootCAB64              = "dGVzdC1jYS1wZW0tcGxhY2Vob2xkZXI="                                 // base64("test-ca-pem-placeholder")
	goldenBootDisk               = "/dev/vda"
	goldenBootBootif             = "01-52-54-00-12-34-56"

	// goldenGenericBootCmdlinePath is the byte-exact /boot render of a Generic machine (contract v5).
	goldenGenericBootCmdlinePath = "../test/contract/golden_generic_boot_cmdline.txt"
	goldenGenericTargetImageURL  = "http://images.example.invalid/generic.raw"
	goldenGenericMachine         = "machine-01"

	// goldenOCIBootCmdlinePath is the byte-exact /boot render of a machine on an OCI image (contract v5.3).
	goldenOCIBootCmdlinePath = "../test/contract/golden_oci_boot_cmdline.txt"
	goldenOCITargetImageURL  = "oci://registry.example.invalid/images/kairos:v1"
)

// TestBuildBootIPXEScript_GoldenCmdline is the byte-exact deploy-path guard
// (GA-P2-VALIDATION.md §1.4 row 1). It calls buildBootIPXEScript directly —
// no HTTP, no envtest — with the fixed inputs above, deriving the
// provider-id via the REAL providerID() function (not hand-typed), and
// asserts the output is byte-identical to the golden fixture. Any drift in
// param order, a renamed beskar7.* key, or a stray space fails this test.
func TestBuildBootIPXEScript_GoldenCmdline(t *testing.T) {
	golden, err := os.ReadFile(filepath.Clean(goldenBootCmdlinePath))
	if err != nil {
		t.Fatalf("read golden boot cmdline at %s: %v", goldenBootCmdlinePath, err)
	}

	// providerID(ns, host) — same call renderBootScript makes and
	// handleReadyHost uses to stamp Spec.ProviderID. NOT hand-typed, so this
	// test cannot itself introduce the divergence it's meant to prevent.
	pid := providerID(goldenBootNamespace, goldenBootHost)

	got := buildBootIPXEScript(bootScriptParams{
		InspectionImageURL: goldenBootInspectionImageURL,
		APIBase:            goldenBootAPIBase,
		Namespace:          goldenBootNamespace,
		HostName:           goldenBootHost,
		Token:              goldenBootToken,
		TargetImageURL:     goldenBootTargetImageURL,
		TargetDigest:       goldenBootTargetDigest,
		ProviderID:         pid,
		CABase64:           goldenBootCAB64,
		TargetDisk:         goldenBootDisk,
		Bootif:             goldenBootBootif,
		StaticIP:           "", // no StaticIP in the golden fixture
	})

	if got != string(golden) {
		t.Errorf("buildBootIPXEScript output does not match golden fixture %s (byte drift).\n--- got ---\n%q\n--- want ---\n%q",
			goldenBootCmdlinePath, got, string(golden))
	}
}

// TestBuildRunIPXEScript_GoldenInspectCmdline guards the onboarding render: inspect
// mode with none of a claim's parameters, byte-identical to the shared fixture.
func TestBuildRunIPXEScript_GoldenInspectCmdline(t *testing.T) {
	golden, err := os.ReadFile(filepath.Clean(goldenInspectBootCmdlinePath))
	if err != nil {
		t.Fatalf("read golden inspect boot cmdline at %s: %v", goldenInspectBootCmdlinePath, err)
	}
	got := buildRunIPXEScript(runScriptParams{
		InspectionImageURL: goldenBootInspectionImageURL,
		APIBase:            goldenBootAPIBase,
		Namespace:          goldenBootNamespace,
		HostName:           goldenBootHost,
		Token:              goldenBootToken,
		Mode:               bootModeInspect,
		CABase64:           goldenBootCAB64,
		Bootif:             goldenBootBootif,
	})
	if got != string(golden) {
		t.Errorf("buildRunIPXEScript output does not match golden fixture %s (byte drift).\n"+
			"--- got ---\n%q\n--- want ---\n%q", goldenInspectBootCmdlinePath, got, string(golden))
	}
}

// TestBuildBootIPXEScript_GoldenGenericCmdline pins the Generic render to golden_generic_boot_cmdline.txt.
func TestBuildBootIPXEScript_GoldenGenericCmdline(t *testing.T) {
	golden, err := os.ReadFile(filepath.Clean(goldenGenericBootCmdlinePath))
	if err != nil {
		t.Fatalf("read golden generic boot cmdline at %s: %v", goldenGenericBootCmdlinePath, err)
	}

	got := buildBootIPXEScript(bootScriptParams{
		InspectionImageURL: goldenBootInspectionImageURL,
		APIBase:            goldenBootAPIBase,
		Namespace:          goldenBootNamespace,
		HostName:           goldenBootHost,
		Token:              goldenBootToken,
		TargetImageURL:     goldenGenericTargetImageURL,
		TargetDigest:       goldenBootTargetDigest,
		ProviderID:         providerID(goldenBootNamespace, goldenBootHost),
		CABase64:           goldenBootCAB64,
		Layout:             bootLayoutGeneric,
		Hostname:           goldenGenericMachine,
		TargetDisk:         goldenBootDisk,
		Bootif:             goldenBootBootif,
	})

	if got != string(golden) {
		t.Errorf("buildBootIPXEScript output does not match golden fixture %s (byte drift).\n--- got ---\n%q\n--- want ---\n%q",
			goldenGenericBootCmdlinePath, got, string(golden))
	}
}

// TestBuildBootIPXEScript_GoldenOCICmdline pins the oci:// render to golden_oci_boot_cmdline.txt.
func TestBuildBootIPXEScript_GoldenOCICmdline(t *testing.T) {
	golden, err := os.ReadFile(filepath.Clean(goldenOCIBootCmdlinePath))
	if err != nil {
		t.Fatalf("read golden oci boot cmdline at %s: %v", goldenOCIBootCmdlinePath, err)
	}
	spec := &infrav1.Beskar7MachineSpec{TargetImageURL: goldenOCITargetImageURL}
	if err := validateTargetImageURL(spec); err != nil {
		t.Fatalf("the golden target is not one /boot renders: %v", err)
	}

	got := buildBootIPXEScript(bootScriptParams{
		InspectionImageURL: goldenBootInspectionImageURL,
		APIBase:            goldenBootAPIBase,
		Namespace:          goldenBootNamespace,
		HostName:           goldenBootHost,
		Token:              goldenBootToken,
		TargetImageURL:     goldenOCITargetImageURL,
		TargetDigest:       goldenBootTargetDigest,
		ProviderID:         providerID(goldenBootNamespace, goldenBootHost),
		CABase64:           goldenBootCAB64,
		TargetDisk:         goldenBootDisk,
		Bootif:             goldenBootBootif,
	})

	if got != string(golden) {
		t.Errorf("buildBootIPXEScript output does not match golden fixture %s (byte drift).\n"+
			"--- got ---\n%q\n--- want ---\n%q",
			goldenOCIBootCmdlinePath, got, string(golden))
	}
}

// TestValidateProviderID_InjectionGuard table-tests validateProviderID
// (GA-P2-VALIDATION.md §1.4 row 2, GA-CONTRACT-FREEZE.md §3.4). Mirrors the
// validateBootDigest / validateStaticIP table-test style in
// controllers/boot_handler_test.go.
func TestValidateProviderID_InjectionGuard(t *testing.T) {
	cases := []struct {
		name    string
		input   string
		wantErr bool
	}{
		// ── accept ──
		{name: "canonical form", input: "b7://default/worker-1", wantErr: false},
		{name: "hyphens in both segments", input: "b7://my-namespace/my-host-01", wantErr: false},
		{name: "dots in the name segment", input: "b7://default/host.example-01", wantErr: false},
		{name: "dots in the namespace segment", input: "b7://ns.sub/host", wantErr: false},
		{name: "digits in both segments", input: "b7://ns1/host2", wantErr: false},
		// ── reject ──
		{name: "embedded space", input: "b7://default/worker 1", wantErr: true},
		{name: "embedded tab", input: "b7://default/worker\t1", wantErr: true},
		{name: "embedded newline", input: "b7://default/worker\n1", wantErr: true},
		{name: "embedded NUL", input: "b7://default/worker\x001", wantErr: true},
		{name: "missing b7:// prefix", input: "default/worker-1", wantErr: true},
		{name: "wrong scheme prefix", input: "http://default/worker-1", wantErr: true},
		{name: "no slash separator", input: "b7://defaultworker1", wantErr: true},
		{name: "empty namespace", input: "b7:///worker-1", wantErr: true},
		{name: "empty host", input: "b7://default/", wantErr: true},
		{name: "empty string", input: "", wantErr: true},
		{name: "path-traversal shape (embedded ../ extra segment)", input: "b7://default/../etc/passwd", wantErr: true},
		{name: "path-traversal shape (namespace side)", input: "b7://../etc/worker-1", wantErr: true},
		{name: "uppercase namespace (RFC1123 is lowercase)", input: "b7://Default/worker-1", wantErr: true},
		{name: "uppercase host (RFC1123 is lowercase)", input: "b7://default/Worker-1", wantErr: true},
		{name: "extra path segment (name contains slash)", input: "b7://default/worker-1/extra", wantErr: true},
		{name: "injection: trailing beskar7.x= via space", input: "b7://default/worker-1 beskar7.x=ATTACKER", wantErr: true},
	}

	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			err := validateProviderID(tc.input)
			if tc.wantErr && err == nil {
				t.Errorf("validateProviderID(%q): expected an error, got nil", tc.input)
			}
			if !tc.wantErr && err != nil {
				t.Errorf("validateProviderID(%q): expected no error, got %v", tc.input, err)
			}
		})
	}
}

// goldenProviderIDArtifact mirrors the JSON shape of
// test/contract/golden_provider_id_artifact.json (GA-P2-VALIDATION.md §1.3).
// Field order/names must stay in lockstep with the fixture and with the
// beskar7-inspector repo's Rust deserialization of the same bytes.
type goldenProviderIDArtifact struct {
	Namespace                 string `json:"namespace"`
	Host                      string `json:"host"`
	ArtifactPath              string `json:"artifactPath"`
	Content                   string `json:"content"`
	ContentHasTrailingNewline bool   `json:"contentHasTrailingNewline"`
	Mode                      string `json:"mode"`
	Owner                     string `json:"owner"`
}

// TestGoldenProviderIDArtifact_MatchesComputedValue is the beskar7-executable
// half of the artifact-side dual-repo guard (GA-P2-VALIDATION.md §1.4 row 5,
// §1.7). It cannot prove the inspector writes the artifact correctly (that
// requires a real COS_OEM-mounted block device — out of reach for Go CI, see
// §1.7) but it proves the fixture's expected content is not hand-typed drift
// from what the controller's real providerID() actually computes.
func TestGoldenProviderIDArtifact_MatchesComputedValue(t *testing.T) {
	raw, err := os.ReadFile(filepath.Clean(goldenProviderIDArtifactPath))
	if err != nil {
		t.Fatalf("read golden provider-id artifact at %s: %v", goldenProviderIDArtifactPath, err)
	}

	var fixture goldenProviderIDArtifact
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatalf("decode golden provider-id artifact: %v", err)
	}

	want := providerID(fixture.Namespace, fixture.Host)
	if fixture.Content != want {
		t.Errorf("golden_provider_id_artifact.json content %q does not equal providerID(%q, %q) = %q",
			fixture.Content, fixture.Namespace, fixture.Host, want)
	}

	if fixture.ArtifactPath != "/oem/beskar7/provider-id" {
		t.Errorf("artifactPath = %q, want %q (contract v4.2 §3.4)", fixture.ArtifactPath, "/oem/beskar7/provider-id")
	}
	if fixture.ContentHasTrailingNewline {
		t.Errorf("contentHasTrailingNewline = true, want false — the artifact MUST NOT carry a trailing newline (contract v4.2 §3.4)")
	}
	if fixture.Mode != "0600" {
		t.Errorf("mode = %q, want %q", fixture.Mode, "0600")
	}
	if fixture.Owner != "root" {
		t.Errorf("owner = %q, want %q", fixture.Owner, "root")
	}
	if strings.Contains(fixture.Content, "\n") {
		t.Errorf("content %q contains an embedded newline — the artifact bytes MUST be exactly the provider-id string", fixture.Content)
	}
}

// goldenNetworkDataArtifactPath is the canonical descriptor of the
// /network-data endpoint and the /oem/beskar7/network-data COS_OEM artifact
// (contract v4.3), shared with beskar7-inspector.
const goldenNetworkDataArtifactPath = "../test/contract/golden_network_data_artifact.json"

const (
	goldenNetworkDataMachine = "b7m-01"
	goldenNetworkDataSecret  = "host-01-network"
	goldenNetworkDataToken   = "test-token-0123456789abcdef"
)

// goldenNetworkDataArtifact mirrors golden_network_data_artifact.json.
type goldenNetworkDataArtifact struct {
	Namespace          string `json:"namespace"`
	Host               string `json:"host"`
	Endpoint           string `json:"endpoint"`
	SecretKey          string `json:"secretKey"`
	HostAnnotation     string `json:"hostAnnotation"`
	MaxSizeBytes       int    `json:"maxSizeBytes"`
	Content            string `json:"content"`
	ArtifactPath       string `json:"artifactPath"`
	Mode               string `json:"mode"`
	Owner              string `json:"owner"`
	StatusServed       int    `json:"statusServed"`
	StatusNoData       int    `json:"statusNoData"`
	StatusUnauthorized int    `json:"statusUnauthorized"`
	StatusRefused      int    `json:"statusRefused"`
}

func readGoldenNetworkDataArtifact(t *testing.T) goldenNetworkDataArtifact {
	t.Helper()
	raw, err := os.ReadFile(filepath.Clean(goldenNetworkDataArtifactPath))
	if err != nil {
		t.Fatalf("read %s: %v", goldenNetworkDataArtifactPath, err)
	}
	var fixture goldenNetworkDataArtifact
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatalf("decode %s: %v", goldenNetworkDataArtifactPath, err)
	}
	return fixture
}

// goldenNetworkDataCase is one host and network data Secret state the fixture
// gives a status for.
type goldenNetworkDataCase struct {
	setRef         bool
	annotationHost string
	// claimMovedTo, when set, is the machine the host's claim names instead of
	// the one its credentials are bound to.
	claimMovedTo string
}

// serveGoldenNetworkData drives the real NetworkDataHandler for the fixture's
// claimed host, as boundCallbackHost resolves it, and returns the response.
func serveGoldenNetworkData(t *testing.T, fixture goldenNetworkDataArtifact, tc goldenNetworkDataCase) *httptest.ResponseRecorder {
	t.Helper()
	scheme := newSchemeForTest(t)
	host := &infrav1.PhysicalHost{
		ObjectMeta: metav1.ObjectMeta{Namespace: fixture.Namespace, Name: fixture.Host, UID: types.UID("golden-host-uid")},
		Spec: infrav1.PhysicalHostSpec{
			ConsumerRef: &corev1.ObjectReference{
				Kind: "Beskar7Machine", APIVersion: InfrastructureAPIVersion,
				Name: goldenNetworkDataMachine, Namespace: fixture.Namespace,
			},
		},
	}
	if tc.setRef {
		host.Spec.NetworkDataSecretRef = goldenNetworkDataSecret
	}
	if tc.claimMovedTo != "" {
		host.Spec.ConsumerRef.Name = tc.claimMovedTo
	}
	credentials := unownedCredentialSecret(fixture.Namespace, fixture.Host,
		boundCredentialData(goldenNetworkDataMachine, goldenNetworkDataToken, time.Hour, "", 0))
	if err := controllerutil.SetControllerReference(host, credentials, scheme); err != nil {
		t.Fatalf("own credentials Secret: %v", err)
	}
	networkData := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Namespace:   fixture.Namespace,
			Name:        goldenNetworkDataSecret,
			Annotations: map[string]string{fixture.HostAnnotation: tc.annotationHost},
		},
		Data: map[string][]byte{fixture.SecretKey: []byte(fixture.Content)},
	}
	machine := &infrav1.Beskar7Machine{ObjectMeta: metav1.ObjectMeta{Namespace: fixture.Namespace, Name: goldenNetworkDataMachine}}
	objects := []client.Object{host, credentials, networkData, machine}
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(objects...).Build()

	req := httptest.NewRequest(http.MethodGet, fixture.Endpoint, nil)
	req.Header.Set("Authorization", "Bearer "+goldenNetworkDataToken)
	req.SetPathValue("namespace", fixture.Namespace)
	req.SetPathValue("hostName", fixture.Host)
	w := httptest.NewRecorder()
	(&NetworkDataHandler{Client: c, Log: logr.Discard()}).ServeHTTP(w, req)
	return w
}

// TestGoldenNetworkDataArtifact_MatchesHandler proves the fixture the inspector
// vendors is what the controller really does: the same Secret key, annotation
// and cap, the content served byte for byte, and the status for each case. It
// cannot prove the inspector writes the file; that is the inspector's own test.
func TestGoldenNetworkDataArtifact_MatchesHandler(t *testing.T) {
	fixture := readGoldenNetworkDataArtifact(t)

	if fixture.SecretKey != networkDataSecretKey {
		t.Errorf("secretKey = %q, want %q", fixture.SecretKey, networkDataSecretKey)
	}
	if fixture.HostAnnotation != NetworkDataHostAnnotation {
		t.Errorf("hostAnnotation = %q, want %q", fixture.HostAnnotation, NetworkDataHostAnnotation)
	}
	if fixture.MaxSizeBytes != maxNetworkDataSize {
		t.Errorf("maxSizeBytes = %d, want %d", fixture.MaxSizeBytes, maxNetworkDataSize)
	}
	if fixture.ArtifactPath != "/oem/beskar7/network-data" || fixture.Mode != "0600" || fixture.Owner != "root" {
		t.Errorf("artifact = %s %s %s, want /oem/beskar7/network-data 0600 root (contract v4.3 §9.1)", fixture.ArtifactPath, fixture.Mode, fixture.Owner)
	}

	served := serveGoldenNetworkData(t, fixture, goldenNetworkDataCase{setRef: true, annotationHost: fixture.Host})
	if served.Code != fixture.StatusServed {
		t.Fatalf("served: status %d, want %d", served.Code, fixture.StatusServed)
	}
	if got := served.Body.String(); got != fixture.Content {
		t.Errorf("served body differs from the fixture content:\n got %q\nwant %q", got, fixture.Content)
	}

	if got := serveGoldenNetworkData(t, fixture, goldenNetworkDataCase{}).Code; got != fixture.StatusNoData {
		t.Errorf("no ref: status %d, want %d", got, fixture.StatusNoData)
	}
	if got := serveGoldenNetworkData(t, fixture, goldenNetworkDataCase{setRef: true, annotationHost: fixture.Host, claimMovedTo: "b7m-02"}).Code; got != fixture.StatusUnauthorized {
		t.Errorf("claim moved: status %d, want %d", got, fixture.StatusUnauthorized)
	}
	if got := serveGoldenNetworkData(t, fixture, goldenNetworkDataCase{setRef: true, annotationHost: "another-host"}).Code; got != fixture.StatusRefused {
		t.Errorf("refused Secret: status %d, want %d", got, fixture.StatusRefused)
	}
}

const (
	// goldenConfigDriveArtifactPath is the descriptor of the CIDATA config drive a Generic machine gets (contract v5 §9.5).
	goldenConfigDriveArtifactPath = "../test/contract/golden_config_drive_artifact.json"

	configDriveLabel        = "CIDATA"
	configDriveFilesystem   = "vfat"
	configDrivePlacement    = "end"
	configDriveMaxSizeMiB   = 16
	configDriveGPTBasicData = "EBD0A0A2-B9E5-4433-87C0-68B6B72699C7"
	configDriveMBRType      = "0x0e"
	configDriveUserData     = "/user-data"
	configDriveMetaData     = "/meta-data"
	configDriveNetworkCfg   = "/network-config"
	metaDataInstanceID      = "instance-id"
	metaDataProviderID      = "provider-id"
	metaDataLocalHostname   = "local-hostname"
)

// goldenConfigDriveArtifact mirrors golden_config_drive_artifact.json, which beskar7-inspector decodes too.
type goldenConfigDriveArtifact struct {
	Namespace string `json:"namespace"`
	Host      string `json:"host"`
	Machine   string `json:"machine"`
	Partition struct {
		Placement    string   `json:"placement"`
		SizeMiB      int      `json:"sizeMiB"`
		MaxSizeMiB   int      `json:"maxSizeMiB"`
		AlignmentMiB int      `json:"alignmentMiB"`
		Filesystem   string   `json:"filesystem"`
		Label        string   `json:"label"`
		GPTType      string   `json:"gptType"`
		GPTName      string   `json:"gptName"`
		MBRType      string   `json:"mbrType"`
		MountOptions []string `json:"mountOptions"`
	} `json:"partition"`
	Files struct {
		UserData      configDriveFile `json:"userData"`
		MetaData      configDriveFile `json:"metaData"`
		NetworkConfig configDriveFile `json:"networkConfig"`
	} `json:"files"`
}

type configDriveFile struct {
	Path      string            `json:"path"`
	Source    string            `json:"source,omitempty"`
	Verbatim  bool              `json:"verbatim,omitempty"`
	Content   map[string]string `json:"content,omitempty"`
	WrittenOn int               `json:"writtenOn,omitempty"`
	OmittedOn int               `json:"omittedOn,omitempty"`
}

// TestGoldenConfigDriveArtifact_MatchesComputedValue proves the descriptor's meta-data is what the controller computes.
func TestGoldenConfigDriveArtifact_MatchesComputedValue(t *testing.T) {
	raw, err := os.ReadFile(filepath.Clean(goldenConfigDriveArtifactPath))
	if err != nil {
		t.Fatalf("read golden config drive artifact at %s: %v", goldenConfigDriveArtifactPath, err)
	}
	var fixture goldenConfigDriveArtifact
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatalf("decode golden config drive artifact: %v", err)
	}

	pid := providerID(fixture.Namespace, fixture.Host)
	wantMetaData := map[string]string{
		metaDataInstanceID:    pid,
		metaDataProviderID:    pid,
		metaDataLocalHostname: fixture.Machine,
	}
	if got := fixture.Files.MetaData.Content; len(got) != len(wantMetaData) {
		t.Errorf("meta-data has keys %v, want exactly %v", got, wantMetaData)
	}
	for key, want := range wantMetaData {
		if got := fixture.Files.MetaData.Content[key]; got != want {
			t.Errorf("meta-data %s = %q, want %q", key, got, want)
		}
	}

	p := fixture.Partition
	if p.Label != configDriveLabel || p.GPTName != configDriveLabel {
		t.Errorf("label %q and GPT name %q, want %q for both (cloud-init NoCloud)", p.Label, p.GPTName, configDriveLabel)
	}
	if p.Filesystem != configDriveFilesystem {
		t.Errorf("filesystem = %q, want %q", p.Filesystem, configDriveFilesystem)
	}
	if p.Placement != configDrivePlacement {
		t.Errorf("placement = %q, want %q (growpart needs the space after the image)", p.Placement, configDrivePlacement)
	}
	if p.SizeMiB <= 0 || p.SizeMiB > p.MaxSizeMiB || p.MaxSizeMiB > configDriveMaxSizeMiB {
		t.Errorf("sizeMiB %d, maxSizeMiB %d: the drive must be at most %d MiB so a Metadata wipe zeroes it whole",
			p.SizeMiB, p.MaxSizeMiB, configDriveMaxSizeMiB)
	}
	if p.GPTType != configDriveGPTBasicData || p.MBRType != configDriveMBRType {
		t.Errorf("gptType %q, mbrType %q, want %q and %q", p.GPTType, p.MBRType, configDriveGPTBasicData, configDriveMBRType)
	}
	for _, opt := range []string{"nodev", "nosuid", "noexec"} {
		if !slices.Contains(p.MountOptions, opt) {
			t.Errorf("mountOptions %v lack %q", p.MountOptions, opt)
		}
	}

	files := fixture.Files
	if files.UserData.Path != configDriveUserData || !files.UserData.Verbatim {
		t.Errorf("user-data = %+v, want %s written verbatim", files.UserData, configDriveUserData)
	}
	if files.MetaData.Path != configDriveMetaData {
		t.Errorf("meta-data path = %q, want %q", files.MetaData.Path, configDriveMetaData)
	}
	if files.NetworkConfig.Path != configDriveNetworkCfg || !files.NetworkConfig.Verbatim {
		t.Errorf("network-config = %+v, want %s written verbatim", files.NetworkConfig, configDriveNetworkCfg)
	}
}
