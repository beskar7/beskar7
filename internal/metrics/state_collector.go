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
	"fmt"
	"strconv"
	"time"

	"github.com/go-logr/logr"
	"github.com/prometheus/client_golang/prometheus"
	"sigs.k8s.io/controller-runtime/pkg/client"

	infrav1 "github.com/beskar7/beskar7/api/v1beta2"
)

// stateCollectTimeout bounds one scrape's reads, which come from memory.
const stateCollectTimeout = 5 * time.Second

func stateDesc(name, help string, labels ...string) *prometheus.Desc {
	return prometheus.NewDesc(prometheus.BuildFQName(MetricNamespace, MetricSubsystem, name), help, labels, nil)
}

var (
	physicalHostStatesDesc = stateDesc("physicalhost_states_total",
		"Number of PhysicalHosts in each state", "state", "namespace")
	physicalHostAvailabilityDesc = stateDesc("physicalhost_availability",
		"Availability ratio of PhysicalHosts (available/total)", "namespace")
	beskar7MachineStatesDesc = stateDesc("beskar7machine_states_total",
		"Number of Beskar7Machines in each phase", "phase", "namespace")
	beskar7ClusterStatesDesc = stateDesc("beskar7cluster_states_total",
		"Number of Beskar7Clusters in each readiness state", "ready", "namespace")
	beskar7ClusterFailureDomainsDesc = stateDesc("beskar7cluster_failure_domains_total",
		"Number of failure domains discovered per cluster", "cluster", "namespace")
)

// physicalHostCanonicalStates lists every state string that can appear in
// PhysicalHost.Status.State. Each is exported for every namespace that has a
// host, at 0 when no host is in it, so an alert on a state always has a series.
var physicalHostCanonicalStates = []string{
	infrav1.StateNone, infrav1.StateUnknown, infrav1.StateEnrolling, infrav1.StateAvailable,
	infrav1.StateInUse, infrav1.StateInspecting, infrav1.StateDeploying, infrav1.StateReady,
	infrav1.StateError, infrav1.StateCleaning, infrav1.StateOnboarding,
}

// beskar7MachineCanonicalPhases lists every phase string that can appear in
// Beskar7Machine.Status.Phase; "" counts machines with no phase yet. A phase
// missing here is never exported.
var beskar7MachineCanonicalPhases = []string{
	"", infrav1.PhasePending, infrav1.PhaseInspecting, infrav1.PhaseProvisioning,
	infrav1.PhaseProvisioned, infrav1.PhaseFailed,
}

// StateCollector exports the gauges that describe the objects as they are now,
// computed when Prometheus scrapes. Nothing is remembered between scrapes, so a
// deleted object or namespace leaves no series behind.
//
// It is a manager runnable and not part of Init, because it registers itself
// only while it runs: a runnable that needs leader election starts once the
// caches have synced, and on the leader alone. Otherwise every replica would
// export the same counts and a sum over the pods would multiply them.
type StateCollector struct {
	// Reader must be backed by the manager's cache: a scrape lists every object.
	Reader client.Reader
	// Registry is where the collector is registered while it runs.
	Registry prometheus.Registerer
	Log      logr.Logger
}

// NeedLeaderElection implements manager.LeaderElectionRunnable.
func (c *StateCollector) NeedLeaderElection() bool { return true }

// Start implements manager.Runnable.
func (c *StateCollector) Start(ctx context.Context) error {
	if err := c.Registry.Register(c); err != nil {
		return fmt.Errorf("unable to register the state metrics: %w", err)
	}
	defer c.Registry.Unregister(c)
	<-ctx.Done()
	return nil
}

// Describe implements prometheus.Collector.
func (c *StateCollector) Describe(ch chan<- *prometheus.Desc) {
	ch <- physicalHostStatesDesc
	ch <- physicalHostAvailabilityDesc
	ch <- beskar7MachineStatesDesc
	ch <- beskar7ClusterStatesDesc
	ch <- beskar7ClusterFailureDomainsDesc
}

// Collect implements prometheus.Collector.
func (c *StateCollector) Collect(ch chan<- prometheus.Metric) {
	ctx, cancel := context.WithTimeout(context.Background(), stateCollectTimeout)
	defer cancel()
	c.collectPhysicalHosts(ctx, ch)
	c.collectBeskar7Machines(ctx, ch)
	c.collectBeskar7Clusters(ctx, ch)
}

// list reads every object of list's kind. A kind that cannot be read is logged
// and left out: an invalid metric would fail the scrape and lose all the others.
func (c *StateCollector) list(ctx context.Context, list client.ObjectList) bool {
	// The objects are only counted, so the cache need not copy each of them.
	if err := c.Reader.List(ctx, list, client.UnsafeDisableDeepCopy); err != nil {
		c.Log.Error(err, "Cannot list objects for the state metrics; leaving them out of this scrape",
			"list", fmt.Sprintf("%T", list))
		return false
	}
	return true
}

func (c *StateCollector) collectPhysicalHosts(ctx context.Context, ch chan<- prometheus.Metric) {
	hosts := &infrav1.PhysicalHostList{}
	if !c.list(ctx, hosts) {
		return
	}
	counts := countsByNamespace{}
	for i := range hosts.Items {
		counts.add(hosts.Items[i].Namespace, hosts.Items[i].Status.State)
	}
	for namespace, states := range counts {
		total := 0
		for _, n := range states {
			total += n
		}
		for _, state := range physicalHostCanonicalStates {
			ch <- gauge(physicalHostStatesDesc, float64(states[state]), state, namespace)
		}
		ch <- gauge(physicalHostAvailabilityDesc, float64(states[infrav1.StateAvailable])/float64(total), namespace)
	}
}

func (c *StateCollector) collectBeskar7Machines(ctx context.Context, ch chan<- prometheus.Metric) {
	machines := &infrav1.Beskar7MachineList{}
	if !c.list(ctx, machines) {
		return
	}
	counts := countsByNamespace{}
	for i := range machines.Items {
		phase := ""
		if p := machines.Items[i].Status.Phase; p != nil {
			phase = *p
		}
		counts.add(machines.Items[i].Namespace, phase)
	}
	for namespace, phases := range counts {
		for _, phase := range beskar7MachineCanonicalPhases {
			ch <- gauge(beskar7MachineStatesDesc, float64(phases[phase]), phase, namespace)
		}
	}
}

func (c *StateCollector) collectBeskar7Clusters(ctx context.Context, ch chan<- prometheus.Metric) {
	clusters := &infrav1.Beskar7ClusterList{}
	if !c.list(ctx, clusters) {
		return
	}
	counts := countsByNamespace{}
	for i := range clusters.Items {
		cluster := &clusters.Items[i]
		counts.add(cluster.Namespace, strconv.FormatBool(cluster.Status.Ready))
		ch <- gauge(beskar7ClusterFailureDomainsDesc, float64(len(cluster.Status.FailureDomains)), cluster.Name, cluster.Namespace)
	}
	for namespace, ready := range counts {
		for _, value := range []string{"true", "false"} {
			ch <- gauge(beskar7ClusterStatesDesc, float64(ready[value]), value, namespace)
		}
	}
}

// countsByNamespace counts objects by namespace, then by state.
type countsByNamespace map[string]map[string]int

func (c countsByNamespace) add(namespace, state string) {
	if c[namespace] == nil {
		c[namespace] = map[string]int{}
	}
	c[namespace][state]++
}

func gauge(desc *prometheus.Desc, value float64, labels ...string) prometheus.Metric {
	return prometheus.MustNewConstMetric(desc, prometheus.GaugeValue, value, labels...)
}
