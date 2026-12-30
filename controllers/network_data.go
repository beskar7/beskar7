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
	"errors"
	"fmt"
	"net/http"

	infrav1 "github.com/beskar7/beskar7/api/v1beta2"
	"github.com/go-logr/logr"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/cluster-api/util/conditions"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// networkDataSecretKey is the key holding the network data in the Secret
// spec.networkDataSecretRef names. Same key as Metal3's networkData Secret.
const networkDataSecretKey = "networkData"

// maxNetworkDataSize caps the served network data. A network-config v2 file
// with bonds, VLANs and routes is a few KiB.
const maxNetworkDataSize = 64 << 10

var (
	errNetworkDataSecretNotFound = errors.New("network data Secret not found")
	errNetworkDataNotAuthorized  = errors.New("network data Secret does not name this host in its " + NetworkDataHostAnnotation + " annotation")
	errNetworkDataInvalid        = errors.New("network data Secret has no usable " + networkDataSecretKey + " value")
	errNetworkDataStale          = errors.New("network data Secret was rendered for another consumer in its " + NetworkDataConsumerAnnotation + " annotation")
)

// loadNetworkData returns the network data bytes for host. It returns nil and
// no error when the host has no spec.networkDataSecretRef. Every refusal wraps
// one of the errNetworkData* errors; any other error is a failed read.
// The Secret is read only in the host's own namespace.
func loadNetworkData(ctx context.Context, c client.Reader, host *infrav1.PhysicalHost) ([]byte, error) {
	name := host.Spec.NetworkDataSecretRef
	if name == "" {
		return nil, nil
	}
	secret := &corev1.Secret{}
	if err := c.Get(ctx, types.NamespacedName{Namespace: host.Namespace, Name: name}, secret); err != nil {
		if apierrors.IsNotFound(err) {
			return nil, fmt.Errorf("%w: %s", errNetworkDataSecretNotFound, name)
		}
		return nil, fmt.Errorf("get network data Secret %s: %w", name, err)
	}
	if secret.Annotations[NetworkDataHostAnnotation] != host.Name {
		return nil, fmt.Errorf("%w: %s", errNetworkDataNotAuthorized, name)
	}
	if !networkDataConsumerMatches(secret, host) {
		return nil, fmt.Errorf("%w: %s", errNetworkDataStale, name)
	}
	data := secret.Data[networkDataSecretKey]
	if len(data) == 0 {
		return nil, fmt.Errorf("%w: %s: key missing or empty", errNetworkDataInvalid, name)
	}
	if len(data) > maxNetworkDataSize {
		return nil, fmt.Errorf("%w: %s: exceeds %d bytes", errNetworkDataInvalid, name, maxNetworkDataSize)
	}
	return data, nil
}

// networkDataConsumerMatches reports whether the Secret's optional consumer
// annotation, when set, names the UID of the machine holding host. An unclaimed
// host passes, so it stays claimable while the Secret still names the old claim.
func networkDataConsumerMatches(secret *corev1.Secret, host *infrav1.PhysicalHost) bool {
	consumer, ok := secret.Annotations[NetworkDataConsumerAnnotation]
	if !ok || host.Spec.ConsumerRef == nil {
		return true
	}
	return consumer != "" && consumer == string(host.Spec.ConsumerRef.UID)
}

// networkDataReason maps a loadNetworkData error to its NetworkDataReady
// reason, or "" for a failed read that says nothing about the Secret.
func networkDataReason(err error) string {
	switch {
	case errors.Is(err, errNetworkDataSecretNotFound):
		return infrav1.NetworkDataSecretNotFoundReason
	case errors.Is(err, errNetworkDataNotAuthorized):
		return infrav1.NetworkDataNotAuthorizedReason
	case errors.Is(err, errNetworkDataInvalid):
		return infrav1.NetworkDataInvalidReason
	case errors.Is(err, errNetworkDataStale):
		return infrav1.NetworkDataStaleReason
	}
	return ""
}

// reconcileNetworkData publishes NetworkDataReady for the host's network data
// Secret, applying the same checks as the /network-data handler. It needs
// nothing from the BMC, so it runs before the BMC is tried.
func (r *PhysicalHostReconciler) reconcileNetworkData(ctx context.Context, logger logr.Logger, host *infrav1.PhysicalHost) {
	if host.Spec.NetworkDataSecretRef == "" {
		conditions.Delete(host, infrav1.NetworkDataReadyCondition)
		return
	}
	_, err := loadNetworkData(ctx, r.Client, host)
	if err == nil {
		setTrue(host, infrav1.NetworkDataReadyCondition, infrav1.NetworkDataAvailableReason)
		return
	}
	reason := networkDataReason(err)
	if reason == "" {
		logger.Error(err, "Network data Secret could not be read, NetworkDataReady left as it is")
		return
	}
	setFalse(host, infrav1.NetworkDataReadyCondition, reason, "%s", err.Error())
}

// hostWaitingForNetworkData reports whether a claimed host must not be booted
// yet because its network data cannot be served: it names a network data
// Secret, and NetworkDataReady is not True for the host's current spec.
//
// Booting anyway would only reach the /network-data endpoint's 409, fail the
// machine, and have its replacement wipe the same host again. Waiting costs
// nothing, and fixing the Secret wakes the host, and through it this machine.
// A condition from an older generation does not count, so a ref changed since
// the host last checked it waits for that check. The 409 still covers a
// Secret that changes after the boot.
func hostWaitingForNetworkData(physicalHost *infrav1.PhysicalHost) bool {
	if physicalHost.Spec.NetworkDataSecretRef == "" {
		return false
	}
	cond := conditions.Get(physicalHost, infrav1.NetworkDataReadyCondition)
	if cond == nil || cond.Status != metav1.ConditionTrue {
		return true
	}
	return cond.ObservedGeneration != physicalHost.Generation
}

// networkDataWaitMessage says why the machine waits, from the host's condition.
func networkDataWaitMessage(physicalHost *infrav1.PhysicalHost) string {
	cond := conditions.Get(physicalHost, infrav1.NetworkDataReadyCondition)
	if cond == nil || cond.Status == metav1.ConditionTrue {
		return "network data Secret " + physicalHost.Spec.NetworkDataSecretRef + " not checked yet"
	}
	return cond.Reason + ": " + cond.Message
}

// networkDataWaitWithheld stands in for the network-data wait on a machine in another namespace.
const networkDataWaitWithheld = "its network data is not ready yet; its details are on the PhysicalHost, ask the host admin"

// networkDataWaitForMachine is the network-data wait b7machine may show. A host in
// another namespace keeps its Secret name and validation message to itself.
func networkDataWaitForMachine(b7machine *infrav1.Beskar7Machine, physicalHost *infrav1.PhysicalHost) string {
	if physicalHost.Namespace != b7machine.Namespace {
		return networkDataWaitWithheld
	}
	return networkDataWaitMessage(physicalHost)
}

// NetworkDataHandler serves the network data Secret bytes of a claimed
// PhysicalHost (contract v4.3 §4.6).
//
// Authentication is the same as /bootstrap: the bearer middleware, then
// boundCallbackHost, so only a token bound to the machine that claims the host
// is served.
//
// Responses:
//   - 200: the "networkData" bytes, verbatim, never parsed.
//   - 401: boundCallbackHost refused the request (the host is gone, its claim
//     moved or its token changed since the bearer check), or the machine is
//     gone or has failed. This is never a 404, because a 404 here installs the
//     host without its network.
//   - 404: only when the host has no spec.networkDataSecretRef. A controller
//     before v4.3 answers 404 too, so the inspector reads both as "no network
//     data".
//   - 409: the ref is set but the Secret is missing, not opted in or invalid.
//     The host must not be installed without the network it was given, so the
//     inspector fails the deploy. NetworkDataReady on the host says why.
//   - 500: the host, its machine, its credentials or the Secret could not be read. The
//     inspector retries it.
type NetworkDataHandler struct {
	Client client.Client
	// APIReader reads the network data Secret straight from the API server, so
	// a Secret that just lost its opt-in is never served from a stale cache
	// (§4.6). Unset, the handler reads through Client.
	APIReader client.Reader
	Log       logr.Logger
	// HostPools is --enable-host-pools: without it no claim in another namespace is valid.
	HostPools bool
}

// claims is what this handler checks a host's claim with.
func (h *NetworkDataHandler) claims() claimReader {
	return claimReader{Reader: h.Client, hostPools: h.HostPools}
}

// secretReader returns the reader the network data Secret is checked with.
func (h *NetworkDataHandler) secretReader() client.Reader {
	if h.APIReader != nil {
		return h.APIReader
	}
	return h.Client
}

// ServeHTTP serves the network data for the host identified by the URL path.
func (h *NetworkDataHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	log := h.Log.WithValues("method", r.Method, "namespace", r.PathValue("namespace"), "host", r.PathValue("hostName"), "remote", r.RemoteAddr)

	ph, consumerKey, err := boundCallbackHost(h.claims(), r)
	if err != nil && callbackReadFailed(err) {
		log.Error(err, "network-data GET: host could not be resolved")
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	if err != nil {
		log.V(1).Info("network-data GET: refused", "err", err.Error())
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}

	b7m := &infrav1.Beskar7Machine{}
	err = h.Client.Get(r.Context(), consumerKey, b7m)
	if client.IgnoreNotFound(err) != nil {
		log.Error(err, "network-data GET: Beskar7Machine could not be read")
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	if err != nil || failureEndedRun(b7m, ph) {
		log.V(1).Info("network-data GET: refused, the Beskar7Machine is gone or has failed")
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}

	if ph.Spec.NetworkDataSecretRef == "" {
		log.V(1).Info("network-data GET: host has no network data")
		http.Error(w, "not found", http.StatusNotFound)
		return
	}

	data, err := loadNetworkData(r.Context(), h.secretReader(), ph)
	if err != nil && networkDataReason(err) != "" {
		log.Info("network-data GET: network data Secret refused", "err", err.Error())
		http.Error(w, "conflict", http.StatusConflict)
		return
	}
	if err != nil {
		log.Error(err, "network-data GET: network data Secret could not be read")
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}

	// The bytes and any digest of them are never logged.
	if err := writeNoStore(w, data); err != nil {
		log.V(1).Info("network-data GET: response write failed", "err", err.Error())
		return
	}
	log.V(1).Info("network-data GET: served network data")
}
