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

package controllers

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"strings"
	"time"

	"github.com/go-logr/logr"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/validation"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	ipamv1 "sigs.k8s.io/cluster-api/api/ipam/v1beta2"
	"sigs.k8s.io/cluster-api/util/conditions"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	infrav1 "github.com/beskar7/beskar7/api/v1beta2"
)

const (
	// KeptIPAddressLabel is on every IPAddressClaim the controller kept after it
	// deleted the machine it belonged to, because the host may still be on and use
	// the address. An event says so too, but events are gone after an hour by
	// default. The claim is to be deleted by hand once the host is off.
	KeptIPAddressLabel = "beskar7.infrastructure.cluster.x-k8s.io/kept-ip-address"
	// IPAddressHostAnnotation names, as <namespace>/<name>, the host that may use
	// the address of an IPAddressClaim. It is how the release knows which host has
	// to be off, also when that host object is gone or the machine holds another
	// host by then. So it must be on the claim before the address can reach a host
	// (#567), and it is on every kept claim.
	IPAddressHostAnnotation = "beskar7.infrastructure.cluster.x-k8s.io/ip-address-host"

	// clusterctlMoveHierarchyLabel is clusterctlv1.ClusterctlMoveHierarchyLabel,
	// copied for the same reason as clusterctlDeleteForMoveAnnotation.
	clusterctlMoveHierarchyLabel = "clusterctl.cluster.x-k8s.io/move-hierarchy"

	// ipAddressPollInterval is how often a machine that waits for an address
	// looks again. A timer, not a watch: see ensureIPAddresses.
	ipAddressPollInterval = 10 * time.Second

	// maxInvalidNetworkDataMessage keeps a message that quotes the template short.
	maxInvalidNetworkDataMessage = 512
)

// ensureNetworkData checks spec.networkData and gets its addresses. The machine
// may go on to claim a host only when proceed is true.
//
// It does nothing once the machine has a providerID: a stricter check in a later
// release, or a lost claim, must not touch a machine that runs.
func (r *Beskar7MachineReconciler) ensureNetworkData(
	ctx context.Context,
	logger logr.Logger,
	b7machine *infrav1.Beskar7Machine,
	machine *clusterv1.Machine,
) (result ctrl.Result, proceed bool, err error) {
	networkData := b7machine.Spec.NetworkData
	if networkData == nil || b7machine.Spec.ProviderID != "" {
		return ctrl.Result{}, true, nil
	}

	if err := checkNetworkData(b7machine); err != nil {
		logger.Info("spec.networkData is invalid", "reason", err.Error())
		r.markTerminalFailure(b7machine, infrav1.InvalidNetworkDataReason, "spec.networkData is invalid: "+err.Error())
		return ctrl.Result{}, false, nil
	}

	bound, waiting, err := r.ensureIPAddresses(ctx, logger, b7machine, machine)
	if err != nil {
		setFalse(b7machine, infrav1.InfrastructureReadyCondition, infrav1.WaitingForIPAddressReason,
			"Cannot get the IP addresses of spec.networkData: %v", err)
		return ctrl.Result{}, false, err
	}
	if len(waiting) > 0 {
		logger.V(1).Info("Waiting for IP addresses", "waiting", waiting)
		setFalse(b7machine, infrav1.InfrastructureReadyCondition, infrav1.WaitingForIPAddressReason,
			"%d of %d IP addresses are not ready: %s", len(waiting), len(networkData.Addresses), strings.Join(waiting, "; "))
		return ctrl.Result{RequeueAfter: ipAddressPollInterval}, false, nil
	}

	// Stop here until the controller renders the template (#567). Going on would
	// install the host without the network its spec asks for.
	logger.Info("spec.networkData is not rendered by this version; claiming no PhysicalHost", "addresses", bound)
	setFalse(b7machine, infrav1.InfrastructureReadyCondition, infrav1.WaitingForNetworkDataReason,
		"This version does not render spec.networkData yet, so no PhysicalHost is claimed. Addresses: %s",
		strings.Join(bound, ", "))
	return ctrl.Result{}, false, nil
}

// checkNetworkData reports what is wrong with spec.networkData.
func checkNetworkData(b7machine *infrav1.Beskar7Machine) error {
	for _, address := range b7machine.Spec.NetworkData.Addresses {
		if name := ipAddressClaimName(b7machine, address.Name); len(name) > validation.DNS1123SubdomainMaxLength {
			return fmt.Errorf("the IPAddressClaim name for address %q would be %d characters long, more than the %d allowed",
				address.Name, len(name), validation.DNS1123SubdomainMaxLength)
		}
	}
	if err := checkNetworkDataTemplate(b7machine.Spec.NetworkData); err != nil {
		message := err.Error()
		if len(message) > maxInvalidNetworkDataMessage {
			message = strings.ToValidUTF8(message[:maxInvalidNetworkDataMessage], "") + "..."
		}
		return errors.New(message)
	}
	return nil
}

func ipAddressClaimName(b7machine *infrav1.Beskar7Machine, address string) string {
	return b7machine.Name + "-" + address
}

// ensureIPAddresses creates the machine's missing IPAddressClaims and reports,
// in the order of the spec, the addresses that are bound and why the others are
// not.
//
// The claims and addresses are read by name through the API server. A read
// through the manager's cache would start a watch, which needs rights the
// controller does not have, and where someone manages the Roles themselves and
// has not added the new rule, the manager would stop for every machine.
func (r *Beskar7MachineReconciler) ensureIPAddresses(
	ctx context.Context,
	logger logr.Logger,
	b7machine *infrav1.Beskar7Machine,
	machine *clusterv1.Machine,
) (bound, waiting []string, err error) {
	for _, address := range b7machine.Spec.NetworkData.Addresses {
		claim, err := r.ensureIPAddressClaim(ctx, logger, b7machine, machine, address)
		if err != nil {
			return nil, nil, err
		}
		value, why, err := r.boundIPAddress(ctx, b7machine, claim)
		if err != nil {
			return nil, nil, err
		}
		if why != "" {
			waiting = append(waiting, fmt.Sprintf("IPAddressClaim %s %s", claim.Name, why))
			continue
		}
		bound = append(bound, address.Name+"="+value)
	}
	return bound, waiting, nil
}

// ensureIPAddressClaim returns the claim for address, which it creates if there is none.
func (r *Beskar7MachineReconciler) ensureIPAddressClaim(
	ctx context.Context,
	logger logr.Logger,
	b7machine *infrav1.Beskar7Machine,
	machine *clusterv1.Machine,
	address infrav1.MachineNetworkAddress,
) (*ipamv1.IPAddressClaim, error) {
	key := client.ObjectKey{Namespace: b7machine.Namespace, Name: ipAddressClaimName(b7machine, address.Name)}
	claim := &ipamv1.IPAddressClaim{}
	err := r.liveReader().Get(ctx, key, claim)
	if err == nil {
		return claim, nil
	}
	if !apierrors.IsNotFound(err) {
		return nil, fmt.Errorf("reading IPAddressClaim %s: %w", key.Name, err)
	}

	// The cluster name lets the IPAM provider see that the Cluster is paused, and
	// clusterctl move follows the owner reference.
	claim = &ipamv1.IPAddressClaim{
		ObjectMeta: metav1.ObjectMeta{
			Name:      key.Name,
			Namespace: key.Namespace,
			Labels:    map[string]string{clusterv1.ClusterNameLabel: machine.Spec.ClusterName},
		},
		Spec: ipamv1.IPAddressClaimSpec{ClusterName: machine.Spec.ClusterName, PoolRef: address.PoolRef},
	}
	if err := controllerutil.SetControllerReference(b7machine, claim, r.Scheme); err != nil {
		return nil, fmt.Errorf("owning IPAddressClaim %s: %w", key.Name, err)
	}
	if err := r.Create(ctx, claim); err != nil {
		return nil, fmt.Errorf("creating IPAddressClaim %s: %w", key.Name, err)
	}
	logger.Info("Created IPAddressClaim", "claim", key.Name, "pool", address.PoolRef.Name)
	return claim, nil
}

// boundIPAddress returns claim's address with its prefix, or why the machine
// cannot use it yet.
//
// A claim that this machine does not own is never used. There can be one under
// the right name when a machine is recreated under its old name: the claim still
// belongs to the old machine, or was kept for its host.
func (r *Beskar7MachineReconciler) boundIPAddress(
	ctx context.Context,
	b7machine *infrav1.Beskar7Machine,
	claim *ipamv1.IPAddressClaim,
) (value, why string, err error) {
	_, kept := claim.Labels[KeptIPAddressLabel]
	switch {
	case !metav1.IsControlledBy(claim, b7machine) && kept:
		return "", fmt.Sprintf("was kept for host %s, which may still be on: delete the claim once it is off",
			claim.Annotations[IPAddressHostAnnotation]), nil
	case !metav1.IsControlledBy(claim, b7machine):
		return "", "belongs to something else", nil
	case !claim.DeletionTimestamp.IsZero():
		return "", "is being deleted", nil
	case claim.Status.AddressRef.Name == "":
		if reason := ipAddressClaimReason(claim); reason != "" {
			return "", "is not bound (" + reason + ")", nil
		}
		return "", "is not bound", nil
	}

	address := &ipamv1.IPAddress{}
	key := client.ObjectKey{Namespace: claim.Namespace, Name: claim.Status.AddressRef.Name}
	if err := r.liveReader().Get(ctx, key, address); err != nil {
		if apierrors.IsNotFound(err) {
			return "", "names an IPAddress that does not exist", nil
		}
		return "", "", fmt.Errorf("reading IPAddress %s: %w", key.Name, err)
	}
	if address.Spec.ClaimRef.Name != claim.Name {
		return "", "names an IPAddress of another claim", nil
	}
	prefix, ok := ipAddressPrefix(&address.Spec)
	if !ok {
		return "", "has an IPAddress that is not valid", nil
	}
	return prefix.String(), "", nil
}

// ipAddressPrefix parses an address with its prefix. An address or gateway with
// a zone is not valid: the zone can hold any text, and these end up in YAML.
func ipAddressPrefix(spec *ipamv1.IPAddressSpec) (netip.Prefix, bool) {
	address, err := netip.ParseAddr(spec.Address)
	if err != nil || address.Zone() != "" || spec.Prefix == nil {
		return netip.Prefix{}, false
	}
	if spec.Gateway != "" {
		if gateway, err := netip.ParseAddr(spec.Gateway); err != nil || gateway.Zone() != "" {
			return netip.Prefix{}, false
		}
	}
	prefix := netip.PrefixFrom(address, int(*spec.Prefix))
	return prefix, prefix.IsValid()
}

// ipAddressClaimReason is the claim's own reason for not being ready, such as
// PoolExhausted. An IPAM provider on the v1beta1 contract sets the deprecated
// conditions only.
func ipAddressClaimReason(claim *ipamv1.IPAddressClaim) string {
	if ready := conditions.Get(claim, ipamv1.IPAddressClaimReadyCondition); ready != nil {
		return ready.Reason
	}
	for _, condition := range claim.GetV1Beta1Conditions() {
		if condition.Type == clusterv1.ReadyV1Beta1Condition {
			return condition.Reason
		}
	}
	return ""
}

// releaseIPAddresses gives the addresses of a deleted machine back to their
// pools, or keeps them reserved when a host may still use them (ipAddressInUse):
// the old OS would go on using them, next to the machine that gets them next.
// host is the host the machine releases, nil if it holds none, and hostOff says
// whether it is known to be off.
//
// It runs before the machine's finalizer is removed, and an error keeps the
// finalizer. Kubernetes deletes a claim together with its owner, so a claim that
// is to stay must have lost its owner reference by then.
func (r *Beskar7MachineReconciler) releaseIPAddresses(
	ctx context.Context,
	logger logr.Logger,
	b7machine *infrav1.Beskar7Machine,
	host *infrav1.PhysicalHost,
	hostOff bool,
) (err error) {
	if b7machine.Spec.NetworkData == nil {
		return nil
	}
	defer func() {
		if err != nil {
			setFalse(b7machine, infrav1.InfrastructureReadyCondition, infrav1.ReleaseIPAddressFailedReason,
				"Cannot release the IP addresses of spec.networkData, retrying: %v", err)
		}
	}()
	for _, address := range b7machine.Spec.NetworkData.Addresses {
		key := client.ObjectKey{Namespace: b7machine.Namespace, Name: ipAddressClaimName(b7machine, address.Name)}
		claim := &ipamv1.IPAddressClaim{}
		if err := r.liveReader().Get(ctx, key, claim); err != nil {
			if apierrors.IsNotFound(err) {
				continue
			}
			if meta.IsNoMatchError(err) {
				// The cluster has no IPAM API, so there is no claim either.
				return nil
			}
			return fmt.Errorf("reading IPAddressClaim %s: %w", key.Name, err)
		}
		// Someone else's, kept by an earlier pass, or already on its way out.
		if !metav1.IsControlledBy(claim, b7machine) || !claim.DeletionTimestamp.IsZero() {
			continue
		}
		usedBy := ipAddressHost(b7machine, claim)
		if ipAddressInUse(usedBy, host, hostOff) {
			if err := r.keepIPAddress(ctx, logger, b7machine, host, claim, usedBy); err != nil {
				return err
			}
			continue
		}
		if err := r.Delete(ctx, claim, client.Preconditions{UID: &claim.UID}); client.IgnoreNotFound(err) != nil {
			return fmt.Errorf("deleting IPAddressClaim %s: %w", key.Name, err)
		}
		logger.Info("Deleted IPAddressClaim", "claim", key.Name)
	}
	return nil
}

// ipAddressHost names the host that may use claim's address, or is empty when no
// host got it. A providerID means that the machine's OS booted there.
func ipAddressHost(b7machine *infrav1.Beskar7Machine, claim *ipamv1.IPAddressClaim) string {
	if host := claim.Annotations[IPAddressHostAnnotation]; host != "" {
		return host
	}
	return strings.TrimPrefix(b7machine.Spec.ProviderID, ProviderIDPrefix)
}

// ipAddressInUse reports whether an address may still be used by usedBy, the
// host that got it. Only a host that is known to be off, and is that very host,
// says no. The machine can hold another one: when its host object is deleted, it
// claims the next.
func ipAddressInUse(usedBy string, host *infrav1.PhysicalHost, hostOff bool) bool {
	if host == nil {
		return usedBy != ""
	}
	return !hostOff || (usedBy != "" && usedBy != client.ObjectKeyFromObject(host).String())
}

// keepIPAddress makes claim outlive the machine and says so. usedBy is the host
// that may use the address, and host the one that is being released.
func (r *Beskar7MachineReconciler) keepIPAddress(
	ctx context.Context,
	logger logr.Logger,
	b7machine *infrav1.Beskar7Machine,
	host *infrav1.PhysicalHost,
	claim *ipamv1.IPAddressClaim,
	usedBy string,
) error {
	if host != nil {
		released := client.ObjectKeyFromObject(host).String()
		if usedBy == "" {
			usedBy = released
		} else if usedBy != released {
			host = nil // the event is not about this host
		}
	}

	base := claim.DeepCopy()
	var owners []metav1.OwnerReference
	for _, owner := range claim.OwnerReferences {
		if owner.UID != b7machine.UID {
			owners = append(owners, owner)
		}
	}
	claim.OwnerReferences = owners
	metav1.SetMetaDataLabel(&claim.ObjectMeta, KeptIPAddressLabel, "true")
	// Without an owner, clusterctl move takes only what has this label.
	metav1.SetMetaDataLabel(&claim.ObjectMeta, clusterctlMoveHierarchyLabel, "")
	metav1.SetMetaDataAnnotation(&claim.ObjectMeta, IPAddressHostAnnotation, usedBy)
	patch := client.MergeFromWithOptions(base, client.MergeFromWithOptimisticLock{})
	if err := r.Patch(ctx, claim, patch); err != nil {
		if apierrors.IsNotFound(err) {
			return nil
		}
		return fmt.Errorf("keeping IPAddressClaim %s: %w", claim.Name, err)
	}

	logger.Info("Kept IPAddressClaim: the host may still be on", "claim", claim.Name, "host", usedBy)
	if r.Recorder == nil {
		return nil
	}
	const note = "Beskar7Machine %s/%s is deleted, but host %s may still be on. IPAddressClaim %s/%s stays, so that " +
		"nothing else gets its address. Delete the claim once the host is off"
	args := []any{b7machine.Namespace, b7machine.Name, usedBy, claim.Namespace, claim.Name}
	if host != nil {
		// The claim is the related object, or the recorder would fold the events
		// of a machine's second claim into those of the first.
		r.Recorder.Eventf(host, claim, corev1.EventTypeWarning, "IPAddressKept", "Release", note, args...)
	} else {
		r.Recorder.Eventf(claim, nil, corev1.EventTypeWarning, "IPAddressKept", "Release", note, args...)
	}
	return nil
}
