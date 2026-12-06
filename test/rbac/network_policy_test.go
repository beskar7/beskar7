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
	"os"
	"path/filepath"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	networkingv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"sigs.k8s.io/yaml"
)

const (
	kindDeployment    = "Deployment"
	kindNetworkPolicy = "NetworkPolicy"

	// managerNamespace is where config/default and the docs install the manager.
	managerNamespace = "capb7-system"

	// networkPolicyComponentDir is the opt-in kustomize component under config/.
	networkPolicyComponentDir = "network-policy"
	// helmNetworkPolicyEnabled turns the chart's NetworkPolicy on.
	helmNetworkPolicyEnabled = "networkPolicy.enabled=true"
	// productionExamplePath holds the narrowed policy users apply instead of the built-in one.
	productionExamplePath = "examples/security/production.yaml"
)

// managerDeployment returns the manager Deployment in built.
func managerDeployment(t *testing.T, built []byte) appsv1.Deployment {
	t.Helper()
	for _, doc := range splitYAMLDocs(built) {
		var d appsv1.Deployment
		if err := yaml.Unmarshal(doc, &d); err != nil || d.Kind != kindDeployment || d.Name != managerDeploymentName {
			continue
		}
		return d
	}
	t.Fatalf("no Deployment %s", managerDeploymentName)
	return appsv1.Deployment{}
}

// networkPolicies returns every NetworkPolicy in raw.
func networkPolicies(t *testing.T, raw []byte) []networkingv1.NetworkPolicy {
	t.Helper()
	var out []networkingv1.NetworkPolicy
	for _, doc := range splitYAMLDocs(raw) {
		var np networkingv1.NetworkPolicy
		if err := yaml.Unmarshal(doc, &np); err != nil || np.Kind != kindNetworkPolicy {
			continue
		}
		out = append(out, np)
	}
	return out
}

// buildWithComponent builds config/default plus one component from config/.
func buildWithComponent(t *testing.T, root, component string) []byte {
	t.Helper()
	dir := t.TempDir()
	rel := func(target string) string {
		r, err := filepath.Rel(dir, target)
		if err != nil {
			t.Fatalf("relative path to %s: %v", target, err)
		}
		return r
	}
	overlay := "resources:\n- " + rel(filepath.Join(root, "config", "default")) + "\n" +
		"components:\n- " + rel(filepath.Join(root, "config", component)) + "\n"
	if err := os.WriteFile(filepath.Join(dir, "kustomization.yaml"), []byte(overlay), 0o600); err != nil {
		t.Fatalf("write overlay: %v", err)
	}
	return kustomizeBuild(t, dir)
}

// assertSelectsManager fails unless np sits in the manager's namespace and selects its pod, and nothing broader.
func assertSelectsManager(t *testing.T, label string, np networkingv1.NetworkPolicy, d appsv1.Deployment) {
	t.Helper()
	if np.Namespace != d.Namespace {
		t.Errorf("%s: NetworkPolicy %s is in namespace %q, the manager in %q", label, np.Name, np.Namespace, d.Namespace)
	}
	ps := np.Spec.PodSelector
	if len(ps.MatchLabels) == 0 && len(ps.MatchExpressions) == 0 {
		t.Errorf("%s: NetworkPolicy %s has an empty podSelector, which selects every pod", label, np.Name)
		return
	}
	sel, err := metav1.LabelSelectorAsSelector(&ps)
	if err != nil {
		t.Fatalf("%s: NetworkPolicy %s podSelector: %v", label, np.Name, err)
	}
	podLabels := labels.Set(d.Spec.Template.Labels)
	if !sel.Matches(podLabels) {
		t.Errorf("%s: NetworkPolicy %s podSelector %q does not match the manager pod labels %v",
			label, np.Name, sel.String(), podLabels)
	}
}

// assertOnePolicySelectsManager fails unless raw has exactly one NetworkPolicy and it selects the manager.
func assertOnePolicySelectsManager(t *testing.T, label string, raw []byte, d appsv1.Deployment) {
	t.Helper()
	nps := networkPolicies(t, raw)
	if len(nps) != 1 {
		t.Fatalf("%s: want 1 NetworkPolicy, got %d", label, len(nps))
	}
	assertSelectsManager(t, label, nps[0], d)
}

// TestNetworkPolicyComponentSelectsManager pins that config/default ships no
// NetworkPolicy and that config/network-policy selects the manager pod.
func TestNetworkPolicyComponentSelectsManager(t *testing.T) {
	requireKustomize(t)
	root := repoRoot(t)

	plain := kustomizeBuild(t, filepath.Join(root, "config", "default"))
	if nps := networkPolicies(t, plain); len(nps) != 0 {
		t.Errorf("config/default ships %d NetworkPolicies; the policy must be opt-in", len(nps))
	}

	built := buildWithComponent(t, root, networkPolicyComponentDir)
	assertOnePolicySelectsManager(t, "config/default + config/network-policy", built, managerDeployment(t, built))
}

// TestHelmNetworkPolicySelectsManager pins that the chart's policy is off by
// default and, when on, selects the manager pod.
func TestHelmNetworkPolicySelectsManager(t *testing.T) {
	if !helmAvailable() {
		t.Skip("helm not found on PATH; skipping chart NetworkPolicy check (CI installs helm for this job)")
	}
	root := repoRoot(t)

	plain := renderHelmTemplate(t, root, "--namespace", managerNamespace)
	if nps := networkPolicies(t, plain); len(nps) != 0 {
		t.Errorf("chart renders %d NetworkPolicies by default; the policy must be opt-in", len(nps))
	}

	rendered := renderHelmTemplate(t, root, "--namespace", managerNamespace, "--set", helmNetworkPolicyEnabled)
	assertOnePolicySelectsManager(t, "chart with "+helmNetworkPolicyEnabled, rendered, managerDeployment(t, rendered))
}

// TestProductionExampleNetworkPolicySelectsManager pins that the narrowed
// policy in the production example selects the manager of both installs.
func TestProductionExampleNetworkPolicySelectsManager(t *testing.T) {
	requireKustomize(t)
	root := repoRoot(t)
	example := mustReadFile(t, filepath.Join(root, productionExamplePath))

	built := kustomizeBuild(t, filepath.Join(root, "config", "default"))
	assertOnePolicySelectsManager(t, productionExamplePath+" vs config/default", example, managerDeployment(t, built))

	if !helmAvailable() {
		t.Skip("helm not found on PATH; skipping the chart half (CI installs helm for this job)")
	}
	rendered := renderHelmTemplate(t, root, "--namespace", managerNamespace)
	assertOnePolicySelectsManager(t, productionExamplePath+" vs chart", example, managerDeployment(t, rendered))
}
