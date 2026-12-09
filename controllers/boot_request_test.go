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
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("validateBootDisk", func() {
	type diskCase struct {
		name    string
		input   string
		wantErr bool
	}
	cases := []diskCase{
		// ── accept ──
		{name: "empty string (optional field)", input: "", wantErr: false},
		{name: "kernel short name", input: "sda", wantErr: false},
		{name: "kernel nvme name", input: "nvme0n1", wantErr: false},
		{name: "by-id path", input: "/dev/disk/by-id/nvme-Samsung_SSD_990_PRO_2TB_S6Z0NX0W123456", wantErr: false},
		{name: "by-path path", input: "/dev/disk/by-path/pci-0000:02:00.0-nvme-1", wantErr: false},
		{name: "dot-separated label", input: "disk.by-id.nvme+foo", wantErr: false},
		// ── reject ──
		{name: "value with space (injection vector)", input: "/dev/sda beskar7.api=ATTACKER", wantErr: true},
		{name: "value with newline (injection vector)", input: "/dev/sda\nbeskar7.token=ATTACKER", wantErr: true},
		{name: "value with tab (injection vector)", input: "/dev/sda\tbeskar7.api=ATTACKER", wantErr: true},
		{name: "value with control char (injection vector)", input: "/dev/sda\x01evil", wantErr: true},
		{name: "value with shell metachar dollar", input: "/dev/sda$PWD", wantErr: true},
	}

	for _, tc := range cases {
		tc := tc
		It("validateBootDisk: "+tc.name, func() {
			err := validateBootDisk(tc.input)
			if tc.wantErr {
				Expect(err).To(HaveOccurred(),
					"expected validateBootDisk to reject %q but it accepted it", tc.input)
			} else {
				Expect(err).NotTo(HaveOccurred(),
					"expected validateBootDisk to accept %q but it rejected: %v", tc.input, err)
			}
		})
	}
})

// ── validateStaticIP unit tests (contract v3 §5, SEC-7) ──────────────────────

var _ = Describe("validateStaticIP", func() {
	type staticIPCase struct {
		name    string
		input   string
		wantErr bool
	}
	cases := []staticIPCase{
		// ── accept ──
		{
			name:    "valid ip+gw+netmask",
			input:   "192.168.150.10::192.168.150.1:255.255.255.0",
			wantErr: false,
		},
		{
			name:    "valid ip+gw+CIDR-prefix",
			input:   "10.0.0.5::10.0.0.1:24",
			wantErr: false,
		},
		{
			name:    "valid ip+no-gw+CIDR-prefix+dns",
			input:   "10.0.0.5:::24:8.8.8.8",
			wantErr: false,
		},
		{
			name:    "valid ip+no-gw+netmask",
			input:   "192.168.1.100:::255.255.255.0",
			wantErr: false,
		},
		{
			name:    "valid ip+gw+netmask+dns",
			input:   "192.168.150.10::192.168.150.1:255.255.255.0:8.8.8.8",
			wantErr: false,
		},
		{
			name:    "valid CIDR prefix 0 (single digit)",
			input:   "10.0.0.1:::0",
			wantErr: false,
		},
		{
			name:    "valid CIDR prefix 32 (two digits)",
			input:   "10.0.0.1:::32",
			wantErr: false,
		},
		{
			name:    "empty string (optional field)",
			input:   "",
			wantErr: false,
		},
		// ── reject ──
		{
			name:    "plain IPv4 with no colons (non-ip= shape)",
			input:   "192.168.1.1",
			wantErr: true,
		},
		{
			name:    "missing double-colon server-IP separator",
			input:   "192.168.1.1:192.168.1.1:255.255.255.0",
			wantErr: true,
		},
		{
			name:    "garbage string",
			input:   "not-an-ip-at-all",
			wantErr: true,
		},
		{
			name:    "value with space (cmdline injection vector)",
			input:   "192.168.1.1::192.168.1.254:24 beskar7.token=ATTACKER",
			wantErr: true,
		},
		{
			name:    "value with newline (cmdline injection vector)",
			input:   "192.168.1.1::192.168.1.254:24\nbeskar7.token=ATTACKER",
			wantErr: true,
		},
		{
			name:    "value with tab (cmdline injection vector)",
			input:   "192.168.1.1::192.168.1.254:24\tbeskar7.api=ATTACKER",
			wantErr: true,
		},
		{
			name:    "beskar7.x= appended after valid prefix (injection via extra param)",
			input:   "192.168.1.1::192.168.1.254:24:8.8.8.8 beskar7.x=INJECTED",
			wantErr: true,
		},
		{
			name:    "hostname instead of IP",
			input:   "host.example.com:::24",
			wantErr: true,
		},
		{
			name:    "CIDR prefix three digits (out of shape)",
			input:   "10.0.0.1:::128",
			wantErr: true,
		},
	}

	for _, tc := range cases {
		tc := tc
		It("validateStaticIP: "+tc.name, func() {
			err := validateStaticIP(tc.input)
			if tc.wantErr {
				Expect(err).To(HaveOccurred(),
					"expected validateStaticIP to reject %q but it accepted it", tc.input)
			} else {
				Expect(err).NotTo(HaveOccurred(),
					"expected validateStaticIP to accept %q but it rejected: %v", tc.input, err)
			}
		})
	}
})

// ── formatBootif unit tests (D-013 / SEC-7 posture) ───────────────────────────

var _ = Describe("formatBootif", func() {
	type bootifCase struct {
		name       string
		input      string
		wantResult string
		wantOK     bool
	}
	cases := []bootifCase{
		// ── accept ──
		{
			name:       "well-formed lowercase MAC",
			input:      "52:54:00:12:34:56",
			wantResult: "01-52-54-00-12-34-56",
			wantOK:     true,
		},
		{
			name:       "well-formed uppercase MAC (lowercased in output)",
			input:      "52:54:00:AA:BB:CC",
			wantResult: "01-52-54-00-aa-bb-cc",
			wantOK:     true,
		},
		{
			name:       "all-zeros broadcast MAC",
			input:      "00:00:00:00:00:00",
			wantResult: "01-00-00-00-00-00-00",
			wantOK:     true,
		},
		{
			name:       "all-ff broadcast MAC",
			input:      "ff:ff:ff:ff:ff:ff",
			wantResult: "01-ff-ff-ff-ff-ff-ff",
			wantOK:     true,
		},
		// ── reject ──
		{
			name:   "empty string",
			input:  "",
			wantOK: false,
		},
		{
			name:   "too short (5 octets)",
			input:  "52:54:00:12:34",
			wantOK: false,
		},
		{
			name:   "too long (7 octets)",
			input:  "52:54:00:12:34:56:78",
			wantOK: false,
		},
		{
			name:   "non-hex characters (injection attempt)",
			input:  "zz:54:00:12:34:56",
			wantOK: false,
		},
		{
			name:   "spaces instead of colons",
			input:  "52 54 00 12 34 56",
			wantOK: false,
		},
		{
			name:   "dashes instead of colons (BOOTIF output form, not input form)",
			input:  "52-54-00-12-34-56",
			wantOK: false,
		},
		{
			name:   "injection: key=value appended after valid prefix",
			input:  "52:54:00:12:34:56 beskar7.api=ATTACKER",
			wantOK: false,
		},
		{
			name:   "injection: newline in value",
			input:  "52:54:00:12:34:56\nbeskar7.token=ATTACKER",
			wantOK: false,
		},
	}

	for _, tc := range cases {
		tc := tc
		It("formatBootif: "+tc.name, func() {
			result, ok := formatBootif(tc.input)
			if tc.wantOK {
				Expect(ok).To(BeTrue(),
					"expected formatBootif(%q) to succeed but it returned false", tc.input)
				Expect(result).To(Equal(tc.wantResult),
					"formatBootif(%q) returned %q, want %q", tc.input, result, tc.wantResult)
			} else {
				Expect(ok).To(BeFalse(),
					"expected formatBootif(%q) to return (false) but it returned (%q, true)", tc.input, result)
				Expect(result).To(Equal(""),
					"on failure formatBootif must return empty string")
			}
		})
	}
})

var _ = Describe("validateConsole", func() {
	cases := []struct {
		name    string
		input   []string
		wantErr bool
	}{
		// ── accept ──
		{name: "nil (optional field)", input: nil},
		{name: "VGA console", input: []string{"tty0"}},
		{name: "serial with options", input: []string{"ttyS1,115200n8"}},
		{name: "serial with baud only", input: []string{"ttyS0,115200"}},
		{name: "arm serial and hypervisor console", input: []string{"ttyAMA0,115200", "hvc0"}},
		{name: "four entries", input: []string{"tty0", "ttyS0", "ttyS1", "hvc0"}},
		// ── reject ──
		{name: "five entries", input: []string{"tty0", "ttyS0", "ttyS1", "ttyS2", "hvc0"}, wantErr: true},
		{name: "empty entry", input: []string{""}, wantErr: true},
		{name: "space (injection vector)", input: []string{"ttyS0 beskar7.token=ATTACKER"}, wantErr: true},
		{name: "newline (injection vector)", input: []string{"ttyS0\nATTACKER"}, wantErr: true},
		{name: "control char", input: []string{"ttyS0\x01"}, wantErr: true},
		{name: "equals sign", input: []string{"ttyS0=x"}, wantErr: true},
		{name: "path", input: []string{"/dev/ttyS0"}, wantErr: true},
		{name: "leading digit", input: []string{"0tty"}, wantErr: true},
		{name: "bad serial options", input: []string{"ttyS0,fast"}, wantErr: true},
	}

	for _, tc := range cases {
		tc := tc
		It("validateConsole: "+tc.name, func() {
			err := validateConsole(tc.input)
			if tc.wantErr {
				Expect(err).To(HaveOccurred(), "expected validateConsole to reject %q", tc.input)
				return
			}
			Expect(err).NotTo(HaveOccurred(), "expected validateConsole to accept %q: %v", tc.input, err)
		})
	}
})
