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

package main

import (
	"context"
	"strings"
	"testing"
)

func TestOnboardingBooted(t *testing.T) {
	host := func(state, phase, startedAt string) map[string]any {
		return map[string]any{"status": map[string]any{
			"state": state,
			"inspection": map[string]any{
				"phase":     phase,
				"startedAt": startedAt,
			},
		}}
	}
	cases := []struct {
		name string
		obj  map[string]any
		want bool
	}{
		{name: "booted", obj: host("Onboarding", "Booting", "2026-12-11T10:00:00Z"), want: true},
		{name: "recorded as booting, not powered on yet", obj: host("Onboarding", "Booting", ""), want: false},
		{name: "pending", obj: host("Onboarding", "Pending", ""), want: false},
		{name: "run over", obj: host("Available", "Complete", "2026-12-11T10:00:00Z"), want: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := onboardingBooted(tc.obj); got != tc.want {
				t.Errorf("onboardingBooted() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestRunInspect_RequiresAPIBase(t *testing.T) {
	err := runInspect(context.Background(), inspectRun{Namespace: "ns", HostName: "host"})
	if err == nil || !strings.Contains(err.Error(), "--api-base") {
		t.Fatalf("runInspect() error = %v, want one naming --api-base", err)
	}
}
