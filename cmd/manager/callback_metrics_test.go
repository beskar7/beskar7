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
	"crypto/tls"
	"net/http"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"
	"sigs.k8s.io/controller-runtime/pkg/client"

	internalmetrics "github.com/beskar7/beskar7/internal/metrics"
)

// TestCallbackServerCountsAnUnwatchedNamespaceAsUnknownHost asks a manager scoped
// to one namespace for a host in another. The cache refuses that read with an error
// of its own, not a NotFound; counted as a failed read, it would let anyone who can
// reach the port raise the alert on /boot failures.
func TestCallbackServerCountsAnUnwatchedNamespaceAsUnknownHost(t *testing.T) {
	restCfg := startEnvtest(t)
	admin, err := client.New(restCfg, client.Options{Scheme: scheme})
	if err != nil {
		t.Fatalf("create client: %v", err)
	}
	unwatched := createCallbackFixture(t, admin, createNamespace(t, admin, "unwatched-"))
	unwatched.startDeploying(t, admin)

	internalmetrics.BootRequestsTotal.Reset()
	certDir := t.TempDir()
	pool := writeServingCert(t, certDir)
	base := runCallbackOnlyManager(t, restCfg, certDir, createNamespace(t, admin, "watched-"))

	started := counts(t, internalmetrics.BootRequestsTotal)
	for _, outcome := range []internalmetrics.BootOutcome{internalmetrics.BootOutcomeError, internalmetrics.BootOutcomeRenderFailed} {
		if n, ok := started[string(outcome)]; !ok || n != 0 {
			t.Errorf("outcome %q before any request: %v (present: %t), want a series at 0", outcome, n, ok)
		}
	}

	c := &http.Client{
		Timeout:   10 * time.Second,
		Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}},
	}
	t.Cleanup(c.CloseIdleConnections)
	authBefore := counts(t, internalmetrics.CallbackAuthFailuresTotal)
	for route, want := range map[string]int{"boot": http.StatusNotFound, "bootstrap": http.StatusUnauthorized} {
		req, err := http.NewRequest(http.MethodGet, unwatched.route(base, route), nil)
		if err != nil {
			t.Fatalf("%s: build request: %v", route, err)
		}
		req.Header.Set("Authorization", "Bearer "+unwatched.token)
		resp, err := c.Do(req)
		if err != nil {
			t.Fatalf("%s: %v", route, err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != want {
			t.Errorf("%s: status %d, want %d", route, resp.StatusCode, want)
		}
	}

	boots, auths := counts(t, internalmetrics.BootRequestsTotal), counts(t, internalmetrics.CallbackAuthFailuresTotal)
	for name, got := range map[string]float64{
		"boot":      boots[string(internalmetrics.BootOutcomeUnknownHost)],
		"bootstrap": auths[string(internalmetrics.CallbackAuthUnknownHost)] - authBefore[string(internalmetrics.CallbackAuthUnknownHost)],
	} {
		if got != 1 {
			t.Errorf("%s: %v requests counted as unknown_host, want 1", name, got)
		}
	}
	if n := boots[string(internalmetrics.BootOutcomeError)]; n != 0 {
		t.Errorf("%v /boot requests counted as error, want 0", n)
	}
}

// counts returns the values of c by outcome or reason.
func counts(t *testing.T, c prometheus.Collector) map[string]float64 {
	t.Helper()
	ch := make(chan prometheus.Metric, 100)
	c.Collect(ch)
	close(ch)
	got := map[string]float64{}
	for metric := range ch {
		m := &dto.Metric{}
		if err := metric.Write(m); err != nil {
			t.Fatal(err)
		}
		for _, l := range m.GetLabel() {
			if l.GetName() == "outcome" || l.GetName() == "reason" {
				got[l.GetValue()] += m.GetCounter().GetValue()
			}
		}
	}
	return got
}
