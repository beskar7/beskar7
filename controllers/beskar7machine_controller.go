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
	"crypto/x509"
	"fmt"
	"net/http"
	"sync"
	"time"

	infrav1 "github.com/beskar7/beskar7/api/v1beta2"
	internalmetrics "github.com/beskar7/beskar7/internal/metrics"
	internalredfish "github.com/beskar7/beskar7/internal/redfish"
	"github.com/go-logr/logr"
	"github.com/pkg/errors"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/events"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/cluster-api/util"
	"sigs.k8s.io/cluster-api/util/conditions"
	"sigs.k8s.io/cluster-api/util/patch"
	"sigs.k8s.io/cluster-api/util/paused"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
)

const (
	// Beskar7MachineFinalizer allows cleanup before removal
	Beskar7MachineFinalizer = "beskar7machine.infrastructure.cluster.x-k8s.io"

	// ProviderIDPrefix is the prefix used for ProviderID
	ProviderIDPrefix = "b7://"

	// InfrastructureAPIVersion for owner references
	InfrastructureAPIVersion = "infrastructure.cluster.x-k8s.io/v1beta2"

	// DefaultInspectionTimeout is the default bound on the Inspecting phase.
	DefaultInspectionTimeout = 10 * time.Minute

	// DefaultDeploymentTimeout is the default bound on the Deploying phase (D-015).
	// Deploying encompasses the inspector writing a multi-GB OS image to disk, so
	// the default is larger than the inspection timeout. Operators with fast storage
	// or very small images may lower it; operators with slow links should raise it.
	DefaultDeploymentTimeout = 20 * time.Minute

	// InspectionPowerRecheckDelay is how long into an inspection the controller
	// waits before it will believe a report that the host is powered off.
	// A freshly powered-on host can still be advertising a stale Off for a short
	// while, so reacting immediately would power-cycle healthy hosts; ten minutes
	// of silence is far too long to wait, so the check sits between the two.
	InspectionPowerRecheckDelay = 2 * time.Minute

	// DeploymentTimedOutReason is the terminal reason set when a host stays in
	// StateDeploying longer than the configured deployment timeout (D-015).
	DeploymentTimedOutReason = "DeploymentTimedOut"

	// ForceReleaseAnnotation, when set to "true" on a Beskar7Machine being deleted,
	// causes the controller to skip the Redfish power-off and boot-override clear
	// during deletion. Use only when the BMC is permanently unreachable.
	ForceReleaseAnnotation = "infrastructure.cluster.x-k8s.io/force-release"

	// ReleasePowerOffRequestedAnnotation is set by the controller on a
	// Beskar7Machine being deleted, to the time (RFC 3339) the BMC accepted the
	// graceful shutdown of the host it is releasing while the host was still
	// on. It keeps the machine's finalizer, and so the host's claim, until the
	// host is off or the controller has forced it off (releaseHostPower), and
	// it carries the grace period across a manager restart.
	ReleasePowerOffRequestedAnnotation = "infrastructure.cluster.x-k8s.io/release-power-off-requested-at"

	// ReleasedHostOffAnnotation is set by the controller on a Beskar7Machine being
	// deleted, to the <namespace>/<name> of the PhysicalHost it has just released
	// and knows to be off. The machine's IP addresses go back to their pools only
	// after that, and a pass that has to repeat it finds no host to ask any more.
	ReleasedHostOffAnnotation = "infrastructure.cluster.x-k8s.io/released-host-off"

	// releaseShutdownGrace is how long a released host gets to reach Off after
	// the BMC accepted its graceful shutdown. A host released soon after it
	// booted its OS can lose the request: the guest is not handling ACPI yet,
	// and nothing sends it again.
	releaseShutdownGrace = 90 * time.Second

	// releaseForceOffWindow is how long past releaseShutdownGrace the
	// controller keeps retrying a ForcePowerOff the BMC refuses, or a BMC it
	// cannot reach, before it releases the host anyway.
	releaseForceOffWindow = 30 * time.Second

	// releasePowerPollInterval is how often a pending release reads the host's
	// power state. The wait is a timer, not a watch: the power state lives on
	// the BMC, and nothing in the cluster changes when the host goes off.
	releasePowerPollInterval = 5 * time.Second

	// PhysicalHostStateIndex is the cache field index key for PhysicalHost.Status.State.
	// Registered in SetupWithManager; used in findAndClaimOrGetAssociatedHost to filter
	// Available hosts server-side instead of listing all hosts and filtering in Go.
	PhysicalHostStateIndex = "status.state"

	// clusterctlDeleteForMoveAnnotation is clusterctlv1.DeleteForMoveAnnotation
	// (sigs.k8s.io/cluster-api/cmd/clusterctl/api/v1alpha3/annotations.go).
	// Beskar7 does not depend on the clusterctl client module, so the key is
	// copied here rather than imported. The mover patches it onto the source
	// object with an empty value immediately before Delete, and may
	// force-strip finalizers itself moments later without waiting for this
	// controller to react (mover.go deleteSourceObject) — Cluster.spec.paused
	// is already true on the source by then, which normally keeps Reconcile
	// from ever reaching reconcileDelete, but a stale cache read of that
	// pause is the race this annotation guards against. Present, it marks
	// this deletion as the source side of a move: reconcileDelete (D-028)
	// must not power the host off or release its claim, because the same
	// host is being force-moved to the target (its move-hierarchy label,
	// physicalhost_types.go) with the claim still live in Spec.
	clusterctlDeleteForMoveAnnotation = "clusterctl.cluster.x-k8s.io/delete-for-move"
)

// Beskar7MachineReconciler reconciles a Beskar7Machine object.
// Simplified for iPXE + inspection workflow.
type Beskar7MachineReconciler struct {
	client.Client
	Scheme               *runtime.Scheme
	RedfishClientFactory internalredfish.RedfishClientFactory
	Log                  logr.Logger
	// MaxConcurrentReconciles is the worker count for this controller. Zero
	// means DefaultMaxConcurrentReconciles (1).
	MaxConcurrentReconciles int
	// InspectionTimeout bounds how long a host may stay in Inspecting before the
	// machine is marked terminally failed (InspectionTimedOut). Zero means use
	// DefaultInspectionTimeout. Set from the --inspection-timeout manager flag so
	// operators with slow-POST hardware can raise it.
	InspectionTimeout time.Duration
	// DeploymentTimeout bounds how long a host may stay in Deploying before the
	// machine is marked terminally failed (DeploymentTimedOut, D-015). Zero means
	// use DefaultDeploymentTimeout. Set from the --deployment-timeout manager flag.
	DeploymentTimeout time.Duration
	// ChecksumRootCAs, when non-nil, replaces the system roots that verify the
	// HTTPS server of a spec.targetImageDigestURL (D-038). Production leaves it
	// nil; it is the seam through which tests trust an httptest server, the way
	// RedfishClientFactory is the seam for the BMC.
	ChecksumRootCAs *x509.CertPool
	// HostPools is --enable-host-pools: claims through a PhysicalHostPool and its watches.
	HostPools bool
	// WatchNamespaces is the namespace set the manager cache is scoped to (--namespace, --watch-namespaces); empty
	// means every namespace. The cache fails an untyped List for a namespace outside the set, so the cluster-scoped
	// Namespace watch must drop those events before it lists their machines.
	WatchNamespaces []string
	// APIReader reads a just-claimed host the cache may not have seen yet, and the Cluster API IPAM objects of a
	// machine with spec.networkData, which must not go through the cache (ensureIPAddresses).
	APIReader client.Reader
	// Recorder reports, on the PhysicalHost, the IP address claims kept because a released host may still be on.
	Recorder events.EventRecorder

	// checksumHTTPClient is the client for the checksum fetch, built on first use
	// from ChecksumRootCAs (checksumClient).
	checksumHTTPClient *http.Client
	checksumClientOnce sync.Once
	// digestRetries holds, per Beskar7Machine (namespace/name), the backoff of a
	// digest URL that did not resolve (digestRetry), and digestPins the digest
	// last resolved while status may not show it yet (digestPin). In memory only:
	// a restart retries at once, and status is what survives it.
	digestRetries sync.Map
	digestPins    sync.Map

	// booted records, per PhysicalHost UID, the claim (bootClaim) this
	// controller last booted the host for in triggerInspection. A pass that
	// reads the host from a cache which has not yet seen the inspect request of
	// the pass before it must not restart the host again; the request annotation
	// covers that once the cache catches up, and after a controller restart.
	booted sync.Map

	// recentClaims maps a Beskar7Machine UID to the host last claimed for it.
	recentClaims sync.Map

	// firstBootWaits maps the UID of a deleted Beskar7Machine to the time its
	// release first waited for the host's first boot (releaseWaitsForFirstBoot).
	// In memory only: the wait is for the PhysicalHost reconciler of this
	// process, which starts over after a restart.
	firstBootWaits sync.Map
}

//+kubebuilder:rbac:groups=infrastructure.cluster.x-k8s.io,resources=beskar7machines,verbs=get;list;watch;create;update;patch;delete
//+kubebuilder:rbac:groups=infrastructure.cluster.x-k8s.io,resources=beskar7machines/status,verbs=get;update;patch
//+kubebuilder:rbac:groups=infrastructure.cluster.x-k8s.io,resources=beskar7machines/finalizers,verbs=update
//+kubebuilder:rbac:groups=cluster.x-k8s.io,resources=machines;machines/status,verbs=get;list;watch
//+kubebuilder:rbac:groups=infrastructure.cluster.x-k8s.io,resources=physicalhosts,verbs=get;list;watch;patch
// Beskar7MachineTemplate is read-only — there is no template controller. CAPI's
// MachineDeployment / KCP walks the template via the shared informer cache, so
// list+watch are required. The chart's hand-maintained RBAC has carried this
// rule for a long time; this marker makes the generated config/rbac/role.yaml
// match the chart so kustomize-based installs are not silently more restrictive.
//+kubebuilder:rbac:groups=infrastructure.cluster.x-k8s.io,resources=beskar7machinetemplates,verbs=get;list;watch
// Secret access in this controller is by name only:
//   - getRedfishClientForHost (resolveBMCAccess): r.Get on the BMC
//     credentials Secret named by host.Spec.RedfishConnection.CredentialsSecretRef,
//     and on the CA bundle Secret named by CABundleSecretRef.
//   - reconcileBootstrapData: r.Get on the bootstrap-data Secret named by
//     machine.Spec.Bootstrap.DataSecretName.
//   - ensureBootstrapCredentials: Get, then Create or Update at the read
//     resourceVersion, on the per-host bootstrap-token Secret (deterministic
//     name; PhysicalHost-owned).
//   - setInspectionRequestWithCurrentCredentials (newRequestSigner): r.Get on
//     the same Secret, to sign an inspection request (D-037).
// No code path performs List or Watch over Secrets here, so list/watch
// are intentionally omitted (SEC-2 / D-007). The aggregate ClusterRole
// will still grant secrets:list,watch because PhysicalHostReconciler's
// SetupWithManager registers a Secret informer.
//+kubebuilder:rbac:groups="",resources=secrets,verbs=get;create;update;patch;delete
// The IPAM objects of spec.networkData are read by name through APIReader, so
// there is no list or watch here either.
//+kubebuilder:rbac:groups=ipam.cluster.x-k8s.io,resources=ipaddressclaims,verbs=get;create;patch;delete
//+kubebuilder:rbac:groups=ipam.cluster.x-k8s.io,resources=ipaddresses,verbs=get

// Reconcile handles Beskar7Machine reconciliation for iPXE + inspection workflow.
func (r *Beskar7MachineReconciler) Reconcile(ctx context.Context, req ctrl.Request) (_ ctrl.Result, reterr error) {
	log := r.Log.WithValues("beskar7machine", req.NamespacedName)
	log.Info("Starting reconciliation")

	// Fetch the Beskar7Machine
	b7machine := &infrav1.Beskar7Machine{}
	err := r.Get(ctx, req.NamespacedName, b7machine)
	if err != nil {
		if apierrors.IsNotFound(err) {
			log.Info("Beskar7Machine resource not found, ignoring")
			r.forgetTargetImageDigest(req.NamespacedName)
			return ctrl.Result{}, nil
		}
		log.Error(err, "Unable to fetch Beskar7Machine")
		return ctrl.Result{}, err
	}

	// Fetch the owner Machine
	machine, err := util.GetOwnerMachine(ctx, r.Client, b7machine.ObjectMeta)
	if err != nil {
		log.Error(err, "Failed to get owner Machine")
		return ctrl.Result{}, err
	}
	if machine == nil {
		log.Info("Waiting for Machine Controller to set OwnerRef")
		return ctrl.Result{RequeueAfter: 10 * time.Second}, nil
	}

	log = log.WithValues("machine", machine.Name)

	// Get the owner cluster
	cluster, err := util.GetClusterFromMetadata(ctx, r.Client, machine.ObjectMeta)
	if err != nil {
		log.Error(err, "Failed to get cluster from machine metadata")
		return ctrl.Result{}, err
	}

	// Cluster.spec.paused, the paused annotation on the Cluster and the one on
	// this object all pause reconciliation; the helper also keeps the Paused
	// condition current, which is why it runs before the patch helper snapshot.
	if isPaused, requeue, err := paused.EnsurePausedCondition(ctx, r.Client, cluster, b7machine); err != nil || isPaused || requeue {
		if isPaused {
			log.Info("Beskar7Machine reconciliation is paused")
		}
		return ctrl.Result{}, err
	}

	// Initialize patch helper
	patchHelper, err := patch.NewHelper(b7machine, r.Client)
	if err != nil {
		log.Error(err, "Failed to init patch helper")
		return ctrl.Result{}, err
	}

	// Objects written before v0.6.0 carry conditions with no reason, which the
	// metav1.Condition schema rejects on write. Repair them here, after the
	// helper has snapshotted the object, so the fix is seen as a change.
	repairLegacyConditions(b7machine, log)

	// Always patch on exit
	defer func() {
		setReadySummary(b7machine, log, infrav1.InfrastructureReadyCondition, infrav1.PhysicalHostAssociatedCondition, infrav1.BootstrapDataReadyCondition)
		if err := patchHelper.Patch(ctx, b7machine, patch.WithOwnedConditions{Conditions: []string{
			clusterv1.ReadyCondition,
			clusterv1.PausedCondition,
			infrav1.InfrastructureReadyCondition,
			infrav1.PhysicalHostAssociatedCondition,
			infrav1.BootstrapDataReadyCondition,
		}}); err != nil {
			if deletedBeforePatch(b7machine, err) {
				log.V(1).Info("Beskar7Machine was already deleted; nothing left to patch")
			} else {
				log.Error(err, "Failed to patch Beskar7Machine")
				if reterr == nil {
					reterr = err
				}
			}
		}
		log.Info("Finished reconciliation")
	}()

	// Handle deletion
	if !b7machine.DeletionTimestamp.IsZero() {
		return r.reconcileDelete(ctx, log, b7machine)
	}

	// Releases before v0.17.0 copied the PhysicalHost's addresses here. Cleared
	// on every pass, ahead of the terminal-failure return, so a failed machine
	// loses them too. The helper has already snapshotted the machine, so the
	// deferred patch carries the change.
	b7machine.Status.Addresses = nil

	// A terminal failure must actually be terminal. markTerminalFailure marks
	// the machine Failed and never clears it ("needs operator intervention"),
	// but nothing stopped a later reconcile from running the normal state
	// machine anyway: if the PhysicalHost subsequently recovered,
	// handleReadyHost would set Ready/Provisioned on a machine that had already
	// failed. That was observed on real hardware — a Beskar7Machine ended up
	// Ready=true, Phase=Provisioned AND a terminal InspectionTimedOut failure.
	//
	// The contradiction is not cosmetic. CAPI mirrors the Ready summary into
	// the owning Machine's InfrastructureReady condition and a MachineHealthCheck
	// may remediate on it, so the pair "provisioned and permanently failed" both
	// misleads an operator reading status and invites remediation of a node that
	// is actually serving traffic.
	//
	// Deletion is handled above, so a failed machine can still be deleted and
	// release its PhysicalHost. Under a MachineDeployment that is precisely how
	// CAPI self-heals: the failed replica is deleted and replaced.
	if isTerminallyFailed(b7machine) {
		log.Info("Beskar7Machine is in a terminal failure state; skipping reconciliation",
			"reason", conditions.GetReason(b7machine, infrav1.InfrastructureReadyCondition))
		// The run is over, so the host's callback token stops outliving it (D-036).
		// Done here, not where the failure is marked, because this runs on every
		// pass of a failed machine: it also reaches a failure recorded before an
		// upgrade, and a write that fails is retried. The error is returned with
		// the machine's status untouched, so the retry never un-fails it.
		if err := r.limitBootstrapTokenAfterFailure(ctx, log, b7machine, time.Now()); err != nil {
			log.Error(err, "Failed to shorten the bootstrap token of a failed run")
			return ctrl.Result{}, err
		}
		return ctrl.Result{}, nil
	}

	// Handle normal reconciliation
	return r.reconcileNormal(ctx, log, b7machine, machine)
}

// reconcileNormal handles normal (non-deletion) reconciliation.
func (r *Beskar7MachineReconciler) reconcileNormal(ctx context.Context, logger logr.Logger, b7machine *infrav1.Beskar7Machine, machine *clusterv1.Machine) (ctrl.Result, error) {
	logger.Info("Reconciling Beskar7Machine create/update")

	// Add finalizer
	if controllerutil.AddFinalizer(b7machine, Beskar7MachineFinalizer) {
		logger.Info("Adding finalizer")
		return ctrl.Result{RequeueAfter: requeueShortly}, nil
	}

	var physicalHost *infrav1.PhysicalHost
	if !provisionedBefore(b7machine) {
		defer func() { recordProvisioningStages(b7machine, physicalHost, time.Now()) }()
	}

	// Find or get associated host. The spec's hostSelector and the failure
	// domain CAPI placed the owning Machine into both constrain a fresh claim.
	placement, err := hostPlacementSelector(b7machine, machine)
	if err != nil {
		if errors.Is(err, errInvalidHostSelector) {
			// It can never match; the spec has to change. Terminal, so it shows
			// in `kubectl describe machine` instead of requeueing forever.
			logger.Error(err, "Beskar7Machine hostSelector is invalid")
			setFalse(b7machine, infrav1.PhysicalHostAssociatedCondition, infrav1.InvalidHostSelectorReason, "%v", err)
			r.markTerminalFailure(b7machine, infrav1.InvalidHostSelectorReason, err.Error())
			return ctrl.Result{}, nil
		}
		logger.Error(err, "Invalid host placement constraint")
		setFalse(b7machine, infrav1.PhysicalHostAssociatedCondition, infrav1.PhysicalHostAssociationFailedReason, "Invalid host placement constraint: %v", err)
		return ctrl.Result{}, err
	}

	// A Generic machine whose Machine name cannot be its hostname fails before it holds any hardware.
	if !r.ensureMachineHostname(logger, b7machine, machine) {
		return ctrl.Result{}, nil
	}

	// A machine that names its image digest by URL has it resolved and pinned
	// before it claims anything, so a URL that does not resolve never holds
	// hardware (D-038).
	if result, proceed, err := r.ensureTargetImageDigest(ctx, logger, b7machine); err != nil || !proceed {
		if err != nil {
			internalmetrics.RecordError("beskar7machine", b7machine.Namespace, internalmetrics.ErrorTypeTransient)
		}
		return result, err
	}

	// A machine with spec.networkData has its template checked and its addresses
	// bound before it claims anything, so neither a bad template nor an empty
	// pool holds hardware.
	if result, proceed, err := r.ensureNetworkData(ctx, logger, b7machine, machine); err != nil || !proceed {
		if err != nil {
			internalmetrics.RecordError("beskar7machine", b7machine.Namespace, internalmetrics.ErrorTypeTransient)
		}
		return result, err
	}

	physicalHost, result, err := r.findAndClaimOrGetAssociatedHost(ctx, logger, b7machine, placement)
	if errors.Is(err, errPoolNotAvailable) {
		// Not terminal: the administrator can create the pool or grant the namespace.
		logger.Info("PhysicalHostPool is not available to this namespace, requeuing", "pool", b7machine.Spec.PoolRef)
		setFalse(b7machine, infrav1.PhysicalHostAssociatedCondition, infrav1.PoolNotAvailableReason,
			"PhysicalHostPool %q does not exist or does not grant this namespace", b7machine.Spec.PoolRef)
		return ctrl.Result{RequeueAfter: time.Minute}, nil
	}
	if errors.Is(err, errProviderIDHostMissing) {
		// Not terminal: the host can come back, for example when a pool host's
		// namespace is moved too, and the host watch then re-enqueues the machine.
		logger.Info("The PhysicalHost named by providerID is not found, waiting for it",
			"providerID", b7machine.Spec.ProviderID)
		setFalse(b7machine, infrav1.PhysicalHostAssociatedCondition, infrav1.WaitingForPhysicalHostReason,
			"PhysicalHost %s is not found or not claimed by this machine; a machine never claims a second host "+
				"once it has a providerID", b7machine.Spec.ProviderID)
		return ctrl.Result{RequeueAfter: time.Minute}, nil
	}
	if err != nil {
		logger.Error(err, "Failed to find, claim, or get associated PhysicalHost")
		setFalse(b7machine, infrav1.PhysicalHostAssociatedCondition, infrav1.PhysicalHostAssociationFailedReason, "Failed to associate with PhysicalHost: %v", err)
		internalmetrics.RecordError("beskar7machine", b7machine.Namespace, internalmetrics.ErrorTypeTransient)
		return result, err
	}

	if physicalHost != nil {
		logger.Info("Successfully associated with PhysicalHost", "physicalhost", physicalHost.Name)
		setTrue(b7machine, infrav1.PhysicalHostAssociatedCondition, infrav1.PhysicalHostAssociatedReason)
		// The Ready summary skips a condition that is missing, so with
		// PhysicalHostAssociated=True as its only input it would publish
		// Ready=True. The state machine further down sets InfrastructureReady
		// on a full pass; this covers every return before it (the pass that
		// claims the host, a revoked pool claim, an error on the way), including
		// one working from a cached copy that predates the previous pass's write.
		if !conditions.Has(b7machine, infrav1.InfrastructureReadyCondition) {
			setFalse(b7machine, infrav1.InfrastructureReadyCondition, infrav1.PhysicalHostNotReadyReason,
				"PhysicalHost %q is claimed and not provisioned yet", physicalHost.Name)
		}
		valid, err := r.markPoolClaim(ctx, b7machine, physicalHost)
		if err != nil {
			return ctrl.Result{}, err
		}
		if !valid {
			// A revoked grant starts nothing new for the claim: no boot, no state step.
			// Pool and namespace label changes re-enqueue the machine; the minute is a backstop.
			logger.Info("Pool claim no longer valid, holding the host as it is",
				"host", client.ObjectKeyFromObject(physicalHost), "pool", physicalHost.Spec.ConsumerPool)
			return ctrl.Result{RequeueAfter: time.Minute}, nil
		}
	} else if placement != nil || claimTimeHardwareMatching(b7machine) {
		// Distinct from an empty inventory: hosts may well be Available, just
		// not where CAPI placed this Machine. Requeue, never terminal — a host in
		// that domain can free up, or the operator can label one. The minute is
		// a backstop: a host entering Available re-enqueues the machine at once
		// (AvailablePhysicalHostToWaitingBeskar7Machines).
		logger.Info("No available PhysicalHost satisfies the placement or hardware constraint, requeuing")
		setFalse(b7machine, infrav1.PhysicalHostAssociatedCondition, infrav1.NoMatchingPhysicalHostReason, "No available PhysicalHost matches %s%s",
			claimConstraintDescription(b7machine, placement), r.noClaimableHostNote(ctx, b7machine, placement))
		return ctrl.Result{RequeueAfter: time.Minute}, nil
	} else {
		logger.Info("No available or associated PhysicalHost found, requeuing")
		setFalse(b7machine, infrav1.PhysicalHostAssociatedCondition, infrav1.WaitingForPhysicalHostReason, "No available PhysicalHost found%s",
			r.noClaimableHostNote(ctx, b7machine, nil))
		return ctrl.Result{RequeueAfter: time.Minute}, nil
	}

	if !result.IsZero() {
		return result, nil
	}

	logger = logger.WithValues("physicalhost", physicalHost.Name)

	// Bootstrap data must be available before we boot the inspection image, so
	// the host can fetch it during cloud-init / Ignition. We do not fetch the
	// bytes here (that's the server-side bootstrap endpoint's job) — only verify
	// the Secret exists.
	if result, err := r.ensureBootstrapDataReady(ctx, logger, b7machine, machine); err != nil || !result.IsZero() {
		if err != nil {
			internalmetrics.RecordError("beskar7machine", b7machine.Namespace, internalmetrics.ErrorTypeTransient)
		}
		return result, err
	}
	// A terminal bootstrap failure returns a zero result, and the state machine below would overwrite its Phase.
	if isTerminallyFailed(b7machine) {
		return ctrl.Result{}, nil
	}

	// Handle based on PhysicalHost state and inspection status
	return r.handlePhysicalHostState(ctx, logger, b7machine, physicalHost)
}

// errInvalidHostSelector marks a hostSelector that cannot be parsed. That is a
// property of the spec, not of the cluster, so the caller treats it as terminal.
var errInvalidHostSelector = errors.New("invalid hostSelector")

// errPoolNotAvailable marks a machine whose poolRef cannot be used for a new claim.
var errPoolNotAvailable = errors.New("PhysicalHostPool not available")

// errProviderIDHostMissing marks a machine whose providerID names a host it no longer finds: its PhysicalHost was
// deleted, or clusterctl move has not brought a pool host's namespace yet.
var errProviderIDHostMissing = errors.New("the PhysicalHost named by providerID is not found")

// getRedfishClientForHost creates a Redfish client for the given PhysicalHost.
//
// It reads the host's spec as this controller last saw it, which may carry an
// address its own reconciler has not checked yet, so it runs the same gate
// (resolveBMCAccess, D-030) rather than trusting the host's
// RedfishConnectionReady condition. The PhysicalHost reconciler is the one
// that publishes a refusal as a condition; here it is only an error.
func (r *Beskar7MachineReconciler) getRedfishClientForHost(ctx context.Context, logger logr.Logger, host *infrav1.PhysicalHost) (internalredfish.Client, error) {
	access, err := resolveBMCAccess(ctx, r.Client, host)
	if err != nil {
		return nil, err
	}
	return r.RedfishClientFactory(ctx, host.Spec.RedfishConnection.Address, access.username, access.password, access.insecure, access.caBundle)
}

// SetupWithManager sets up the controller.
func (r *Beskar7MachineReconciler) SetupWithManager(mgr ctrl.Manager) error {
	if err := r.defaultFactory(); err != nil {
		return err
	}
	if r.APIReader == nil {
		r.APIReader = mgr.GetAPIReader()
	}
	// Register a cache field index on PhysicalHost.Status.State so that
	// findAndClaimOrGetAssociatedHost can filter Available hosts server-side
	// instead of listing all hosts in the namespace and filtering in Go.
	if err := mgr.GetFieldIndexer().IndexField(
		context.Background(),
		&infrav1.PhysicalHost{},
		PhysicalHostStateIndex,
		func(obj client.Object) []string {
			host, ok := obj.(*infrav1.PhysicalHost)
			if !ok {
				return nil
			}
			return []string{string(host.Status.State)}
		},
	); err != nil {
		return fmt.Errorf("failed to index PhysicalHost.status.state: %w", err)
	}
	if err := mgr.GetFieldIndexer().IndexField(
		context.Background(),
		&infrav1.Beskar7Machine{},
		Beskar7MachinePoolRefIndex,
		func(obj client.Object) []string {
			m, ok := obj.(*infrav1.Beskar7Machine)
			if !ok || m.Spec.PoolRef == "" {
				return nil
			}
			return []string{m.Spec.PoolRef}
		},
	); err != nil {
		return fmt.Errorf("failed to index Beskar7Machine.spec.poolRef: %w", err)
	}
	if err := mgr.GetFieldIndexer().IndexField(context.Background(), &infrav1.PhysicalHost{}, PhysicalHostConsumerIndex, physicalHostConsumer); err != nil {
		return fmt.Errorf("failed to index PhysicalHost.spec.consumerRef: %w", err)
	}
	b := ctrl.NewControllerManagedBy(mgr).
		For(&infrav1.Beskar7Machine{})
	if r.HostPools {
		// A pool or namespace label change can grant a waiting machine or revoke a held claim.
		b = b.Watches(&infrav1.PhysicalHostPool{}, handler.EnqueueRequestsFromMapFunc(r.poolToBeskar7Machines)).
			Watches(&corev1.Namespace{}, handler.EnqueueRequestsFromMapFunc(r.namespaceToPoolBeskar7Machines),
				builder.WithPredicates(r.poolNamespaceWatchPredicate()))
	}
	return b.
		Watches(
			&infrav1.PhysicalHost{},
			handler.EnqueueRequestsFromMapFunc(r.PhysicalHostToBeskar7Machine),
		).
		Watches(
			&infrav1.PhysicalHost{},
			handler.EnqueueRequestsFromMapFunc(r.AvailablePhysicalHostToWaitingBeskar7Machines),
			builder.WithPredicates(hostBecameClaimable()),
		).
		WithOptions(controller.Options{
			MaxConcurrentReconciles: maxConcurrentOrDefault(r.MaxConcurrentReconciles),
		}).
		Complete(r)
}

// PhysicalHostToBeskar7Machine maps a PhysicalHost change to a reconcile
// request for the Beskar7Machine that currently consumes it. PhysicalHosts
// without a ConsumerRef, or with a ConsumerRef pointing at a non-Beskar7Machine
// kind, produce no requests.
func (r *Beskar7MachineReconciler) PhysicalHostToBeskar7Machine(ctx context.Context, obj client.Object) []reconcile.Request {
	host, ok := obj.(*infrav1.PhysicalHost)
	if !ok {
		r.Log.Error(nil, "Expected a PhysicalHost in PhysicalHostToBeskar7Machine map", "object", obj)
		return nil
	}
	cr := host.Spec.ConsumerRef
	if cr == nil {
		return nil
	}
	if cr.Kind != "Beskar7Machine" || cr.APIVersion != InfrastructureAPIVersion {
		return nil
	}
	return []reconcile.Request{
		{NamespacedName: types.NamespacedName{Namespace: cr.Namespace, Name: cr.Name}},
	}
}

// hostBecameClaimable admits exactly the PhysicalHost events on which an
// unclaimed host becomes claimable: creation already in that state, the
// transition into Available (enrolment, release by a deleted machine), and an
// Available host whose network data turns ready. Status churn on a host that
// is already claimable does not pass, so waiting machines are not re-enqueued
// on every host resync.
func hostBecameClaimable() predicate.Funcs {
	return predicate.Funcs{
		CreateFunc:  func(e event.CreateEvent) bool { return hostClaimable(e.Object) },
		UpdateFunc:  func(e event.UpdateEvent) bool { return hostClaimable(e.ObjectNew) && !hostClaimable(e.ObjectOld) },
		DeleteFunc:  func(event.DeleteEvent) bool { return false },
		GenericFunc: func(event.GenericEvent) bool { return false },
	}
}

// hostClaimable reports whether o is a PhysicalHost the claim in
// findAndClaimOrGetAssociatedHost would take.
func hostClaimable(o client.Object) bool {
	h, ok := o.(*infrav1.PhysicalHost)
	return ok && h.Status.State == infrav1.StateAvailable && hostFree(h) && !hostWaitingForNetworkData(h)
}

// AvailablePhysicalHostToWaitingBeskar7Machines maps a PhysicalHost that has
// just become claimable to every Beskar7Machine in its namespace that is
// still waiting for one. The no-host path requeues after a minute as a
// backstop, and a machine that reconciled moments before its host finished
// enrolling would otherwise sit out that whole minute: nothing else
// re-enqueues it, and controller-runtime's priority queue collapses a
// pending delayed requeue into any earlier event-driven reconcile.
func (r *Beskar7MachineReconciler) AvailablePhysicalHostToWaitingBeskar7Machines(ctx context.Context, obj client.Object) []reconcile.Request {
	host, ok := obj.(*infrav1.PhysicalHost)
	if !ok {
		r.Log.Error(nil, "Expected a PhysicalHost in AvailablePhysicalHostToWaitingBeskar7Machines map", "object", obj)
		return nil
	}
	if !hostClaimable(host) {
		return nil
	}
	machines := &infrav1.Beskar7MachineList{}
	if err := r.List(ctx, machines, client.InNamespace(host.Namespace)); err != nil {
		r.Log.Error(err, "Failed to list Beskar7Machines waiting for a PhysicalHost", "namespace", host.Namespace)
		return nil
	}
	// Machines in any namespace whose pool this host is labelled into.
	poolMachines, err := r.waitingPoolMachines(ctx, host)
	if err != nil {
		r.Log.Error(err, "Failed to list Beskar7Machines waiting on the pools of a PhysicalHost", "host", client.ObjectKeyFromObject(host))
	}
	candidates := append(machines.Items, poolMachines...)
	seen := make(map[types.NamespacedName]bool, len(candidates))
	var requests []reconcile.Request
	for i := range candidates {
		m := &candidates[i]
		if seen[client.ObjectKeyFromObject(m)] {
			continue
		}
		seen[client.ObjectKeyFromObject(m)] = true
		if !m.DeletionTimestamp.IsZero() || isTerminallyFailed(m) ||
			conditions.IsTrue(m, infrav1.PhysicalHostAssociatedCondition) {
			continue
		}
		requests = append(requests, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(m)})
	}
	return requests
}

// defaultFactory sets RedfishClientFactory to the real gofish-backed constructor
// when the caller left it nil. Separated from SetupWithManager to keep the defaulting
// logic directly testable without spinning up a full controller-runtime Manager.
func (r *Beskar7MachineReconciler) defaultFactory() error {
	if r.RedfishClientFactory == nil {
		r.RedfishClientFactory = internalredfish.NewClient
	}
	if r.RedfishClientFactory == nil {
		// Should be unreachable, but guards against a future programming error
		// that nilifies the field after this call.
		return fmt.Errorf("Beskar7MachineReconciler: RedfishClientFactory is nil after defaulting")
	}
	return nil
}
