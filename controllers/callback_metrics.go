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

package controllers

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net/http"
	"path"
	"slices"
	"strings"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	infrav1 "github.com/beskar7/beskar7/api/v1beta2"
	"github.com/beskar7/beskar7/internal/auth"
	internalmetrics "github.com/beskar7/beskar7/internal/metrics"
)

const (
	callbackRoutePrefix = "/api/v1/"
	// callbackRouteOther stands for every request no route matches.
	callbackRouteOther = "other"
	callbackHealthPath = "/healthz"
)

// callbackRoute names the route that serves r for a metric label, such as
// "inspection". It reads the pattern the mux matched, never the path.
func callbackRoute(r *http.Request) string {
	_, pattern, _ := strings.Cut(r.Pattern, " ")
	route, ok := strings.CutPrefix(pattern, callbackRoutePrefix)
	if !ok {
		return callbackRouteOther
	}
	route, _, _ = strings.Cut(route, "/")
	return route
}

// instrumentCallbacks records every request mux answers, but for the health check.
func instrumentCallbacks(mux *http.ServeMux) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		recorder := &statusRecorder{ResponseWriter: w, code: http.StatusOK}
		mux.ServeHTTP(recorder, r)
		if r.Pattern == callbackHealthPath {
			return
		}
		route := callbackRoute(r)
		internalmetrics.RecordCallbackRequest(route, recorder.code, time.Since(start))
		// The verifier counts the other failures; it never sees this one.
		if _, ok := auth.BearerToken(r); !ok && recorder.code == http.StatusUnauthorized {
			internalmetrics.RecordCallbackAuthFailure(route, internalmetrics.CallbackAuthMissingToken)
		}
	})
}

// statusRecorder remembers the status code a handler sends.
type statusRecorder struct {
	http.ResponseWriter
	code        int
	wroteHeader bool
}

// WriteHeader implements http.ResponseWriter.
func (s *statusRecorder) WriteHeader(code int) {
	if !s.wroteHeader {
		s.code, s.wroteHeader = code, true
		// http.MaxBytesReader closes the connection of a body over the limit only
		// through net/http's own ResponseWriter, which it cannot see behind this one.
		if code == http.StatusRequestEntityTooLarge {
			s.Header().Set("Connection", "close")
		}
	}
	s.ResponseWriter.WriteHeader(code)
}

// Write implements http.ResponseWriter. The first one sends a 200 if no code was sent.
func (s *statusRecorder) Write(b []byte) (int, error) {
	s.wroteHeader = true
	return s.ResponseWriter.Write(b)
}

// Unwrap is for http.ResponseController.
func (s *statusRecorder) Unwrap() http.ResponseWriter { return s.ResponseWriter }

// callbackAuthError is a verifier's refusal with the reason it is counted under.
type callbackAuthError struct {
	error
	reason internalmetrics.CallbackAuthFailure
}

func (e callbackAuthError) Unwrap() error { return e.error }

// clientHungUp reports whether ctx, a request's, ended because the client went away.
// A read or write that failed then says nothing about the API server.
func clientHungUp(ctx context.Context) bool {
	return errors.Is(ctx.Err(), context.Canceled)
}

// callbackAuthReadFailure is the reason for a failed read of the host or its credentials.
func callbackAuthReadFailure(ctx context.Context) internalmetrics.CallbackAuthFailure {
	if clientHungUp(ctx) {
		return internalmetrics.CallbackAuthCanceled
	}
	return internalmetrics.CallbackAuthError
}

// callbackReadError is the verifier's error for a failed read of the host or its credentials. It wraps
// auth.ErrUnavailable, so the inspector retries, unless RBAC forbids the read or the client hung up.
func callbackReadError(ctx context.Context, err error) error {
	reason := callbackAuthReadFailure(ctx)
	if reason == internalmetrics.CallbackAuthError && !apierrors.IsForbidden(err) {
		err = fmt.Errorf("%w: %w", auth.ErrUnavailable, err)
	}

	return callbackAuthError{err, reason}
}

// watchedHostClient answers NotFound for a PhysicalHost outside the namespaces the
// manager watches. The cache has an error of its own for those, so anyone who can
// reach the callback port could make a request look like a failed read.
type watchedHostClient struct {
	client.Client
	// namespaces is what the cache is scoped to; empty means all.
	namespaces []string
}

// Get implements client.Reader.
func (c watchedHostClient) Get(ctx context.Context, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
	if _, ok := obj.(*infrav1.PhysicalHost); ok && len(c.namespaces) > 0 && !slices.Contains(c.namespaces, key.Namespace) {
		return fmt.Errorf("namespace %q is not watched: %w", key.Namespace,
			apierrors.NewNotFound(infrav1.GroupVersion.WithResource("physicalhosts").GroupResource(), key.Name))
	}
	return c.Client.Get(ctx, key, obj, opts...)
}

// recordCallbackSignalRejection counts a signal under the name of its annotation key, a constant.
func recordCallbackSignalRejection(namespace, key string) {
	internalmetrics.RecordCallbackSignalRejection(namespace, path.Base(key))
}

// recordCallbackCertificate publishes when the certificate the server now presents expires.
func recordCallbackCertificate(cert tls.Certificate) {
	leaf := cert.Leaf
	if leaf == nil {
		var err error
		if leaf, err = x509.ParseCertificate(cert.Certificate[0]); err != nil {
			ctrl.Log.WithName("callback-server").Error(err, "Cannot read the expiry of the callback certificate")
			return
		}
	}
	internalmetrics.SetCallbackCertificateExpiry(leaf.NotAfter)
}
