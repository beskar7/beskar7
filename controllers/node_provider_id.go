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
	"strings"
	"time"

	infrav1 "github.com/beskar7/beskar7/api/v1beta2"
	"github.com/go-logr/logr"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/cluster-api/controllers/clustercache"
	"sigs.k8s.io/cluster-api/util"
	"sigs.k8s.io/cluster-api/util/annotations"
	"sigs.k8s.io/cluster-api/util/conditions"
	"sigs.k8s.io/cluster-api/util/patch"
	"sigs.k8s.io/cluster-api/util/predicates"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
)

const (
	// nodeNotFoundRequeue is how often a Ready machine looks for its Node while the host joins.
	nodeNotFoundRequeue = 15 * time.Second

	// workloadClusterUnreachableRequeue is how often a Ready machine retries an unreachable workload cluster.
	workloadClusterUnreachableRequeue = 30 * time.Second

	// nodeProviderIDMismatchRequeue is the backstop for a mismatched Node, whose fix no watch here sees.
	nodeProviderIDMismatchRequeue = 5 * time.Minute

	// workloadValueMaxLen caps a value from the workload cluster before it reaches a condition, a log or an error.
	workloadValueMaxLen = 256

	// workloadValueCutMarker ends a value cut at workloadValueMaxLen.
	workloadValueCutMarker = "..."

	// workloadCallTimeout bounds each call to a workload API server, below ClusterCache's 10s client timeout.
	workloadCallTimeout = 5 * time.Second
)

// boundWorkloadValue cuts s to workloadValueMaxLen bytes without splitting a rune; callers quote it with %q.
func boundWorkloadValue(s string) string {
	if len(s) <= workloadValueMaxLen {
		return s
	}
	return strings.ToValidUTF8(s[:workloadValueMaxLen], "") + workloadValueCutMarker
}

// reconcileNodeProviderID sets the machine's ProviderID on the workload Node named after the owner Machine
// while that Node has none (#297).
func (r *NodeProviderIDReconciler) reconcileNodeProviderID(
	ctx context.Context,
	logger logr.Logger,
	b7machine *infrav1.Beskar7Machine,
) (ctrl.Result, error) {
	// No ClusterCache means --enable-node-provider-id is off; a condition left from when it was on would never change.
	if r.ClusterCache == nil {
		conditions.Delete(b7machine, infrav1.NodeProviderIDReadyCondition)
		return ctrl.Result{}, nil
	}
	if !b7machine.Status.Ready || b7machine.Spec.ProviderID == "" {
		return ctrl.Result{}, nil
	}

	machine, err := util.GetOwnerMachine(ctx, r.Client, b7machine.ObjectMeta)
	if err != nil {
		return ctrl.Result{}, fmt.Errorf("get owner Machine: %w", err)
	}
	if machine == nil {
		return ctrl.Result{}, nil
	}

	cluster, err := util.GetClusterFromMetadata(ctx, r.Client, machine.ObjectMeta)
	if err != nil {
		return ctrl.Result{}, fmt.Errorf("get Cluster of Machine %q: %w", machine.Name, err)
	}
	// Pausing stops this controller like the Beskar7Machine controller; that one owns the Paused condition.
	if annotations.IsPaused(cluster, b7machine) {
		return ctrl.Result{}, nil
	}
	// Same check as the ClusterCache filter, so an opted-out cluster is never asked for and carries no condition.
	optedIn, err := nodeProviderIDOptedIn(ctx, r.Client, cluster)
	if err != nil {
		return ctrl.Result{}, fmt.Errorf("read the setNodeProviderID of Cluster %q: %w", cluster.Name, err)
	}
	if !optedIn {
		conditions.Delete(b7machine, infrav1.NodeProviderIDReadyCondition)
		return ctrl.Result{}, nil
	}

	if machine.Status.NodeRef.IsDefined() {
		// Cluster API matched the Node by providerID, so it carries ours.
		setTrue(b7machine, infrav1.NodeProviderIDReadyCondition, infrav1.NodeProviderIDSetReason)
		return ctrl.Result{}, nil
	}

	// Uncached, so no Node informer runs on every workload cluster for a few reads.
	workloadClient, err := r.ClusterCache.GetUncachedClient(ctx, client.ObjectKeyFromObject(cluster))
	if err != nil {
		reason := boundWorkloadValue(err.Error())
		logger.V(1).Info("No client for the workload cluster yet", "cluster", cluster.Name, "err", reason)
		setFalse(b7machine, infrav1.NodeProviderIDReadyCondition, infrav1.WorkloadClusterUnreachableReason,
			"Workload cluster %q is not reachable: %q", cluster.Name, reason)
		return ctrl.Result{RequeueAfter: workloadClusterUnreachableRequeue}, nil
	}

	node := &corev1.Node{}
	getCtx, cancelGet := context.WithTimeout(ctx, workloadCallTimeout)
	err = workloadClient.Get(getCtx, client.ObjectKey{Name: machine.Name}, node)
	cancelGet()
	if err != nil {
		if apierrors.IsNotFound(err) {
			setFalse(b7machine, infrav1.NodeProviderIDReadyCondition, infrav1.NodeNotFoundReason,
				"Node %q has not registered in workload cluster %q yet", machine.Name, cluster.Name)
			return ctrl.Result{RequeueAfter: nodeNotFoundRequeue}, nil
		}
		setFalse(b7machine, infrav1.NodeProviderIDReadyCondition, infrav1.WorkloadClusterUnreachableReason,
			"Reading Node %q from workload cluster %q failed: %q",
			machine.Name,
			cluster.Name,
			boundWorkloadValue(err.Error()))
		return ctrl.Result{RequeueAfter: workloadClusterUnreachableRequeue}, nil
	}

	want := b7machine.Spec.ProviderID
	switch node.Spec.ProviderID {
	case want:
		setTrue(b7machine, infrav1.NodeProviderIDReadyCondition, infrav1.NodeProviderIDSetReason)
		return ctrl.Result{}, nil
	case "":
		// Fall through to the patch below.
	default:
		nodeProviderID := boundWorkloadValue(node.Spec.ProviderID)
		logger.V(1).Info("Node has a different providerID; not changing it", "node", node.Name,
			"nodeProviderID", nodeProviderID, "providerID", want)
		setFalse(b7machine, infrav1.NodeProviderIDReadyCondition, infrav1.NodeProviderIDMismatchReason,
			"Node %q has providerID %q, expected %q", node.Name, nodeProviderID, want)
		return ctrl.Result{RequeueAfter: nodeProviderIDMismatchRequeue}, nil
	}

	// The lock makes a racing writer win even without the API server's providerID immutability rule.
	before := node.DeepCopy()
	node.Spec.ProviderID = want
	patchCtx, cancelPatch := context.WithTimeout(ctx, workloadCallTimeout)
	err = workloadClient.Patch(patchCtx, node, client.MergeFromWithOptions(before, client.MergeFromWithOptimisticLock{}))
	cancelPatch()
	if apierrors.IsConflict(err) {
		logger.V(1).Info("Node changed since it was read; reading it again", "node", node.Name)
		return ctrl.Result{RequeueAfter: requeueShortly}, nil
	}
	if err != nil {
		return ctrl.Result{}, fmt.Errorf("set providerID on Node %q: %q", node.Name, boundWorkloadValue(err.Error()))
	}
	logger.Info("Set providerID on the workload cluster Node", "node", node.Name, "providerID", want)
	setTrue(b7machine, infrav1.NodeProviderIDReadyCondition, infrav1.NodeProviderIDSetReason)
	return ctrl.Result{}, nil
}

// Helper functions
func providerID(namespace, name string) string {
	return fmt.Sprintf("%s%s/%s", ProviderIDPrefix, namespace, name)
}

func parseProviderID(id string) (string, string, error) {
	rest, ok := strings.CutPrefix(id, ProviderIDPrefix)
	if !ok {
		return "", "", fmt.Errorf("invalid provider ID %q: missing %q prefix", id, ProviderIDPrefix)
	}
	parts := strings.SplitN(rest, "/", 2)
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return "", "", fmt.Errorf("invalid provider ID %q: expected %s<namespace>/<name>", id, ProviderIDPrefix)
	}
	if strings.Contains(parts[1], "/") {
		return "", "", fmt.Errorf("invalid provider ID %q: name segment contains '/'", id)
	}
	return parts[0], parts[1], nil
}

// nodeProviderIDControllerName sets this controller apart from the Beskar7Machine controller, which has the same For.
const nodeProviderIDControllerName = "beskar7machine-nodeproviderid"

// NodeProviderIDReconciler sets Node.spec.providerID on workload clusters (#297) in a queue of its own,
// so a slow workload API server never holds the Beskar7Machine controller's workers.
type NodeProviderIDReconciler struct {
	client.Client
	Log logr.Logger
	// ClusterCache gives clients for workload clusters; nil means --enable-node-provider-id is off.
	ClusterCache clustercache.ClusterCache
	// MaxConcurrentReconciles is the worker count for this controller. Zero
	// means DefaultMaxConcurrentReconciles (1).
	MaxConcurrentReconciles int
}

// Reconcile writes only NodeProviderIDReady, so the Beskar7Machine controller's conditions are never overwritten.
func (r *NodeProviderIDReconciler) Reconcile(ctx context.Context, req ctrl.Request) (_ ctrl.Result, reterr error) {
	logger := r.Log.WithValues("beskar7machine", req.NamespacedName)

	b7machine := &infrav1.Beskar7Machine{}
	if err := r.Get(ctx, req.NamespacedName, b7machine); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	if !b7machine.DeletionTimestamp.IsZero() {
		return ctrl.Result{}, nil
	}

	patchHelper, err := patch.NewHelper(b7machine, r.Client)
	if err != nil {
		return ctrl.Result{}, err
	}
	defer func() {
		err := patchHelper.Patch(ctx, b7machine, patch.WithOwnedConditions{Conditions: []string{
			infrav1.NodeProviderIDReadyCondition,
		}})
		// A machine deleted while this pass ran is gone, which is not an error.
		if err != nil && !onlyNotFound(err) {
			reterr = errors.Join(reterr, err)
		}
	}()

	return r.reconcileNodeProviderID(ctx, logger, b7machine)
}

// SetupWithManager registers the controller with its own name, queue and workers.
func (r *NodeProviderIDReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		Named(nodeProviderIDControllerName).
		For(
			&infrav1.Beskar7Machine{},
			builder.WithPredicates(nodeProviderIDCandidate())).
		// An opt-in flip or an unpause changes nothing on the machine, and a paused pass sets no timer.
		Watches(
			&clusterv1.Cluster{},
			handler.EnqueueRequestsFromMapFunc(r.ClusterToBeskar7Machines),
			builder.WithPredicates(nodeProviderIDClusterChanged(mgr.GetScheme(), r.Log))).
		WithOptions(controller.Options{
			MaxConcurrentReconciles: maxConcurrentOrDefault(r.MaxConcurrentReconciles),
		}).
		Complete(r)
}

// nodeProviderIDClusterChanged passes a Cluster update that changes what this controller does for its machines:
// the opt-in annotation, or a pause or unpause through spec.paused or the paused annotation.
func nodeProviderIDClusterChanged(scheme *runtime.Scheme, logger logr.Logger) predicate.Funcs {
	optIn := nodeProviderIDAnnotationChanged()
	pausedSpec := predicates.ClusterPausedTransitions(scheme, logger)
	return predicate.Funcs{
		CreateFunc:  func(event.CreateEvent) bool { return false },
		DeleteFunc:  func(event.DeleteEvent) bool { return false },
		GenericFunc: func(event.GenericEvent) bool { return false },
		UpdateFunc: func(e event.UpdateEvent) bool {
			if e.ObjectOld == nil || e.ObjectNew == nil {
				return false
			}
			return optIn.Update(e) || pausedSpec.Update(e) ||
				annotations.HasPaused(e.ObjectOld) != annotations.HasPaused(e.ObjectNew)
		},
	}
}

// nodeProviderIDCandidate passes a Beskar7Machine this controller may act on: Ready, or still carrying its condition.
// Updates pass only when Ready, the providerID or the paused annotation changed, so this controller's own status
// writes do not wake it.
func nodeProviderIDCandidate() predicate.Funcs {
	candidate := func(obj client.Object) (*infrav1.Beskar7Machine, bool) {
		b7machine, ok := obj.(*infrav1.Beskar7Machine)
		if !ok {
			return nil, false
		}
		return b7machine, b7machine.Status.Ready || conditions.Has(b7machine, infrav1.NodeProviderIDReadyCondition)
	}
	return predicate.Funcs{
		CreateFunc: func(e event.CreateEvent) bool {
			_, ok := candidate(e.Object)
			return ok
		},
		UpdateFunc: func(e event.UpdateEvent) bool {
			oldMachine, okOld := e.ObjectOld.(*infrav1.Beskar7Machine)
			newMachine, okNew := candidate(e.ObjectNew)
			if !okOld || !okNew {
				return false
			}
			return oldMachine.Status.Ready != newMachine.Status.Ready ||
				oldMachine.Spec.ProviderID != newMachine.Spec.ProviderID ||
				annotations.HasPaused(oldMachine) != annotations.HasPaused(newMachine)
		},
		DeleteFunc:  func(event.DeleteEvent) bool { return false },
		GenericFunc: func(event.GenericEvent) bool { return false },
	}
}

const (
	// beskar7ClusterKind is the infrastructure kind a Cluster must reference to opt in.
	beskar7ClusterKind = "Beskar7Cluster"

	// nodeProviderIDFilterTimeout bounds the filter's Beskar7Cluster read, which has no caller context.
	nodeProviderIDFilterTimeout = 5 * time.Second
)

// beskar7ClusterKey is the key of the Beskar7Cluster the Cluster's infrastructureRef names; false for any other ref.
func beskar7ClusterKey(cluster *clusterv1.Cluster) (client.ObjectKey, bool) {
	if cluster == nil {
		return client.ObjectKey{}, false
	}
	ref := cluster.Spec.InfrastructureRef
	if ref.Kind != beskar7ClusterKind || ref.APIGroup != infrav1.GroupVersion.Group || ref.Name == "" {
		return client.ObjectKey{}, false
	}
	return client.ObjectKey{Namespace: cluster.Namespace, Name: ref.Name}, true
}

// nodeProviderIDOptedIn reads spec.setNodeProviderID from the Beskar7Cluster the Cluster's infrastructureRef names.
func nodeProviderIDOptedIn(ctx context.Context, reader client.Reader, cluster *clusterv1.Cluster) (bool, error) {
	key, ok := beskar7ClusterKey(cluster)
	if !ok {
		return false, nil
	}
	b7cluster := &infrav1.Beskar7Cluster{}
	if err := reader.Get(ctx, key, b7cluster); err != nil {
		return false, client.IgnoreNotFound(err)
	}
	return b7cluster.Spec.SetNodeProviderID, nil
}

// NewNodeProviderIDClusterFilter returns the ClusterCache filter, which passes only a Cluster whose Beskar7Cluster
// opted in. NodeProviderIDAnnotation only makes ClusterCache run it again; a failed read keeps the Cluster out.
func NewNodeProviderIDClusterFilter(reader client.Reader) func(*clusterv1.Cluster) bool {
	logger := ctrl.Log.WithName("node-provider-id-filter")
	return func(cluster *clusterv1.Cluster) bool {
		ctx, cancel := context.WithTimeout(context.Background(), nodeProviderIDFilterTimeout)
		defer cancel()
		optedIn, err := nodeProviderIDOptedIn(ctx, reader, cluster)
		if err != nil {
			logger.Error(err, "Failed to read the Beskar7Cluster; not connecting",
				"cluster", client.ObjectKeyFromObject(cluster))
			return false
		}
		return optedIn
	}
}

// reconcileNodeProviderIDAnnotation mirrors spec.setNodeProviderID onto the owner Cluster as NodeProviderIDAnnotation.
func (r *Beskar7ClusterReconciler) reconcileNodeProviderIDAnnotation(ctx context.Context, logger logr.Logger, cluster *clusterv1.Cluster, b7cluster *infrav1.Beskar7Cluster) error {
	// With the operator switch off the manager writes nothing to the Cluster, so no tenant sees an opt-in take effect.
	if !r.NodeProviderIDEnabled {
		return nil
	}
	// Only the Beskar7Cluster the Cluster's infrastructureRef names may switch it.
	if key, ok := beskar7ClusterKey(cluster); !ok || key.Name != b7cluster.Name {
		logger.V(1).Info("Cluster's infrastructureRef names another object; not mirroring setNodeProviderID")
		return nil
	}

	want := b7cluster.Spec.SetNodeProviderID
	value, has := cluster.GetAnnotations()[NodeProviderIDAnnotation]
	if want && value == NodeProviderIDAnnotationValue {
		return nil
	}
	if !want && !has {
		return nil
	}

	// Deletes only our key: a MergeFrom of an emptied map sends "annotations": null and drops other writers' keys.
	patch := removeAnnotationsPatch(NodeProviderIDAnnotation)
	if want {
		before := cluster.DeepCopy()
		annotations := cluster.GetAnnotations()
		if annotations == nil {
			annotations = map[string]string{}
		}
		annotations[NodeProviderIDAnnotation] = NodeProviderIDAnnotationValue
		cluster.SetAnnotations(annotations)
		patch = client.MergeFrom(before)
	}
	if err := r.Patch(ctx, cluster, patch); err != nil {
		return fmt.Errorf("mirror setNodeProviderID onto Cluster %q: %w", cluster.Name, err)
	}
	logger.Info("Mirrored setNodeProviderID onto the Cluster", "setNodeProviderID", want)
	return nil
}

// nodeProviderIDAnnotationChanged passes a Cluster update only when NodeProviderIDAnnotation changed.
func nodeProviderIDAnnotationChanged() predicate.Funcs {
	return predicate.Funcs{
		CreateFunc:  func(event.CreateEvent) bool { return false },
		DeleteFunc:  func(event.DeleteEvent) bool { return false },
		GenericFunc: func(event.GenericEvent) bool { return false },
		UpdateFunc: func(e event.UpdateEvent) bool {
			if e.ObjectOld == nil || e.ObjectNew == nil {
				return false
			}
			return e.ObjectOld.GetAnnotations()[NodeProviderIDAnnotation] != e.ObjectNew.GetAnnotations()[NodeProviderIDAnnotation]
		},
	}
}

// ClusterToBeskar7Machines maps a Cluster to the Beskar7Machines labelled with its name.
func (r *NodeProviderIDReconciler) ClusterToBeskar7Machines(
	ctx context.Context,
	obj client.Object,
) []reconcile.Request {
	cluster, ok := obj.(*clusterv1.Cluster)
	if !ok {
		return nil
	}
	machines := &infrav1.Beskar7MachineList{}
	if err := r.List(ctx, machines, client.InNamespace(cluster.Namespace),
		client.MatchingLabels{clusterv1.ClusterNameLabel: cluster.Name}); err != nil {
		r.Log.Error(err, "Failed to list Beskar7Machines of a Cluster", "cluster", client.ObjectKeyFromObject(cluster))
		return nil
	}
	requests := make([]reconcile.Request, 0, len(machines.Items))
	for i := range machines.Items {
		requests = append(requests, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(&machines.Items[i])})
	}
	return requests
}
