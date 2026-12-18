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
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
)

const (
	testNamespace     = "lab"
	testHost          = "worker-01"
	testMAC           = "52:54:00:aa:bb:cc"
	testNonce         = "Zm9vYmFyLW5vbmNlLTAxMjM0NTY3ODk"
	testToken         = "dGhlLWJlYXJlci10b2tlbi1uZXZlci1sb2dnZWQ"
	testControllerURL = "https://192.0.2.10:8082"
	testSelfURL       = "https://boot.example:8443/ipxe/"
)

func bootstrapSecret(nonce string) *corev1.Secret {
	return &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Namespace: testNamespace, Name: testHost + bootstrapSecretSuffix},
		Data: map[string][]byte{
			bootNonceSecretKey: []byte(nonce),
			"plaintext-token":  []byte(testToken),
		},
	}
}

// testServer returns a server over the given client and the buffer its log writes to.
func testServer(t *testing.T, reader client.Reader) (*server, *bytes.Buffer) {
	t.Helper()
	logs := &bytes.Buffer{}
	s, err := newServer(serverParams{
		Hosts:         hostTable{testMAC: types.NamespacedName{Namespace: testNamespace, Name: testHost}},
		Reader:        reader,
		ControllerURL: testControllerURL,
		SelfURL:       testSelfURL,
		Log:           slog.New(slog.NewTextHandler(logs, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}
	return s, logs
}

func get(s *server, target string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, target, nil))
	return rec
}

func TestServeHTTP(t *testing.T) {
	cases := []struct {
		name     string
		objects  []client.Object
		target   string
		wantCode int
		wantBody string
	}{
		{
			name:     "first request from DHCP chains back with the MAC",
			target:   "/ipxe/",
			wantCode: http.StatusOK,
			wantBody: "#!ipxe\nchain https://boot.example:8443/ipxe?mac=${net0/mac}\n",
		},
		{
			name:     "known host is chained to its boot URL",
			objects:  []client.Object{bootstrapSecret(testNonce)},
			target:   "/ipxe/?mac=" + testMAC,
			wantCode: http.StatusOK,
			wantBody: "chain https://192.0.2.10:8082/api/v1/boot/lab/worker-01/" + testNonce +
				"?mac=${net0/mac} || goto failed\n",
		},
		{
			name:     "MAC in another notation matches",
			objects:  []client.Object{bootstrapSecret(testNonce)},
			target:   "/ipxe/?mac=52-54-00-AA-BB-CC",
			wantCode: http.StatusOK,
			wantBody: "/api/v1/boot/lab/worker-01/" + testNonce,
		},
		{name: "invalid MAC", target: "/ipxe/?mac=not-a-mac", wantCode: http.StatusBadRequest},
		{name: "unknown MAC", target: "/ipxe/?mac=52:54:00:00:00:01", wantCode: http.StatusNotFound},
		{name: "no bootstrap Secret yet", target: "/ipxe/?mac=" + testMAC, wantCode: http.StatusNotFound},
		{
			name:     "Secret without a nonce",
			objects:  []client.Object{bootstrapSecret("")},
			target:   "/ipxe/?mac=" + testMAC,
			wantCode: http.StatusNotFound,
		},
		{
			name:     "nonce that could inject iPXE commands",
			objects:  []client.Object{bootstrapSecret("abc\nshell")},
			target:   "/ipxe/?mac=" + testMAC,
			wantCode: http.StatusInternalServerError,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, logs := testServer(t, fake.NewClientBuilder().WithObjects(tc.objects...).Build())
			rec := get(s, tc.target)
			if rec.Code != tc.wantCode {
				t.Fatalf("status %d, want %d; body %q", rec.Code, tc.wantCode, rec.Body.String())
			}
			if !strings.Contains(rec.Body.String(), tc.wantBody) {
				t.Fatalf("body %q does not contain %q", rec.Body.String(), tc.wantBody)
			}
			for _, secret := range []string{testNonce, testToken, "shell"} {
				if strings.Contains(logs.String(), secret) {
					t.Fatalf("log contains a credential: %q", logs.String())
				}
			}
			if tc.wantCode != http.StatusOK && strings.Contains(rec.Body.String(), "shell") {
				t.Fatalf("error body echoes the Secret: %q", rec.Body.String())
			}
		})
	}
}

func TestServeHTTPAPIError(t *testing.T) {
	failing := fake.NewClientBuilder().WithInterceptorFuncs(interceptor.Funcs{
		Get: func(context.Context, client.WithWatch, client.ObjectKey, client.Object, ...client.GetOption) error {
			return errors.New("forbidden by RBAC")
		},
	}).Build()
	s, logs := testServer(t, failing)
	rec := get(s, "/ipxe/?mac="+testMAC)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status %d, want 500", rec.Code)
	}
	if !strings.Contains(logs.String(), "forbidden by RBAC") {
		t.Fatalf("log does not name the API error: %q", logs.String())
	}
}

func TestServeHTTPRejectsOtherMethods(t *testing.T) {
	s, _ := testServer(t, fake.NewClientBuilder().Build())
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/ipxe/?mac="+testMAC, nil))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("status %d, want 405", rec.Code)
	}
}

func TestNewServerRequiresHTTPS(t *testing.T) {
	base := serverParams{
		Hosts:         hostTable{testMAC: {Namespace: testNamespace, Name: testHost}},
		Reader:        fake.NewClientBuilder().Build(),
		ControllerURL: testControllerURL,
		SelfURL:       testSelfURL,
		Log:           slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil)),
	}
	cases := map[string]func(p *serverParams){
		"plain http controller URL": func(p *serverParams) { p.ControllerURL = "http://192.0.2.10:8082" },
		"plain http self URL":       func(p *serverParams) { p.SelfURL = "http://boot.example/ipxe" },
		"self URL with a query":     func(p *serverParams) { p.SelfURL = testSelfURL + "?x=1" },
		"relative controller URL":   func(p *serverParams) { p.ControllerURL = "/api" },
		"no hosts":                  func(p *serverParams) { p.Hosts = nil },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			p := base
			mutate(&p)
			if _, err := newServer(p); err == nil {
				t.Fatal("newServer accepted invalid params")
			}
		})
	}
}
