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

package rbac

import (
	"slices"
	"strings"
	"testing"
)

const (
	// maxHostInspectionsFlag is the manager flag the chart value onboarding.maxConcurrent renders.
	maxHostInspectionsFlag = "--max-concurrent-host-inspections"
	// maxHostInspectionsValue is the chart value that sets maxHostInspectionsFlag.
	maxHostInspectionsValue = "onboarding.maxConcurrent"
)

// TestHelmChartRendersMaxHostInspections proves the chart renders the onboarding cap flag for a set value, 0 included,
// and leaves it out when the value is unset so the manager default applies.
func TestHelmChartRendersMaxHostInspections(t *testing.T) {
	if !helmAvailable() {
		t.Skip("helm not found on PATH; skipping the onboarding cap flag check (CI installs helm for this job)")
	}
	root := repoRoot(t)
	cases := []struct {
		name  string
		value string
		want  string
	}{
		{name: "unset"},
		{name: "a cap", value: "3", want: maxHostInspectionsFlag + "=3"},
		{name: "no cap", value: "0", want: maxHostInspectionsFlag + "=0"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var extra []string
			if tc.value != "" {
				extra = []string{"--set", maxHostInspectionsValue + "=" + tc.value}
			}
			args := managerArgs(t, renderHelmTemplate(t, root, extra...))
			rendered := slices.IndexFunc(args, func(a string) bool { return strings.HasPrefix(a, maxHostInspectionsFlag) })
			if tc.want == "" {
				if rendered >= 0 {
					t.Fatalf("unset value rendered %q, want no %s", args[rendered], maxHostInspectionsFlag)
				}
				return
			}
			if !slices.Contains(args, tc.want) {
				t.Fatalf("manager args %v, want %q", args, tc.want)
			}
		})
	}
}
