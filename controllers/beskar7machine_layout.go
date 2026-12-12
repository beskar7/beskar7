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
	"time"

	"github.com/go-logr/logr"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/cluster-api/util"
	"sigs.k8s.io/cluster-api/util/conditions"
	ctrl "sigs.k8s.io/controller-runtime"

	infrav1 "github.com/beskar7/beskar7/api/v1beta2"
)

const (
	// bootstrapFormatSecretKey is the bootstrap data Secret key naming the data's format (CAPI bootstrap contract).
	bootstrapFormatSecretKey = "format"
	// bootstrapFormatCloudConfig is the only format either image layout places.
	bootstrapFormatCloudConfig = "cloud-config"

	// nodeProviderIDRequiredRequeue is how often a Generic machine rechecks the providerID opt-ins.
	nodeProviderIDRequiredRequeue = time.Minute
)

// unsupportedBootstrapFormat returns the format a bootstrap data Secret names when no layout can place it, else "".
func unsupportedBootstrapFormat(data map[string][]byte) string {
	format := string(data[bootstrapFormatSecretKey])
	if format == "" || format == bootstrapFormatCloudConfig {
		return ""
	}
	return format
}

// ensureGenericLayoutPrerequisites holds a Generic machine before its claim until the controller may set its Node's
// providerID (contract v5 §9.5). A machine that already holds a host carries on, so turning an opt-in off never
// strands a run.
func (r *Beskar7MachineReconciler) ensureGenericLayoutPrerequisites(
	ctx context.Context,
	logger logr.Logger,
	b7machine *infrav1.Beskar7Machine,
	machine *clusterv1.Machine,
) (ctrl.Result, bool, error) {
	if b7machine.Spec.EffectiveTargetImageLayout() != infrav1.TargetImageLayoutGeneric || b7machine.Spec.ProviderID != "" {
		clearNodeProviderIDRequired(b7machine)
		return ctrl.Result{}, true, nil
	}

	missing, err := r.missingNodeProviderIDOptIn(ctx, machine)
	if err != nil {
		return ctrl.Result{}, false, err
	}
	if missing == "" {
		clearNodeProviderIDRequired(b7machine)
		return ctrl.Result{}, true, nil
	}

	held, err := r.findClaimedHostForRelease(ctx, logger, b7machine)
	if err != nil {
		return ctrl.Result{}, false, fmt.Errorf("check whether the machine holds a host: %w", err)
	}
	if held != nil {
		logger.Info("Generic machine lost a Node providerID opt-in after its claim; carrying on with the run",
			"missing", missing, "host", held.Name)
		clearNodeProviderIDRequired(b7machine)
		return ctrl.Result{}, true, nil
	}

	logger.Info("Generic machine waits for the Node providerID opt-ins before claiming a host", "missing", missing)
	setFalse(b7machine, infrav1.InfrastructureReadyCondition, infrav1.NodeProviderIDRequiredReason,
		"targetImageLayout Generic needs the controller to set the Node's providerID: %s", missing)
	return ctrl.Result{RequeueAfter: nodeProviderIDRequiredRequeue}, false, nil
}

// missingNodeProviderIDOptIn names the providerID opt-in that is off for machine's Cluster, or "" when both are on.
func (r *Beskar7MachineReconciler) missingNodeProviderIDOptIn(ctx context.Context, machine *clusterv1.Machine) (string, error) {
	if !r.NodeProviderIDEnabled {
		return "start the manager with --enable-node-provider-id", nil
	}
	cluster, err := util.GetClusterByName(ctx, r.Client, machine.Namespace, machine.Spec.ClusterName)
	if err != nil {
		return "", fmt.Errorf("get Cluster %q: %w", machine.Spec.ClusterName, err)
	}
	optedIn, err := nodeProviderIDOptedIn(ctx, r.Client, cluster)
	if err != nil {
		return "", fmt.Errorf("read the setNodeProviderID of Cluster %q: %w", cluster.Name, err)
	}
	if !optedIn {
		return fmt.Sprintf("set spec.setNodeProviderID on the Beskar7Cluster of Cluster %q", cluster.Name), nil
	}
	return "", nil
}

// clearNodeProviderIDRequired removes InfrastructureReady when it reports the opt-in wait, so it does not outlive it.
func clearNodeProviderIDRequired(b7machine *infrav1.Beskar7Machine) {
	if conditions.GetReason(b7machine, infrav1.InfrastructureReadyCondition) == infrav1.NodeProviderIDRequiredReason {
		conditions.Delete(b7machine, infrav1.InfrastructureReadyCondition)
	}
}
