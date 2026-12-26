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
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strings"
	"time"

	infrav1 "github.com/beskar7/beskar7/api/v1beta2"
	"github.com/beskar7/beskar7/internal/auth"
	"github.com/go-logr/logr"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/cluster-api/util"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
)

// The per-host bootstrap-token Secret is the only source of the credentials
// the callback server checks (D-029). The Beskar7Machine controller writes it
// when it mints; the bearer verifier and the /boot handler read it; the
// PhysicalHost controller mirrors its hashes and expiries into
// Status.Bootstrap for operators and tooling, and nothing reads that mirror to
// authenticate. Only a Secret writer can change what authenticates, and a
// Secret writer in the namespace already controls its bootstrap data.

// Data keys of the per-host bootstrap-token Secret. The plaintext keys are also
// read by the operator's boot service (docs/ipxe-setup.md).
const (
	bootstrapTokenSecretKey = "plaintext-token"
	bootNonceSecretKey      = "plaintext-boot-nonce"
	// The expiries are written by the manager when it mints. A credential
	// whose expiry is missing or unparseable never verifies.
	bootstrapTokenIssuedAtSecretKey  = "token-issued-at"
	bootstrapTokenExpiresAtSecretKey = "token-expires-at"
	bootNonceExpiresAtSecretKey      = "boot-nonce-expires-at"
	// bootstrapConsumerSecretKey names the Beskar7Machine the credentials were
	// minted for. A callback authenticates only while the host's ConsumerRef
	// names that same machine. The binding is by name, not UID, because
	// clusterctl move recreates the Beskar7Machine with a new UID.
	bootstrapConsumerSecretKey = "consumer"
	// bootstrapConsumerUIDSecretKey is the UID of that machine. The mint reads
	// it, so that a Beskar7Machine recreated under the same name is a new claim
	// and gets fresh credentials (contract §12) instead of inheriting the
	// earlier machine's; verification reads it for a pool claim.
	bootstrapConsumerUIDSecretKey = "consumer-uid"
	// bootstrapConsumerNamespaceSecretKey is that machine's namespace; absent means the host's own (before pools).
	bootstrapConsumerNamespaceSecretKey = "consumer-namespace"
	// bootstrapPurposeSecretKey names what the credentials may do (credentialPurpose*).
	bootstrapPurposeSecretKey = "purpose"
	// bootstrapRunIDSecretKey is the onboarding run inspect credentials are bound to (status.inspection.runID).
	bootstrapRunIDSecretKey = "run-id"
	// cleaningImageURLSecretKey holds --cleaning-image-url so the /boot handler needs no flag of its own.
	cleaningImageURLSecretKey = "cleaning-image-url"
	// inspectImageURLSecretKey holds the spec.inspection.imageURL an onboarding run was minted with.
	inspectImageURLSecretKey = "inspect-image-url"
	// runEndedTokenHashSecretKey holds the hash of the token whose run is over (runEnded). It names the token,
	// so a value an older controller left behind when it minted says nothing about the new one.
	runEndedTokenHashSecretKey = "run-ended-token-hash"
)

// Purposes of the credentials in a bootstrap-token Secret.
const (
	// credentialPurposeProvision is a purpose a claim's credentials may carry, read as a claim's but not
	// written yet: v0.14 refuses it, so a later release switches the write to it.
	credentialPurposeProvision = "provision"
	// credentialPurposeUnset is the purpose a claim's credentials are written with, as v0.14 wrote them,
	// so a rollback to it or a v0.14 callback-only instance still serves a run in flight; see forProvision.
	credentialPurposeUnset = ""
	// credentialPurposeClean is the purpose of credentials minted for a cleaning run.
	credentialPurposeClean = "clean"
	// credentialPurposeInspect is the purpose of credentials minted for an onboarding run.
	credentialPurposeInspect = "inspect"
)

// bootstrapTokenSecretName returns the deterministic name of the per-host
// Secret holding the callback credentials (D-006).
func bootstrapTokenSecretName(hostName string) string {
	return hostName + "-bootstrap-token"
}

// bootstrapCredentials is the content of a host's bootstrap-token Secret. A zero
// time means the Secret carries no parseable value for it.
type bootstrapCredentials struct {
	token          string
	tokenIssuedAt  time.Time
	tokenExpiresAt time.Time
	nonce          string
	nonceExpiresAt time.Time
	consumer       string
	consumerUID    string
	purpose        string
	cleaningImage  string
	inspectImage   string
	consumerNS     string
	runID          string
	runEndedHash   string
}

// consumerKey is the machine the credentials are bound to; a missing namespace means host's own.
func (c bootstrapCredentials) consumerKey(host *infrav1.PhysicalHost) types.NamespacedName {
	ns := c.consumerNS
	if ns == "" {
		ns = host.Namespace
	}
	return types.NamespacedName{Namespace: ns, Name: c.consumer}
}

// readBootstrapCredentials parses secret, which may be nil.
func readBootstrapCredentials(secret *corev1.Secret) bootstrapCredentials {
	if secret == nil {
		return bootstrapCredentials{}
	}
	return bootstrapCredentials{
		token:          string(secret.Data[bootstrapTokenSecretKey]),
		tokenIssuedAt:  parseCredentialTime(secret.Data[bootstrapTokenIssuedAtSecretKey]),
		tokenExpiresAt: parseCredentialTime(secret.Data[bootstrapTokenExpiresAtSecretKey]),
		nonce:          string(secret.Data[bootNonceSecretKey]),
		nonceExpiresAt: parseCredentialTime(secret.Data[bootNonceExpiresAtSecretKey]),
		consumer:       string(secret.Data[bootstrapConsumerSecretKey]),
		consumerUID:    string(secret.Data[bootstrapConsumerUIDSecretKey]),
		purpose:        string(secret.Data[bootstrapPurposeSecretKey]),
		cleaningImage:  string(secret.Data[cleaningImageURLSecretKey]),
		inspectImage:   string(secret.Data[inspectImageURLSecretKey]),
		consumerNS:     string(secret.Data[bootstrapConsumerNamespaceSecretKey]),
		runID:          string(secret.Data[bootstrapRunIDSecretKey]),
		runEndedHash:   string(secret.Data[runEndedTokenHashSecretKey]),
	}
}

// writeTo stores c in secret's data, removing the key of every empty field and
// leaving keys it does not own alone.
func (c bootstrapCredentials) writeTo(secret *corev1.Secret) {
	if secret.Data == nil {
		secret.Data = map[string][]byte{}
	}
	put := func(key, value string) {
		if value == "" {
			delete(secret.Data, key)
			return
		}
		secret.Data[key] = []byte(value)
	}
	put(bootstrapTokenSecretKey, c.token)
	put(bootstrapTokenIssuedAtSecretKey, formatCredentialTime(c.tokenIssuedAt))
	put(bootstrapTokenExpiresAtSecretKey, formatCredentialTime(c.tokenExpiresAt))
	put(bootNonceSecretKey, c.nonce)
	put(bootNonceExpiresAtSecretKey, formatCredentialTime(c.nonceExpiresAt))
	put(bootstrapConsumerSecretKey, c.consumer)
	put(bootstrapConsumerUIDSecretKey, c.consumerUID)
	put(bootstrapConsumerNamespaceSecretKey, c.consumerNS)
	put(bootstrapPurposeSecretKey, c.purpose)
	put(cleaningImageURLSecretKey, c.cleaningImage)
	put(inspectImageURLSecretKey, c.inspectImage)
	put(bootstrapRunIDSecretKey, c.runID)
	put(runEndedTokenHashSecretKey, c.runEndedHash)
}

// forProvision reports whether c was minted for a claim. A claim's Secret is
// written with no purpose (as v0.14 wrote it), and counts only with a
// consumer, so a missing purpose alone never grants a claim's routes. A
// "provision" purpose counts too, which a later release will write.
func (c bootstrapCredentials) forProvision() bool {
	switch c.purpose {
	case credentialPurposeProvision:
		return true
	case credentialPurposeUnset:
		return c.consumer != ""
	default:
		return false
	}
}

// forCleaning reports whether c was minted for a cleaning run.
func (c bootstrapCredentials) forCleaning() bool {
	return c.purpose == credentialPurposeClean
}

// forInspection reports whether c was minted for an onboarding run.
func (c bootstrapCredentials) forInspection() bool {
	return c.purpose == credentialPurposeInspect
}

// tokenValid reports whether c holds a bearer token that has an expiry and
// has not reached it.
func (c bootstrapCredentials) tokenValid(now time.Time) bool {
	return c.token != "" && !c.tokenExpiresAt.IsZero() && now.Before(c.tokenExpiresAt)
}

// runEnded reports whether the run c's token was minted for is over
// (cutBootstrapTokenSecret). The token then opens only /provisioned and
// /provision-failed, which the inspector may still be retrying (#369).
func (c bootstrapCredentials) runEnded() bool {
	return auth.Verify(c.token, c.runEndedHash)
}

// nonceValid reports whether c holds a boot nonce that has an expiry and has
// not reached it. Whether it has been consumed is a separate question
// (bootNonceConsumed).
func (c bootstrapCredentials) nonceValid(now time.Time) bool {
	return c.nonce != "" && !c.nonceExpiresAt.IsZero() && now.Before(c.nonceExpiresAt)
}

// parseCredentialTime parses an RFC 3339 time from the Secret, returning the
// zero time for a missing or malformed value so that the credential it
// belongs to fails closed.
func parseCredentialTime(raw []byte) time.Time {
	if len(raw) == 0 {
		return time.Time{}
	}
	t, err := time.Parse(time.RFC3339, string(raw))
	if err != nil {
		return time.Time{}
	}
	return t
}

// formatCredentialTime is parseCredentialTime's inverse; the zero time is "".
func formatCredentialTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

// bootstrapSecretOwnedBy reports whether secret's controller reference names
// host by UID: whether it is the Secret the manager created for this host
// object.
//
// The name is deterministic, so anyone allowed to create Secrets in the
// namespace can put one there first, and a Secret a deleted host of the same
// name left behind still sits there until garbage collection removes it.
// Neither is the host's (D-031). The UID, not the name, is what tells them
// apart. clusterctl move rewrites ownerRef UIDs to the recreated owner's, so a
// moved Secret is still the moved host's.
func bootstrapSecretOwnedBy(secret *corev1.Secret, host *infrav1.PhysicalHost) bool {
	if host.UID == "" {
		return false
	}
	owner := metav1.GetControllerOf(secret)
	return owner != nil && owner.UID == host.UID
}

// errBootstrapSecretNotOwned is returned when the Secret under a host's
// bootstrap-token name is not the host's (bootstrapSecretOwnedBy). The
// controller never takes such a Secret over.
var errBootstrapSecretNotOwned = errors.New("bootstrap-token Secret is not owned by its PhysicalHost")

// errBootstrapSecretUnreadable is returned (wrapped with the cause) when the
// Secret under a host's bootstrap-token name could not be read for a reason
// other than not existing. Unlike every other failure of
// boundBootstrapCredentials it says nothing about the credentials, so a caller
// that has to decide something permanent from them waits instead.
var errBootstrapSecretUnreadable = errors.New("bootstrap-token Secret could not be read")

// boundBootstrapCredentials returns the credentials in host's bootstrap-token
// Secret together with the Beskar7Machine they are bound to, but only while
// host is claimed and its claim names that machine: host.Spec.ConsumerRef must
// resolve to a Beskar7Machine in host's own namespace, or in a namespace the
// claim's pool still grants and that proves the claim (resolveConsumer), whose
// name, and for a pool claim UID, is the Secret's consumer. The Secret itself
// must be the host's (bootstrapSecretOwnedBy).
//
// A host nobody claims, a claim naming a different machine than the one the
// credentials were minted for (a re-pointed ConsumerRef, or a re-claim the new
// machine has not minted for yet), a Secret written before the binding
// existed, and a Secret the host does not own all fail here, so none of them
// authenticates a callback. The error is for server-side logs only and
// carries no credential material.
func boundBootstrapCredentials(ctx context.Context, c claimReader, host *infrav1.PhysicalHost) (bootstrapCredentials, types.NamespacedName, error) {
	consumer, ok, err := resolveConsumer(ctx, c, host)
	if err != nil {
		return bootstrapCredentials{}, types.NamespacedName{},
			fmt.Errorf("resolve the consumer of host %s/%s: %w", host.Namespace, host.Name, err)
	}
	if !ok {
		return bootstrapCredentials{}, types.NamespacedName{}, fmt.Errorf("host %s/%s has no valid Beskar7Machine consumer", host.Namespace, host.Name)
	}
	creds, err := readOwnedCredentials(ctx, c, host)
	if err != nil {
		return bootstrapCredentials{}, types.NamespacedName{}, err
	}
	name := bootstrapTokenSecretName(host.Name)
	if !creds.forProvision() {
		return bootstrapCredentials{}, types.NamespacedName{},
			fmt.Errorf("bootstrap-token Secret %s holds credentials for a %q run, not a claim", name, creds.purpose)
	}
	if creds.consumer == "" || creds.consumerKey(host) != consumer.key ||
		(consumer.uid != "" && creds.consumerUID != string(consumer.uid)) {
		return bootstrapCredentials{}, types.NamespacedName{},
			fmt.Errorf("bootstrap-token Secret %s is not bound to the host's current consumer", name)
	}
	return creds, consumer.key, nil
}

// readOwnedCredentials reads host's bootstrap-token Secret, refusing one the host does not own.
func readOwnedCredentials(ctx context.Context, c client.Reader, host *infrav1.PhysicalHost) (bootstrapCredentials, error) {
	secret := &corev1.Secret{}
	key := types.NamespacedName{Namespace: host.Namespace, Name: bootstrapTokenSecretName(host.Name)}
	if err := c.Get(ctx, key, secret); err != nil {
		if !apierrors.IsNotFound(err) {
			return bootstrapCredentials{}, fmt.Errorf("get bootstrap-token Secret %s: %w: %w", key.Name, errBootstrapSecretUnreadable, err)
		}
		return bootstrapCredentials{}, fmt.Errorf("get bootstrap-token Secret %s: %w", key.Name, err)
	}
	if !bootstrapSecretOwnedBy(secret, host) {
		return bootstrapCredentials{}, fmt.Errorf("%w: %s", errBootstrapSecretNotOwned, key.Name)
	}
	return readBootstrapCredentials(secret), nil
}

// errNotCleaning is returned by boundCleaningCredentials for a host that is not
// in a cleaning run.
var errNotCleaning = errors.New("host is not in a cleaning run")

// boundCleaningCredentials returns the cleaning credentials of an unclaimed
// Cleaning host; it and boundBootstrapCredentials never accept each other's.
func boundCleaningCredentials(ctx context.Context, c client.Reader, host *infrav1.PhysicalHost) (bootstrapCredentials, error) {
	if host.Spec.ConsumerRef != nil || host.Status.State != infrav1.StateCleaning {
		return bootstrapCredentials{}, fmt.Errorf("%w: %s/%s", errNotCleaning, host.Namespace, host.Name)
	}
	creds, err := readOwnedCredentials(ctx, c, host)
	if err != nil {
		return bootstrapCredentials{}, err
	}
	if !creds.forCleaning() || creds.consumer != "" {
		name := bootstrapTokenSecretName(host.Name)
		return bootstrapCredentials{}, fmt.Errorf("bootstrap-token Secret %s holds no cleaning credentials", name)
	}
	return creds, nil
}

// errNotOnboarding is returned by boundInspectCredentials for a host that is not booting an onboarding run.
var errNotOnboarding = errors.New("host is not booting an onboarding run")

// boundInspectCredentials returns the inspect credentials of an unclaimed host
// booting an onboarding run, bound to the run in status.inspection.runID. It is
// what a callback is checked against, so nothing gets in once the run is over.
// It and boundBootstrapCredentials never accept each other's.
func boundInspectCredentials(ctx context.Context, c client.Reader, host *infrav1.PhysicalHost) (bootstrapCredentials, error) {
	if host.Status.State != infrav1.StateOnboarding || host.OnboardingPhase() != infrav1.InspectionPhaseBooting {
		return bootstrapCredentials{}, fmt.Errorf("%w: %s/%s", errNotOnboarding, host.Namespace, host.Name)
	}
	return inspectRunCredentials(ctx, c, host)
}

// errNoOnboardingRun is returned by inspectRunCredentials for a claimed host or one with no run ID.
var errNoOnboardingRun = errors.New("host has no onboarding run")

// inspectRunCredentials returns the inspect credentials of an unclaimed host
// bound to the run in status.inspection.runID, in any phase. A signal is
// checked against it: the handler accepted the signal while the run was
// booting, and the run may have ended since.
func inspectRunCredentials(ctx context.Context, c client.Reader, host *infrav1.PhysicalHost) (bootstrapCredentials, error) {
	runID := host.InspectionRunID()
	if host.Spec.ConsumerRef != nil || runID == "" {
		return bootstrapCredentials{}, fmt.Errorf("%w: %s/%s", errNoOnboardingRun, host.Namespace, host.Name)
	}
	creds, err := readOwnedCredentials(ctx, c, host)
	if err != nil {
		return bootstrapCredentials{}, err
	}
	name := bootstrapTokenSecretName(host.Name)
	if !creds.forInspection() || creds.consumer != "" {
		return bootstrapCredentials{}, fmt.Errorf("bootstrap-token Secret %s holds no inspect credentials", name)
	}
	if creds.runID != runID {
		return bootstrapCredentials{},
			fmt.Errorf("bootstrap-token Secret %s is not bound to the host's current onboarding run", name)
	}
	return creds, nil
}

// writeCredentialsParams is the input of writeBootstrapCredentialsSecret.
type writeCredentialsParams struct {
	Client client.Client
	Scheme *runtime.Scheme
	Host   *infrav1.PhysicalHost
	// Existing is the Secret Creds were computed from, or nil when there was none.
	Existing *corev1.Secret
	Creds    bootstrapCredentials
}

// writeBootstrapCredentialsSecret stores Creds in the host's bootstrap-token Secret
// in one write. It updates Existing at the resourceVersion it was read at, or
// creates the Secret, so a write computed from a stale read fails instead of
// replacing a newer one. The Secret is owned by the PhysicalHost (GC'd with it,
// D-006). An existing Secret the host does not own is refused with
// errBootstrapSecretNotOwned, never adopted (D-031): SetControllerReference
// alone would take over one nobody controls, and one a deleted host of the same
// name controlled. Neither plaintext is ever logged.
func writeBootstrapCredentialsSecret(ctx context.Context, params writeCredentialsParams) error {
	host := params.Host
	if params.Existing != nil && !bootstrapSecretOwnedBy(params.Existing, host) {
		return fmt.Errorf("%w: %s", errBootstrapSecretNotOwned, params.Existing.Name)
	}
	secret := params.Existing
	if secret == nil {
		secret = &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{
				Name:      bootstrapTokenSecretName(host.Name),
				Namespace: host.Namespace,
			},
			Type: corev1.SecretTypeOpaque,
		}
	}
	if secret.Labels == nil {
		secret.Labels = map[string]string{}
	}
	secret.Labels[inspectionResultLabelOwnedBy] = inspectionResultOwnerValue
	secret.Labels[inspectionResultLabelHost] = host.Name
	if err := controllerutil.SetControllerReference(host, secret, params.Scheme); err != nil {
		return fmt.Errorf("set controller reference on bootstrap-token Secret: %w", err)
	}
	params.Creds.writeTo(secret)
	if params.Existing == nil {
		return params.Client.Create(ctx, secret)
	}
	return params.Client.Update(ctx, secret)
}

// verifyBootNonce reports whether nonce is the unexpired boot nonce creds
// holds. The comparison is sha256(nonce) against sha256(creds.nonce) in
// constant time (auth.Verify).
//
// Deliberately does NOT check the consume record — that check belongs in the
// consume path so the already-consumed branch can render identical content.
func verifyBootNonce(nonce string, creds bootstrapCredentials, now time.Time) bool {
	if !creds.nonceValid(now) {
		return false
	}
	return auth.Verify(nonce, auth.Hash(creds.nonce))
}

// bootNonceConsumed reports whether the consume record in bs names the boot
// nonce whose hash is nonceHash (D-010).
//
// The record is never cleared: Status.Bootstrap outlives a claim, and the
// nonce the next claim mints sits next to the record of the one before.
// Telling the two apart by hash is what keeps that new nonce unconsumed until
// its own first fetch.
//
// A record without a hash, written by a handler from before the record named
// one, is not attributed to the current nonce here, so the next fetch records
// its consume afresh. The Beskar7Machine reads such a record the other way
// (bootNonceConsumeUnattributed): it never reuses a nonce the record might
// describe.
func bootNonceConsumed(bs *infrav1.BootstrapStatus, nonceHash string) bool {
	return bs != nil && bs.BootNonceConsumedAt != nil &&
		nonceHash != "" && bs.BootNonceConsumedHash == nonceHash
}

// bootNonceConsumeUnattributed reports whether bs carries a consume record that
// does not say which nonce it consumed: one written by a /boot handler from
// before BootNonceConsumedHash existed, which may describe the current nonce or
// an earlier one.
func bootNonceConsumeUnattributed(bs *infrav1.BootstrapStatus) bool {
	return bs != nil && bs.BootNonceConsumedAt != nil && bs.BootNonceConsumedHash == ""
}

// bootNonceClientHash identifies clientIP as the client that consumed nonce,
// for the consume record (BootNonceConsumedClientHash): the hex HMAC-SHA256 of
// the address, keyed with the nonce. Keyed, because a plain hash of an IPv4
// address is reversed by trying all 2^32 of them, and status is readable by
// far more people than the Secret is.
func bootNonceClientHash(nonce, clientIP string) string {
	if ip := net.ParseIP(clientIP); ip != nil {
		clientIP = ip.String()
	}
	mac := hmac.New(sha256.New, []byte(nonce))
	mac.Write([]byte(clientIP))
	return hex.EncodeToString(mac.Sum(nil))
}

// bootNonceRetryAllowed reports whether the consume record in bs lets the
// consumed nonce be served once more to the client clientHash identifies:
// only the client that consumed it, and only within auth.BootNonceRetryWindow
// of the consume (D-031). The caller has already established that the record
// names the nonce (bootNonceConsumed). A record that names no client, written
// before D-031, allows nobody.
func bootNonceRetryAllowed(bs *infrav1.BootstrapStatus, clientHash string, now time.Time) bool {
	if bs == nil || bs.BootNonceConsumedAt == nil || bs.BootNonceConsumedClientHash == "" {
		return false
	}
	if subtle.ConstantTimeCompare([]byte(bs.BootNonceConsumedClientHash), []byte(clientHash)) != 1 {
		return false
	}
	return now.Before(bs.BootNonceConsumedAt.Add(auth.BootNonceRetryWindow))
}

// mirrorBootstrapCredentials copies the hashes and lifetimes of the credentials
// in the host's bootstrap-token Secret into Status.Bootstrap, for operators and
// tooling (hack/smoke, cmd/mock-inspector) to read, and publishes the host's
// bootstrap URL with them. It is a mirror and never an input to authentication:
// the bearer verifier and /boot read the Secret itself (D-029).
// SetupWithManager maps a change to the Secret onto this host, so the mirror
// follows the Secret.
//
// The URL is not copied from anywhere: the reconciler derives it from its
// BootstrapURLBase and the host's namespace and name. It appears in the pass
// that mirrors live credentials, so it is never published before the hashes it
// belongs with, and an annotation cannot supply or change it.
//
// A Secret with no consumer binding was written before D-029 and is left
// unmirrored: it authenticates nothing (boundBootstrapCredentials), so there is
// no live credential to show, and status keeps what the release that wrote it
// put there until the next claim mints fresh credentials over the Secret. A
// missing Secret clears the hashes and lifetimes and leaves the URL, which
// names the host and not a claim, like the consume record the /boot handler
// owns (D-010). The plaintexts never leave the Secret.
func (r *PhysicalHostReconciler) mirrorBootstrapCredentials(ctx context.Context, logger logr.Logger, physicalHost *infrav1.PhysicalHost) {
	secret := &corev1.Secret{}
	key := types.NamespacedName{Namespace: physicalHost.Namespace, Name: bootstrapTokenSecretName(physicalHost.Name)}
	var creds bootstrapCredentials
	if err := r.Get(ctx, key, secret); err != nil {
		if !apierrors.IsNotFound(err) {
			logger.Error(err, "Failed to read the bootstrap-token Secret to mirror it into status", "secret", key.Name)
			return
		}
		if physicalHost.Status.Bootstrap == nil {
			return
		}
	} else {
		creds = readBootstrapCredentials(secret)
		if !creds.forProvision() && !creds.forCleaning() && !creds.forInspection() {
			return
		}
	}

	setBootstrapMirror(physicalHost, creds)
	if creds.consumer != "" && r.BootstrapURLBase != "" {
		physicalHost.Status.Bootstrap.URL = bootstrapURL(r.BootstrapURLBase, physicalHost)
	}
}

// setBootstrapMirror copies the hashes and lifetimes of creds into Status.Bootstrap.
func setBootstrapMirror(host *infrav1.PhysicalHost, creds bootstrapCredentials) {
	if host.Status.Bootstrap == nil {
		host.Status.Bootstrap = &infrav1.BootstrapStatus{}
	}
	bs := host.Status.Bootstrap
	bs.TokenHash = mirroredHash(creds.token)
	bs.IssuedAt = mirroredTime(creds.tokenIssuedAt)
	bs.ExpiresAt = mirroredTime(creds.tokenExpiresAt)
	bs.BootNonceHash = mirroredHash(creds.nonce)
	bs.BootNonceExpiresAt = mirroredTime(creds.nonceExpiresAt)
}

// bootstrapURL is where the host fetches its bootstrap data from the callback
// server at base: the route GET /api/v1/bootstrap/{namespace}/{hostName}.
func bootstrapURL(base string, host *infrav1.PhysicalHost) string {
	return fmt.Sprintf("%s/api/v1/bootstrap/%s/%s", strings.TrimRight(base, "/"), host.Namespace, host.Name)
}

func mirroredHash(plaintext string) string {
	if plaintext == "" {
		return ""
	}
	return auth.Hash(plaintext)
}

func mirroredTime(t time.Time) *metav1.Time {
	if t.IsZero() {
		return nil
	}
	mt := metav1.NewTime(t)
	return &mt
}

// bootstrapDataSecretKey is the canonical key under which CAPI bootstrap
// providers store user-data in the bootstrap Secret. Defined by the CAPI
// bootstrap-provider contract.
const bootstrapDataSecretKey = "value"

// maxBootstrapDataSize is a defensive cap on bootstrap user-data size. Real
// kubeadm / cloud-init payloads are well under 64 KiB; anything above 1 MiB is
// a sign of operator misconfiguration (e.g. an entire image baked into the
// secret) and we refuse to serve it. The 1 MiB cap also matches
// inspectionMaxBodyBytes — same envelope on both sides of the callback server.
const maxBootstrapDataSize = 1 << 20

// BootstrapHandler serves the bootstrap data Secret bytes for the
// Beskar7Machine that consumes a given PhysicalHost.
//
// Authentication: callers must present "Authorization: Bearer <token>" with the
// unexpired token held in the targeted PhysicalHost's bootstrap-token Secret,
// bound to the Beskar7Machine the host's ConsumerRef names (D-029), and whose
// run is not over. The bearer middleware (auth.RequireBearer +
// newRunTokenVerifier) enforces this before ServeHTTP is invoked. The same bearer token authorises the inspection
// POST and the bootstrap GET on the same host — by design (D-004).
//
// Resolution chain (handler internals):
//
//	PhysicalHost(ns,host)
//	  └─ Spec.ConsumerRef → Beskar7Machine, only the one the host's
//	     bootstrap-token Secret is bound to
//	       └─ OwnerReferences → cluster.x-k8s.io/Machine
//	            └─ Spec.Bootstrap.DataSecretName → Secret
//	                 └─ data["value"] → response body
//
// Every failure path returns the same opaque "404 not found" body so that
// callers cannot use the response to distinguish "host doesn't exist" from
// "host has no consumer" from "secret missing" from "secret has no value
// key". Specific reasons are logged at V(1) only. A machine that has failed
// gets the bearer gate's 401 instead, which ends the inspector's run. The
// single 500 case (oversize secret) is operator-fault, not host-fault.
type BootstrapHandler struct {
	Client client.Client
	Log    logr.Logger
	// HostPools is --enable-host-pools: without it no claim in another namespace is valid.
	HostPools bool
}

// claims is what this handler checks a host's claim with.
func (h *BootstrapHandler) claims() claimReader {
	return claimReader{Reader: h.Client, hostPools: h.HostPools}
}

// ServeHTTP serves the bootstrap data Secret bytes for the host identified by
// the URL path. Authentication has already been validated by the bearer
// middleware before this method runs.
func (h *BootstrapHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	log := h.Log.WithValues("method", r.Method, "namespace", r.PathValue("namespace"), "host", r.PathValue("hostName"), "remote", r.RemoteAddr)
	ctx := r.Context()

	// 1-2. The host, the Beskar7Machine its credentials are bound to, and the
	// token checked again against them (boundCallbackHost). A host in
	// namespace A can never serve namespace B's bootstrap data, and a
	// ConsumerRef re-pointed after the verifier ran cannot reach another
	// machine's data.
	ph, consumerKey, err := boundCallbackHost(h.claims(), r)
	if err != nil {
		log.V(1).Info("bootstrap GET: refused", "err", err.Error())
		http.Error(w, "not found", http.StatusNotFound)
		return
	}

	b7m := &infrav1.Beskar7Machine{}
	if err := h.Client.Get(ctx, consumerKey, b7m); err != nil {
		log.V(1).Info("bootstrap GET: Beskar7Machine lookup failed", "err", err.Error())
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	// A 404 would keep the inspector polling (contract §9.2); a 401 ends its run.
	if failureEndedRun(b7m, ph) {
		log.V(1).Info("bootstrap GET: refused, the Beskar7Machine has failed")
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}

	// The inspector writes the disk on a 200, so it gets one only after the machine accepted its report (contract §4.3).
	if !inspectionAccepted(ph) {
		log.V(1).Info("bootstrap GET: the machine has not accepted this run's inspection report", "state", ph.Status.State)
		http.Error(w, "not found", http.StatusNotFound)
		return
	}

	// A Generic machine is served only to an inspector whose report declared v5 or later, so an older one,
	// which would write the disk and then fail on the missing COS_OEM, never gets that far (contract v5 §4.3).
	if b7m.Spec.EffectiveTargetImageLayout() == infrav1.TargetImageLayoutGeneric && !genericBootstrapAllowed(ph) {
		log.V(1).Info("bootstrap GET: Generic machine and no v5 inspection report for this run yet")
		http.Error(w, "not found", http.StatusNotFound)
		return
	}

	// 3. Walk to the owner CAPI Machine via OwnerReferences.
	machine, err := util.GetOwnerMachine(ctx, h.Client, b7m.ObjectMeta)
	if err != nil {
		log.V(1).Info("bootstrap GET: owner Machine lookup failed", "err", err.Error())
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	if machine == nil {
		log.V(1).Info("bootstrap GET: Beskar7Machine has no owner Machine yet")
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	if machine.Spec.Bootstrap.DataSecretName == nil {
		log.V(1).Info("bootstrap GET: owner Machine has no Spec.Bootstrap.DataSecretName")
		http.Error(w, "not found", http.StatusNotFound)
		return
	}

	// 4. Fetch the bootstrap data Secret. CAPI convention places it in the
	// owner Machine's namespace, which equals the Beskar7Machine's namespace
	// (CAPI controllers reject cross-namespace bootstrap-data secrets).
	secret := &corev1.Secret{}
	secretKey := types.NamespacedName{Namespace: b7m.Namespace, Name: *machine.Spec.Bootstrap.DataSecretName}
	if err := h.Client.Get(ctx, secretKey, secret); err != nil {
		log.V(1).Info("bootstrap GET: bootstrap data Secret lookup failed", "err", err.Error())
		http.Error(w, "not found", http.StatusNotFound)
		return
	}

	// 5. Extract the bytes.
	data, ok := secret.Data[bootstrapDataSecretKey]
	if !ok || len(data) == 0 {
		log.V(1).Info("bootstrap GET: bootstrap data Secret has no usable 'value' key")
		http.Error(w, "not found", http.StatusNotFound)
		return
	}

	// 6. Sanity cap. >1 MiB of bootstrap user-data is operator-fault, not
	// host-fault: differentiate this case with 500 so an oncall sees it
	// distinctly from the 404 chain-walk failures. We never echo the size to
	// the client.
	if len(data) > maxBootstrapDataSize {
		log.Error(nil, "bootstrap GET: bootstrap data Secret exceeds size cap",
			"limit", maxBootstrapDataSize, "size", len(data))
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}

	// 7. Serve the bytes. Cache-Control: no-store so reverse proxies and
	// HTTP-cache-aware clients do not retain bootstrap data on disk. We do
	// not log the bytes nor any digest of them — the manager logs say only
	// that a bootstrap fetch happened, not what it returned.
	if err := writeNoStore(w, data); err != nil {
		// Client disconnect mid-write is the typical case. V(1) — not actionable
		// at INFO. Do not include any bytes-related detail in the log.
		log.V(1).Info("bootstrap GET: response write failed", "err", err.Error())
		return
	}
	log.V(1).Info("bootstrap GET: served bootstrap data")
}
