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
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"os"
	"path/filepath"
	"strings"
	"testing"

	infrav1 "github.com/beskar7/beskar7/api/v1beta2"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const (
	// goldenCallbackCAPath is a CA bundle of two certificates (contract v5.5).
	goldenCallbackCAPath = "../test/contract/golden_callback_ca.pem"
	// goldenCADERCmdlinePath is the byte-exact /boot render with that bundle as beskar7.ca-der (contract v5.5).
	goldenCADERCmdlinePath = "../test/contract/golden_ca_der_boot_cmdline.txt"
)

func readGoldenCallbackCA(t *testing.T) []byte {
	t.Helper()
	bundle, err := os.ReadFile(filepath.Clean(goldenCallbackCAPath))
	if err != nil {
		t.Fatalf("read %s: %v", goldenCallbackCAPath, err)
	}

	return bundle
}

// certsInPEM returns the DER of every certificate in bundle.
func certsInPEM(bundle []byte) [][]byte {
	var certs [][]byte
	for block, rest := pem.Decode(bundle); block != nil; block, rest = pem.Decode(rest) {
		if block.Type == pemTypeCertificate {
			certs = append(certs, block.Bytes)
		}
	}

	return certs
}

// certsInCADER decodes a beskar7.ca-der value as the inspector does.
func certsInCADER(t *testing.T, value string) [][]byte {
	t.Helper()
	var certs [][]byte
	for _, encoded := range strings.Split(value, ",") {
		der, err := base64.StdEncoding.DecodeString(encoded)
		if err != nil {
			t.Fatalf("decode %q: %v", encoded, err)
		}
		if _, err := x509.ParseCertificate(der); err != nil {
			t.Fatalf("parse %q: %v", encoded, err)
		}
		certs = append(certs, der)
	}

	return certs
}

func sameCerts(a, b [][]byte) bool {
	return bytes.Equal(bytes.Join(a, nil), bytes.Join(b, nil)) && len(a) == len(b)
}

// TestBuildBootIPXEScript_GoldenCADERCmdline pins the beskar7.ca-der render to the shared fixture.
func TestBuildBootIPXEScript_GoldenCADERCmdline(t *testing.T) {
	golden, err := os.ReadFile(filepath.Clean(goldenCADERCmdlinePath))
	if err != nil {
		t.Fatalf("read %s: %v", goldenCADERCmdlinePath, err)
	}
	caDER, err := callbackCADER(readGoldenCallbackCA(t))
	if err != nil {
		t.Fatal(err)
	}

	got := buildBootIPXEScript(bootScriptParams{
		InspectionImageURL: goldenBootInspectionImageURL,
		APIBase:            goldenBootAPIBase,
		Namespace:          goldenBootNamespace,
		HostName:           goldenBootHost,
		Token:              goldenBootToken,
		TargetImageURL:     goldenBootTargetImageURL,
		TargetDigest:       goldenBootTargetDigest,
		ProviderID:         providerID(goldenBootNamespace, goldenBootHost),
		CABase64:           goldenBootCAB64,
		CADER:              caDER,
		TargetDisk:         goldenBootDisk,
		Bootif:             goldenBootBootif,
	})

	if got != string(golden) {
		t.Errorf("render does not match %s\n got: %q\nwant: %q", goldenCADERCmdlinePath, got, golden)
	}
}

func TestCallbackCADER(t *testing.T) {
	bundle := readGoldenCallbackCA(t)
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER})

	for name, in := range map[string][]byte{
		"a bundle":                bundle,
		"text around the bundle":  []byte("# Example CA\n" + string(bundle) + "\nend\n"),
		"a key next to the certs": append(bytes.Clone(keyPEM), bundle...),
	} {
		t.Run(name, func(t *testing.T) {
			value, err := callbackCADER(in)
			if err != nil {
				t.Fatal(err)
			}
			if !sameCerts(certsInCADER(t, value), certsInPEM(bundle)) {
				t.Errorf("%q does not hold the certificates of the bundle", value)
			}
			if strings.ContainsAny(value, " \t\n\"") {
				t.Errorf("%q would not stay one kernel parameter", value)
			}
		})
	}

	for name, in := range map[string][]byte{
		"nothing":      nil,
		"no PEM":       []byte("test-ca-pem"),
		"only a key":   keyPEM,
		"a cut bundle": bundle[:100],
	} {
		t.Run(name, func(t *testing.T) {
			if value, err := callbackCADER(in); err == nil {
				t.Errorf("want an error, got %q", value)
			}
		})
	}
}

// caParam returns the name and the value of the CA parameter in cmdline, which must be there once in one form.
func caParam(t *testing.T, cmdline string) (name, value string) {
	t.Helper()
	for _, field := range strings.Fields(cmdline) {
		key, v, _ := strings.Cut(field, "=")
		if key != bootParamCA && key != bootParamCADER {
			continue
		}
		if name != "" {
			t.Fatalf("both %s and %s are in %q", name, key, cmdline)
		}
		name, value = key, v
	}
	if name == "" {
		t.Fatalf("no CA in %q", cmdline)
	}

	return name, value
}

// Every inspector reads beskar7.ca, and only a v5.5 one reads beskar7.ca-der. So a line that fits with beskar7.ca,
// even if only without the consoles, must keep it.
func TestBootScriptShortensTheCAOnlyWhenItMust(t *testing.T) {
	bundle := readGoldenCallbackCA(t)
	consoles := []string{"tty0", "ttyS0,115200n8"}
	steps := []string{"ca, consoles", "ca", "ca-der, consoles", "ca-der", "refused"}

	step := 0
	for pad := 1; pad <= 2100; pad++ {
		script, err := renderClaimBootWithCA(t, bundle, pad, consoles)
		got := "refused"
		if err == nil {
			cmdline, cut := cmdlineAfterEFIStub(t, script)
			if cut {
				t.Fatalf("pad %d: the kernel cuts the served command line", pad)
			}
			name, value := caParam(t, cmdline)
			got = strings.TrimPrefix(name, "beskar7.")
			if strings.Contains(cmdline, "console=") {
				got += ", consoles"
			}

			certs := certsInCAParam(t, name, value)
			if !sameCerts(certs, certsInPEM(bundle)) {
				t.Fatalf("pad %d: %s does not hold the certificates of the bundle", pad, name)
			}
		}
		if got == steps[step] {
			continue
		}
		if step++; step == len(steps) || got != steps[step] {
			t.Fatalf("pad %d gives %q, want the order %q", pad, got, steps)
		}
	}
	if step != len(steps)-1 {
		t.Fatalf("stopped at %q, want all of %q", steps[step], steps)
	}
}

// certsInCAParam returns the certificates of a CA parameter in either form.
func certsInCAParam(t *testing.T, name, value string) [][]byte {
	t.Helper()
	if name == bootParamCADER {
		return certsInCADER(t, value)
	}
	bundle, err := base64.StdEncoding.DecodeString(value)
	if err != nil {
		t.Fatal(err)
	}

	return certsInPEM(bundle)
}

func TestRunBootScriptShortensTheCA(t *testing.T) {
	bundle := readGoldenCallbackCA(t)
	handler := &BootHandler{Config: BootHandlerConfig{
		APIBase: bootTestAPIBase,
		CA:      staticBootCA(bundle),
	}}
	host := func(nameLen int) *infrav1.PhysicalHost {
		return &infrav1.PhysicalHost{ObjectMeta: metav1.ObjectMeta{Name: strings.Repeat("h", nameLen), Namespace: "ns"}}
	}

	for _, purpose := range []string{credentialPurposeClean, credentialPurposeInspect} {
		for nameLen, want := range map[int]string{
			10:  bootParamCA,
			253: bootParamCADER,
		} {
			script, err := handler.renderRunBootScript(host(nameLen), bootstrapCredentials{
				token:         strings.Repeat("t", 43),
				purpose:       purpose,
				cleaningImage: "https://boot.example.com/" + strings.Repeat("i", 100),
				inspectImage:  "https://boot.example.com/" + strings.Repeat("i", 100),
			}, "52:54:00:12:34:56")
			if err != nil {
				t.Fatalf("%s, host name of %d: %v", purpose, nameLen, err)
			}
			cmdline, _ := cmdlineAfterEFIStub(t, script)
			if name, _ := caParam(t, cmdline); name != want {
				t.Errorf("%s, host name of %d: the CA is in %s, want %s", purpose, nameLen, name, want)
			}
		}
	}
}

func TestBootScriptIsRefusedWhenTheCAHasNoShorterForm(t *testing.T) {
	handler := &BootHandler{Config: BootHandlerConfig{
		APIBase: bootTestAPIBase,
		CA:      staticBootCA(bytes.Repeat([]byte("A"), kernelCmdlineMaxBytes)),
	}}
	host := &infrav1.PhysicalHost{ObjectMeta: metav1.ObjectMeta{Name: "h", Namespace: "ns"}}
	creds := bootstrapCredentials{token: "token", purpose: credentialPurposeClean, cleaningImage: "https://boot.example.com/inspect"}

	script, err := handler.renderRunBootScript(host, creds, "")
	if err == nil {
		t.Fatalf("want an error, got %q", script)
	}
	if !strings.Contains(err.Error(), "no PEM certificate") {
		t.Errorf("the error does not say what is wrong with the CA: %v", err)
	}
}
