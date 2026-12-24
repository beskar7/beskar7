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
	"bytes"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"sigs.k8s.io/yaml"
)

const metricsPortName = "https-metrics"

// serviceMonitor holds the fields the chart sets, so the test needs no
// Prometheus Operator dependency.
type serviceMonitor struct {
	metav1.ObjectMeta `json:"metadata"`
	Spec              struct {
		NamespaceSelector struct {
			MatchNames []string `json:"matchNames"`
		} `json:"namespaceSelector"`
		Selector  metav1.LabelSelector `json:"selector"`
		Endpoints []struct {
			Port            string `json:"port"`
			Scheme          string `json:"scheme"`
			HonorLabels     bool   `json:"honorLabels"`
			BearerTokenFile string `json:"bearerTokenFile"`
		} `json:"endpoints"`
	} `json:"spec"`
}

type monitoringObjects struct {
	services   []corev1.Service
	monitors   []serviceMonitor
	deployment appsv1.Deployment
}

func renderMonitoring(t *testing.T, extraArgs ...string) monitoringObjects {
	t.Helper()
	if !helmAvailable() {
		t.Skip("helm not found on PATH; skipping the chart monitoring check (CI installs helm for this job)")
	}
	var out monitoringObjects
	for _, doc := range bytes.Split(renderHelmTemplate(t, repoRoot(t), extraArgs...), []byte("\n---")) {
		var kind metav1.TypeMeta
		if err := yaml.Unmarshal(doc, &kind); err != nil {
			t.Fatalf("parse rendered document: %v", err)
		}
		var err error
		switch kind.Kind {
		case "Service":
			var svc corev1.Service
			err = yaml.Unmarshal(doc, &svc)
			out.services = append(out.services, svc)
		case "ServiceMonitor":
			var sm serviceMonitor
			err = yaml.Unmarshal(doc, &sm)
			out.monitors = append(out.monitors, sm)
		case "Deployment":
			err = yaml.Unmarshal(doc, &out.deployment)
		}
		if err != nil {
			t.Fatalf("parse rendered %s: %v", kind.Kind, err)
		}
	}
	return out
}

func (o monitoringObjects) metricsServices() []corev1.Service {
	var out []corev1.Service
	for _, svc := range o.services {
		for _, p := range svc.Spec.Ports {
			if p.Name == metricsPortName {
				out = append(out, svc)
			}
		}
	}
	return out
}

var withServiceMonitor = []string{
	"--api-versions", "monitoring.coreos.com/v1",
	"--set", "monitoring.serviceMonitor.enabled=true",
}

// TestHelmChartMetricsServiceReachesTheManager follows the Service to the
// manager pod's metrics port, by labels and by port name.
func TestHelmChartMetricsServiceReachesTheManager(t *testing.T) {
	objs := renderMonitoring(t)
	svcs := objs.metricsServices()
	if len(svcs) != 1 {
		t.Fatalf("chart renders %d Services with a %s port, want 1", len(svcs), metricsPortName)
	}
	svc, pod := svcs[0], objs.deployment.Spec.Template
	if !labels.SelectorFromSet(svc.Spec.Selector).Matches(labels.Set(pod.Labels)) {
		t.Errorf("Service selector %v does not match the manager pod labels %v", svc.Spec.Selector, pod.Labels)
	}
	target := svc.Spec.Ports[0].TargetPort.String()
	found := false
	for _, p := range pod.Spec.Containers[0].Ports {
		found = found || (p.Name == target && p.ContainerPort == 8443)
	}
	if !found {
		t.Errorf("target port %q is not the manager's 8443 port", target)
	}
	if len(objs.monitors) != 0 {
		t.Errorf("default values render %d ServiceMonitors, want 0", len(objs.monitors))
	}
}

// TestHelmChartServiceMonitorSelectsOnlyTheMetricsService also covers a
// ServiceMonitor in another namespace, which must still look in the release's.
func TestHelmChartServiceMonitorSelectsOnlyTheMetricsService(t *testing.T) {
	args := append([]string{
		"--set", "monitoring.serviceMonitor.namespace=observability",
		"--set", "monitoring.serviceMonitor.labels.release=prometheus",
	}, withServiceMonitor...)
	objs := renderMonitoring(t, args...)
	if len(objs.monitors) != 1 {
		t.Fatalf("chart renders %d ServiceMonitors, want 1", len(objs.monitors))
	}
	sm := objs.monitors[0]
	if sm.Namespace != "observability" || sm.Labels["release"] != "prometheus" {
		t.Errorf("ServiceMonitor namespace %q and labels %v ignore the chart values", sm.Namespace, sm.Labels)
	}
	selector, err := metav1.LabelSelectorAsSelector(&sm.Spec.Selector)
	if err != nil {
		t.Fatalf("ServiceMonitor selector: %v", err)
	}
	var selected []string
	for _, svc := range objs.services {
		if selector.Matches(labels.Set(svc.Labels)) {
			selected = append(selected, svc.Name)
			if ns := sm.Spec.NamespaceSelector.MatchNames; len(ns) != 1 || ns[0] != svc.Namespace {
				t.Errorf("ServiceMonitor looks in namespaces %v, the Service is in %q", ns, svc.Namespace)
			}
		}
	}
	if want := objs.metricsServices()[0].Name; len(selected) != 1 || selected[0] != want {
		t.Errorf("ServiceMonitor selects Services %v, want only %s", selected, want)
	}
	if len(sm.Spec.Endpoints) != 1 {
		t.Fatalf("ServiceMonitor has %d endpoints, want 1", len(sm.Spec.Endpoints))
	}
	ep := sm.Spec.Endpoints[0]
	if ep.Port != metricsPortName || ep.Scheme != "https" || ep.BearerTokenFile == "" {
		t.Errorf("endpoint %+v does not scrape %s over HTTPS with a token", ep, metricsPortName)
	}
	if !ep.HonorLabels {
		t.Error("honorLabels is off, so Prometheus renames the metrics' namespace label to exported_namespace")
	}
}

func TestHelmChartMonitoringSwitches(t *testing.T) {
	cases := []struct {
		name                   string
		args                   []string
		wantServices, wantMons int
	}{
		{"no Prometheus Operator CRDs", []string{"--set", "monitoring.serviceMonitor.enabled=true"}, 1, 0},
		{"monitoring off", append([]string{"--set", "monitoring.enabled=false"}, withServiceMonitor...), 0, 0},
		{"values without monitoring", []string{"--set", "monitoring=null"}, 0, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			objs := renderMonitoring(t, tc.args...)
			if got := len(objs.metricsServices()); got != tc.wantServices {
				t.Errorf("%d metrics Services, want %d", got, tc.wantServices)
			}
			if got := len(objs.monitors); got != tc.wantMons {
				t.Errorf("%d ServiceMonitors, want %d", got, tc.wantMons)
			}
		})
	}
}
