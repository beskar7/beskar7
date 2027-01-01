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
	"encoding/json"
	"fmt"
	"strings"
	"sync"

	infrav1 "github.com/beskar7/beskar7/api/v1beta2"
	"github.com/go-logr/logr"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/events"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
)

const (
	pciLabelControllerName        = "physicalhost-pcilabels"
	eventPCILabelConfigMapInvalid = "PCILabelConfigMapInvalid"
	eventActionPCILabel           = "Label"

	pciLabelInvalidEventMaxEntries = 5
	pciLabelEventNoteMaxBytes      = 1024
)

// PhysicalHostPCILabelReconciler labels inspected PhysicalHosts with readable PCI device counts.
type PhysicalHostPCILabelReconciler struct {
	client.Client
	Log            logr.Logger
	Recorder       events.EventRecorder
	LabelConfigMap types.NamespacedName
	// MaxConcurrentReconciles is the worker count for this controller. Zero means DefaultMaxConcurrentReconciles.
	MaxConcurrentReconciles int

	invalidConfigMu sync.Mutex
	invalidConfigRV string
}

type pciLabelPatch struct {
	Metadata pciLabelPatchMetadata `json:"metadata"`
}

type pciLabelPatchMetadata struct {
	Labels map[string]*string `json:"labels"`
}

func (r *PhysicalHostPCILabelReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	host := &infrav1.PhysicalHost{}
	if err := r.Get(ctx, req.NamespacedName, host); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	if isPaused(host) {
		return ctrl.Result{}, nil
	}

	names, err := r.pciLabelMapping(ctx)
	if err != nil {
		return ctrl.Result{}, err
	}
	desired := pciLabelsForReport(host.Status.InspectionReport, names)
	changes := pciLabelChanges(host.Labels, desired)
	if len(changes) == 0 {
		return ctrl.Result{}, nil
	}
	patch, err := newPCILabelPatch(changes)
	if err != nil {
		return ctrl.Result{}, err
	}
	if err := r.Patch(ctx, host, patch); err != nil {
		return ctrl.Result{}, err
	}
	return ctrl.Result{}, nil
}

func (r *PhysicalHostPCILabelReconciler) pciLabelMapping(ctx context.Context) (map[string]string, error) {
	cm := &corev1.ConfigMap{}
	if err := r.Get(ctx, r.LabelConfigMap, cm); err != nil {
		if apierrors.IsNotFound(err) {
			return map[string]string{}, nil
		}
		return nil, err
	}
	names, bad := parsePCILabelMapping(cm.Data)
	r.reportInvalidConfigMap(cm, bad)
	return names, nil
}

func (r *PhysicalHostPCILabelReconciler) reportInvalidConfigMap(cm *corev1.ConfigMap, bad []string) {
	if len(bad) == 0 || r.Recorder == nil {
		return
	}
	r.invalidConfigMu.Lock()
	if r.invalidConfigRV == cm.ResourceVersion {
		r.invalidConfigMu.Unlock()
		return
	}
	r.invalidConfigRV = cm.ResourceVersion
	r.invalidConfigMu.Unlock()

	r.Log.Info("Ignoring invalid PCI label ConfigMap entries",
		"configmap", client.ObjectKeyFromObject(cm), "entries", bad)
	r.Recorder.Eventf(cm, nil, corev1.EventTypeWarning, eventPCILabelConfigMapInvalid, eventActionPCILabel,
		"%s", invalidPCILabelEventNote(bad))
}

// invalidPCILabelEventNote lists the first few bad entries within the event note size limit.
func invalidPCILabelEventNote(bad []string) string {
	header := fmt.Sprintf("Ignoring %d invalid PCI label entries", len(bad))
	if len(bad) == 0 {
		return header
	}
	shown := make([]string, 0, pciLabelInvalidEventMaxEntries)
	used := len(header) + 2
	for _, entry := range bad {
		if len(shown) == pciLabelInvalidEventMaxEntries {
			break
		}
		remaining := len(bad) - len(shown) - 1
		reserve := 0
		if remaining > 0 {
			reserve = len(fmt.Sprintf("; ... and %d more", remaining))
		}
		add := len(entry)
		if len(shown) > 0 {
			add += 2
		}
		if used+add+reserve > pciLabelEventNoteMaxBytes {
			break
		}
		shown = append(shown, entry)
		used += add
	}
	if len(shown) == 0 {
		return header + "; see the manager log"
	}
	note := header + ": " + strings.Join(shown, "; ")
	if len(shown) < len(bad) {
		note += fmt.Sprintf("; ... and %d more", len(bad)-len(shown))
	}
	return note
}

func pciLabelChanges(current, desired map[string]string) map[string]*string {
	changes := make(map[string]*string)
	for key := range current {
		if !strings.HasPrefix(key, infrav1.PCILabelPrefix) {
			continue
		}
		if _, ok := desired[key]; !ok {
			changes[key] = nil
		}
	}
	for key, value := range desired {
		if existing, ok := current[key]; ok && existing == value {
			continue
		}
		changes[key] = &value
	}
	return changes
}

func newPCILabelPatch(changes map[string]*string) (client.Patch, error) {
	data, err := json.Marshal(pciLabelPatch{Metadata: pciLabelPatchMetadata{Labels: changes}})
	if err != nil {
		return nil, err
	}
	return client.RawPatch(types.MergePatchType, data), nil
}

// ConfigMapToPhysicalHosts maps a ConfigMap change to every inspected PhysicalHost.
func (r *PhysicalHostPCILabelReconciler) ConfigMapToPhysicalHosts(
	ctx context.Context,
	obj client.Object,
) []reconcile.Request {
	if _, ok := obj.(*corev1.ConfigMap); !ok {
		return nil
	}
	hosts := &infrav1.PhysicalHostList{}
	if err := r.List(ctx, hosts); err != nil {
		r.Log.Error(err, "Failed to list PhysicalHosts for PCI label ConfigMap change")
		return nil
	}
	requests := make([]reconcile.Request, 0, len(hosts.Items))
	for i := range hosts.Items {
		host := &hosts.Items[i]
		if host.Status.InspectionReport == nil {
			continue
		}
		requests = append(requests, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(host)})
	}
	return requests
}

// SetupWithManager registers the controller with its own name, queue and workers.
func (r *PhysicalHostPCILabelReconciler) SetupWithManager(mgr ctrl.Manager) error {
	if r.LabelConfigMap.Name == "" || r.LabelConfigMap.Namespace == "" {
		return fmt.Errorf("PCI label ConfigMap is not configured")
	}
	return ctrl.NewControllerManagedBy(mgr).
		Named(pciLabelControllerName).
		For(
			&infrav1.PhysicalHost{},
			builder.WithPredicates(physicalHostPCILabelPredicate())).
		Watches(
			&corev1.ConfigMap{},
			handler.EnqueueRequestsFromMapFunc(r.ConfigMapToPhysicalHosts),
			builder.WithPredicates(pciLabelConfigMapPredicate(r.LabelConfigMap))).
		WithOptions(controller.Options{
			MaxConcurrentReconciles: maxConcurrentOrDefault(r.MaxConcurrentReconciles),
		}).
		Complete(r)
}
