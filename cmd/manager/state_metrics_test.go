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

package main

import (
	"context"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"

	infrav1 "github.com/beskar7/beskar7/api/v1beta2"
	internalmetrics "github.com/beskar7/beskar7/internal/metrics"
)

// TestStateMetricsLeaderOnly runs two replicas of a manager: only the leader
// may export the state gauges, or a sum over the pods would count every object
// twice, and the standby has to export them once it takes over.
func TestStateMetricsLeaderOnly(t *testing.T) {
	restCfg := startEnvtest(t)
	c, err := client.New(restCfg, client.Options{Scheme: scheme})
	if err != nil {
		t.Fatal(err)
	}
	host := &infrav1.PhysicalHost{
		ObjectMeta: metav1.ObjectMeta{Name: "host-1", Namespace: "default"},
		Spec: infrav1.PhysicalHostSpec{RedfishConnection: infrav1.RedfishConnection{
			Address: "https://bmc.invalid", CredentialsSecretRef: "bmc-creds",
		}},
	}
	if err := c.Create(context.Background(), host); err != nil {
		t.Fatal(err)
	}

	start := func() (reg *prometheus.Registry, elected <-chan struct{}, stop func()) {
		t.Helper()
		lease, renew, retry := 3*time.Second, 2*time.Second, 200*time.Millisecond
		mgr, err := ctrl.NewManager(restCfg, ctrl.Options{
			Scheme:                        scheme,
			Metrics:                       metricsserver.Options{BindAddress: "0"},
			HealthProbeBindAddress:        "0",
			LeaderElection:                true,
			LeaderElectionID:              "state-metrics-test",
			LeaderElectionNamespace:       "default",
			LeaderElectionReleaseOnCancel: true,
			LeaseDuration:                 &lease, RenewDeadline: &renew, RetryPeriod: &retry,
		})
		if err != nil {
			t.Fatal(err)
		}
		reg = prometheus.NewRegistry()
		if err := mgr.Add(&internalmetrics.StateCollector{Reader: mgr.GetCache(), Registry: reg, Log: ctrl.Log}); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() { defer close(done); _ = mgr.Start(ctx) }()
		stopped := false
		stop = func() {
			if !stopped {
				stopped = true
				cancel()
				<-done
			}
		}
		t.Cleanup(stop)
		return reg, mgr.Elected(), stop
	}
	hostSeries := func(reg *prometheus.Registry) int {
		t.Helper()
		families, err := reg.Gather()
		if err != nil {
			t.Fatal(err)
		}
		for _, f := range families {
			if f.GetName() == "beskar7_controller_physicalhost_states_total" {
				return len(f.GetMetric())
			}
		}
		return 0
	}
	waitForSeries := func(who string, reg *prometheus.Registry) {
		t.Helper()
		for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
			if hostSeries(reg) > 0 {
				return
			}
		}
		t.Fatalf("the %s never exported the state metrics", who)
	}

	leader, _, stopLeader := start()
	waitForSeries("leader", leader)

	standby, standbyElected, _ := start()
	for end := time.Now().Add(2 * time.Second); time.Now().Before(end); time.Sleep(100 * time.Millisecond) {
		if n := hostSeries(standby); n != 0 {
			t.Fatalf("the standby exports %d state series, want none", n)
		}
	}
	select {
	case <-standbyElected:
		t.Fatal("the standby was elected while the leader ran")
	default:
	}

	stopLeader()
	waitForSeries("new leader", standby)
	if n := hostSeries(leader); n != 0 {
		t.Errorf("the stopped leader still exports %d state series", n)
	}
}
