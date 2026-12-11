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
	"os"
	"testing"

	infrav1 "github.com/beskar7/beskar7/api/v1beta2"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	"sigs.k8s.io/yaml"
)

// physicalHostCRDPaths are the generated PhysicalHost CRDs, the base and the chart's copy.
var physicalHostCRDPaths = []string{
	"../config/crd/bases/infrastructure.cluster.x-k8s.io_physicalhosts.yaml",
	"../charts/beskar7/crds/infrastructure.cluster.x-k8s.io_physicalhosts.yaml",
}

// TestConsolePattern_MatchesCRD keeps consolePattern equal to the CRD's items pattern for spec.inspector.console.
func TestConsolePattern_MatchesCRD(t *testing.T) {
	for _, path := range physicalHostCRDPaths {
		t.Run(path, func(t *testing.T) {
			got := inspectorConsoleItemsPattern(t, path)
			if got != consolePattern.String() {
				t.Errorf("spec.inspector.console items pattern in %s is %q, consolePattern is %q", path, got, consolePattern.String())
			}
		})
	}
}

// inspectorConsoleItemsPattern reads spec.inspector.console.items.pattern from the CRD's served version.
func inspectorConsoleItemsPattern(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	crd := &apiextensionsv1.CustomResourceDefinition{}
	if err := yaml.Unmarshal(raw, crd); err != nil {
		t.Fatalf("decode %s: %v", path, err)
	}
	for _, v := range crd.Spec.Versions {
		if v.Name != infrav1.GroupVersion.Version {
			continue
		}
		if v.Schema == nil || v.Schema.OpenAPIV3Schema == nil {
			t.Fatalf("%s: version %s has no schema", path, v.Name)
		}
		console := v.Schema.OpenAPIV3Schema.Properties["spec"].Properties["inspector"].Properties["console"]
		if console.Items == nil || console.Items.Schema == nil {
			t.Fatalf("%s: spec.inspector.console has no items schema", path)
		}
		return console.Items.Schema.Pattern
	}
	t.Fatalf("%s: no version %s", path, infrav1.GroupVersion.Version)
	return ""
}
