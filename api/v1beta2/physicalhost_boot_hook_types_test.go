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
	"reflect"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestPreBootHookOwners(t *testing.T) {
	if got := (&PhysicalHost{}).PreBootHookOwners(); got != nil {
		t.Errorf("PreBootHookOwners() with no annotations = %q, want nil", got)
	}

	host := &PhysicalHost{
		ObjectMeta: metav1.ObjectMeta{
			Annotations: map[string]string{
				PreBootHookAnnotationPrefix + "fabric-controller": "",
				PreBootHookAnnotationPrefix + "dhcp":              "set by dhcp",
				"cluster.x-k8s.io/paused":                         "",
			},
		},
	}
	want := []string{"dhcp", "fabric-controller"}
	if got := host.PreBootHookOwners(); !reflect.DeepEqual(got, want) {
		t.Errorf("PreBootHookOwners() = %q, want %q", got, want)
	}
}
