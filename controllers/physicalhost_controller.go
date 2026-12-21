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
	"fmt"
	"maps"
	"slices"
	"time"

	infrav1 "github.com/beskar7/beskar7/api/v1beta2"
	internalmetrics "github.com/beskar7/beskar7/internal/metrics"
	internalredfish "github.com/beskar7/beskar7/internal/redfish"
	"github.com/go-logr/logr"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/events"
	"k8s.io/client-go/util/workqueue"
	"sigs.k8s.io/cluster-api/util/patch"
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
	// PhysicalHostFinalizer allows PhysicalHostReconciler to clean up resources before removal
	PhysicalHostFinalizer = "physicalhost.infrastructure.cluster.x-k8s.io"

	// InspectionRequestAnnotation is set by Beskar7Machine to signal an inspection intent.
	// The PhysicalHost controller reads it and drives InspectionPhase / State accordingly.
	// Valid values: "inspect", "inspect-complete", "timeout".
	//
	// Like the three annotations the callback handlers write, it counts only with the
	// binding the Beskar7Machine controller writes in the sibling annotation
	// callbackBindingAnnotation(InspectionRequestAnnotation) (callback_binding.go, D-037).
	InspectionRequestAnnotation = "infrastructure.cluster.x-k8s.io/inspection-request"

	// inspectionTimedOutMessage is the ErrorMessage the "timeout" inspection
	// request leaves on the host. provisioningRunFailed recognises the timeout by
	// it rather than by InspectionPhase Timeout: the inspection handler accepts a
	// report whatever the host's state, and a report posted after the timeout
	// moves the phase on to Complete.
	inspectionTimedOutMessage = "Inspection timed out"

	// DefaultTransientRetryInterval is the flat interval between attempts to
	// reach a BMC that failed at the network level (connection refused or
	// reset, no route, DNS, timeout — internalredfish.IsTransientConnectionError).
	// Short enough that a host re-enrols promptly once its BMC answers, long
	// enough not to hammer a BMC that is rebooting. Other Redfish failures
	// keep the workqueue's exponential backoff (see SetupWithManager).
	DefaultTransientRetryInterval = 15 * time.Second
)

// PhysicalHostReconciler reconciles a PhysicalHost object.
// Simplified for power management only - provisioning happens via iPXE + inspection.
type PhysicalHostReconciler struct {
	client.Client
	Log                  logr.Logger
	Scheme               *runtime.Scheme
	Recorder             events.EventRecorder
	RedfishClientFactory internalredfish.RedfishClientFactory
	// APIReader reads the host's bootstrap-token Secret straight from the API
	// server, to check the binding of the annotations the reconciler acts on
	// (D-034, D-037). Not the cache: the Beskar7Machine controller signs an
	// inspect request in the same pass that mints or rotates the credentials, so
	// a cache that has not seen the write yet would show the previous credentials
	// and the genuine request would be rejected and removed. It also reads the
	// host itself before a pass that may boot a cleaning run (hostReadBehind).
	// SetupWithManager defaults it to the manager's API reader; unset, the
	// reconciler reads through Client, which is only as fresh as Client is.
	APIReader client.Reader
	// BootstrapURLBase is the scheme+host+port of the manager's callback server
	// (--bootstrap-url-base). The reconciler derives Status.Bootstrap.URL from it,
	// <BootstrapURLBase>/api/v1/bootstrap/<namespace>/<name>, so no annotation
	// carries the URL for it to copy. Must be non-empty; SetupWithManager refuses
	// an empty one. A reconciler built outside a manager and left without one
	// publishes no URL.
	BootstrapURLBase string
	// MaxConcurrentReconciles is the worker count for this controller. Zero
	// means DefaultMaxConcurrentReconciles (1).
	MaxConcurrentReconciles int
	// TransientRetryInterval overrides DefaultTransientRetryInterval. Zero
	// means the default. Not a manager flag; it exists so the envtest specs
	// can watch several retries without waiting a quarter of a minute each.
	TransientRetryInterval time.Duration
	// CleaningImageURL is the inspector base URL a released host boots to be wiped (--cleaning-image-url).
	CleaningImageURL string
	// CleaningTimeout bounds a cleaning run (--cleaning-timeout); required, above zero.
	CleaningTimeout time.Duration
	// HostPools is --enable-host-pools: without it no claim in another namespace is valid.
	HostPools bool
	// OnboardingTimeout bounds an onboarding run; zero means DefaultOnboardingTimeout.
	OnboardingTimeout time.Duration
	// MaxConcurrentHostInspections caps the onboarding runs at once (--max-concurrent-host-inspections); zero means no cap.
	MaxConcurrentHostInspections int

	// onboardingSlots counts the runs this process started until the cache shows them.
	onboardingSlots onboardingSlots
}

//+kubebuilder:rbac:groups=infrastructure.cluster.x-k8s.io,resources=physicalhosts,verbs=get;list;watch;create;update;patch;delete
//+kubebuilder:rbac:groups=infrastructure.cluster.x-k8s.io,resources=physicalhosts/status,verbs=get;update;patch
//+kubebuilder:rbac:groups=infrastructure.cluster.x-k8s.io,resources=physicalhosts/finalizers,verbs=update
// Secret access is read-only and restricted to BMC credential lookup
// (see resolveBMCAccess). list/watch are required because
// SetupWithManager registers a .Watches(&corev1.Secret{}, ...) informer
// to trigger reconciles on credential rotation and on the D-030
// annotations changing; controller-runtime's
// cached client backs that informer with a list+watch on the cluster.
// SEC-2 (D-007): the cluster-wide list/watch on Secret is the residual
// scope after PR-7. Eliminating it requires either dropping the watch
// or replacing it with a label-selected partial cache (v0.5 follow-up).
//+kubebuilder:rbac:groups="",resources=secrets,verbs=get;list;watch
// create/update: the cleaning run writes its credentials into the host's own bootstrap-token Secret.
//+kubebuilder:rbac:groups="",resources=secrets,verbs=create;update
// ConfigMaps are only ever fetched by name (the inspection-result
// ConfigMap referenced from the InspectionResultAnnotation) and
// upserted/deleted by the inspection handler. The informer also needs to
// watch ConfigMaps so the controller-runtime cache can serve cached Gets
// from the InspectionHandler's CreateOrUpdate path — without list+watch
// the reflector loops on "configmaps is forbidden" and the first POST
// times out waiting for the informer to sync. The previous SEC-2 / D-007
// note that omitted these is superseded by the inspection-handler design.
//+kubebuilder:rbac:groups="",resources=configmaps,verbs=get;list;watch;create;update;patch;delete
//+kubebuilder:rbac:groups="",resources=events,verbs=create;patch
//+kubebuilder:rbac:groups=events.k8s.io,resources=events,verbs=create;patch
// beskar7machines is read-only here: adoptProvisionedClaim looks up the
// consumer named by ConsumerRef.Name to compare its ProviderID against this
// host, and SetupWithManager watches Beskar7Machine so a newly-landed machine
// (clusterctl move creates it after its host, D-028) wakes the host at once
// instead of waiting for the next resync.
//+kubebuilder:rbac:groups=infrastructure.cluster.x-k8s.io,resources=beskar7machines,verbs=get;list;watch

// Reconcile handles PhysicalHost reconciliation.
// Simplified workflow: Connect via Redfish → Verify connection → Report ready.
func (r *PhysicalHostReconciler) Reconcile(ctx context.Context, req ctrl.Request) (_ ctrl.Result, reterr error) {
	logger := r.Log.WithValues("physicalhost", req.NamespacedName)
	logger.Info("Starting reconciliation")

	// Fetch the PhysicalHost instance
	physicalHost := &infrav1.PhysicalHost{}
	if err := r.Get(ctx, req.NamespacedName, physicalHost); err != nil {
		if apierrors.IsNotFound(err) {
			logger.Info("PhysicalHost resource not found, ignoring since object must be deleted")
			return ctrl.Result{}, nil
		}
		logger.Error(err, "Unable to fetch PhysicalHost")
		return ctrl.Result{}, err
	}

	// Recompute state-gauge and availability metrics on every reconcile so the
	// gauges stay current even when reconcile short-circuits (deletion, finalizer
	// add, pause). A List error here is non-fatal — the metric is best-effort.
	r.recomputePhysicalHostMetrics(ctx, logger, req.Namespace)

	// Respect the cluster.x-k8s.io/paused annotation. PhysicalHost is standalone
	// inventory with no owner Cluster, so only the resource-level annotation
	// applies (there is no cluster-pause to inherit). Returning before the patch
	// helper is set up means a paused host is left completely untouched — no
	// finalizer add, no Redfish I/O, no status write. Reconciliation resumes on
	// the next event after the annotation is removed.
	if isPaused(physicalHost) {
		logger.Info("PhysicalHost reconciliation is paused")
		return ctrl.Result{}, nil
	}

	// Booting a cleaning run mints its credentials and power-cycles the host,
	// and the Secret write queues the host again while the pass runs. The next
	// pass can then read the host from a cache that has not seen this one's
	// status, find the run unbooted, and boot it again: a second reset, and
	// credentials the inspector does not hold. So a pass that may boot one goes
	// ahead only on the current host, and otherwise leaves it untouched for the
	// event of the write the cache is missing.
	// An onboarding run powers the host on and off the same way, and so does the first boot of the installed OS.
	if mayBootCleaning(physicalHost, r.HostPools) || physicalHost.Status.State == infrav1.StateOnboarding ||
		installedOSBootPending(physicalHost) {
		behind, err := r.hostReadBehind(ctx, physicalHost)
		if err != nil {
			return ctrl.Result{}, err
		}
		if behind {
			logger.V(1).Info("Host read is older than the API server's; not acting on its run from it")
			return ctrl.Result{RequeueAfter: requeueShortly}, nil
		}
	}

	// Written on its own, since the helper's first patch (conditions) is refused while the stored value is invalid.
	if err := r.patchLegacyContractVersion(ctx, logger, physicalHost); err != nil {
		return ctrl.Result{}, err
	}

	// Initialize patch helper. A single deferred Patch replaces both r.Update (finalizer)
	// and r.Status().Update calls — controller-runtime merges spec and status in one round-trip.
	patchHelper, err := patch.NewHelper(physicalHost, r.Client)
	if err != nil {
		return ctrl.Result{}, fmt.Errorf("failed to init patch helper for PhysicalHost: %w", err)
	}

	annotationsRead := maps.Clone(physicalHost.Annotations)

	// Objects written before v0.6.0 carry conditions with no reason, which the
	// metav1.Condition schema rejects on write. Repair them here, after the
	// helper has snapshotted the object, so the fix is seen as a change.
	repairLegacyConditions(physicalHost, logger)
	defer func() {
		consumed := restoreConsumedAnnotations(physicalHost, annotationsRead)
		if perr := patchHelper.Patch(ctx, physicalHost,
			patch.WithStatusObservedGeneration{},
		); perr != nil {
			logger.Error(perr, "failed to patch PhysicalHost")
			if reterr == nil {
				reterr = perr
			}
		} else if len(consumed) > 0 {
			if err := r.Patch(ctx, physicalHost, removeAnnotationsPatch(consumed...)); err != nil && !apierrors.IsNotFound(err) {
				logger.Error(err, "failed to remove consumed annotations", "annotations", consumed)
				if reterr == nil {
					reterr = err
				}
			}
		}
		logger.Info("Finished reconciliation")
	}()

	// Handle deletion
	if !physicalHost.DeletionTimestamp.IsZero() {
		return r.reconcileDelete(ctx, logger, physicalHost)
	}

	// Add finalizer if not present; the deferred patch persists it.
	if controllerutil.AddFinalizer(physicalHost, PhysicalHostFinalizer) {
		logger.Info("Adding finalizer")
		return ctrl.Result{RequeueAfter: requeueShortly}, nil
	}

	// Reconcile normal operation
	return r.reconcileNormal(ctx, logger, physicalHost)
}

// restoreConsumedAnnotations puts back every annotation this pass read and then
// deleted, and returns their keys, so that the deferred patch.Helper sends no
// annotation change and Reconcile removes them by key afterwards
// (removeAnnotationsPatch). Left to the helper, deleting the host's last
// annotation empties the map, which JSON omits, so its merge patch carries
// "annotations": null and deletes every annotation on the server. That
// includes one the inspection handler or the Beskar7Machine controller wrote
// after this pass read the host: an inspection report lost that way left the
// run to time out. Removing them after the helper's status write also means
// the status an annotation fed into is published before the annotation goes.
func restoreConsumedAnnotations(physicalHost *infrav1.PhysicalHost, read map[string]string) []string {
	var consumed []string
	for key, value := range read {
		if _, kept := physicalHost.Annotations[key]; kept {
			continue
		}
		if physicalHost.Annotations == nil {
			physicalHost.Annotations = map[string]string{}
		}
		physicalHost.Annotations[key] = value
		consumed = append(consumed, key)
	}
	slices.Sort(consumed)
	return consumed
}

// reconcileNormal handles normal (non-deletion) reconciliation.
func (r *PhysicalHostReconciler) reconcileNormal(ctx context.Context, logger logr.Logger, physicalHost *infrav1.PhysicalHost) (ctrl.Result, error) {
	logger.Info("Reconciling PhysicalHost", "currentState", physicalHost.Status.State)

	// Runs before anything else, including the credentials lookup and every
	// Redfish call below: a moved host's own consumer may not have landed yet,
	// or its credentials Secret may arrive after the host does, or its BMC may
	// be unreachable, and none of that should delay recognising a claim this
	// host already fulfilled.
	r.adoptProvisionedClaim(ctx, logger, physicalHost)

	// Cleaning is entered, and its reports applied, before anything can make the host Available.
	started, err := r.startCleaningOnRelease(ctx, logger, physicalHost)
	if err != nil {
		return ctrl.Result{}, err
	}
	if started {
		return ctrl.Result{RequeueAfter: requeueShortly}, nil
	}
	forgetCleaningOnClaim(physicalHost)
	forgetBootOnClaim(physicalHost)
	retried, err := r.applyCleaningRequest(ctx, logger, physicalHost)
	if err != nil {
		return ctrl.Result{}, err
	}
	if retried {
		return ctrl.Result{RequeueAfter: requeueShortly}, nil
	}
	r.applyCleanFailedRequestAnnotation(ctx, logger, physicalHost)
	r.applyCleanedRequestAnnotation(ctx, logger, physicalHost)

	// A claim ends an onboarding run before anything can power the host.
	r.abandonOnboardingOnClaim(ctx, logger, physicalHost)
	syncInventoryCondition(physicalHost)

	// The inspector's reports go first, before the BMC is tried. They need
	// nothing from the BMC, and the run's Error they may write outlasts whatever
	// the connection does next: no connection failure overwrites a claimed
	// host's provisioning state (inProvisioningSubState).
	//
	// The success report goes right after the failure report, ahead of the
	// machine's requests as well, so the two are always weighed against the same
	// state and the failure report is the one applied when both are waiting. One
	// inspector run never sends both — it reports a failure only for a deploy
	// step, before it would post /provisioned (contract §9.1) — so both waiting
	// means something is off, and the failure is the conservative reading: a
	// machine failed in error is replaced, while one provisioned on a disk that
	// was reported broken would stay. Weighed after inspect-complete, a success
	// report kept while the host was Inspecting would be applied in the pass that
	// moves the host to Deploying, one pass ahead of a failure report kept with it.
	firstBootWaited := installedOSBootStarted(physicalHost)
	r.applyProvisionFailedRequestAnnotation(ctx, logger, physicalHost)
	r.applyProvisionedRequestAnnotation(ctx, logger, physicalHost)
	// A first boot this pass started powers the host only in a pass the read-behind guard above covers.
	if !firstBootWaited && installedOSBootPending(physicalHost) {
		return ctrl.Result{RequeueAfter: requeueShortly}, nil
	}

	// Needs nothing from the BMC either, so a BMC failure below never hides it.
	r.reconcileNetworkData(ctx, logger, physicalHost)

	// The credentials, and whether they may go to this host's address at all
	// (D-030): nothing below may build a Redfish client without them.
	access, err := resolveBMCAccess(ctx, r.Client, physicalHost)
	if err != nil {
		reason := bmcAccessReason(err)
		logger.Error(err, "BMC credentials cannot be used for this host", "reason", reason)
		r.applyRunAnnotations(ctx, logger, physicalHost)
		r.setConnectionError(physicalHost, err.Error())
		setFalse(physicalHost, infrav1.RedfishConnectionReadyCondition, reason, "%s", err.Error())
		switch reason {
		case infrav1.CredentialsNotAuthorizedReason, infrav1.InsecureCABundleConflictReason:
			// The spec or the credentials Secret has to change, and either
			// change is a watch event that reconciles the host at once
			// (SetupWithManager, SecretToPhysicalHosts). Until then, retrying
			// only repeats the refusal, so a long requeue without an error
			// keeps a host nobody has fixed yet from hot-looping or flooding
			// the log. There is no PhysicalHost validating webhook, so this is
			// also where the conflicting TLS settings are rejected.
			internalmetrics.RecordError("physicalhost", physicalHost.Namespace, internalmetrics.ErrorTypeValidation)
			return ctrl.Result{RequeueAfter: 5 * time.Minute}, nil
		default:
			// Missing credentials or CA bundle: return the error without an
			// explicit RequeueAfter so the workqueue's exponential rate-limiter
			// (SetupWithManager) governs the retry interval rather than pinging
			// a persistently-misconfigured host at a fixed cadence.
			internalmetrics.RecordError("physicalhost", physicalHost.Namespace, internalmetrics.ErrorTypeConnection)
			return ctrl.Result{}, err
		}
	}

	// Create Redfish client
	rfClient, err := r.RedfishClientFactory(ctx,
		physicalHost.Spec.RedfishConnection.Address,
		access.username,
		access.password,
		access.insecure,
		access.caBundle,
	)
	if err != nil {
		logger.Error(err, "Failed to create Redfish client")
		internalmetrics.RecordRedfishConnection(physicalHost.Namespace, internalmetrics.ProvisioningOutcomeFailed, internalmetrics.ErrorTypeConnection)
		internalmetrics.RecordError("physicalhost", physicalHost.Namespace, internalmetrics.ErrorTypeConnection)
		if internalredfish.IsTransientConnectionError(err) {
			r.applyRunAnnotations(ctx, logger, physicalHost)
			// Time the BMC does not answer does not count against the run's boot.
			stopBootClock(physicalHost)
			return r.retryTransientRedfishFailure(logger, physicalHost, err), nil
		}
		r.applyRunAnnotations(ctx, logger, physicalHost)
		r.setConnectionError(physicalHost, fmt.Sprintf("Redfish connection failed: %v", err))
		setFalse(physicalHost, infrav1.RedfishConnectionReadyCondition, infrav1.RedfishConnectionFailedReason, "Connection failed: %v", err)
		// Not a network-level failure (malformed address, certificate the client
		// rejects, refused credentials): something has to change before a retry
		// can succeed, so the workqueue's exponential backoff (SetupWithManager)
		// governs the cadence.
		return ctrl.Result{}, err
	}
	defer rfClient.Close(ctx)

	// Redfish client created successfully — count the connection.
	internalmetrics.RecordRedfishConnection(physicalHost.Namespace, internalmetrics.ProvisioningOutcomeSuccess, internalmetrics.ErrorTypeUnknown)

	// Get system information
	sysInfo, err := rfClient.GetSystemInfo(ctx)
	if err != nil {
		logger.Error(err, "Failed to get system info from Redfish")
		internalmetrics.RecordError("physicalhost", physicalHost.Namespace, internalmetrics.ErrorTypeTransient)
		// The service root answered but the first real query did not reach the
		// BMC (the connection was refused or dropped between the two calls):
		// the same network-level failure as above, retried the same way.
		if internalredfish.IsTransientConnectionError(err) {
			r.applyRunAnnotations(ctx, logger, physicalHost)
			// Time the BMC does not answer does not count against the run's boot.
			stopBootClock(physicalHost)
			return r.retryTransientRedfishFailure(logger, physicalHost, err), nil
		}
		r.applyRunAnnotations(ctx, logger, physicalHost)
		r.setConnectionError(physicalHost, fmt.Sprintf("Failed to query system: %v", err))
		setFalse(physicalHost, infrav1.RedfishConnectionReadyCondition, infrav1.RedfishQueryFailedReason, "Query failed: %v", err)
		// Workqueue exponential backoff via SetupWithManager handles the retry cadence.
		return ctrl.Result{}, err
	}

	// Update hardware details
	physicalHost.Status.HardwareDetails = infrav1.HardwareDetails{
		Manufacturer: sysInfo.Manufacturer,
		Model:        sysInfo.Model,
		SerialNumber: sysInfo.SerialNumber,
		Status: infrav1.HardwareStatus{
			Health:       string(sysInfo.Status.Health),
			HealthRollup: string(sysInfo.Status.HealthRollup),
			State:        string(sysInfo.Status.State),
		},
	}

	// Get power state
	powerState, err := rfClient.GetPowerState(ctx)
	if err != nil {
		logger.Error(err, "Failed to get power state")
		// Non-fatal, continue
	} else {
		physicalHost.Status.ObservedPowerState = string(powerState)
		logger.Info("Observed power state", "state", powerState)
	}

	// Detect network addresses
	addresses, err := rfClient.GetNetworkAddresses(ctx)
	if err != nil {
		logger.Error(err, "Failed to get network addresses", "error", err)
		// Non-fatal, continue without addresses
	} else {
		physicalHost.Status.Addresses = internalredfish.ConvertToMachineAddresses(addresses)
		logger.Info("Retrieved network addresses", "count", len(addresses))
	}

	// Connection successful - mark as ready
	setTrue(physicalHost, infrav1.RedfishConnectionReadyCondition, infrav1.RedfishConnectedReason)

	r.applyRunAnnotations(ctx, logger, physicalHost)

	// Determine state based on ConsumerRef
	if physicalHost.Spec.ConsumerRef != nil {
		// Host is claimed: guard transitions that must NOT overwrite the
		// sub-states driven by the annotation handlers above. They include the
		// Error a failed run leaves (provisioningRunFailed), which stays until
		// the host is released; any other Error was about the BMC, and the
		// connection above has just succeeded.
		if physicalHost.Status.State != infrav1.StateInUse && !inProvisioningSubState(physicalHost) {
			logger.Info("Host claimed, transitioning to InUse", "consumer", physicalHost.Spec.ConsumerRef.Name)
			r.updateStatus(physicalHost, infrav1.StateInUse, true, "")
		}
		// HostAvailable follows the claim, not the sub-state, so it is asserted
		// on every claimed reconcile rather than on the InUse edge above: a
		// host that is already Inspecting, Deploying or Ready never crosses that
		// edge. Re-asserting an unchanged status leaves lastTransitionTime alone.
		setFalse(physicalHost, infrav1.HostAvailableCondition, infrav1.HostClaimedReason,
			"Claimed by %s %s", physicalHost.Spec.ConsumerRef.Kind, physicalHost.Spec.ConsumerRef.Name)
		// Runs after the state is set, so the event names the claimed state.
		r.ignoreInspectionRequest(logger, physicalHost)
		if installedOSBootPending(physicalHost) {
			return r.reconcileInstalledOSBoot(ctx, hostRunPass{
				Logger:  logger,
				Host:    physicalHost,
				Redfish: rfClient,
				Run:     runFirstBoot,
			})
		}
	} else {
		r.ignoreInspectionRequest(logger, physicalHost)
		switch {
		case physicalHost.Status.State == infrav1.StateOnboarding:
			return r.reconcileOnboarding(ctx, hostRunPass{
				Logger:  logger,
				Host:    physicalHost,
				Redfish: rfClient,
				Run:     runOnboarding,
			})
		case physicalHost.Status.State == infrav1.StateCleaning:
			return r.reconcileCleaning(ctx, hostRunPass{
				Logger:  logger,
				Host:    physicalHost,
				Redfish: rfClient,
				Run:     runCleaning,
			})
		case cleaningHeld(physicalHost) && cleaningEnabled(physicalHost):
			// failCleaning only logs a failed retire, so it is retried here.
			if err := r.retireCleaningCredentials(ctx, logger, physicalHost); err != nil {
				return ctrl.Result{}, err
			}
			logger.Info("Holding the host in Error after a failed cleaning run", "errorMessage", physicalHost.Status.ErrorMessage)
			return ctrl.Result{RequeueAfter: cleaningIdleRequeue}, nil
		case cleaningHeld(physicalHost):
			return r.skipCleaning(ctx, hostRunPass{
				Logger:  logger,
				Host:    physicalHost,
				Redfish: rfClient,
				Run:     runCleaning,
			})
		}
		if physicalHost.Status.State != infrav1.StateAvailable {
			logger.Info("Host available, transitioning to Available")
			r.updateStatus(physicalHost, infrav1.StateAvailable, true, "")
		}
		// Same level-triggered shape as the claimed branch: True for as long
		// as nobody holds the host.
		setTrue(physicalHost, infrav1.HostAvailableCondition, infrav1.HostAvailableReason)
		if mayStartOnboarding(physicalHost) {
			return r.startOnboarding(ctx, logger, physicalHost)
		}
		clearOnboardingWait(physicalHost)
	}

	logger.Info("Reconciliation complete", "state", physicalHost.Status.State, "ready", physicalHost.Status.Ready)
	return ctrl.Result{RequeueAfter: 5 * time.Minute}, nil
}

// reconcileDelete handles PhysicalHost deletion.
func (r *PhysicalHostReconciler) reconcileDelete(ctx context.Context, logger logr.Logger, physicalHost *infrav1.PhysicalHost) (ctrl.Result, error) {
	logger.Info("Reconciling PhysicalHost deletion")

	// If still claimed, log warning but allow deletion. Guard the Recorder:
	// it may be nil in tests (and historically was unset in main.go), and a
	// nil dereference here would panic the delete reconcile *before* the
	// finalizer is removed, stranding the host in Terminating forever.
	if physicalHost.Spec.ConsumerRef != nil {
		logger.Info("Warning: Deleting PhysicalHost that is still claimed", "consumer", physicalHost.Spec.ConsumerRef.Name)
		if r.Recorder != nil {
			r.Recorder.Eventf(physicalHost, nil, corev1.EventTypeWarning, "DeletingClaimedHost", "Delete",
				"Deleting host that is still claimed by %s", physicalHost.Spec.ConsumerRef.Name)
		}
	}

	// Remove finalizer; the deferred patch persists this.
	if controllerutil.RemoveFinalizer(physicalHost, PhysicalHostFinalizer) {
		logger.Info("Finalizer removed")
	}

	return ctrl.Result{}, nil
}

// updateStatus is a helper to update PhysicalHost status fields.
func (r *PhysicalHostReconciler) updateStatus(ph *infrav1.PhysicalHost, state string, ready bool, errorMsg string) {
	ph.Status.State = state
	ph.Status.Ready = ready
	ph.Status.ErrorMessage = errorMsg
}

// recomputePhysicalHostMetrics lists all PhysicalHosts in the given namespace and
// emits state-gauge + availability metrics in a single List call. Called at the
// top of each Reconcile so metrics stay current even when the reconcile short-circuits.
// Errors are logged and swallowed — a metric failure must not affect reconcile correctness.
func (r *PhysicalHostReconciler) recomputePhysicalHostMetrics(ctx context.Context, logger logr.Logger, namespace string) {
	list := &infrav1.PhysicalHostList{}
	if err := r.List(ctx, list, client.InNamespace(namespace)); err != nil {
		logger.V(1).Info("Failed to list PhysicalHosts for metric recompute; skipping", "err", err.Error())
		return
	}
	counts := make(map[string]int, len(list.Items))
	availableCount := 0
	for _, h := range list.Items {
		counts[h.Status.State]++
		if h.Status.State == infrav1.StateAvailable {
			availableCount++
		}
	}
	internalmetrics.UpdatePhysicalHostStateCounts(namespace, counts)
	internalmetrics.UpdatePhysicalHostAvailability(namespace, availableCount, len(list.Items))
}

// SetupWithManager sets up the controller with the Manager.
func (r *PhysicalHostReconciler) SetupWithManager(mgr ctrl.Manager) error {
	if err := r.validateAndDefault(); err != nil {
		return err
	}
	if r.APIReader == nil {
		r.APIReader = mgr.GetAPIReader()
	}
	return ctrl.NewControllerManagedBy(mgr).
		For(&infrav1.PhysicalHost{}).
		Watches(
			&corev1.Secret{},
			handler.EnqueueRequestsFromMapFunc(r.SecretToPhysicalHosts),
		).
		Watches(
			&infrav1.Beskar7Machine{},
			handler.EnqueueRequestsFromMapFunc(r.Beskar7MachineToPhysicalHost),
			builder.WithPredicates(beskar7MachineProviderIDLanded()),
		).
		WithOptions(controller.Options{
			MaxConcurrentReconciles: maxConcurrentOrDefault(r.MaxConcurrentReconciles),
			// Exponential backoff for Redfish failures that need something to
			// change before a retry can succeed (wrong address, wrong creds,
			// rejected certificate, no ComputerSystem). The previous fixed
			// RequeueAfter: 1*time.Minute on every error path meant a
			// persistently-misconfigured BMC was pinged every 60s forever; now
			// such a host backs off geometrically (5s, 10s, 20s, ... capped at
			// 30m) and settles into a low-frequency check instead of a hot loop.
			//
			// Network-level failures (BMC rebooting, endpoint not yet programmed)
			// never reach this limiter: reconcileNormal returns a flat
			// RequeueAfter with no error for them (retryTransientRedfishFailure),
			// because the failed reconcile's own status write re-enqueues the host
			// ahead of the rate-limited retry and compounds the backoff.
			RateLimiter: workqueue.NewTypedItemExponentialFailureRateLimiter[reconcile.Request](
				5*time.Second,
				30*time.Minute,
			),
		}).
		Complete(r)
}

// SecretToPhysicalHosts maps Secret changes to PhysicalHost reconcile requests:
// a host's BMC credentials Secret, its network data Secret and its
// bootstrap-token Secret. The latter
// carries a controller reference to its host, but Owns would register a second
// Secret watch; one mapper covers both. The watch has no predicate, so an edit
// to the credentials Secret's annotations alone (D-030) reconciles every host
// that names it: that is how annotating the Secret recovers a host refused
// with CredentialsNotAuthorized, which is otherwise only requeued after minutes.
func (r *PhysicalHostReconciler) SecretToPhysicalHosts(ctx context.Context, obj client.Object) []reconcile.Request {
	secret, ok := obj.(*corev1.Secret)
	if !ok {
		r.Log.Error(nil, "Expected a Secret but got something else", "object", obj)
		return nil
	}

	// Find all PhysicalHosts in the same namespace that reference this secret
	physicalHostList := &infrav1.PhysicalHostList{}
	if err := r.List(ctx, physicalHostList, client.InNamespace(secret.Namespace)); err != nil {
		r.Log.Error(err, "Failed to list PhysicalHosts for Secret watch", "secret", secret.Name)
		return nil
	}

	var requests []reconcile.Request
	for _, ph := range physicalHostList.Items {
		// The BMC credentials a host connects with, its bootstrap-token
		// Secret, which mirrorBootstrapCredentials copies into its status,
		// and its network data Secret, which NetworkDataReady describes.
		if ph.Spec.RedfishConnection.CredentialsSecretRef == secret.Name ||
			bootstrapTokenSecretName(ph.Name) == secret.Name ||
			ph.Spec.NetworkDataSecretRef == secret.Name {
			requests = append(requests, reconcile.Request{
				NamespacedName: types.NamespacedName{
					Namespace: ph.Namespace,
					Name:      ph.Name,
				},
			})
		}
	}

	return requests
}

// beskar7MachineProviderIDLanded admits exactly the Beskar7Machine events that
// can make an adoption newly possible: creation with a ProviderID already set
// (clusterctl's mover creates the Beskar7Machine well after its host, so by
// the time it lands ProviderID is already in its Spec — D-028), and an update
// where ProviderID changed. Anything else — status churn, an unrelated spec
// edit, a create with no ProviderID yet — would re-enqueue a host for no
// reason, ping-ponging against Beskar7MachineToPhysicalHost's own watch on
// this controller's host writes.
func beskar7MachineProviderIDLanded() predicate.Funcs {
	return predicate.Funcs{
		CreateFunc: func(e event.CreateEvent) bool {
			m, ok := e.Object.(*infrav1.Beskar7Machine)
			return ok && m.Spec.ProviderID != ""
		},
		UpdateFunc: func(e event.UpdateEvent) bool {
			oldM, ok := e.ObjectOld.(*infrav1.Beskar7Machine)
			if !ok {
				return false
			}
			newM, ok := e.ObjectNew.(*infrav1.Beskar7Machine)
			return ok && oldM.Spec.ProviderID != newM.Spec.ProviderID
		},
		DeleteFunc:  func(event.DeleteEvent) bool { return false },
		GenericFunc: func(event.GenericEvent) bool { return false },
	}
}

// Beskar7MachineToPhysicalHost maps a Beskar7Machine to the PhysicalHost its
// Spec.ProviderID names, so a host adopts as soon as its consumer lands
// (D-028) instead of waiting for its own next resync. parseProviderID rejects
// anything not shaped b7://<namespace>/<name>; the namespace segment must be
// the machine's own unless the machine claims through a pool. The mapping only
// wakes the host; adoption still checks the claim (resolveConsumer).
func (r *PhysicalHostReconciler) Beskar7MachineToPhysicalHost(ctx context.Context, obj client.Object) []reconcile.Request {
	m, ok := obj.(*infrav1.Beskar7Machine)
	if !ok {
		r.Log.Error(nil, "Expected a Beskar7Machine in Beskar7MachineToPhysicalHost map", "object", obj)
		return nil
	}
	if m.Spec.ProviderID == "" {
		return nil
	}
	ns, name, err := parseProviderID(m.Spec.ProviderID)
	if err != nil {
		return nil
	}
	// A host in another namespace is only ever claimed through the machine's pool.
	if ns != m.Namespace && (m.Spec.PoolRef == "" || !r.HostPools) {
		return nil
	}
	return []reconcile.Request{{NamespacedName: types.NamespacedName{Namespace: ns, Name: name}}}
}

// NewPhysicalHostReconciler creates a new PhysicalHostReconciler
func NewPhysicalHostReconciler(
	c client.Client,
	scheme *runtime.Scheme,
	redfishFactory internalredfish.RedfishClientFactory,
	logger logr.Logger,
	recorder events.EventRecorder,
) *PhysicalHostReconciler {
	return &PhysicalHostReconciler{
		Client:               c,
		Log:                  logger,
		Scheme:               scheme,
		Recorder:             recorder,
		RedfishClientFactory: redfishFactory,
	}
}

// defaultFactory sets RedfishClientFactory to the real gofish-backed constructor
// when the caller left it nil. Separated from SetupWithManager to keep the defaulting
// logic directly testable without spinning up a full controller-runtime Manager.
func (r *PhysicalHostReconciler) defaultFactory() error {
	if r.RedfishClientFactory == nil {
		r.RedfishClientFactory = internalredfish.NewClient
	}
	if r.RedfishClientFactory == nil {
		// Should be unreachable, but guard against a future programming error
		// that nilifies the field after this call.
		return fmt.Errorf("PhysicalHostReconciler: RedfishClientFactory is nil after defaulting")
	}
	return nil
}

// bindingReader returns the reader the bindings of the annotations are checked
// with, and a host about to boot a cleaning run is compared against
// (hostReadBehind): APIReader, or Client when none was set (a reconciler built
// outside a manager).
func (r *PhysicalHostReconciler) bindingReader() client.Reader {
	if r.APIReader != nil {
		return r.APIReader
	}
	return r.Client
}

// bindingClaims is bindingReader with the host pool switch, for checking a claim's callbacks.
func (r *PhysicalHostReconciler) bindingClaims() claimReader {
	return claimReader{Reader: r.bindingReader(), hostPools: r.HostPools}
}

// validateAndDefault defaults the RedfishClientFactory and validates that
// BootstrapURLBase is non-empty. Both are required for normal operation;
// failing fast at setup time keeps a host from being published without its
// bootstrap URL.
func (r *PhysicalHostReconciler) validateAndDefault() error {
	if err := r.defaultFactory(); err != nil {
		return err
	}
	if r.BootstrapURLBase == "" {
		return fmt.Errorf("PhysicalHostReconciler: BootstrapURLBase is empty; set --bootstrap-url-base")
	}
	return r.validateCleaningConfig()
}
