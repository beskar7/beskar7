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

package rbac

import (
	"slices"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/yaml"
)

const (
	pciLabelConfigMapFlag = "--pci-label-configmap="
	pciLabelConfigMapName = "capb7-pci-device-names"
)

// TestHelmChartRendersPCILabelConfigMap checks the manager flag and rendered device name ConfigMap.
func TestHelmChartRendersPCILabelConfigMap(t *testing.T) {
	if !helmAvailable() {
		t.Skip("helm not found on PATH; skipping the PCI label ConfigMap check (CI installs helm for this job)")
	}
	root := repoRoot(t)
	cases := []struct {
		name       string
		namespace  string
		extraArgs  []string
		wantArg    string
		wantConfig map[string]string
	}{
		{
			name:      "defaults",
			namespace: "capb7-system",
			wantArg:   pciLabelConfigMapFlag + "capb7-system/" + pciLabelConfigMapName,
			wantConfig: map[string]string{
				"10de-2331": "nvidia-h100",
				"10de-1eb8": "nvidia-t4",
				"10de-20b5": "nvidia-a100",
			},
		},
		{
			name:      "custom namespace",
			namespace: "gpu-system",
			wantArg:   pciLabelConfigMapFlag + "gpu-system/" + pciLabelConfigMapName,
			wantConfig: map[string]string{
				"10de-2331": "nvidia-h100",
			},
		},
		{
			name:       "empty device names",
			namespace:  "capb7-system",
			extraArgs:  []string{"--set-json", "pciLabels.deviceNames={}"},
			wantArg:    pciLabelConfigMapFlag + "capb7-system/" + pciLabelConfigMapName,
			wantConfig: map[string]string{},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			extra := append([]string{"--namespace", tc.namespace}, tc.extraArgs...)
			rendered := renderHelmTemplate(t, root, extra...)
			args := managerArgs(t, rendered)
			if !slices.Contains(args, tc.wantArg) {
				t.Fatalf("manager args %v, want %q", args, tc.wantArg)
			}
			configMap := findConfigMapByName(t, rendered, pciLabelConfigMapName)
			if configMap.Namespace != tc.namespace {
				t.Fatalf("ConfigMap namespace = %q, want %q", configMap.Namespace, tc.namespace)
			}
			for key, want := range tc.wantConfig {
				if got := configMap.Data[key]; got != want {
					t.Errorf("ConfigMap data[%q] = %q, want %q", key, got, want)
				}
			}
			if len(tc.extraArgs) > 0 && len(configMap.Data) != 0 {
				t.Errorf("ConfigMap data = %v, want empty", configMap.Data)
			}
		})
	}
}

func findConfigMapByName(t *testing.T, raw []byte, name string) corev1.ConfigMap {
	t.Helper()
	for _, doc := range yamlDocSeparator.Split(string(raw), -1) {
		if !strings.Contains(doc, "kind: ConfigMap") {
			continue
		}
		var configMap corev1.ConfigMap
		if err := yaml.Unmarshal([]byte(doc), &configMap); err != nil {
			t.Fatalf("unmarshal rendered ConfigMap: %v", err)
		}
		if configMap.Name == name {
			return configMap
		}
	}
	t.Fatalf("rendered chart has no ConfigMap named %q", name)
	return corev1.ConfigMap{}
}
