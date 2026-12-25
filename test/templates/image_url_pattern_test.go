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

package templates

import (
	"os"
	"path/filepath"
	"testing"

	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/yaml"
)

const (
	machineCRDFile = "infrastructure.cluster.x-k8s.io_beskar7machines.yaml"
	classFileGlob  = "clusterclass-*.yaml"
	imageVariable  = "image"
	imageURLField  = "url"
)

// TestClassesTakeTheTargetImageURLsTheCRDTakes keeps every ClusterClass image.url pattern equal to the CRD's.
func TestClassesTakeTheTargetImageURLsTheCRDTakes(t *testing.T) {
	want := targetImageURLPattern(t)
	files, err := filepath.Glob(filepath.Join(repoRoot, "templates", classFileGlob))
	if err != nil {
		t.Fatal(err)
	}
	if len(files) == 0 {
		t.Fatalf("no %s under templates/", classFileGlob)
	}

	for _, file := range files {
		t.Run(filepath.Base(file), func(t *testing.T) {
			class := &clusterv1.ClusterClass{}
			readYAML(t, file, class)
			if got := imageURLPattern(t, class); got != want {
				t.Errorf("image.url pattern differs from the CRD's targetImageURL\n got: %s\nwant: %s", got, want)
			}
		})
	}
}

func readYAML(t *testing.T, path string, into any) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Clean(path))
	if err != nil {
		t.Fatal(err)
	}
	if err := yaml.Unmarshal(raw, into); err != nil {
		t.Fatalf("%s: %v", path, err)
	}
}

// targetImageURLPattern is the pattern the Beskar7Machine CRD sets on spec.targetImageURL.
func targetImageURLPattern(t *testing.T) string {
	t.Helper()
	crd := &apiextensionsv1.CustomResourceDefinition{}
	readYAML(t, filepath.Join(repoRoot, "config", "crd", "bases", machineCRDFile), crd)
	for _, version := range crd.Spec.Versions {
		if !version.Storage || version.Schema == nil {
			continue
		}
		spec := version.Schema.OpenAPIV3Schema.Properties["spec"]
		if pattern := spec.Properties["targetImageURL"].Pattern; pattern != "" {
			return pattern
		}
	}
	t.Fatalf("%s: no targetImageURL pattern in the storage version", machineCRDFile)
	return ""
}

func imageURLPattern(t *testing.T, class *clusterv1.ClusterClass) string {
	t.Helper()
	for _, variable := range class.Spec.Variables {
		if variable.Name == imageVariable {
			return variable.Schema.OpenAPIV3Schema.Properties[imageURLField].Pattern
		}
	}
	t.Fatalf("no %s variable", imageVariable)
	return ""
}
