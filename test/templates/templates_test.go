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
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"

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
func render(t *testing.T, name, kubernetesVersion string) []*unstructured.Unstructured {
	t.Helper()
	var objs []*unstructured.Unstructured
	for _, src := range sources(t, name) {
		objs = append(objs, renderFile(t, src, kubernetesVersion)...)
	}
	return objs
}

func renderFile(t *testing.T, name, kubernetesVersion string) []*unstructured.Unstructured {
	t.Helper()
	values := sampleValues(kubernetesVersion)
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
		for _, obj := range render(t, name, templates[name]) {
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
