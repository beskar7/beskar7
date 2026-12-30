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

package contract

import (
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"os"
	"slices"
	"strings"
	"testing"
)

const (
	callbackCAFixturePath = "golden_callback_ca.pem"
	caDERFixturePath      = "golden_ca_der_boot_cmdline.txt"
	cmdlineKeyCADER       = "beskar7.ca-der"
	// callbackCAFixtureCerts is more than one, so that the fixtures pin the separator.
	callbackCAFixtureCerts = 2
)

// TestGoldenCADERBootCmdline_MatchesProvisioningRender keeps the fixture on the provisioning inputs, and its CA on
// golden_callback_ca.pem.
func TestGoldenCADERBootCmdline_MatchesProvisioningRender(t *testing.T) {
	provisioning, err := os.ReadFile("golden_boot_cmdline.txt")
	if err != nil {
		t.Fatalf("read golden_boot_cmdline.txt: %v", err)
	}
	got, err := os.ReadFile(caDERFixturePath)
	if err != nil {
		t.Fatalf("read %s: %v", caDERFixturePath, err)
	}

	fields := strings.Split(string(provisioning), " ")
	for i, field := range fields {
		if key, _, _ := strings.Cut(field, "="); key == cmdlineKeyCA {
			fields[i] = cmdlineKeyCADER + "=" + strings.Join(callbackCAFixtureDER(t), ",")
		}
	}

	if want := strings.Join(fields, " "); string(got) != want {
		t.Errorf("%s is not the provisioning render with %s\n got: %q\nwant: %q",
			caDERFixturePath, cmdlineKeyCADER, got, want)
	}
}

// callbackCAFixtureDER returns each certificate of golden_callback_ca.pem as base64 DER.
func callbackCAFixtureDER(t *testing.T) []string {
	t.Helper()
	bundle, err := os.ReadFile(callbackCAFixturePath)
	if err != nil {
		t.Fatalf("read %s: %v", callbackCAFixturePath, err)
	}

	var certs []string
	for block, rest := pem.Decode(bundle); block != nil; block, rest = pem.Decode(rest) {
		cert, err := x509.ParseCertificate(block.Bytes)
		if err != nil {
			t.Fatalf("%s: %v", callbackCAFixturePath, err)
		}
		if !cert.IsCA {
			t.Errorf("%s: %s is not a CA", callbackCAFixturePath, cert.Subject)
		}
		certs = append(certs, base64.StdEncoding.EncodeToString(block.Bytes))
	}
	if len(certs) != callbackCAFixtureCerts || len(slices.Compact(slices.Clone(certs))) != len(certs) {
		t.Fatalf("%s has %d certificates, want %d different ones", callbackCAFixturePath, len(certs), callbackCAFixtureCerts)
	}

	return certs
}
