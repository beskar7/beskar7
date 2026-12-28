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
	"maps"
	"slices"
	"strings"

	infrav1 "github.com/beskar7/beskar7/api/v1beta2"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
)

func physicalHostPCILabelPredicate() predicate.Funcs {
	return predicate.Funcs{
		CreateFunc: func(e event.CreateEvent) bool {
			host, ok := e.Object.(*infrav1.PhysicalHost)
			return ok && host.Status.InspectionReport != nil
		},
		UpdateFunc: func(e event.UpdateEvent) bool {
			oldHost, okOld := e.ObjectOld.(*infrav1.PhysicalHost)
			newHost, okNew := e.ObjectNew.(*infrav1.PhysicalHost)
			if !okOld || !okNew {
				return false
			}
			return pciReportInputsChanged(oldHost.Status.InspectionReport, newHost.Status.InspectionReport) ||
				pciPrefixLabelsChanged(oldHost.Labels, newHost.Labels) ||
				isPaused(oldHost) != isPaused(newHost)
		},
		DeleteFunc:  func(event.DeleteEvent) bool { return false },
		GenericFunc: func(event.GenericEvent) bool { return false },
	}
}

func pciReportInputsChanged(oldReport, newReport *infrav1.InspectionReport) bool {
	if (oldReport == nil) != (newReport == nil) {
		return true
	}
	if oldReport == nil {
		return false
	}
	return oldReport.PCIDevicesError != newReport.PCIDevicesError ||
		!slices.Equal(oldReport.PCIDevices, newReport.PCIDevices)
}

func pciPrefixLabelsChanged(oldLabels, newLabels map[string]string) bool {
	return !maps.Equal(prefixedPCILabels(oldLabels), prefixedPCILabels(newLabels))
}

func prefixedPCILabels(labels map[string]string) map[string]string {
	prefixed := make(map[string]string)
	for key, value := range labels {
		if strings.HasPrefix(key, infrav1.PCILabelPrefix) {
			prefixed[key] = value
		}
	}
	return prefixed
}

func pciLabelConfigMapPredicate(key types.NamespacedName) predicate.Funcs {
	matches := func(obj client.Object) (*corev1.ConfigMap, bool) {
		cm, ok := obj.(*corev1.ConfigMap)
		if !ok {
			return nil, false
		}
		return cm, cm.Namespace == key.Namespace && cm.Name == key.Name
	}
	return predicate.Funcs{
		CreateFunc: func(e event.CreateEvent) bool {
			_, ok := matches(e.Object)
			return ok
		},
		UpdateFunc: func(e event.UpdateEvent) bool {
			oldCM, okOld := matches(e.ObjectOld)
			newCM, okNew := matches(e.ObjectNew)
			if !okOld || !okNew {
				return false
			}
			return !maps.Equal(oldCM.Data, newCM.Data)
		},
		DeleteFunc: func(e event.DeleteEvent) bool {
			_, ok := matches(e.Object)
			return ok
		},
		GenericFunc: func(event.GenericEvent) bool { return false },
	}
}
