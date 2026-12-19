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

// Package templates checks the clusterctl workload cluster templates under
// templates/ the way clusterctl reads them: with its own variable processor,
// against the variables docs/cluster-templates.md promises, and against an API
// server serving the CRDs they are written for.
package templates

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"testing"
	"text/template"

	corev1 "k8s.io/api/core/v1"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	utilyaml "k8s.io/apimachinery/pkg/util/yaml"
	"sigs.k8s.io/cluster-api/cmd/clusterctl/client/yamlprocessor"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/envtest"
	"sigs.k8s.io/yaml"
)

var repoRoot = filepath.Join("..", "..")

const sampleNamespace = "tmpl-test"

// templates maps each shipped template to a Kubernetes version in the form its
// distribution's kubelet reports (docs/cluster-templates.md, The Kubernetes version).
var templates = map[string]string{
	"cluster-template.yaml":                         "v1.34.3",
	"cluster-template-clusterclass.yaml":            "v1.34.3",
	"cluster-template-kairos-k0s.yaml":              "v1.34.8+k0s",
	"cluster-template-kairos-k3s.yaml":              "v1.34.3+k3s3",
	"cluster-template-kairos-k0s-clusterclass.yaml": "v1.34.8+k0s",
	"cluster-template-kairos-k3s-clusterclass.yaml": "v1.34.3+k3s3",
}

func sampleValues(kubernetesVersion string) map[string]string {
	return map[string]string{
		"CLUSTER_NAME":                "demo",
		"NAMESPACE":                   sampleNamespace,
		"KUBERNETES_VERSION":          kubernetesVersion,
		"CONTROL_PLANE_MACHINE_COUNT": "3",
		"WORKER_MACHINE_COUNT":        "2",
		"CONTROL_PLANE_ENDPOINT_HOST": "192.0.2.50",
		"CONTROL_PLANE_VIP_INTERFACE": "enp1s0",
		"INSPECTION_IMAGE_URL":        "http://192.0.2.1:8090",
		"TARGET_IMAGE_URL":            "http://192.0.2.1:8090/kairos.raw",
		"TARGET_IMAGE_DIGEST":         "sha256:" + strings.Repeat("0", 64),
		"KAIROS_SSH_PUBLIC_KEY":       "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIexample test",
		"SSH_PUBLIC_KEY":              "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIexample test",
	}
}

// family is the value of the Templates column of the docs/cluster-templates.md
// variables table, besides "all", that covers a template.
func family(name string) string {
	if strings.Contains(name, "kairos") {
		return "Kairos"
	}
	return "kubeadm"
}

// documentedVariable is one row of the docs/cluster-templates.md variables table.
type documentedVariable struct {
	def       string // "" when the variable is required
	templates string // "all", "Kairos" or "kubeadm"
}

func readTemplate(t *testing.T, name string) []byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(repoRoot, "templates", name))
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// classFile names the clusterclass-<name>.yaml a template's topology Cluster
// refers to, the file clusterctl adds to the template when the namespace has no
// class of that name; "" when the template uses no ClusterClass.
func classFile(t *testing.T, name string) string {
	t.Helper()
	reader := utilyaml.NewYAMLReader(bufio.NewReader(bytes.NewReader(readTemplate(t, name))))
	for {
		doc, err := reader.Read()
		if errors.Is(err, io.EOF) {
			return ""
		}
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		obj := &unstructured.Unstructured{}
		if err := yaml.Unmarshal(doc, &obj.Object); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if obj.GetKind() != "Cluster" {
			continue
		}
		class, found, err := unstructured.NestedString(obj.Object, "spec", "topology", "classRef", "name")
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if !found {
			return ""
		}
		return "clusterclass-" + class + ".yaml"
	}
}

// sources is what clusterctl reads to generate a cluster from a template: the
// template, and the ClusterClass it refers to.
func sources(t *testing.T, name string) []string {
	t.Helper()
	if class := classFile(t, name); class != "" {
		return []string{name, class}
	}
	return []string{name}
}

// documentedVariables parses the variables table of docs/cluster-templates.md.
func documentedVariables(t *testing.T) map[string]documentedVariable {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(repoRoot, "docs", "cluster-templates.md"))
	if err != nil {
		t.Fatal(err)
	}
	row := regexp.MustCompile("^\\| `([A-Z][A-Z0-9_]*)` \\| (required|`([^`]*)`) \\| (all|Kairos|kubeadm) \\|")
	vars := map[string]documentedVariable{}
	inSection := false
	for _, line := range strings.Split(string(raw), "\n") {
		if strings.HasPrefix(line, "## ") {
			inSection = line == "## Variables"
			continue
		}
		if !inSection {
			continue
		}
		if m := row.FindStringSubmatch(line); m != nil {
			if _, dup := vars[m[1]]; dup {
				t.Fatalf("variable %s is documented twice", m[1])
			}
			vars[m[1]] = documentedVariable{def: m[3], templates: m[4]}
		}
	}
	if len(vars) == 0 {
		t.Fatal("no variables table found under \"## Variables\" in docs/cluster-templates.md")
	}
	return vars
}

func TestTemplateVariablesAreDocumented(t *testing.T) {
	documented := documentedVariables(t)
	proc := yamlprocessor.NewSimpleProcessor()
	for name := range templates {
		found := map[string]*string{}
		for _, src := range sources(t, name) {
			vars, err := proc.GetVariableMap(readTemplate(t, src))
			if err != nil {
				t.Fatalf("%s: %v", src, err)
			}
			for v, def := range vars {
				found[v] = def
			}
		}
		covers := func(d documentedVariable) bool { return d.templates == "all" || d.templates == family(name) }
		for v, def := range found {
			want, ok := documented[v]
			if !ok || !covers(want) {
				t.Errorf("%s: variable %s is not in the docs/cluster-templates.md table for %s templates", name, v, family(name))
				continue
			}
			got := ""
			if def != nil {
				got = *def
			}
			if got != want.def {
				t.Errorf("%s: variable %s has default %q in the template but %q in the docs", name, v, got, want.def)
			}
		}
		for v, d := range documented {
			if _, ok := found[v]; !ok && covers(d) {
				t.Errorf("%s: documented variable %s (%s) is not used by the template", name, v, d.templates)
			}
		}
	}
}

func TestTemplatesDifferOnlyByDistribution(t *testing.T) {
	// Each k3s file is its k0s counterpart with the distribution swapped; a
	// change made to one file and not the other is a bug.
	for _, tc := range []struct {
		k0s, k3s string
		swap     *strings.Replacer
	}{{
		k0s: "cluster-template-kairos-k0s.yaml",
		k3s: "cluster-template-kairos-k3s.yaml",
		swap: strings.NewReplacer(
			"distribution: k0s", "distribution: k3s",
			"workerTokenSecretRef:", "k3sTokenSecretRef:",
			"Kairos with k0s (the kairos-k0s flavor)", "Kairos with k3s (the kairos-k3s flavor)",
		),
	}, {
		k0s:  "cluster-template-kairos-k0s-clusterclass.yaml",
		k3s:  "cluster-template-kairos-k3s-clusterclass.yaml",
		swap: strings.NewReplacer("k0s", "k3s"),
	}, {
		k0s:  "clusterclass-beskar7-kairos-k0s.yaml",
		k3s:  "clusterclass-beskar7-kairos-k3s.yaml",
		swap: strings.NewReplacer("k0s", "k3s", "workerTokenSecretRef", "k3sTokenSecretRef"),
	}} {
		if tc.swap.Replace(string(readTemplate(t, tc.k0s))) != string(readTemplate(t, tc.k3s)) {
			t.Errorf("%s differs from %s in more than the distribution, the token field and the names", tc.k3s, tc.k0s)
		}
	}
}

func TestEveryTemplateShips(t *testing.T) {
	entries, err := os.ReadDir(filepath.Join(repoRoot, "templates"))
	if err != nil {
		t.Fatal(err)
	}
	var files []string
	for _, e := range entries {
		files = append(files, e.Name())
	}

	makefile, err := os.ReadFile(filepath.Join(repoRoot, "Makefile"))
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`(?m)^CLUSTER_TEMPLATES = ((?:.*\\\n)*.*)$`).FindSubmatch(makefile)
	if m == nil {
		t.Fatal("no CLUSTER_TEMPLATES in the Makefile")
	}
	shipped := strings.Fields(strings.ReplaceAll(string(m[1]), "\\", ""))
	sort.Strings(shipped)
	if strings.Join(shipped, " ") != strings.Join(files, " ") {
		t.Errorf("Makefile CLUSTER_TEMPLATES %v is not the content of templates/ %v", shipped, files)
	}

	release, err := os.ReadFile(filepath.Join(repoRoot, ".github", "workflows", "release.yml"))
	if err != nil {
		t.Fatal(err)
	}
	// The release checks, checksums, uploads and attaches every asset, as it
	// does metadata.yaml.
	want := strings.Count(string(release), "metadata.yaml")
	referenced := map[string]bool{}
	for _, f := range files {
		if got := strings.Count(string(release), f); got != want {
			t.Errorf("release.yml names %s %d times, metadata.yaml %d times", f, got, want)
		}
		if strings.HasPrefix(f, "cluster-template") {
			if _, ok := templates[f]; !ok {
				t.Errorf("%s is not in this test's templates", f)
			}
			if class := classFile(t, f); class != "" {
				referenced[class] = true
			}
		}
	}
	for _, f := range files {
		if strings.HasPrefix(f, "clusterclass-") && !referenced[f] {
			t.Errorf("no template uses %s", f)
		}
	}
}

// Cluster API copies controlPlaneEndpoint into the Cluster only while the
// Cluster has none, so every class must refuse a new one.
func TestClassesRefuseANewEndpoint(t *testing.T) {
	classes, err := filepath.Glob(filepath.Join(repoRoot, "templates", "clusterclass-*.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if len(classes) == 0 {
		t.Fatal("no clusterclass-*.yaml in templates/")
	}
	for _, path := range classes {
		name := filepath.Base(path)
		reader := utilyaml.NewYAMLReader(bufio.NewReader(bytes.NewReader(readTemplate(t, name))))
		var class *unstructured.Unstructured
		for class == nil {
			doc, err := reader.Read()
			if errors.Is(err, io.EOF) {
				t.Fatalf("%s: no ClusterClass", name)
			}
			if err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			obj := &unstructured.Unstructured{}
			if err := yaml.Unmarshal(doc, &obj.Object); err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			if obj.GetKind() == "ClusterClass" {
				class = obj
			}
		}
		variables, _, _ := unstructured.NestedSlice(class.Object, "spec", "variables")
		var rules []interface{}
		found := false
		for _, v := range variables {
			variable := v.(map[string]interface{})
			if variable["name"] == "controlPlaneEndpoint" {
				found = true
				rules, _, _ = unstructured.NestedSlice(variable, "schema", "openAPIV3Schema", "x-kubernetes-validations")
			}
		}
		if !found {
			t.Errorf("%s: no controlPlaneEndpoint variable", name)
			continue
		}
		immutable := false
		for _, r := range rules {
			if rule, _ := r.(map[string]interface{}); rule["rule"] == "self == oldSelf" {
				immutable = true
			}
		}
		if !immutable {
			t.Errorf("%s: the controlPlaneEndpoint variable has no x-kubernetes-validations rule self == oldSelf", name)
		}
	}
}

// render returns the objects clusterctl generates from a template: its own and
// those of the ClusterClass it refers to.
func render(t *testing.T, name string, values map[string]string) []*unstructured.Unstructured {
	t.Helper()
	var objs []*unstructured.Unstructured
	for _, src := range sources(t, name) {
		objs = append(objs, renderFile(t, src, values)...)
	}
	return objs
}

func renderFile(t *testing.T, name string, values map[string]string) []*unstructured.Unstructured {
	t.Helper()
	out, err := yamlprocessor.NewSimpleProcessor().Process(readTemplate(t, name), func(v string) (string, error) {
		if val, ok := values[v]; ok {
			return val, nil
		}
		return "", errors.New("not set")
	})
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	if strings.Contains(string(out), "${") {
		t.Fatalf("%s: unresolved variable after rendering", name)
	}

	reader := utilyaml.NewYAMLReader(bufio.NewReader(bytes.NewReader(out)))
	var objs []*unstructured.Unstructured
	for {
		doc, err := reader.Read()
		if errors.Is(err, io.EOF) {
			return objs
		}
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		obj := &unstructured.Unstructured{}
		if err := yaml.UnmarshalStrict(doc, &obj.Object); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if len(obj.Object) == 0 {
			continue
		}
		if obj.GetKind() == "" || obj.GetName() == "" {
			t.Fatalf("%s: a document has no kind or name", name)
		}
		if obj.GetNamespace() != sampleNamespace {
			t.Errorf("%s: %s %s is in namespace %q, not ${NAMESPACE}", name, obj.GetKind(), obj.GetName(), obj.GetNamespace())
		}
		objs = append(objs, obj)
	}
}

func TestTemplatesRenderAndAreAcceptedByTheAPIServer(t *testing.T) {
	if os.Getenv("KUBEBUILDER_ASSETS") == "" {
		t.Skip("KUBEBUILDER_ASSETS is not set")
	}
	env := &envtest.Environment{
		CRDDirectoryPaths: []string{
			filepath.Join(repoRoot, "config", "crd", "bases"),
			filepath.Join(repoRoot, "config", "test-external-crds"),
		},
		ErrorIfCRDPathMissing: true,
	}
	cfg, err := env.Start()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = env.Stop() })
	c, err := client.New(cfg, client.Options{})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := c.Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: sampleNamespace}}); err != nil {
		t.Fatal(err)
	}

	names := make([]string, 0, len(templates))
	for name := range templates {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		for _, obj := range render(t, name, sampleValues(templates[name])) {
			gvk := obj.GroupVersionKind()
			what := name + ": " + gvk.Kind + " " + obj.GetName()
			if _, err := c.RESTMapper().RESTMapping(gvk.GroupKind(), gvk.Version); err != nil {
				if apimeta.IsNoMatchError(err) {
					// The Kairos kinds belong to CAPK, whose CRDs are not loaded here.
					t.Logf("%s: %s is not served by the test API server; not validated", what, gvk.GroupVersion())
					continue
				}
				t.Fatalf("%s: %v", what, err)
			}
			if err := c.Create(ctx, obj, client.DryRunAll, client.FieldValidation("Strict")); err != nil {
				t.Errorf("%s: rejected: %v", what, err)
			}
		}
	}
}

// TestKubeadmClassGeneratesTheDefaultTemplate checks that a Cluster from the
// ClusterClass beskar7 gets what cluster-template.yaml renders: the class's
// templates, patched the way Cluster API patches them, must equal the default
// template's objects. A change made to one and not the other is a bug.
func TestKubeadmClassGeneratesTheDefaultTemplate(t *testing.T) {
	values := sampleValues(templates["cluster-template.yaml"])
	// Neither the template defaults nor the class's placeholders, so that a
	// missing patch shows.
	values["CONTROL_PLANE_ENDPOINT_PORT"] = "7443"
	values["TARGET_IMAGE_DIGEST"] = "sha256:" + strings.Repeat("a", 64)
	plain := render(t, "cluster-template.yaml", values)
	fromClass := render(t, "cluster-template-clusterclass.yaml", values)

	cluster := find(t, plain, "Cluster", "demo")
	kcp := find(t, plain, "KubeadmControlPlane", "demo-control-plane")
	md := find(t, plain, "MachineDeployment", "demo-md-0")
	topologyCluster := find(t, fromClass, "Cluster", "demo")
	class := find(t, fromClass, "ClusterClass", "beskar7")
	targets := kubeadmClassTargets(t, fromClass, class)
	applyClassPatches(t, class, topologyVariables(t, topologyCluster), targets)

	for _, c := range []struct {
		what      string
		plain     *unstructured.Unstructured
		plainPath []string
		class     *unstructured.Unstructured
		classPath []string
	}{
		{"cluster network", cluster, []string{"spec", "clusterNetwork"}, topologyCluster, []string{"spec", "clusterNetwork"}},
		{"Beskar7Cluster", find(t, plain, "Beskar7Cluster", "demo"), []string{"spec"}, targets[0].obj, []string{"spec", "template", "spec"}},
		{"control-plane kubeadm config", kcp, []string{"spec", "kubeadmConfigSpec"}, targets[1].obj, []string{"spec", "template", "spec", "kubeadmConfigSpec"}},
		{"control-plane Beskar7MachineTemplate", find(t, plain, "Beskar7MachineTemplate", str(t, kcp, "spec", "machineTemplate", "spec", "infrastructureRef", "name")), []string{"spec", "template", "spec"}, targets[2].obj, []string{"spec", "template", "spec"}},
		{"worker KubeadmConfigTemplate", find(t, plain, "KubeadmConfigTemplate", str(t, md, "spec", "template", "spec", "bootstrap", "configRef", "name")), []string{"spec", "template", "spec"}, targets[3].obj, []string{"spec", "template", "spec"}},
		{"worker Beskar7MachineTemplate", find(t, plain, "Beskar7MachineTemplate", str(t, md, "spec", "template", "spec", "infrastructureRef", "name")), []string{"spec", "template", "spec"}, targets[4].obj, []string{"spec", "template", "spec"}},
	} {
		want, _, _ := unstructured.NestedFieldNoCopy(c.plain.Object, c.plainPath...)
		got, _, _ := unstructured.NestedFieldNoCopy(c.class.Object, c.classPath...)
		if want == nil || !reflect.DeepEqual(got, want) {
			wantYAML, _ := yaml.Marshal(want)
			gotYAML, _ := yaml.Marshal(got)
			t.Errorf("%s: the ClusterClass generates\n%s\ncluster-template.yaml renders\n%s", c.what, gotYAML, wantYAML)
		}
	}
}

// The poolRef and host selector patches are off while their variables are
// unset (enabledIf), so the test above never applies them. Set, each must
// change its own fields of its own templates and nothing else: on its own,
// since with all three set a selector that leaks onto the workers is
// overwritten by the worker selector patch, and all together.
func TestKubeadmClassPatchesTheOptionalVariablesOntoTheirTemplates(t *testing.T) {
	values := sampleValues(templates["cluster-template.yaml"])
	values["TARGET_IMAGE_DIGEST"] = "sha256:" + strings.Repeat("a", 64)
	fromClass := render(t, "cluster-template-clusterclass.yaml", values)
	class := find(t, fromClass, "ClusterClass", "beskar7")
	vars := topologyVariables(t, find(t, fromClass, "Cluster", "demo"))

	controlPlaneSelector := map[string]interface{}{"matchLabels": map[string]interface{}{"node-role": "control-plane", "rack": "a"}}
	workerSelector := map[string]interface{}{"matchExpressions": []interface{}{
		map[string]interface{}{"key": "rack", "operator": "In", "values": []interface{}{"b", "c"}},
	}}
	optional := map[string]interface{}{
		"poolRef":                  "rack-pool",
		"controlPlaneHostSelector": controlPlaneSelector,
		"workerHostSelector":       workerSelector,
	}
	for name := range optional {
		if _, set := vars[name]; set {
			t.Fatalf("the clusterclass flavor sets %s, so this test no longer compares against the class without it", name)
		}
	}
	// What each variable sets on a Beskar7MachineTemplate of the given role.
	sets := func(name, role string) (string, interface{}, bool) {
		switch name {
		case "poolRef":
			return "poolRef", optional[name], true
		case "controlPlaneHostSelector":
			return "hostSelector", controlPlaneSelector, role == "controlPlane"
		default:
			return "hostSelector", workerSelector, role != "controlPlane"
		}
	}

	for _, set := range [][]string{
		{"poolRef"},
		{"controlPlaneHostSelector"},
		{"workerHostSelector"},
		{"poolRef", "controlPlaneHostSelector", "workerHostSelector"},
	} {
		t.Run(strings.Join(set, "+"), func(t *testing.T) {
			want := kubeadmClassTargets(t, fromClass, class)
			applyClassPatches(t, class, vars, want)
			withOptional := map[string]interface{}{}
			for name, value := range vars {
				withOptional[name] = value
			}
			for _, name := range set {
				withOptional[name] = optional[name]
				for _, w := range want {
					if w.obj.GetKind() != "Beskar7MachineTemplate" {
						continue
					}
					if field, value, ok := sets(name, w.role); ok {
						if err := unstructured.SetNestedField(w.obj.Object, value, "spec", "template", "spec", field); err != nil {
							t.Fatal(err)
						}
					}
				}
			}
			got := kubeadmClassTargets(t, fromClass, class)
			applyClassPatches(t, class, withOptional, got)

			for i := range want {
				if !reflect.DeepEqual(got[i].obj.Object, want[i].obj.Object) {
					wantYAML, _ := yaml.Marshal(want[i].obj.Object)
					gotYAML, _ := yaml.Marshal(got[i].obj.Object)
					t.Errorf("%s %s (%s): the class generates\n%s\nwant\n%s",
						got[i].obj.GetKind(), got[i].obj.GetName(), got[i].role, gotYAML, wantYAML)
				}
			}
		})
	}
}

// kubeadmClassTargets returns copies of the templates of the ClusterClass
// beskar7, each with the role its selectors match on: the Beskar7ClusterTemplate,
// the KubeadmControlPlaneTemplate, the control plane's Beskar7MachineTemplate,
// then the worker KubeadmConfigTemplate and Beskar7MachineTemplate.
func kubeadmClassTargets(t *testing.T, fromClass []*unstructured.Unstructured, class *unstructured.Unstructured) []classTarget {
	t.Helper()
	workers, _, _ := unstructured.NestedSlice(class.Object, "spec", "workers", "machineDeployments")
	if len(workers) != 1 {
		t.Fatalf("ClusterClass beskar7 has %d MachineDeployment classes, want 1", len(workers))
	}
	worker := &unstructured.Unstructured{Object: workers[0].(map[string]interface{})}
	if got := str(t, worker, "class"); got != "default-worker" {
		t.Fatalf("ClusterClass beskar7 has the MachineDeployment class %q, want default-worker", got)
	}
	targets := []classTarget{
		{find(t, fromClass, "Beskar7ClusterTemplate", str(t, class, "spec", "infrastructure", "templateRef", "name")), "infrastructureCluster"},
		{find(t, fromClass, "KubeadmControlPlaneTemplate", str(t, class, "spec", "controlPlane", "templateRef", "name")), "controlPlane"},
		{find(t, fromClass, "Beskar7MachineTemplate", str(t, class, "spec", "controlPlane", "machineInfrastructure", "templateRef", "name")), "controlPlane"},
		{find(t, fromClass, "KubeadmConfigTemplate", str(t, worker, "bootstrap", "templateRef", "name")), "default-worker"},
		{find(t, fromClass, "Beskar7MachineTemplate", str(t, worker, "infrastructure", "templateRef", "name")), "default-worker"},
	}
	for i := range targets {
		targets[i].obj = targets[i].obj.DeepCopy()
	}
	return targets
}

// classTarget is a template of a ClusterClass and what its patch selectors
// match it by: "infrastructureCluster", "controlPlane" (the control plane's
// template and its machine infrastructure template) or the name of the
// MachineDeployment class it belongs to.
type classTarget struct {
	obj  *unstructured.Unstructured
	role string
}

func find(t *testing.T, objs []*unstructured.Unstructured, kind, name string) *unstructured.Unstructured {
	t.Helper()
	for _, obj := range objs {
		if obj.GetKind() == kind && obj.GetName() == name {
			return obj
		}
	}
	t.Fatalf("no %s %s", kind, name)
	return nil
}

func str(t *testing.T, obj *unstructured.Unstructured, path ...string) string {
	t.Helper()
	v, found, err := unstructured.NestedString(obj.Object, path...)
	if err != nil || !found {
		t.Fatalf("%s %s: no string at %s", obj.GetKind(), obj.GetName(), strings.Join(path, "."))
	}
	return v
}

func topologyVariables(t *testing.T, cluster *unstructured.Unstructured) map[string]interface{} {
	t.Helper()
	list, _, err := unstructured.NestedSlice(cluster.Object, "spec", "topology", "variables")
	if err != nil {
		t.Fatal(err)
	}
	vars := map[string]interface{}{}
	for _, item := range list {
		v := item.(map[string]interface{})
		vars[v["name"].(string)] = v["value"]
	}
	return vars
}

// applyClassPatches applies a ClusterClass's patches to its templates the way
// Cluster API's topology controller does, for the subset of the patch API the
// shipped classes use: add and replace on object fields, a value from a
// variable or from a template. Templates get Cluster API's variables but not
// its sprig functions; a patch the subset cannot apply fails the test.
func applyClassPatches(t *testing.T, class *unstructured.Unstructured, vars map[string]interface{}, targets []classTarget) {
	t.Helper()
	execute := func(what, tpl string) string {
		parsed, err := template.New(what).Option("missingkey=zero").Parse(tpl)
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		var out bytes.Buffer
		if err := parsed.Execute(&out, vars); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		return out.String()
	}
	patches, _, _ := unstructured.NestedSlice(class.Object, "spec", "patches")
	for _, p := range patches {
		patch := p.(map[string]interface{})
		name := patch["name"].(string)
		if enabledIf, ok := patch["enabledIf"].(string); ok && execute(name+" enabledIf", enabledIf) != "true" {
			continue
		}
		definitions, _ := patch["definitions"].([]interface{})
		for _, d := range definitions {
			definition := d.(map[string]interface{})
			selector := definition["selector"].(map[string]interface{})
			match := selector["matchResources"].(map[string]interface{})
			for _, target := range targets {
				gv, kind := target.obj.GetAPIVersion(), target.obj.GetKind()
				if selector["apiVersion"] != gv || selector["kind"] != kind || !selects(match, target.role) {
					continue
				}
				for _, j := range definition["jsonPatches"].([]interface{}) {
					jsonPatch := j.(map[string]interface{})
					pointer, _ := jsonPatch["path"].(string)
					what := name + " " + pointer
					var value interface{}
					switch from, _ := jsonPatch["valueFrom"].(map[string]interface{}); {
					case from["variable"] != nil:
						v, found, err := unstructured.NestedFieldNoCopy(vars, strings.Split(fmt.Sprint(from["variable"]), ".")...)
						if err != nil || !found {
							t.Fatalf("%s: variable %v is not set", what, from["variable"])
						}
						value = v
					case from["template"] != nil:
						if err := yaml.Unmarshal([]byte(execute(what, fmt.Sprint(from["template"]))), &value); err != nil {
							t.Fatalf("%s: %v", what, err)
						}
					default:
						t.Fatalf("%s: only valueFrom.variable and valueFrom.template are applied here", what)
					}
					path := strings.Split(strings.TrimPrefix(pointer, "/"), "/")
					_, exists, _ := unstructured.NestedFieldNoCopy(target.obj.Object, path...)
					_, parentExists, _ := unstructured.NestedFieldNoCopy(target.obj.Object, path[:len(path)-1]...)
					switch op := jsonPatch["op"]; {
					case op == "replace" && !exists, op == "add" && !parentExists:
						t.Fatalf("%s: %s on %s %s: the path does not exist", what, op, kind, target.obj.GetName())
					case op != "replace" && op != "add":
						t.Fatalf("%s: only add and replace are applied here", what)
					}
					if err := unstructured.SetNestedField(target.obj.Object, value, path...); err != nil {
						t.Fatalf("%s: %v", what, err)
					}
				}
			}
		}
	}
}

func selects(match map[string]interface{}, role string) bool {
	switch role {
	case "infrastructureCluster", "controlPlane":
		return match[role] == true
	}
	md, _ := match["machineDeploymentClass"].(map[string]interface{})
	names, _ := md["names"].([]interface{})
	for _, n := range names {
		if n == role {
			return true
		}
	}
	return false
}
