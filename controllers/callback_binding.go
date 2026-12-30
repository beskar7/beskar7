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
	"encoding/json"

	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	infrav1 "github.com/beskar7/beskar7/api/v1beta2"
	"github.com/beskar7/beskar7/internal/auth"
	"github.com/go-logr/logr"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// Neither the callback handlers nor the Beskar7Machine controller write
// PhysicalHost.Status. They leave a signal in an annotation
// (InspectionResultAnnotation, ProvisionedRequestAnnotation and
// ProvisionFailedRequestAnnotation from the handlers; InspectionRequestAnnotation
// from the machine controller) and the PhysicalHost reconciler turns it into
// state. Anyone allowed to patch PhysicalHosts could write the same
// annotations, and push a host to Ready, inject a hardware report or fail a run
// without any inspector or machine (SEC-15, D-037).
//
// Each signal therefore carries a binding in a sibling annotation, written in
// the same patch: the hex HMAC-SHA256, keyed by the host's per-host bearer
// token, of the signal's key and value together with the host and the claim
// and boot cycle it is about (D-034). A handler can compute it because the
// bearer middleware has just authenticated the caller with that token
// (newCallbackSigner); the machine controller, which mints the token, signs
// with the credentials in the Secret (newRequestSigner). The reconciler
// recomputes it from the host's bootstrap-token Secret (D-029). Forging a
// signal then takes the Secret, the same bar as reading the host's bootstrap
// data.
//
// No wire change: the inspector sends exactly what it always did. The callback
// handlers, the machine controller and the reconciler have to run the same
// version, as they already did for the annotations themselves.

// callbackBindingDomain separates these MACs from any other use of the token.
// Changing the message layout means changing this string.
const callbackBindingDomain = "beskar7-callback-binding-v1"

// inspectBindingDomain is the domain of signals bound to inspect credentials, so
// none can be replayed as a claim's or a cleaning run's.
const inspectBindingDomain = "beskar7-inspect-binding-v1"

// callbackBindingSuffix is appended to a signal annotation's key to name the
// annotation that carries its binding.
const callbackBindingSuffix = "-binding"

// callbackBindingAnnotation returns the key of the annotation carrying the
// binding of the signal annotation key.
func callbackBindingAnnotation(key string) string {
	return key + callbackBindingSuffix
}

// contentDigest is the digest a signal that points at stored content binds in
// place of that content: the hex SHA-256 of what is stored.
func contentDigest(content string) string {
	sum := sha256.Sum256([]byte(content))
	return hex.EncodeToString(sum[:])
}

// errCallbackBindingUnavailable is returned when the host's credentials cannot
// bind a signal at all: a Secret without a token or without a boot nonce.
var errCallbackBindingUnavailable = errors.New("the host's bootstrap-token Secret holds no bearer token or boot nonce to bind a callback to")

// callbackBinder computes and checks the bindings of one host's signals under
// one reading of its bootstrap-token Secret.
type callbackBinder struct {
	host      *infrav1.PhysicalHost
	token     string
	domain    string
	nonceHash string
	// scope is the consumer's UID for a claim or cleaning run, and the run ID for an onboarding run.
	scope string
}

// newCallbackBinder returns the binder for host under creds, which must come
// from one of the bound*Credentials functions for the same host. It refuses
// credentials with no token (an empty key would let anyone compute a binding)
// or no boot nonce (nothing would tell one boot cycle from the next). The
// consumer's UID may be empty, on a Secret written before the UID was recorded:
// the token and the nonce still tie the binding to one cycle of the claim.
// Inspect credentials sign under their own domain and bind the run ID.
func newCallbackBinder(host *infrav1.PhysicalHost, creds bootstrapCredentials) (*callbackBinder, error) {
	if creds.token == "" || creds.nonce == "" {
		return nil, errCallbackBindingUnavailable
	}
	binder := &callbackBinder{
		host:      host,
		token:     creds.token,
		domain:    callbackBindingDomain,
		nonceHash: auth.Hash(creds.nonce),
		scope:     creds.consumerUID,
	}
	if creds.forInspection() {
		if creds.runID == "" {
			return nil, errCallbackBindingUnavailable
		}
		binder.domain, binder.scope = inspectBindingDomain, creds.runID
	}
	return binder, nil
}

// newCallbackSigner returns the binder a callback handler signs with, for a
// request the bearer middleware has authenticated with presentedToken.
//
// The middleware checked the token against its own read of the Secret. A
// release and re-mint landing between that read and this one would pair the old
// token with the new claim, and sign a callback of the old cycle into the new
// one, so the token is checked again against the credentials this binder is
// built from, as the bootstrap handler does.
func newCallbackSigner(ctx context.Context, c claimReader, host *infrav1.PhysicalHost, presentedToken string, now time.Time) (*callbackBinder, error) {
	creds, _, err := boundBootstrapCredentials(ctx, c, host)
	if err != nil {
		return nil, fmt.Errorf("read the credentials to bind the callback to: %w", err)
	}
	if !creds.tokenValid(now) || !auth.Verify(presentedToken, auth.Hash(creds.token)) {
		return nil, errors.New("the callback's bearer token does not match the host's current credentials")
	}
	return newCallbackBinder(host, creds)
}

// newCleaningCallbackSigner is newCallbackSigner against the host's cleaning credentials.
func newCleaningCallbackSigner(ctx context.Context, c client.Reader, host *infrav1.PhysicalHost, presentedToken string) (*callbackBinder, error) {
	creds, err := boundCleaningCredentials(ctx, c, host)
	if err != nil {
		return nil, fmt.Errorf("read the cleaning credentials to bind the callback to: %w", err)
	}
	if !creds.tokenValid(time.Now()) || !auth.Verify(presentedToken, auth.Hash(creds.token)) {
		return nil, errors.New("the callback's bearer token does not match the host's cleaning credentials")
	}
	return newCallbackBinder(host, creds)
}

// newInspectCallbackSigner is newCallbackSigner against the host's inspect credentials.
func newInspectCallbackSigner(ctx context.Context, c client.Reader, host *infrav1.PhysicalHost, presentedToken string) (*callbackBinder, error) {
	creds, err := boundInspectCredentials(ctx, c, host)
	if err != nil {
		return nil, fmt.Errorf("read the inspect credentials to bind the callback to: %w", err)
	}
	if !creds.tokenValid(time.Now()) || !auth.Verify(presentedToken, auth.Hash(creds.token)) {
		return nil, errors.New("the callback's bearer token does not match the host's inspect credentials")
	}
	return newCallbackBinder(host, creds)
}

// newRequestSigner returns the binder the Beskar7Machine controller signs an
// inspection request with when it did not just mint the credentials (D-037):
// the credentials in the host's bootstrap-token Secret, under the checks
// boundBootstrapCredentials makes (the host is claimed, the Secret is the
// host's and was minted for the machine the claim names). Nothing is presented
// here, since the machine controller is the one that wrote the credentials. The
// token's expiry is not checked, because the verifier does not check it.
//
// A request written in the pass that mints or rotates the credentials signs
// with the ones the mint returned (newCallbackBinder), never with a read of the
// Secret made through a cache that may not have seen the mint. This one is for
// the requests in the middle of a run, when nothing has changed the token, the
// nonce or the consumer for longer than any cache lags.
func newRequestSigner(ctx context.Context, c claimReader, host *infrav1.PhysicalHost) (*callbackBinder, error) {
	creds, _, err := boundBootstrapCredentials(ctx, c, host)
	if err != nil {
		return nil, fmt.Errorf("read the credentials to bind the request to: %w", err)
	}
	return newCallbackBinder(host, creds)
}

// mac returns the binding of the signal annotation key carrying value. digest
// is contentDigest of what the signal points at, or empty for a signal that
// carries all it says in its value.
//
// The message is the domain, then the fields below, NUL-separated: the key, the
// host's namespace, name and UID, the UID of the Beskar7Machine the credentials
// were minted for (the run ID under inspectBindingDomain), the hash of the boot nonce current in the Secret (a signal
// captured in an earlier boot cycle of the same claim binds a nonce that is no
// longer there), the digest, and the value. The value comes last because it is
// the one field that can hold anything; every field before it is a name, a
// UID or a hex digest, so the encoding is unambiguous.
func (b *callbackBinder) mac(key, value, digest string) string {
	mac := hmac.New(sha256.New, []byte(b.token))
	mac.Write([]byte(strings.Join([]string{
		b.domain,
		key,
		b.host.Namespace,
		b.host.Name,
		string(b.host.UID),
		b.scope,
		b.nonceHash,
		digest,
		value,
	}, "\x00")))
	return hex.EncodeToString(mac.Sum(nil))
}

// setAnnotation sets the signal annotation key to value on host, and its
// binding next to it, so one merge patch carries both.
func (b *callbackBinder) setAnnotation(host *infrav1.PhysicalHost, key, value, digest string) {
	if host.Annotations == nil {
		host.Annotations = map[string]string{}
	}
	host.Annotations[key] = value
	host.Annotations[callbackBindingAnnotation(key)] = b.mac(key, value, digest)
}

// holds reports whether host's annotations carry a binding for the signal
// annotation key that matches the signal's value. Constant-time (hmac.Equal).
func (b *callbackBinder) holds(host *infrav1.PhysicalHost, key, digest string) bool {
	got, ok := host.Annotations[callbackBindingAnnotation(key)]
	if !ok {
		return false
	}
	want := b.mac(key, host.Annotations[key], digest)
	return hmac.Equal([]byte(got), []byte(want))
}

// dropCallbackAnnotation removes the signal annotation key from host, and its
// binding with it. Reconcile removes what a pass consumed by key afterwards
// (restoreConsumedAnnotations), so this is the one way an apply function
// consumes a signal.
func dropCallbackAnnotation(host *infrav1.PhysicalHost, key string) {
	delete(host.Annotations, key)
	delete(host.Annotations, callbackBindingAnnotation(key))
}

// callbackVerdict is what verifyCallbackAnnotation made of a signal.
type callbackVerdict int

const (
	// callbackBound: the binding matches; the signal may be acted on.
	callbackBound callbackVerdict = iota
	// callbackRejected: it does not match, or there is nothing it could match.
	// The signal and its binding have been removed from the host.
	callbackRejected
	// callbackUnverifiable: the credentials could not be read just now. The
	// signal is left as it is for the next pass; dropping it would lose a real
	// one to an API error.
	callbackUnverifiable
)

// verifyCallbackAnnotation checks the signal annotation key on host, which must
// be present, against the host's bootstrap-token Secret, and removes the signal
// and its binding from host unless it is bound (callbackRejected). It never
// checks the token's expiry: the handler authenticated the caller when it wrote
// the signal, and the token is cut to a few minutes at Ready (D-031) while a
// /provisioned report may still be waiting.
//
// c has to read the Secret live. A signal is written right after the Secret
// changes (the machine controller signs an inspect request in the pass that
// mints or rotates the credentials), so a cache that has not caught up shows
// credentials the signal was not bound to, and a genuine signal would be
// rejected and removed. The PhysicalHost reconciler passes its APIReader.
//
// A signal is bound when the Secret is the host's (bootstrapSecretOwnedBy), is
// bound to the machine the host's claim names, and the binding is the one the
// Secret's token, consumer UID and current boot nonce give for this key, value
// and digest. A missing or foreign Secret, a missing or wrong binding, and a
// nonce or consumer that has changed since the handler wrote it all reject.
//
// The log line names the host and the key and nothing else: no token, no
// binding, no value.
func verifyCallbackAnnotation(ctx context.Context, c claimReader, logger logr.Logger, host *infrav1.PhysicalHost, key, digest string) callbackVerdict {
	creds, _, err := boundBootstrapCredentials(ctx, c, host)
	return checkCallbackAnnotation(callbackCheck{Logger: logger, Host: host, Key: key, Digest: digest, Creds: creds, CredsErr: err})
}

// callbackCheck is a signal and the credentials, or the error reading them, it must be bound to.
type callbackCheck struct {
	Logger   logr.Logger
	Host     *infrav1.PhysicalHost
	Key      string
	Digest   string
	Creds    bootstrapCredentials
	CredsErr error
}

// checkCallbackAnnotation decides a signal against credentials already read.
func checkCallbackAnnotation(in callbackCheck) callbackVerdict {
	logger, host, key, digest, creds, err := in.Logger, in.Host, in.Key, in.Digest, in.Creds, in.CredsErr
	if err != nil {
		if consumerUnreadable(err) {
			logger.Error(err, "Cannot read what a callback annotation is checked against; leaving it for the next reconcile",
				"host", host.Name, "annotation", key)
			return callbackUnverifiable
		}
		return rejectCallbackAnnotation(logger, host, key, err)
	}
	binder, err := newCallbackBinder(host, creds)
	if err != nil {
		return rejectCallbackAnnotation(logger, host, key, err)
	}
	if !binder.holds(host, key, digest) {
		return rejectCallbackAnnotation(logger, host, key, nil)
	}
	return callbackBound
}

// rejectCallbackAnnotation drops an unbound signal. why is for the debug log
// only; it carries no credential material by construction.
func rejectCallbackAnnotation(logger logr.Logger, host *infrav1.PhysicalHost, key string, why error) callbackVerdict {
	logger.Info("Ignoring an annotation that is not bound to the host's credentials; removing it",
		"host", host.Name, "annotation", key)
	if why != nil {
		logger.V(1).Info("Callback annotation not bound", "host", host.Name, "annotation", key, "reason", why.Error())
	}
	recordCallbackSignalRejection(host.Namespace, key)
	dropCallbackAnnotation(host, key)
	return callbackRejected
}

const (
	headerContentType      = "Content-Type"
	headerCacheControl     = "Cache-Control"
	headerPragma           = "Pragma"
	contentTypeOctetStream = "application/octet-stream"
	cacheControlNoStore    = "no-store"
	pragmaNoCache          = "no-cache"
)

var errCallbackTokenMismatch = errors.New("bearer token does not match the host's current credentials")

// errCallbackHostUnreadable is returned (wrapped with the cause) when the
// PhysicalHost a callback names could not be read for a reason other than not
// existing.
var errCallbackHostUnreadable = errors.New("PhysicalHost could not be read")

// writeNoStore writes data as a 200 octet-stream that no proxy or HTTP cache
// may keep.
func writeNoStore(w http.ResponseWriter, data []byte) error {
	w.Header().Set(headerContentType, contentTypeOctetStream)
	w.Header().Set(headerCacheControl, cacheControlNoStore)
	w.Header().Set(headerPragma, pragmaNoCache)
	w.WriteHeader(http.StatusOK)
	_, err := w.Write(data)
	return err
}

// boundCallbackHost resolves the PhysicalHost a claimed-host callback
// (/bootstrap, /network-data) names and the Beskar7Machine its credentials are
// bound to, and checks the bearer token again against those credentials.
//
// The bearer verifier checked the token against its own read of the
// bootstrap-token Secret. A release and re-mint landing between that read and
// this one would pair the old token with the new claim, so the token is checked
// again here. The lookup is pinned to the host's own namespace, and only the
// machine the host's credentials were minted for is returned (SEC-12, D-029).
// Both endpoints go through this one function, so a change to who may call
// them changes both at once.
func boundCallbackHost(c claimReader, r *http.Request) (*infrav1.PhysicalHost, types.NamespacedName, error) {
	namespace := r.PathValue("namespace")
	hostName := r.PathValue("hostName")
	if namespace == "" || hostName == "" {
		return nil, types.NamespacedName{}, errors.New("missing namespace or hostName in request path")
	}
	ph := &infrav1.PhysicalHost{}
	if err := c.Get(r.Context(), types.NamespacedName{Namespace: namespace, Name: hostName}, ph); err != nil {
		if !apierrors.IsNotFound(err) {
			return nil, types.NamespacedName{}, fmt.Errorf("PhysicalHost lookup failed: %w: %w", errCallbackHostUnreadable, err)
		}
		return nil, types.NamespacedName{}, fmt.Errorf("PhysicalHost lookup failed: %w", err)
	}
	creds, consumerKey, err := boundBootstrapCredentials(r.Context(), c, ph)
	if err != nil {
		return nil, types.NamespacedName{}, fmt.Errorf("PhysicalHost has no Beskar7Machine consumer bound to its credentials: %w", err)
	}
	token, ok := auth.BearerToken(r)
	if !ok || !creds.tokenValid(time.Now()) || !auth.Verify(token, auth.Hash(creds.token)) {
		return nil, types.NamespacedName{}, errCallbackTokenMismatch
	}
	return ph, consumerKey, nil
}

// callbackReadFailed reports whether a boundCallbackHost error comes from a
// failed read rather than a refusal, so the caller may answer 5xx and let the
// inspector retry.
func callbackReadFailed(err error) bool {
	return errors.Is(err, errCallbackHostUnreadable) || consumerUnreadable(err)
}

// removeAnnotationsPatch returns a merge patch that deletes exactly keys and
// no other annotation. A merge patch computed by diffing a copy of the object
// does not: when the deletion leaves the copy's map empty, JSON omits it
// (omitempty) and the patch becomes "annotations": null, which deletes every
// annotation on the server, including any another writer added after the copy
// was read.
func removeAnnotationsPatch(keys ...string) client.Patch {
	nulls := make(map[string]any, len(keys))
	for _, key := range keys {
		nulls[key] = nil
	}
	// Marshalling maps of strings to nil cannot fail.
	data, _ := json.Marshal(map[string]any{"metadata": map[string]any{"annotations": nulls}})
	return client.RawPatch(types.MergePatchType, data)
}

// BMCAddressesAnnotation, BMCInsecureTransportAnnotation and
// BMCCASecretAnnotation live on the Secret a PhysicalHost's
// redfishConnection.credentialsSecretRef names, never on the host (D-030,
// SEC-16; D-033, SEC-17). The Secret's credentials are sent only to a host
// whose redfishConnection.address hostname BMCAddressesAnnotation lists, only
// over verified TLS unless BMCInsecureTransportAnnotation is "true", and, for a
// host with a caBundleSecretRef, only if BMCCASecretAnnotation names that same
// CA Secret (resolveBMCAccess). They sit on the Secret because only someone who
// may write that Secret should decide where its credentials go; anyone who may
// patch a PhysicalHost can already choose its address and its CA.
//
// BMCAddressesAnnotation's value is a comma- and/or whitespace-separated list of
// IP addresses, CIDRs (matched against IP addresses only), hostnames (matched
// exactly, case-insensitively) and *.suffix wildcards (one or more labels under
// the suffix, never the suffix itself). Matching is literal; a listed name is
// resolved only when the client connects, as an absolute DNS name without the
// pod's search path (D-032), so an in-cluster name must be fully qualified.
// CIDRs wider than /8 (IPv4) or /32 (IPv6), wildcards over a public suffix, and
// a single malformed entry each make the annotation authorise no address at
// all.
//
// BMCCASecretAnnotation's value is the name of one Secret in the same
// namespace, compared exactly with caBundleSecretRef. Hosts without a
// caBundleSecretRef do not consult it.
const (
	BMCAddressesAnnotation         = "beskar7.infrastructure.cluster.x-k8s.io/bmc-addresses"
	BMCInsecureTransportAnnotation = "beskar7.infrastructure.cluster.x-k8s.io/bmc-insecure-transport"
	BMCCASecretAnnotation          = "beskar7.infrastructure.cluster.x-k8s.io/bmc-ca-secret"
)

// NetworkDataHostAnnotation lives on the Secret a PhysicalHost's
// spec.networkDataSecretRef names, and its value must be that host's name, or
// the Secret is not served (contract v4.3 §4.6). It sits on the Secret for the
// same reason as BMCCASecretAnnotation: anyone who may patch a PhysicalHost
// could otherwise point it at any Secret in the namespace and have its bytes
// served to whoever holds the host's token.
const NetworkDataHostAnnotation = "beskar7.infrastructure.cluster.x-k8s.io/network-data-host"

// NetworkDataConsumerAnnotation is optional and lives on the same Secret as
// NetworkDataHostAnnotation. When set, its value must equal the UID in the
// host's spec.consumerRef, or the Secret is not served while the host is
// claimed. It binds the Secret to one claim, not only to the host, so a host
// reclaimed before its Secret is rendered again never boots with the network
// of the previous claim. Unclaimed hosts do not consult it, and a Secret
// without it behaves as before.
const NetworkDataConsumerAnnotation = "beskar7.infrastructure.cluster.x-k8s.io/network-data-consumer"

// NodeProviderIDAnnotation on a CAPI Cluster mirrors Beskar7Cluster.spec.setNodeProviderID.
// ClusterCache's filter only sees the Cluster, so the switch has to live on it;
// the Beskar7Cluster controller owns the annotation and removes it when the switch is off.
const (
	NodeProviderIDAnnotation      = "beskar7.infrastructure.cluster.x-k8s.io/set-node-provider-id"
	NodeProviderIDAnnotationValue = "true"
)

// BootstrapURLAnnotation is retired. Releases before it signalled the per-host
// bootstrap URL through it: the Beskar7Machine controller computed the URL and
// annotated the PhysicalHost with it, and the PhysicalHost controller copied the
// value into Status.Bootstrap.URL without checking who had written it, so anyone
// allowed to patch a PhysicalHost could put any URL in that status field. The
// PhysicalHost controller now derives the URL itself, from --bootstrap-url-base
// and the host's namespace and name (mirrorBootstrapCredentials). Nothing in the
// manager writes the annotation; the controller removes one on sight without
// reading it (dropRetiredAnnotations), and the key stays defined only so it can.
const BootstrapURLAnnotation = "infrastructure.cluster.x-k8s.io/bootstrap-url"

// BootstrapTokenAnnotation and BootNonceAnnotation are retired (D-029). Releases
// before D-029 signalled the hash and expiry of a freshly minted bearer token
// and boot nonce through them, and the PhysicalHost controller copied both into
// Status.Bootstrap, which the callback server trusted, so anyone allowed to
// patch a PhysicalHost could forge callback credentials (SEC-12). Nothing in
// the manager writes them: the credentials live only in the per-host
// bootstrap-token Secret. The PhysicalHost controller removes either one on
// sight without reading it (dropRetiredAnnotations); the keys stay
// defined only so it can.
const (
	BootstrapTokenAnnotation = "infrastructure.cluster.x-k8s.io/bootstrap-token"
	BootNonceAnnotation      = "infrastructure.cluster.x-k8s.io/boot-nonce"
)

// InspectionResultAnnotation is set by the inspection HTTP handler on a PhysicalHost
// to signal that a validated InspectionReport has been stored on a ConfigMap in the
// host's namespace. The PhysicalHost controller reads this annotation, fetches the
// referenced ConfigMap, persists the report to Status.InspectionReport + transitions
// Status.InspectionPhase to Complete, deletes the ConfigMap, and clears the
// annotation. Closes BUG-1 fully via D-005.
//
// Value: the metadata.name of the ConfigMap (always in the same namespace as the
// PhysicalHost).
//
// Like the two below, it counts only with the binding the handler writes in the
// sibling annotation callbackBindingAnnotation(InspectionResultAnnotation)
// (D-034); the binding of this one also covers the report.json the ConfigMap holds.
const InspectionResultAnnotation = "infrastructure.cluster.x-k8s.io/inspection-result-ref"

// ProvisionedRequestAnnotation is set by the provisioned HTTP handler on a PhysicalHost
// to signal that the inspector has completed OS deployment and the host is ready.
// The PhysicalHost controller reads this annotation, transitions State from Deploying
// to Ready, and clears the annotation once status shows Ready, so it is not acted on
// twice (D-015). On a claimed host that is still Inspecting it leaves the annotation in
// place until the host is Deploying, and clears it without a transition if the host goes
// anywhere else (applyProvisionedRequestAnnotation).
//
// Value: "provisioned" — a fixed string, no data payload.
// The authenticated POST itself is the signal; the body is advisory only (D-015).
// The reconciler acts on it only with its binding (callback_binding.go, D-034).
const ProvisionedRequestAnnotation = "infrastructure.cluster.x-k8s.io/provisioned-request"

// ProvisionFailedRequestAnnotation is set by the provision-failed HTTP handler on a
// PhysicalHost to signal that the inspector encountered a fatal error during OS
// deployment (image fetch, digest-verify, whole-disk write, or COS_OEM inject) and
// the deploy cannot proceed. The PhysicalHost controller reads this annotation,
// transitions State to Error, sets Status.ErrorMessage to the sanitized failure
// message, and clears the annotation so it is not acted on twice (v4.1). On a claimed
// host that is still Inspecting it leaves the annotation in place until the host is
// Deploying, and clears it without a transition if the host goes anywhere else
// (applyProvisionFailedRequestAnnotation).
//
// Value: a sanitized human-readable failure reason (≤256 chars, control-chars stripped,
// prefixed with "inspector reported deploy failure: "). The authenticated POST itself is
// the failure signal; the reason is advisory only and MUST be treated as untrusted input.
// The reconciler acts on it only with its binding (callback_binding.go, D-034).
const ProvisionFailedRequestAnnotation = "infrastructure.cluster.x-k8s.io/provision-failed-request"

// CleanedRequestAnnotation carries the inspector's bound /cleaned report; value "cleaned".
const CleanedRequestAnnotation = "infrastructure.cluster.x-k8s.io/cleaned-request"

// CleanFailedRequestAnnotation carries the inspector's bound /clean-failed report; value the sanitized reason.
const CleanFailedRequestAnnotation = "infrastructure.cluster.x-k8s.io/clean-failed-request"
