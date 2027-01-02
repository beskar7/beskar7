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
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/go-logr/logr"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/certwatcher"
	"sigs.k8s.io/controller-runtime/pkg/client"

	infrav1 "github.com/beskar7/beskar7/api/v1beta2"
	"github.com/beskar7/beskar7/internal/auth"
	"github.com/beskar7/beskar7/internal/http1only"
	internalmetrics "github.com/beskar7/beskar7/internal/metrics"
)

// readCallbackCA reads the PEM CA bytes from certDir for the BootHandler's
// BootHandlerConfig.CA (beskar7.ca= or beskar7.ca-der= in the iPXE cmdline).
//
// The inspector uses this CA to verify the callback's TLS certificate on the
// subsequent inspection POST and bootstrap GET (§8). Preference order:
//  1. ca.crt — written by cert-manager and the chart's self-signed path;
//     a dedicated CA cert is the best choice.
//  2. tls.crt — last-resort fallback when ca.crt is absent. NOTE: the Rust
//     inspector verifies with rustls/webpki, which REJECTS a CA:TRUE cert
//     presented as the end-entity. A single self-signed CA:TRUE cert used as
//     both the served leaf and this CA fails the callback TLS handshake (even
//     though curl/OpenSSL accept it). Always provide a dedicated ca.crt plus a
//     non-CA leaf in tls.crt — cert-manager and the chart's self-signed path
//     (genCA + genSignedCert) both do. See docs/inspector-contract.md §8.
//
// Returns the raw PEM bytes. SetupCallbackServer calls it once so a missing CA
// blocks manager startup (fail at setup, not at first /boot request), and the
// /boot handler calls it on every render so the CA follows a renewal.
func readCallbackCA(certDir string) ([]byte, error) {
	candidates := []string{
		filepath.Join(certDir, "ca.crt"),
		filepath.Join(certDir, "tls.crt"),
	}
	for _, p := range candidates {
		f, err := os.Open(p)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return nil, fmt.Errorf("open %q: %w", p, err)
		}
		b, err := io.ReadAll(f)
		_ = f.Close()
		if err != nil {
			return nil, fmt.Errorf("read %q: %w", p, err)
		}
		if len(b) > 0 {
			return b, nil
		}
	}
	return nil, fmt.Errorf("no readable CA file found in cert dir %q (tried ca.crt, tls.crt)", certDir)
}

// CallbackServerParams are the settings of the callback server.
type CallbackServerParams struct {
	Port    int
	CertDir string
	// BootstrapURLBase is the externally-reachable HTTPS base URL of this server
	// (e.g. "https://beskar7.example.com:8082"). It is rendered into the
	// beskar7.api= kernel cmdline parameter by the /boot handler. Must be non-empty.
	BootstrapURLBase string
	// TrustedProxies are the networks whose X-Forwarded-For the /boot rate limiter
	// will believe. Empty means the header is ignored and the peer address is used.
	TrustedProxies []*net.IPNet
	// HostPools is --enable-host-pools: without it no claim in another namespace is valid.
	HostPools bool
	// WatchNamespaces is what the manager's cache is scoped to; empty means all namespaces.
	WatchNamespaces []string
}

// SetupCallbackServer wires the host-callback HTTPS server into the manager.
//
// The server hosts six host-scoped endpoints:
//
//   - POST /api/v1/inspection/{namespace}/{hostName}: receives inspection
//     reports from the inspection image (handled by InspectionHandler).
//     Bearer-gated.
//   - GET  /api/v1/bootstrap/{namespace}/{hostName}: serves the bootstrap data
//     Secret bytes for the Beskar7Machine that consumes the targeted host
//     (handled by BootstrapHandler). Bearer-gated.
//   - GET  /api/v1/network-data/{namespace}/{hostName}: serves the network data
//     Secret bytes of a claimed host (handled by NetworkDataHandler, v4.3).
//     Bearer-gated, same token rule as bootstrap.
//   - POST /api/v1/provisioned/{namespace}/{hostName}: receives the OS-deployment
//     complete signal from the inspector (handled by ProvisionedHandler). Bearer-gated.
//     Returns 202 Accepted; body is advisory only — the authenticated POST is the signal.
//   - POST /api/v1/provision-failed/{namespace}/{hostName}: receives an explicit
//     OS-deployment failure signal from the inspector (handled by ProvisionFailedHandler).
//     Bearer-gated. Returns 202 Accepted; body carries an advisory reason field.
//   - GET  /api/v1/boot/{namespace}/{hostName}/{nonce}: serves the per-host
//     iPXE boot script (handled by BootHandler). NOT bearer-gated — gated by
//     the single-use boot nonce (D-009). Rate-limited per source IP.
//
// All bearer-auth failures return an opaque 401. All /boot nonce failures return
// an opaque 404. TLS is mandatory and the server speaks HTTP/1.1 only; the cert
// dir defaults to the webhook cert dir (same Pod, same DNS name, one cert via
// cert-manager).
//
// See CallbackServerParams for the settings.
func SetupCallbackServer(mgr ctrl.Manager, params CallbackServerParams) error {
	port, certDir, bootstrapURLBase, trustedProxies := params.Port, params.CertDir, params.BootstrapURLBase, params.TrustedProxies
	if certDir == "" {
		return fmt.Errorf("callback server cert dir is empty; set --inspection-cert-dir")
	}
	certPath := filepath.Join(certDir, "tls.crt")
	keyPath := filepath.Join(certDir, "tls.key")
	// Fail at setup, not at first request, so misconfiguration is loud.
	if _, err := os.Stat(certPath); err != nil {
		return fmt.Errorf("callback server cert %q not readable: %w", certPath, err)
	}
	if _, err := os.Stat(keyPath); err != nil {
		return fmt.Errorf("callback server key %q not readable: %w", keyPath, err)
	}

	// The /boot handler renders the CA into beskar7.ca= (§8); the inspector
	// verifies the callback TLS certificate against it on the subsequent
	// inspection POST and bootstrap GET. Preference: ca.crt (cert-manager and
	// the chart's self-signed path both write a dedicated ca.crt alongside
	// tls.crt/tls.key). Fallback: tls.crt itself (self-signed certificates are
	// their own CA). Read once here so a missing CA fails setup, then again on
	// every render so it follows a renewed certificate.
	if _, err := readCallbackCA(certDir); err != nil {
		return fmt.Errorf("read callback CA for /boot handler: %w", err)
	}

	// Serve the certificate through a certwatcher, as the webhook server does,
	// so a renewal written into certDir — a Secret volume updated by the
	// kubelet after cert-manager renews, or files copied in for a
	// callback-only instance — is presented on new connections without a
	// restart (SEC-14). It needs no leader election, so every replica reloads.
	certWatcher, err := certwatcher.New(certPath, keyPath)
	if err != nil {
		return fmt.Errorf("load callback server certificate: %w", err)
	}
	certWatcher.RegisterCallback(recordCallbackCertificate)
	if err := mgr.Add(certWatcher); err != nil {
		return fmt.Errorf("add callback certificate watcher to manager: %w", err)
	}

	// Pre-warm the informers the handlers read through the cached client.
	//
	// The ConfigMap one matters in every mode: the inspection handler writes
	// a transient per-host inspection-result ConfigMap on every POST (D-005);
	// without pre-warming, the first POST after manager startup blocks for
	// up to the cache's sync timeout waiting for the lazily-created
	// informer to populate, which under a kind-fresh cluster regularly
	// exceeds the kube-apiserver's request budget and surfaces as
	// "Timeout: failed waiting for *v1.ConfigMap Informer to sync" — the
	// inspector POST then 5xx's and the smoke-test inspector simulator
	// cannot drive the host to Ready.
	//
	// The others matter in callback-only mode (--controllers=none). In the
	// full manager the reconcilers' watches create the PhysicalHost and
	// Beskar7Machine informers at start and the first reconcile creates the
	// Machine one; with no reconciler registered nothing does, and every
	// first callback of a kind would pay the same lazy-sync cost. Calling
	// GetInformer here registers the informers with the cache; mgr.Start()
	// boots them alongside the other watches. The cache keys informers by
	// type, so in the full manager these are the ones the controllers use
	// anyway and nothing extra is created.
	//
	// Secrets are left out on purpose. The full manager's PhysicalHost watch
	// creates that informer, and a callback-only instance reads Secrets live
	// (cmd/manager clientOptions, CALLBACK-SECRET-READ): an informer
	// registered here would list and watch every Secret of the watched
	// namespaces, which its Role does not grant and its process should not hold.
	for _, obj := range []client.Object{
		&corev1.ConfigMap{},
		&infrav1.PhysicalHost{},
		&infrav1.Beskar7Machine{},
		&clusterv1.Machine{},
	} {
		if _, err := mgr.GetCache().GetInformer(context.Background(), obj); err != nil {
			return fmt.Errorf("pre-warm %T informer for the callback handlers: %w", obj, err)
		}
	}

	inspectionLog := ctrl.Log.WithName("inspection-handler")
	inspectionHandler := &InspectionHandler{
		Client:    mgr.GetClient(),
		HostPools: params.HostPools,
		Log:       inspectionLog,
	}

	bootstrapLog := ctrl.Log.WithName("bootstrap-handler")
	bootstrapHandler := &BootstrapHandler{
		Client:    mgr.GetClient(),
		HostPools: params.HostPools,
		Log:       bootstrapLog,
	}

	networkDataLog := ctrl.Log.WithName("network-data-handler")
	networkDataHandler := &NetworkDataHandler{
		Client:    mgr.GetClient(),
		APIReader: mgr.GetAPIReader(),
		Log:       networkDataLog,
		HostPools: params.HostPools,
	}

	provisionedLog := ctrl.Log.WithName("provisioned-handler")
	provisionedHandler := &ProvisionedHandler{
		Client:    mgr.GetClient(),
		HostPools: params.HostPools,
		Log:       provisionedLog,
	}

	provisionFailedLog := ctrl.Log.WithName("provision-failed-handler")
	provisionFailedHandler := &ProvisionFailedHandler{
		Client:    mgr.GetClient(),
		HostPools: params.HostPools,
		Log:       provisionFailedLog,
	}

	cleanedLog := ctrl.Log.WithName("cleaned-handler")
	cleanedHandler := &CleaningReportHandler{Client: mgr.GetClient(), Log: cleanedLog}
	cleanFailedLog := ctrl.Log.WithName("clean-failed-handler")
	cleanFailedHandler := &CleaningReportHandler{Client: mgr.GetClient(), Log: cleanFailedLog, Failed: true}

	// Whatever reads a host for a caller that is not authenticated yet goes through this one.
	hosts := watchedHostClient{Client: mgr.GetClient(), namespaces: params.WatchNamespaces}

	internalmetrics.StartBootFailureCounters()
	bootLog := ctrl.Log.WithName("boot-handler")
	bootHandler := &BootHandler{
		Client:    hosts,
		HostPools: params.HostPools,
		Log:       bootLog,
		Config: BootHandlerConfig{
			APIBase:        bootstrapURLBase,
			CA:             func() ([]byte, error) { return readCallbackCA(certDir) },
			TrustedProxies: trustedProxies,
		},
	}

	// The bearer token authorises requests for one PhysicalHost. Once its run is
	// over, only /provisioned and /provision-failed still accept it (#369). We
	// construct one verifier per route so the log handle reflects the route.
	claims := claimReader{Reader: hosts, hostPools: params.HostPools}
	inspectionVerifier := newInspectionTokenVerifier(claims, inspectionLog)
	bootstrapVerifier := newRunTokenVerifier(claims, bootstrapLog)
	networkDataVerifier := newRunTokenVerifier(claims, networkDataLog)
	provisionedVerifier := newBearerTokenVerifier(claims, provisionedLog)
	provisionFailedVerifier := newBearerTokenVerifier(claims, provisionFailedLog)

	mux := http.NewServeMux()
	// Go 1.22+ pattern matching: bind path values for the verifier and handler.
	mux.Handle("POST /api/v1/inspection/{namespace}/{hostName}",
		auth.RequireBearer(inspectionLog, inspectionVerifier, inspectionHandler))
	mux.Handle("GET /api/v1/bootstrap/{namespace}/{hostName}",
		auth.RequireBearer(bootstrapLog, bootstrapVerifier, bootstrapHandler))
	// Network data (v4.3): same token rule as bootstrap. A controller before
	// v4.3 returns 404 here, which the inspector reads as "no network data".
	mux.Handle("GET /api/v1/network-data/{namespace}/{hostName}",
		auth.RequireBearer(networkDataLog, networkDataVerifier, networkDataHandler))
	// Provisioned callback (D-015): inspector signals OS deployment complete.
	// Bearer-gated with the same per-host token as inspection/bootstrap.
	mux.Handle("POST /api/v1/provisioned/{namespace}/{hostName}",
		auth.RequireBearer(provisionedLog, provisionedVerifier, provisionedHandler))
	// Provision-failed callback (v4.1): inspector signals an explicit deploy failure.
	// Bearer-gated with the same per-host token as inspection/bootstrap/provisioned.
	// A v4 controller without this route returns 404, which the v4.1 inspector tolerates.
	mux.Handle("POST /api/v1/provision-failed/{namespace}/{hostName}",
		auth.RequireBearer(provisionFailedLog, provisionFailedVerifier, provisionFailedHandler))
	// Cleaning reports (v4.4) take only the cleaning run's token.
	mux.Handle("POST /api/v1/cleaned/{namespace}/{hostName}",
		auth.RequireBearer(cleanedLog, newCleaningTokenVerifier(hosts, cleanedLog), cleanedHandler))
	mux.Handle("POST /api/v1/clean-failed/{namespace}/{hostName}",
		auth.RequireBearer(cleanFailedLog, newCleaningTokenVerifier(hosts, cleanFailedLog), cleanFailedHandler))
	// /boot is NOT bearer-gated. Rate limiting is applied inside BootHandler.ServeHTTP.
	mux.Handle("GET /api/v1/boot/{namespace}/{hostName}/{nonce}", bootHandler)
	mux.HandleFunc(callbackHealthPath, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		if _, err := w.Write([]byte("ok")); err != nil {
			ctrl.Log.WithName("callback-server").Error(err, "Failed to write health check response")
		}
	})

	server := &http.Server{
		Addr:              fmt.Sprintf(":%d", port),
		Handler:           instrumentCallbacks(mux),
		ReadTimeout:       15 * time.Second,
		ReadHeaderTimeout: 5 * time.Second,
		WriteTimeout:      15 * time.Second,
		IdleTimeout:       60 * time.Second,
		// TLS 1.2 is the Go server default this server has always used; it is
		// spelled out because a tls.Config is set now.
		TLSConfig: &tls.Config{
			GetCertificate: certWatcher.GetCertificate,
			MinVersion:     tls.VersionTLS12,
		},
	}
	// The protocol is negotiated before any bearer check, for anything that can
	// reach this port, and every client (the inspector, iPXE) speaks HTTP/1.1:
	// serve nothing else.
	http1only.Server(server)

	// Fail at setup when the port is taken: a manager that runs without this
	// server looks healthy while no host can report back.
	listener, err := net.Listen("tcp", server.Addr)
	if err != nil {
		return fmt.Errorf("listen on the callback port: %w", err)
	}

	go func() {
		ctrl.Log.WithName("callback-server").Info("Starting callback HTTPS server", "port", port)
		// No file arguments: given any, net/http loads a static certificate
		// into TLSConfig.Certificates, and crypto/tls serves that one instead
		// of GetCertificate's to every client that sends no SNI — every
		// inspector given an IP-literal beskar7.api, the recommended setup.
		if err := server.ServeTLS(listener, "", ""); err != nil && !errors.Is(err, http.ErrServerClosed) {
			ctrl.Log.WithName("callback-server").Error(err, "Callback HTTPS server failed")
		}
	}()

	if err := mgr.Add(&callbackServerRunnable{server: server}); err != nil {
		return fmt.Errorf("failed to add callback server to manager: %w", err)
	}
	return nil
}

// newBearerTokenVerifier constructs the auth.Verifier of the provisioned and
// provision-failed POSTs: only a claim's token, never a cleaning or onboarding
// run's. Until it expires, it is accepted after its run is over too, for the
// inspector's retries of these two (D-031, D-036); newRunTokenVerifier is for
// every other claim-only endpoint. It is a free function (not a
// method) so tests can compose a verifier against a fake client without
// standing up a full server.
//
// The host's bootstrap-token Secret is the only thing it checks (D-029);
// PhysicalHost.Status.Bootstrap is a mirror for operators and is never read
// here, because anyone who can patch a PhysicalHost could otherwise steer
// what authenticates. Verification flow:
//  1. Resolve {namespace,hostName} from path values. Reject if either empty.
//  2. Get the PhysicalHost. NotFound → reject (no leak: same 401 as bad token).
//  3. Read the credentials bound to the host's current claim
//     (boundBootstrapCredentials): reject a host nobody claims, and one whose
//     claim names a different Beskar7Machine than the one the Secret's
//     credentials were minted for.
//  4. Reject unless the Secret holds a token with a parseable expiry that has
//     not passed. A missing or malformed expiry fails closed.
//  5. Reject unless sha256(presented) equals sha256(Secret token), compared in
//     constant time (auth.Verify).
//
// Returned errors are descriptive for logging only — never echoed to the
// client. Every rejection is logged here at Info with the host coordinates and
// the remote address (never the token): a rejected bearer is the only
// server-side trace of a host booting with a credential that cannot
// authenticate — a stale cmdline, an expired token, a claim that moved on —
// and at default verbosity the machine would otherwise just time out in
// Inspecting with nothing in the manager log to say why.
func newBearerTokenVerifier(c claimReader, log logr.Logger) auth.Verifier {
	return newCredentialVerifier(c, log, claimCredentials(c))
}

// newRunTokenVerifier is newBearerTokenVerifier for the endpoints only a run in
// progress uses (bootstrap and network-data GETs): it refuses a token whose run
// is over (#369).
func newRunTokenVerifier(c claimReader, log logr.Logger) auth.Verifier {
	return newCredentialVerifier(c, log, duringRun(claimCredentials(c)))
}

// newCleaningTokenVerifier accepts only the unexpired token of the host's cleaning run.
func newCleaningTokenVerifier(c client.Client, log logr.Logger) auth.Verifier {
	lookup := func(ctx context.Context, host *infrav1.PhysicalHost) (bootstrapCredentials, error) {
		return boundCleaningCredentials(ctx, c, host)
	}
	return newCredentialVerifier(c, log, lookup)
}

// newInspectionTokenVerifier accepts a claim's token, or the onboarding run's on an Onboarding host, while that
// run is in progress.
func newInspectionTokenVerifier(c claimReader, log logr.Logger) auth.Verifier {
	lookup := func(ctx context.Context, host *infrav1.PhysicalHost) (bootstrapCredentials, error) {
		return inspectionReportCredentials(ctx, c, host)
	}
	return newCredentialVerifier(c, log, duringRun(lookup))
}

// inspectionReportCredentials returns the credentials an inspection report is checked
// against: the onboarding run's on an Onboarding host, and the claim's on any other.
func inspectionReportCredentials(ctx context.Context, c claimReader, host *infrav1.PhysicalHost) (bootstrapCredentials, error) {
	if host.Status.State == infrav1.StateOnboarding {
		return boundInspectCredentials(ctx, c, host)
	}
	creds, _, err := boundBootstrapCredentials(ctx, c, host)
	return creds, err
}

// credentialLookup returns the credentials a route accepts for host.
type credentialLookup func(ctx context.Context, host *infrav1.PhysicalHost) (bootstrapCredentials, error)

// claimCredentials looks up the credentials bound to a host's current claim.
func claimCredentials(c claimReader) credentialLookup {
	return func(ctx context.Context, host *infrav1.PhysicalHost) (bootstrapCredentials, error) {
		creds, _, err := boundBootstrapCredentials(ctx, c, host)
		return creds, err
	}
}

// duringRun makes lookup refuse credentials whose run is over.
func duringRun(lookup credentialLookup) credentialLookup {
	return func(ctx context.Context, host *infrav1.PhysicalHost) (bootstrapCredentials, error) {
		creds, err := lookup(ctx, host)
		if err != nil {
			return bootstrapCredentials{}, err
		}
		if creds.runEnded() {
			return bootstrapCredentials{}, fmt.Errorf("the run of host %s/%s is over", host.Namespace, host.Name)
		}
		return creds, nil
	}
}

// newCredentialVerifier accepts only the unexpired token lookup returns for the host the path names.
// Every rejection is logged with the host and remote address, never the token (loggedVerifier).
func newCredentialVerifier(c client.Reader, log logr.Logger, lookup credentialLookup) auth.Verifier {
	verify := func(token string, r *http.Request) error {
		namespace := r.PathValue("namespace")
		hostName := r.PathValue("hostName")
		if namespace == "" || hostName == "" {
			return fmt.Errorf("missing namespace or hostName in request path")
		}
		ph := &infrav1.PhysicalHost{}
		if err := c.Get(r.Context(), types.NamespacedName{Namespace: namespace, Name: hostName}, ph); err != nil {
			// Only NotFound is about the host; an API server that is starting can answer Forbidden.
			err = fmt.Errorf("get PhysicalHost: %w", err)
			if apierrors.IsNotFound(err) {
				return callbackAuthError{err, internalmetrics.CallbackAuthUnknownHost}
			}
			return callbackReadError(r.Context(), err)
		}
		creds, err := lookup(r.Context(), ph)
		if err != nil {
			if consumerUnreadable(err) {
				return callbackReadError(r.Context(), err)
			}
			return callbackAuthError{err, internalmetrics.CallbackAuthNoCredentials}
		}
		// The reasons below are quoted in docs/troubleshooting.md and docs/security/troubleshooting.md.
		if creds.token == "" {
			return callbackAuthError{fmt.Errorf("no bootstrap token issued for host %s/%s", namespace, hostName), internalmetrics.CallbackAuthNoCredentials}
		}
		if creds.tokenExpiresAt.IsZero() {
			return callbackAuthError{fmt.Errorf("bootstrap token for host %s/%s has no valid expiry", namespace, hostName), internalmetrics.CallbackAuthExpired}
		}
		if !time.Now().Before(creds.tokenExpiresAt) {
			return callbackAuthError{fmt.Errorf("bootstrap token expired for host %s/%s", namespace, hostName), internalmetrics.CallbackAuthExpired}
		}
		if !auth.Verify(token, auth.Hash(creds.token)) {
			return callbackAuthError{fmt.Errorf("bootstrap token mismatch for host %s/%s", namespace, hostName), internalmetrics.CallbackAuthMismatch}
		}
		return nil
	}
	return loggedVerifier(log, verify)
}

// loggedVerifier logs each rejection with the host and remote address, never the token, and counts it.
func loggedVerifier(log logr.Logger, verify auth.Verifier) auth.Verifier {
	return func(token string, r *http.Request) error {
		err := verify(token, r)
		if err != nil {
			// Host and remote only. The reason strings above carry no token
			// material by construction; the presented token and the
			// Authorization header are never logged.
			hostLog := log.WithValues(
				"namespace", r.PathValue("namespace"),
				"host", r.PathValue("hostName"),
				"remote", r.RemoteAddr)
			if errors.Is(err, auth.ErrUnavailable) {
				hostLog.Error(err, "auth: could not check bearer token")
			} else {
				hostLog.Info("auth: rejected bearer token", "reason", err.Error())
			}
			reason := internalmetrics.CallbackAuthError
			var refused callbackAuthError
			if errors.As(err, &refused) {
				reason = refused.reason
			}
			internalmetrics.RecordCallbackAuthFailure(callbackRoute(r), reason)
		}
		return err
	}
}

// callbackServerRunnable implements manager.Runnable for graceful shutdown.
type callbackServerRunnable struct {
	server *http.Server
}

func (r *callbackServerRunnable) Start(ctx context.Context) error {
	<-ctx.Done()
	ctrl.Log.WithName("callback-server").Info("Shutting down callback HTTPS server")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	return r.server.Shutdown(shutdownCtx)
}
