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

package rbac

import (
	"path/filepath"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/yaml"
)

// servingCertificate holds the cert-manager Certificate fields the test reads.
type servingCertificate struct {
	metav1.TypeMeta `json:",inline"`
	Spec            struct {
		CommonName string   `json:"commonName"`
		DNSNames   []string `json:"dnsNames"`
		Subject    struct {
			Organizations []string `json:"organizations"`
		} `json:"subject"`
	} `json:"spec"`
}

// The default certificate is also the callback CA, which /boot puts on a kernel
// command line of 2047 bytes. A common name is in it twice (subject and issuer)
// and costs about 175 bytes there, enough for /boot to refuse a default install.
func TestDefaultServingCertificateHasNoCommonName(t *testing.T) {
	root := repoRoot(t)
	sources := map[string]func(*testing.T) []byte{
		"kustomize": func(t *testing.T) []byte {
			return mustReadFile(t, filepath.Join(root, "config", "certmanager", "certificate.yaml"))
		},
		"chart": func(t *testing.T) []byte {
			if !helmAvailable() {
				t.Skip("helm not found on PATH; skipping the chart's certificate (CI installs helm for this job)")
			}
			return renderHelmTemplate(t, root)
		},
	}
	for name, source := range sources {
		t.Run(name, func(t *testing.T) {
			found := 0
			for _, doc := range splitYAMLDocs(source(t)) {
				var cert servingCertificate
				if err := yaml.Unmarshal(doc, &cert); err != nil {
					t.Fatal(err)
				}
				if cert.Kind != "Certificate" {
					continue
				}
				found++
				if cert.Spec.CommonName != "" {
					t.Errorf("commonName = %q, want none", cert.Spec.CommonName)
				}
				if len(cert.Spec.DNSNames) == 0 {
					t.Error("no dnsNames: the certificate names no server")
				}
				if len(cert.Spec.Subject.Organizations) == 0 {
					t.Error("no subject.organizations: without a common name the certificate would have an empty issuer")
				}
			}
			if found != 1 {
				t.Fatalf("found %d Certificates, want 1", found)
			}
		})
	}
}
