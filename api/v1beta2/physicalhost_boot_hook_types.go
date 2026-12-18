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

package v1beta2

import (
	"slices"
	"strings"
)

const (
	// PreBootHookAnnotationPrefix starts the annotation an owner sets on a PhysicalHost to hold every boot
	// Beskar7 starts on it, one key per owner: the suffix names the owner and the value is ignored. Beskar7
	// never removes such a key.
	PreBootHookAnnotationPrefix = "pre-boot.hook.beskar7.infrastructure.cluster.x-k8s.io/"

	// WaitingForBootHookReason marks a run, or a Beskar7Machine's InfrastructureReady, whose boot waits for
	// the host's pre-boot hooks to be removed. InspectorBooted is False with it, and its lastTransitionTime is
	// when the wait began.
	WaitingForBootHookReason string = "WaitingForBootHook"
)

// PreBootHookOwners returns the owners of the host's pre-boot hooks, sorted, or nil when it has none.
func (h *PhysicalHost) PreBootHookOwners() []string {
	var owners []string
	for key := range h.Annotations {
		owner, ok := strings.CutPrefix(key, PreBootHookAnnotationPrefix)
		if !ok {
			continue
		}
		owners = append(owners, owner)
	}
	slices.Sort(owners)
	return owners
}
