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
	"encoding/base64"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/go-logr/logr"
	"golang.org/x/time/rate"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/cluster-api/util"
	"sigs.k8s.io/controller-runtime/pkg/client"

	infrav1 "github.com/beskar7/beskar7/api/v1beta2"
	"github.com/beskar7/beskar7/internal/auth"
	internalmetrics "github.com/beskar7/beskar7/internal/metrics"
)

const (
	// bootHandlerOpaqueFailureStatus is the HTTP status returned for every /boot
	// failure regardless of cause. Per contract §4.1, callers must not be able to
	// distinguish "host not found", "wrong nonce", "nonce expired", or
	// "nonce consumed" from the response.
	bootHandlerOpaqueFailureStatus = http.StatusNotFound

	// bootHandlerOpaqueFailureBody is the fixed body for all /boot failures.
	bootHandlerOpaqueFailureBody = "not found"

	// bootNonceConsumeMaxRetries is the maximum number of optimistic-lock retries
	// in the consume path. Under normal load a single retry suffices; 3 bounds
	// pathological concurrency without spinning forever.
	bootNonceConsumeMaxRetries = 3

	// bootIPRateLimitRPS is the sustained per-IP request rate allowed on /boot.
	// A single NIC retry fires once per boot; 1 r/s per IP is generous for
	// legitimate retries and blocks scanning.
	bootIPRateLimitRPS = 1.0

	// bootIPRateLimitBurst is the burst capacity per IP. iPXE may retry a
	// chainload a few times on a flaky network; 5 lets a slow NIC burst without
	// triggering the limiter under normal operation.
	bootIPRateLimitBurst = 5

	// bootIPRateLimiterTTL is how long an idle per-IP entry stays in the map
	// before eviction. Prevents unbounded map growth on networks that rotate
	// IP assignments frequently.
	bootIPRateLimiterTTL = 5 * time.Minute

	// kernelCmdlineMaxBytes is the longest command line the inspector's kernel
	// keeps: COMMAND_LINE_SIZE is 2048 on x86_64 and arm64, with the final NUL.
	// Past it the kernel's EFI stub drops whole parameters from the end. One of
	// them is beskar7.disk, and an inspector without a pin writes to the smallest
	// disk, so a line that does not fit is never served. (SEC-10)
	kernelCmdlineMaxBytes = 2047

	// kernelImageName is the last element of the kernel URL. iPXE puts it in
	// front of the parameters when it starts the kernel, so it counts too.
	kernelImageName = "vmlinuz"
)

// BootHandlerConfig carries the operator-supplied configuration needed to
// render the iPXE cmdline. Populated once at SetupCallbackServer time and
// shared (read-only) across all handler invocations; CA re-reads its source on
// every call.
type BootHandlerConfig struct {
	// APIBase is the externally-reachable HTTPS base URL of the callback server,
	// e.g. "https://beskar7.example.com:8082". Rendered into beskar7.api=.
	APIBase string

	// CA returns the PEM-encoded CA certificate the inspector uses to verify the
	// callback TLS certificate, for beskar7.ca= or beskar7.ca-der=. It is called
	// on every render: SetupCallbackServer reads the callback cert dir each time
	// (ca.crt if present, else tls.crt), so the CA handed out follows the
	// certificate the server reloads after a renewal (SEC-14) — with a
	// selfSigned issuer, the default, every renewal changes the CA too.
	CA func() ([]byte, error)

	// TrustedProxies are the networks whose X-Forwarded-For header this handler
	// will believe when attributing a request to a client IP for rate limiting.
	// Empty (the default) means the header is ignored entirely and the peer
	// address is used, which is the only safe default on an ungated route.
	//
	// Set this when the callback server sits behind something that rewrites the
	// source address, otherwise every booting host shares one rate-limit bucket:
	// a LoadBalancer or NodePort Service with the default
	// externalTrafficPolicy: Cluster SNATs to a node IP, and an L4 proxy without
	// PROXY protocol presents its own address. A fleet PXE-booting together —
	// after a power event, say — then starves on a single bucket.
	TrustedProxies []*net.IPNet
}

// ipEntry pairs a rate limiter with the time it was last seen. Used by
// BootHandler to evict stale per-IP entries from the limiter map.
type ipEntry struct {
	limiter  *rate.Limiter
	lastSeen time.Time
}

// BootHandler serves the per-host iPXE boot script.
//
// Auth: the {nonce} path segment is verified constant-time against the boot
// nonce in the host's bootstrap-token Secret, within the expiry stored next to
// it, and only while the host's ConsumerRef names the Beskar7Machine the
// Secret is bound to (D-029). Status.Bootstrap's hashes are a mirror and are
// never read here. NOT bearer-gated — the booting host has no bearer token
// yet; that token is delivered by this endpoint in the rendered cmdline.
//
// On success: records the nonce consumed if it is not yet (D-010), naming the
// client that consumed it, and returns the rendered iPXE script. A later fetch
// with the same nonce (race loser or NIC retry) returns identical content and
// records nothing (§4.1), but only from that same client and only within
// auth.BootNonceRetryWindow of the consume (D-031).
//
// Every failure returns the same opaque response so callers cannot distinguish
// "host not found" from "wrong nonce" from "expired" from "consumed" (§4.1).
//
// Status ownership exception: this handler writes exactly one thing, the
// consume record PhysicalHost.Status.Bootstrap.{BootNonceConsumedAt,
// BootNonceConsumedHash, BootNonceConsumedClientHash}, via a single
// optimistic-locked Status().Patch. This is the sole audited exception to the
// D-005 invariant, recorded as D-010 in docs/decisions/.
//
// INVARIANT (D-005 amendment): grep "client.Status().Update" controllers/*_handler.go
// must remain empty. Only the single audited Status().Patch below is permitted.
type BootHandler struct {
	Client client.Client
	Log    logr.Logger
	Config BootHandlerConfig
	// HostPools is --enable-host-pools: without it no claim in another namespace is valid.
	HostPools bool

	// ipLimiters holds per-source-IP rate limiters. Protected by ipLimitersMu.
	// Entries are evicted after bootIPRateLimiterTTL of inactivity.
	ipLimitersMu sync.Mutex
	ipLimiters   map[string]*ipEntry
}

// claims is what this handler checks a host's claim with.
func (h *BootHandler) claims() claimReader {
	return claimReader{Reader: h.Client, hostPools: h.HostPools}
}

// ServeHTTP handles GET /api/v1/boot/{namespace}/{hostName}/{nonce}.
func (h *BootHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	namespace := r.PathValue("namespace")
	hostName := r.PathValue("hostName")
	// nonce is the capability token; never logged (§4.1).
	nonce := r.PathValue("nonce")

	// Log namespace + host + remote IP + outcome. Never the nonce, token,
	// CA bytes, or rendered script.
	log := h.Log.WithValues("namespace", namespace, "host", hostName, "remote", r.RemoteAddr)

	// Rate-limit per client address before touching the API server. The /boot
	// route is ungated (no bearer token), so this bounds the API-server load a
	// flood can generate and slows scanning of the nonce space. The nonce itself
	// is 256 bits from crypto/rand and single-use, so guessing is infeasible
	// regardless; the limiter is defence in depth, not the primary control.
	//
	// "Client address" is the peer, or the X-Forwarded-For entry when the peer is
	// a configured trusted proxy — see clientIP.
	clientIP := h.clientIP(r)
	if !h.allowIP(clientIP) {
		log.V(1).Info("boot GET: rate-limited", "ip", clientIP)
		internalmetrics.RecordBootRequest(internalmetrics.BootOutcomeRateLimited)
		// 429 so operators can distinguish rate-limit events from opaque 404s.
		http.Error(w, "too many requests", http.StatusTooManyRequests)
		return
	}

	// Empty path values are an opaque failure. The route pattern requires all
	// three segments; this guards against a misconfigured mux.
	if namespace == "" || hostName == "" || nonce == "" {
		log.V(1).Info("boot GET: missing path values")
		h.opaqueFailure(w, internalmetrics.BootOutcomeUnknownHost)
		return
	}

	ctx := r.Context()

	// 1. Get the PhysicalHost. NotFound and other errors are both opaque.
	ph := &infrav1.PhysicalHost{}
	if err := h.Client.Get(ctx, types.NamespacedName{Namespace: namespace, Name: hostName}, ph); err != nil {
		log.V(1).Info("boot GET: PhysicalHost lookup failed", "err", err.Error())
		h.opaqueFailure(w, bootReadOutcome(ctx, err, internalmetrics.BootOutcomeUnknownHost))
		return
	}

	// 2. Verify the nonce against the credentials bound to the host's current
	// claim (D-029): the host must be claimed, its claim must name the
	// Beskar7Machine the Secret was minted for, and the nonce must be the
	// Secret's, unexpired, compared in constant time. Any failure is opaque —
	// no oracle for "unclaimed" vs "bad nonce" vs "expired" vs "consumed".
	creds, consumerKey, err := bootCredentials(ctx, h.claims(), ph)
	if err != nil {
		log.V(1).Info("boot GET: no credentials bound to the host's claim or run", "err", err.Error())
		h.opaqueFailure(w, bootReadOutcome(ctx, err, internalmetrics.BootOutcomeNoCredentials))
		return
	}
	if !verifyBootNonce(nonce, creds, time.Now()) {
		log.V(1).Info("boot GET: nonce verification failed")
		h.opaqueFailure(w, bootNonceOutcome(creds))
		return
	}
	// A PXE boot after the install, from firmware that ignored BootNext, falls through to the disk (§4.1).
	if creds.forProvision() && provisionedReportApplied(ph, creds) {
		log.V(1).Info("boot GET: the host's provisioned report is applied")
		h.opaqueFailure(w, internalmetrics.BootOutcomeProvisioned)
		return
	}

	// 3. Consume the nonce (D-010 — atomic single-use under optimistic lock).
	//
	// If this nonce is already consumed, this is a race loser, a NIC retry, or
	// someone else presenting a nonce they saw. The record must name this
	// nonce: Status.Bootstrap outlives a claim, and the record an earlier nonce
	// left says nothing about one minted after it. A consumed nonce renders
	// again only for the client that consumed it, within
	// auth.BootNonceRetryWindow of the consume (D-031), and then identically
	// (§4.1); anyone else gets the opaque failure. The client is the address
	// the rate limiter keys on, so --trusted-proxies applies to both.
	//
	// D-010: this Status().Patch is the sole audited exception to D-005.
	// The fields written (the consume record) are owned exclusively by this
	// handler; no reconciler writes them, so the BUG-1 last-write-wins hazard
	// does not apply. A Conflict is the desired outcome (the winner consumed;
	// the loser confirms it and renders identically if it is the same client).
	clientHash := bootNonceClientHash(creds.nonce, clientIP)
	outcome := internalmetrics.BootOutcomeServed
	if bootNonceConsumed(ph.Status.Bootstrap, auth.Hash(creds.nonce)) {
		outcome = internalmetrics.BootOutcomeServedAgain
		if !bootNonceRetryAllowed(ph.Status.Bootstrap, clientHash, time.Now()) {
			log.V(1).Info("boot GET: nonce already consumed, and not re-served to this request")
			h.opaqueFailure(w, internalmetrics.BootOutcomeNonceConsumed)
			return
		}
	} else {
		var consumeOK bool
		for attempt := 0; attempt < bootNonceConsumeMaxRetries; attempt++ {
			base := ph.DeepCopy()
			if ph.Status.Bootstrap == nil {
				ph.Status.Bootstrap = &infrav1.BootstrapStatus{}
			}
			now := metav1.NewTime(time.Now())
			ph.Status.Bootstrap.BootNonceConsumedAt = &now
			// verifyBootNonce has matched the nonce to the Secret's.
			ph.Status.Bootstrap.BootNonceConsumedHash = auth.Hash(creds.nonce)
			ph.Status.Bootstrap.BootNonceConsumedClientHash = clientHash

			// Status().Update is FORBIDDEN in handler files (D-005).
			// This single Status().Patch is the audited D-010 exception.
			patchErr := h.Client.Status().Patch(ctx, ph,
				client.MergeFromWithOptions(base, client.MergeFromWithOptimisticLock{}))
			if patchErr == nil {
				consumeOK = true
				break
			}
			if !apierrors.IsConflict(patchErr) {
				log.V(1).Info("boot GET: consume patch failed", "err", patchErr.Error())
				h.opaqueFailure(w, bootErrorOutcome(ctx))
				return
			}
			// Conflict: the object was mutated between our Get and our Patch.
			// Re-Get and re-evaluate.
			fresh := &infrav1.PhysicalHost{}
			if getErr := h.Client.Get(ctx, types.NamespacedName{Namespace: namespace, Name: hostName}, fresh); getErr != nil {
				log.V(1).Info("boot GET: re-get after conflict failed", "err", getErr.Error())
				h.opaqueFailure(w, bootReadOutcome(ctx, getErr, internalmetrics.BootOutcomeUnknownHost))
				return
			}
			ph = fresh

			// The nonce must still be the one bound to the host's claim before
			// anything else is judged: the conflict may come with a newer mint
			// (or a changed claim), and the fresh consume record would then
			// describe that nonce, not this one.
			creds, consumerKey, err = bootCredentials(ctx, h.claims(), ph)
			if err != nil || !verifyBootNonce(nonce, creds, time.Now()) {
				log.V(1).Info("boot GET: nonce no longer valid after conflict re-get")
				outcome := bootNonceOutcome(creds)
				if err != nil {
					outcome = bootReadOutcome(ctx, err, internalmetrics.BootOutcomeNoCredentials)
				}
				h.opaqueFailure(w, outcome)
				return
			}
			// Still this nonce, and a concurrent fetch consumed it first: we
			// lost the race. Render identical content below if that fetch was
			// this client's; otherwise the nonce is spent for us.
			if bootNonceConsumed(ph.Status.Bootstrap, auth.Hash(creds.nonce)) {
				if !bootNonceRetryAllowed(ph.Status.Bootstrap, clientHash, time.Now()) {
					log.V(1).Info("boot GET: lost the consume race to another client")
					h.opaqueFailure(w, internalmetrics.BootOutcomeNonceConsumed)
					return
				}
				outcome = internalmetrics.BootOutcomeServedAgain
				consumeOK = true
				break
			}
		}
		if !consumeOK {
			// Exhausted retries without a durable consume or a confirmed
			// already-consumed state.
			log.V(1).Info("boot GET: consume retries exhausted")
			h.opaqueFailure(w, internalmetrics.BootOutcomeError)
			return
		}
	}

	// 4. Render — ONLY after consume is durable (or already-consumed confirmed).
	// renderBootScript is a pure function of (ph, machine, credentials, config)
	// so the response is byte-identical on the fresh-consume and
	// already-consumed paths.
	//
	// The operator's first-stage iPXE chainload appends ?mac=${net0/mac} by
	// convention so multi-NIC hosts can hint which NIC the inspector should treat
	// as the provisioning interface. The value is optional: single-NIC hosts work
	// without it (the inspector falls back to its own NIC selection heuristic).
	mac := r.URL.Query().Get("mac")
	var script string
	switch {
	case creds.forProvision():
		script, err = h.renderBootScript(ctx, log, ph, consumerKey, creds.token, mac)
	case creds.forCleaning(), creds.forInspection():
		script, err = h.renderRunBootScript(ph, creds, mac)
	default:
		log.V(1).Info("boot GET: credentials carry an unknown purpose", "purpose", creds.purpose)
		h.opaqueFailure(w, internalmetrics.BootOutcomeNoCredentials)
		return
	}
	if err != nil {
		log.V(1).Info("boot GET: render failed", "err", err.Error())
		h.opaqueFailure(w, bootReadOutcome(ctx, err, internalmetrics.BootOutcomeRenderFailed))
		return
	}

	log.Info("boot GET: served iPXE script")
	internalmetrics.RecordBootRequest(outcome)
	w.Header().Set("Content-Type", "text/plain")
	w.WriteHeader(http.StatusOK)
	if _, err := w.Write([]byte(script)); err != nil {
		log.V(1).Info("boot GET: response write failed", "err", err.Error())
	}
}

// provisionedReportApplied reports whether the claimed host has applied, or holds bound, a /provisioned report of
// the claim creds belong to.
func provisionedReportApplied(ph *infrav1.PhysicalHost, creds bootstrapCredentials) bool {
	if ph.Status.State == infrav1.StateReady || installedOSBootStarted(ph) {
		return true
	}
	if _, ok := ph.Annotations[ProvisionedRequestAnnotation]; !ok {
		return false
	}
	binder, err := newCallbackBinder(ph, creds)

	return err == nil && binder.holds(ph, ProvisionedRequestAnnotation, "")
}

// opaqueFailure writes the canonical §4.1 failure response. Every failure
// path calls this so the response is byte-identical regardless of cause.
// Mirrors the BootstrapHandler opaque-404 discipline. Only the metric tells the
// causes apart, by outcome.
func (h *BootHandler) opaqueFailure(w http.ResponseWriter, outcome internalmetrics.BootOutcome) {
	internalmetrics.RecordBootRequest(outcome)
	http.Error(w, bootHandlerOpaqueFailureBody, bootHandlerOpaqueFailureStatus)
}

// errBootMachineUnread is returned (wrapped with the cause) when the Beskar7Machine
// or its owner Machine could not be fetched to render a script.
var errBootMachineUnread = errors.New("the machine could not be fetched")

// bootReadOutcome is refused, unless err is a failed read rather than an answer.
func bootReadOutcome(ctx context.Context, err error, refused internalmetrics.BootOutcome) internalmetrics.BootOutcome {
	fetch := refused == internalmetrics.BootOutcomeUnknownHost || errors.Is(err, errBootMachineUnread)
	if consumerUnreadable(err) || (fetch && !apierrors.IsNotFound(err)) {
		return bootErrorOutcome(ctx)
	}
	return refused
}

// bootErrorOutcome is the outcome of a failed read or write.
func bootErrorOutcome(ctx context.Context) internalmetrics.BootOutcome {
	if clientHungUp(ctx) {
		return internalmetrics.BootOutcomeCanceled
	}
	return internalmetrics.BootOutcomeError
}

// bootNonceOutcome is why verifyBootNonce refused a nonce against creds.
func bootNonceOutcome(creds bootstrapCredentials) internalmetrics.BootOutcome {
	if !creds.nonceValid(time.Now()) {
		return internalmetrics.BootOutcomeNonceExpired
	}
	return internalmetrics.BootOutcomeNonceMismatch
}

// renderBootScript reads the Beskar7Machine the host's credentials are bound to
// (consumerKey, from boundBootstrapCredentials) and renders the §4.1 iPXE
// script carrying token, the bearer token from the same Secret read.
//
// macParam is the raw value of the ?mac= query parameter supplied by the
// first-stage iPXE chainload (iPXE convention: ${net0/mac}). It is validated
// and converted to the pxelinux BOOTIF form by formatBootif; an empty or
// malformed value results in no BOOTIF token on the kernel cmdline (omit-on-
// invalid; see formatBootif).
//
// Pure function of (host, machine, token, config, macParam): the rendered
// output is byte-identical on fresh-consume and already-consumed paths for the
// same host and the same macParam. No secret material is logged here; the
// caller logs only namespace + host + outcome.
func (h *BootHandler) renderBootScript(
	ctx context.Context,
	log logr.Logger,
	ph *infrav1.PhysicalHost,
	consumerKey types.NamespacedName,
	token string,
	macParam string,
) (string, error) {
	// consumerKey is namespace-pinned and bound to the Secret (SEC-12, D-029):
	// a host cannot be pointed at another machine to have that machine's spec
	// rendered into its script.
	b7m := &infrav1.Beskar7Machine{}
	if err := h.Client.Get(ctx, consumerKey, b7m); err != nil {
		return "", fmt.Errorf("get Beskar7Machine %s/%s: %w: %w", consumerKey.Namespace, consumerKey.Name, errBootMachineUnread, err)
	}

	// InspectionImageURL is the base URL for vmlinuz + initrd.img (contract v2:
	// this field is the HTTPS base URL of a location serving the inspector
	// vmlinuz and initrd.img).
	if b7m.Spec.InspectionImageURL == "" {
		return "", fmt.Errorf("Beskar7Machine %s/%s has empty InspectionImageURL", b7m.Namespace, b7m.Name)
	}

	// Validate URL fields and the digest before rendering (SEC-7 / C-1a). A space
	// or control character in any value would break out of its cmdline parameter
	// and allow injection or override of subsequent beskar7.* parameters. This
	// check is defence-in-depth on top of the CRD pattern (C-1b); it is the
	// airtight fix because it operates on the value actually rendered, not the
	// value admitted.
	if err := validateBootURL("InspectionImageURL", b7m.Spec.InspectionImageURL); err != nil {
		return "", err
	}
	if err := validateTargetImageURL(&b7m.Spec); err != nil {
		return "", err
	}
	// The digest is the spec's, or else the one the controller pinned from
	// spec.targetImageDigestURL (D-038). Both go through the same check, and an
	// empty one fails it: a machine whose URL has not resolved yet renders nothing.
	targetDigest := effectiveTargetImageDigest(b7m)
	if err := validateBootDigest(targetDigest); err != nil {
		return "", err
	}
	// providerID is controller-computed (not operator-supplied) — the same
	// call site handleReadyHost uses to stamp Beskar7Machine.Spec.ProviderID
	// (contract v4.2, GA-CONTRACT-FREEZE §3.4). Reusing providerID() here,
	// rather than re-deriving the string, is what guarantees the rendered
	// cmdline value and the stamped value can never diverge. Always rendered:
	// the controller always knows the host's namespace/name, regardless of
	// inspection/ready state.
	hostProviderID := providerID(ph.Namespace, ph.Name)
	if err := validateProviderID(hostProviderID); err != nil {
		return "", err
	}
	if b7m.Spec.TargetDisk != "" {
		if err := validateBootDisk(b7m.Spec.TargetDisk); err != nil {
			return "", err
		}
	}
	if err := validateBootDiskRequirements(&b7m.Spec); err != nil {
		return "", err
	}
	// Validate StaticIP before rendering (SEC-7 / C-1a) and fail closed on an
	// invalid value — for parity with the sibling rendered CRD fields (TargetDisk,
	// TargetImageURL, …) and because StaticIP exists for DHCP-less networks, where
	// silently omitting it (the formatBootif posture, right for an optional query
	// hint) would leave the host with no usable network at all. An empty/unset
	// field is the normal DHCP path and renders no beskar7.ip token. The anchored
	// validateStaticIP guard still guarantees no cmdline injection either way.
	var staticIP string
	if b7m.Spec.StaticIP != nil && *b7m.Spec.StaticIP != "" {
		if err := validateStaticIP(*b7m.Spec.StaticIP); err != nil {
			return "", err
		}
		staticIP = *b7m.Spec.StaticIP
	}
	// spec.inspector.console fails closed like StaticIP: it is rendered as kernel
	// parameters, so an invalid value must never reach the cmdline (SEC-7 / C-1a).
	console := ph.InspectorConsole()
	if err := validateConsole(console); err != nil {
		return "", err
	}

	// The handler received the {nonce} in the URL; it hands back the bearer token
	// in the rendered cmdline — these are two distinct secrets (§3, D-009).
	if token == "" {
		return "", fmt.Errorf("bootstrap-token Secret of %s/%s has no plaintext-token key", ph.Namespace, ph.Name)
	}

	if h.Config.CA == nil {
		return "", fmt.Errorf("no callback CA configured")
	}
	caBytes, err := h.Config.CA()
	if err != nil {
		// Operator-fault, not host-fault: every boot fails until the cert dir
		// is fixed, so say so at default verbosity.
		log.Error(err, "boot GET: cannot read the callback CA from the cert dir")
		return "", fmt.Errorf("read callback CA: %w", err)
	}
	// base64-encode the CA PEM for inline delivery via beskar7.ca=; fitKernelCmdline may replace it with beskar7.ca-der.
	caB64 := base64.StdEncoding.EncodeToString(caBytes)

	// Convert the optional ?mac= query param to the pxelinux BOOTIF form.
	// formatBootif returns ("", false) for an empty or malformed MAC so a bad
	// value is simply omitted rather than rendered (omit-on-invalid; SEC-7).
	bootif, _ := formatBootif(macParam)

	params := bootScriptParams{
		InspectionImageURL: b7m.Spec.InspectionImageURL,
		APIBase:            h.Config.APIBase,
		Namespace:          ph.Namespace,
		HostName:           ph.Name,
		Token:              token,
		TargetImageURL:     b7m.Spec.TargetImageURL,
		TargetDigest:       targetDigest,
		ProviderID:         hostProviderID,
		CABase64:           caB64,
		TargetDisk:         b7m.Spec.TargetDisk,
		DiskRequirements:   b7m.Spec.TargetDiskRequirements(),
		Bootif:             bootif,
		StaticIP:           staticIP,
	}
	if b7m.Spec.EffectiveTargetImageLayout() == infrav1.TargetImageLayoutGeneric {
		hostname, err := h.genericHostname(ctx, b7m)
		if err != nil {
			return "", err
		}
		params.Layout = bootLayoutGeneric
		params.Hostname = hostname
	}
	return fitKernelCmdline(log, caBytes, console, func(caDER string, console []string) string {
		params.CADER = caDER
		params.Console = console
		return buildBootIPXEScript(params)
	})
}

// fitKernelCmdline returns the script build renders, as long as the kernel keeps
// its whole command line. The CA goes out as beskar7.ca whenever that fits, since
// every inspector reads it. Otherwise build gets the shorter beskar7.ca-der value,
// which needs an inspector at contract v5.5. A line that is still too long fails
// the render: any other parameter changes what the run does.
func fitKernelCmdline(
	log logr.Logger,
	caPEM []byte,
	console []string,
	build func(caDER string, console []string) string,
) (string, error) {
	if script, fits := fitConsoles(log, "", console, build); fits {
		return script, nil
	}

	caDER, err := callbackCADER(caPEM)
	if err != nil {
		log.Error(err, "boot GET: kernel command line too long, and the callback CA has no shorter form",
			"maxBytes", kernelCmdlineMaxBytes)
		return "", fmt.Errorf("shorten the callback CA: %w", err)
	}
	script, fits := fitConsoles(log, caDER, console, build)
	size := kernelCmdlineBytes(script)
	if !fits {
		log.Info("boot GET: kernel command line too long; use a smaller callback CA or shorter URLs and names",
			"cmdlineBytes", size, "maxBytes", kernelCmdlineMaxBytes)
		return "", fmt.Errorf("kernel command line of %d bytes exceeds the kernel's limit of %d", size, kernelCmdlineMaxBytes)
	}
	log.Info("boot GET: sending the callback CA as "+bootParamCADER+" so that the kernel command line fits; "+
		"this needs an inspector at contract "+caDERMinContract.String()+" or later", "cmdlineBytes", size)

	return script, nil
}

// fitConsoles renders with the console= parameters, or without them when only that
// fits: they only add output. It reports whether the kernel keeps the whole line.
func fitConsoles(
	log logr.Logger,
	caDER string,
	console []string,
	build func(caDER string, console []string) string,
) (string, bool) {
	script := build(caDER, console)
	size := kernelCmdlineBytes(script)
	if size <= kernelCmdlineMaxBytes {
		return script, true
	}

	script = build(caDER, nil)
	if kernelCmdlineBytes(script) > kernelCmdlineMaxBytes {
		return script, false
	}
	log.Info("boot GET: kernel command line too long; leaving out the consoles of spec.inspector.console",
		"cmdlineBytes", size, "maxBytes", kernelCmdlineMaxBytes)

	return script, true
}

// kernelCmdlineBytes is the length of the command line the kernel gets from script.
func kernelCmdlineBytes(script string) int {
	_, rest, _ := strings.Cut(script, "\nkernel ")
	line, _, _ := strings.Cut(rest, "\n")
	_, params, _ := strings.Cut(line, " ")
	return len(kernelImageName) + len(" ") + len(params)
}

// bootLayoutGeneric is the beskar7.layout value of a Generic machine (contract v5 §5).
const bootLayoutGeneric = "generic"

// bootHandoffPowerOff is the beskar7.handoff value every claim boot carries (contract v5.2 §5).
const bootHandoffPowerOff = "power-off"

// genericHostname is the owner Machine's name, which the Node of a Generic machine must carry.
func (h *BootHandler) genericHostname(ctx context.Context, b7m *infrav1.Beskar7Machine) (string, error) {
	machine, err := util.GetOwnerMachine(ctx, h.Client, b7m.ObjectMeta)
	if err != nil {
		return "", fmt.Errorf("get owner Machine of Beskar7Machine %s/%s: %w: %w", b7m.Namespace, b7m.Name, errBootMachineUnread, err)
	}
	if machine == nil {
		return "", fmt.Errorf("generic Beskar7Machine %s/%s has no owner Machine", b7m.Namespace, b7m.Name)
	}
	// Defense in depth against cmdline injection (SEC-7); the claim already refused an invalid name.
	if err := validateMachineHostname(machine.Name); err != nil {
		return "", err
	}
	return machine.Name, nil
}

// bootScriptParams are the caller-resolved inputs of buildBootIPXEScript; an empty optional field renders nothing.
type bootScriptParams struct {
	InspectionImageURL string
	APIBase            string
	Namespace          string
	HostName           string
	Token              string
	TargetImageURL     string
	TargetDigest       string
	ProviderID         string
	CABase64           string
	// CADER is the beskar7.ca-der value; when set it is rendered instead of CABase64.
	CADER string
	// Layout is bootLayoutGeneric for a Generic machine and empty for Kairos.
	Layout string
	// Hostname is rendered only with Layout.
	Hostname   string
	TargetDisk string
	// DiskRequirements describes the target disk, and is never set together with TargetDisk.
	DiskRequirements *infrav1.TargetDiskRequirements
	Bootif           string
	StaticIP         string
	Console          []string
}

// buildBootIPXEScript is a pure function that renders the §4.1 iPXE boot
// script. All inputs are caller-resolved; this function performs no I/O.
// Package-level so tests can call it directly for golden-string assertions.
//
// The parameter order on the kernel cmdline follows contract v5.2 §4.1/§5
// exactly: beskar7.api, beskar7.namespace, beskar7.host, beskar7.token,
// beskar7.target, beskar7.target-digest, beskar7.provider-id,
// beskar7.handoff=power-off, beskar7.ca or beskar7.ca-der[,
// beskar7.layout=generic beskar7.hostname=<machine>][, beskar7.disk or beskar7.disk-*][,
// beskar7.ip=<ip>][, BOOTIF=<bootif>].
//
// beskar7.provider-id is always rendered, immediately after
// beskar7.target-digest (contract v4.2), and beskar7.handoff=power-off right
// after it, before beskar7.ca (contract v5.2). It MUST be the
// same value providerID(ph.Namespace, ph.Name) computes and handleReadyHost
// stamps onto Beskar7Machine.Spec.ProviderID; the caller (renderBootScript) is
// responsible for that reuse, not this function.
//
// The bracketed parameters are rendered only when their field is set, so a
// Kairos machine with none of them renders byte-identically to
// golden_boot_cmdline.txt. beskar7.layout and beskar7.hostname go together
// (contract v5); beskar7.ip is the static-network override (contract v3);
// BOOTIF is last of them. loglevel=5 and one console= per Console entry come
// after, in the order given, so the last entry is the kernel's /dev/console.
// beskar7.timeout and beskar7.debug are never rendered: there is no operator
// UI to supply them yet.
func buildBootIPXEScript(p bootScriptParams) string {
	var optional strings.Builder
	if p.Layout != "" {
		optional.WriteString(" beskar7.layout=" + p.Layout + " beskar7.hostname=" + p.Hostname)
	}
	if p.TargetDisk != "" {
		optional.WriteString(" beskar7.disk=" + p.TargetDisk)
	}
	optional.WriteString(bootDiskParams(p.DiskRequirements))
	if p.StaticIP != "" {
		optional.WriteString(" beskar7.ip=" + p.StaticIP)
	}
	if p.Bootif != "" {
		optional.WriteString(" BOOTIF=" + p.Bootif)
	}
	return fmt.Sprintf(
		"#!ipxe\nkernel %s/"+kernelImageName+" beskar7.api=%s beskar7.namespace=%s beskar7.host=%s beskar7.token=%s "+
			"beskar7.target=%s beskar7.target-digest=%s beskar7.provider-id=%s beskar7.handoff=%s "+
			"%s%s%s\ninitrd %s/initrd.img\nboot\n",
		p.InspectionImageURL,
		p.APIBase,
		p.Namespace,
		p.HostName,
		p.Token,
		p.TargetImageURL,
		p.TargetDigest,
		p.ProviderID,
		bootHandoffPowerOff,
		bootCAParam(p.CABase64, p.CADER),
		optional.String(),
		kernelConsoleParams(p.Console),
		p.InspectionImageURL,
	)
}

const (
	// kernelParamConsole is the kernel's own console parameter (not a beskar7.* one).
	kernelParamConsole = "console="
	// kernelParamLoglevel hides the notice-level (5) "Kernel command line:" print, token included, and keeps warnings (4) on the console.
	kernelParamLoglevel = "loglevel=5"
)

// kernelConsoleParams renders " loglevel=5" then " console=<v>" for each value, in order.
func kernelConsoleParams(values []string) string {
	var b strings.Builder
	b.WriteString(" ")
	b.WriteString(kernelParamLoglevel)
	for _, v := range values {
		b.WriteString(" ")
		b.WriteString(kernelParamConsole)
		b.WriteString(v)
	}
	return b.String()
}
