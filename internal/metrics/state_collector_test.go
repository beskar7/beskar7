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

package metrics

import (
	"context"
	"errors"
	"sort"
	"strings"
	"testing"

	"github.com/go-logr/logr"
	"github.com/prometheus/client_golang/prometheus"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	infrav1 "github.com/beskar7/beskar7/api/v1beta2"
)

func stateClient(t *testing.T, funcs interceptor.Funcs, objs ...client.Object) client.Client {
	t.Helper()
	scheme := runtime.NewScheme()
	if err := infrav1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	return fake.NewClientBuilder().WithScheme(scheme).WithObjects(objs...).WithInterceptorFuncs(funcs).Build()
}

// scrape gathers a StateCollector over c as Prometheus would, keyed like
// "name{label=value,...}" without the beskar7_controller_ prefix.
func scrape(t *testing.T, c client.Reader) map[string]float64 {
	t.Helper()
	reg := prometheus.NewPedanticRegistry()
	reg.MustRegister(&StateCollector{Reader: c, Log: logr.Discard()})
	families, err := reg.Gather()
	if err != nil {
		t.Fatalf("Gather: %v", err)
	}
	got := map[string]float64{}
	for _, f := range families {
		for _, m := range f.GetMetric() {
			labels := make([]string, 0, len(m.GetLabel()))
			for _, l := range m.GetLabel() {
				labels = append(labels, l.GetName()+"="+l.GetValue())
			}
			sort.Strings(labels)
			name := strings.TrimPrefix(f.GetName(), "beskar7_controller_")
			got[name+"{"+strings.Join(labels, ",")+"}"] = m.GetGauge().GetValue()
		}
	}
	return got
}

func expectSeries(t *testing.T, got, want map[string]float64) {
	t.Helper()
	for series, value := range want {
		if v, ok := got[series]; !ok || v != value {
			t.Errorf("%s: want %v, got %v (exported: %v)", series, value, v, ok)
		}
	}
}

func testHost(namespace, name, state string) *infrav1.PhysicalHost {
	return &infrav1.PhysicalHost{
		ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: name},
		Status:     infrav1.PhysicalHostStatus{State: state},
	}
}

func testMachine(namespace, name, phase string) *infrav1.Beskar7Machine {
	m := &infrav1.Beskar7Machine{ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: name}}
	if phase != "" {
		m.Status.Phase = &phase
	}
	return m
}

func testCluster(namespace, name string, ready bool, zones ...string) *infrav1.Beskar7Cluster {
	c := &infrav1.Beskar7Cluster{ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: name}}
	c.Status.Ready = ready
	for _, z := range zones {
		c.Status.FailureDomains = append(c.Status.FailureDomains, clusterv1.FailureDomain{Name: z})
	}
	return c
}

func TestStateCollectorCountsHosts(t *testing.T) {
	got := scrape(t, stateClient(t, interceptor.Funcs{},
		testHost("a", "h1", infrav1.StateAvailable),
		testHost("a", "h2", infrav1.StateReady),
		testHost("a", "h3", infrav1.StateReady),
		testHost("a", "h4", infrav1.StateNone),
		testHost("b", "h1", infrav1.StateError),
	))
	expectSeries(t, got, map[string]float64{
		"physicalhost_states_total{namespace=a,state=Available}": 1,
		"physicalhost_states_total{namespace=a,state=Ready}":     2,
		"physicalhost_states_total{namespace=a,state=}":          1,
		"physicalhost_states_total{namespace=a,state=Error}":     0,
		"physicalhost_states_total{namespace=b,state=Error}":     1,
		"physicalhost_states_total{namespace=b,state=Available}": 0,
		"physicalhost_availability{namespace=a}":                 0.25,
		"physicalhost_availability{namespace=b}":                 0,
	})
}

// Every phase the controller sets must be exported: a phase missing from the
// canonical list is counted, then dropped (machines deploying were invisible).
func TestStateCollectorExportsEveryMachinePhase(t *testing.T) {
	phases := []string{
		"", infrav1.PhasePending, infrav1.PhaseInspecting, infrav1.PhaseProvisioning,
		infrav1.PhaseProvisioned, infrav1.PhaseFailed,
	}
	objs := make([]client.Object, 0, len(phases))
	want := map[string]float64{}
	for _, phase := range phases {
		objs = append(objs, testMachine("a", "m-"+strings.ToLower(phase)+"x", phase))
		want["beskar7machine_states_total{namespace=a,phase="+phase+"}"] = 1
	}
	expectSeries(t, scrape(t, stateClient(t, interceptor.Funcs{}, objs...)), want)
}

func TestStateCollectorDescribesClusters(t *testing.T) {
	got := scrape(t, stateClient(t, interceptor.Funcs{},
		testCluster("a", "one", true, "z1", "z2"),
		testCluster("a", "two", false),
	))
	expectSeries(t, got, map[string]float64{
		"beskar7cluster_states_total{namespace=a,ready=true}":           1,
		"beskar7cluster_states_total{namespace=a,ready=false}":          1,
		"beskar7cluster_failure_domains_total{cluster=one,namespace=a}": 2,
		"beskar7cluster_failure_domains_total{cluster=two,namespace=a}": 0,
	})
}

func TestStateCollectorForgetsDeletedObjects(t *testing.T) {
	host, machine, cluster := testHost("a", "h", infrav1.StateReady), testMachine("a", "m", infrav1.PhaseFailed), testCluster("a", "c", true, "z1")
	c := stateClient(t, interceptor.Funcs{}, host, machine, cluster)
	if len(scrape(t, c)) == 0 {
		t.Fatal("nothing exported before the delete")
	}
	for _, obj := range []client.Object{host, machine, cluster} {
		if err := c.Delete(context.Background(), obj); err != nil {
			t.Fatal(err)
		}
	}
	if got := scrape(t, c); len(got) != 0 {
		t.Errorf("series left behind by deleted objects: %v", got)
	}
}

func TestStateCollectorListErrorKeepsTheOtherMetrics(t *testing.T) {
	got := scrape(t, stateClient(t, interceptor.Funcs{
		List: func(ctx context.Context, c client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
			if _, isHosts := list.(*infrav1.PhysicalHostList); isHosts {
				return errors.New("cache not started")
			}
			return c.List(ctx, list, opts...)
		},
	}, testHost("a", "h", infrav1.StateReady), testMachine("a", "m", infrav1.PhaseFailed)))

	expectSeries(t, got, map[string]float64{"beskar7machine_states_total{namespace=a,phase=Failed}": 1})
	for series := range got {
		if strings.HasPrefix(series, "physicalhost_") {
			t.Errorf("%s exported although the hosts could not be listed", series)
		}
	}
}
