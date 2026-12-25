/*
Copyright 2025 The Beskar7 Authors.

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

package redfish

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	stdlog "log"
	"net/http"
	"net/http/httptest"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"
	"github.com/stmcginnis/gofish/schemas"

	internalmetrics "github.com/beskar7/beskar7/internal/metrics"
)

func TestClassifyFailure(t *testing.T) {
	collection := func(errs ...error) error {
		c := schemas.NewCollectionError()
		for i, err := range errs {
			c.Failures[fmt.Sprintf("/redfish/v1/Systems/%d", i)] = err
		}
		return fmt.Errorf("failed to retrieve systems: %w", c)
	}
	for _, tc := range []struct {
		name string
		err  error
		want internalmetrics.RedfishFailure
	}{
		{"nil", nil, internalmetrics.RedfishFailureNone},
		{"401", schemas.ConstructError(401, []byte("nope")), internalmetrics.RedfishFailureAuth},
		{"403", schemas.ConstructError(403, []byte("nope")), internalmetrics.RedfishFailureAuth},
		{"500", schemas.ConstructError(500, []byte("boom")), internalmetrics.RedfishFailureOther},
		{"503", schemas.ConstructError(503, []byte("starting")), internalmetrics.RedfishFailureUnreachable},
		{"no route", dialError(syscall.EHOSTUNREACH), internalmetrics.RedfishFailureUnreachable},
		{"client timeout", timeoutError{}, internalmetrics.RedfishFailureTimeout},
		{"canceled", fmt.Errorf("failed: %w", context.Canceled), internalmetrics.RedfishFailureCanceled},
		{"no system", errors.New("no systems found"), internalmetrics.RedfishFailureOther},
		{"401 in a collection", collection(schemas.ConstructError(401, []byte("nope"))), internalmetrics.RedfishFailureAuth},
		{"a named kind wins over other in a collection",
			collection(schemas.ConstructError(500, []byte("boom")), dialError(syscall.ECONNREFUSED)), internalmetrics.RedfishFailureUnreachable},
		{"500 in a collection", collection(schemas.ConstructError(500, []byte("boom"))), internalmetrics.RedfishFailureOther},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := ClassifyFailure(tc.err); got != tc.want {
				t.Fatalf("ClassifyFailure(%v) = %q, want %q", tc.err, got, tc.want)
			}
		})
	}
}

// The errors here come from real connections, since the TLS ones are only as good
// as what crypto/tls returns.
func TestConnectOutcomes(t *testing.T) {
	bmc := (&bootBMC{}).handler(t)
	quiet := func(s *httptest.Server) { s.Config.ErrorLog = stdlog.New(io.Discard, "", 0) }

	trusted := httptest.NewUnstartedServer(bmc)
	quiet(trusted)
	trusted.StartTLS()
	defer trusted.Close()

	oldTLS := httptest.NewUnstartedServer(bmc)
	quiet(oldTLS)
	oldTLS.TLS = &tls.Config{MaxVersion: tls.VersionTLS11, MinVersion: tls.VersionTLS10} // #nosec G402 -- the version the client must refuse
	oldTLS.StartTLS()
	defer oldTLS.Close()

	plain := httptest.NewServer(bmc)
	defer plain.Close()

	gone := httptest.NewServer(bmc)
	gone.Close()

	release := make(chan struct{})
	slow := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-release }))
	defer slow.Close()
	defer close(release)

	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	short, cancelShort := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancelShort()

	for _, tc := range []struct {
		name     string
		ctx      context.Context
		address  string
		insecure bool
		want     string
	}{
		{"success", context.Background(), trusted.URL, true, "success"},
		{"untrusted certificate", context.Background(), trusted.URL, false, "tls"},
		{"no common TLS version", context.Background(), oldTLS.URL, true, "tls"},
		{"plain HTTP server", context.Background(), strings.Replace(plain.URL, "http://", "https://", 1), true, "tls"},
		{"nothing listens", context.Background(), gone.URL, false, "unreachable"},
		{"no answer in time", short, slow.URL, false, "timeout"},
		{"canceled", canceled, plain.URL, false, "canceled"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := requestCount(t, "connect", tc.want)
			c, err := NewClient(tc.ctx, tc.address, "admin", "secret", tc.insecure, nil)
			if (err == nil) != (tc.want == "success") {
				t.Fatalf("NewClient error = %v, want outcome %s", err, tc.want)
			}
			if c != nil {
				c.Close(context.Background())
			}
			if got := requestCount(t, "connect", tc.want) - before; got != 1 {
				t.Fatalf("outcome %q recorded %d times for %v, want once", tc.want, got, err)
			}
		})
	}
}

// Every client method records itself once, whatever requests it makes.
func TestEveryOperationIsRecordedOnce(t *testing.T) {
	ctx := context.Background()
	operations := map[string]func(Client) error{
		"get_system_info":            func(c Client) error { _, err := c.GetSystemInfo(ctx); return err },
		"get_power_state":            func(c Client) error { _, err := c.GetPowerState(ctx); return err },
		"get_network_addresses":      func(c Client) error { _, err := c.GetNetworkAddresses(ctx); return err },
		"set_power_state":            func(c Client) error { return c.SetPowerState(ctx, schemas.OnPowerState) },
		"force_power_off":            func(c Client) error { return c.ForcePowerOff(ctx) },
		"reset":                      func(c Client) error { return c.Reset(ctx) },
		"set_boot_source_pxe":        func(c Client) error { return c.SetBootSourcePXE(ctx) },
		"clear_boot_source_override": func(c Client) error { return c.ClearBootSourceOverride(ctx) },
	}

	// Like a real BMC, this one asks for credentials everywhere but at the root.
	bmc := (&bootBMC{}).handler(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, password, _ := r.BasicAuth(); r.URL.Path != bootBMCServiceRoot && password != "secret" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		bmc.ServeHTTP(w, r)
	}))
	defer srv.Close()

	for name, call := range operations {
		t.Run(name, func(t *testing.T) {
			for _, password := range []string{"secret", "wrong"} {
				c, err := NewClient(ctx, srv.URL, "admin", password, false, nil)
				if err != nil {
					t.Fatalf("NewClient: %v", err)
				}
				before := totalRequests(t)
				authBefore := requestCount(t, name, "auth")
				err = call(c)
				if got := totalRequests(t) - before; got != 1 {
					t.Fatalf("%d operations recorded, want 1", got)
				}
				auth := requestCount(t, name, "auth") - authBefore
				if password == "wrong" && (err == nil || auth != 1) {
					t.Fatalf("wrong password: err = %v, auth recorded %d times, want once", err, auth)
				}
				if password == "secret" && auth != 0 {
					t.Fatalf("right password recorded as auth: %v", err)
				}
				c.Close(ctx)
			}
		})
	}
}

func requestCount(t *testing.T, operation, outcome string) uint64 {
	t.Helper()
	m := &dto.Metric{}
	if err := internalmetrics.RedfishRequestDuration.WithLabelValues(operation, outcome).(prometheus.Metric).Write(m); err != nil {
		t.Fatal(err)
	}
	return m.GetHistogram().GetSampleCount()
}

func totalRequests(t *testing.T) uint64 {
	t.Helper()
	ch := make(chan prometheus.Metric, 1000)
	internalmetrics.RedfishRequestDuration.Collect(ch)
	close(ch)
	var n uint64
	for metric := range ch {
		m := &dto.Metric{}
		if err := metric.Write(m); err != nil {
			t.Fatal(err)
		}
		n += m.GetHistogram().GetSampleCount()
	}
	return n
}
