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
	"fmt"
	"log"
	"net/http"
	"strings"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
)

const (
	// modeInspect simulates an onboarding boot (contract v4.5): report the hardware and nothing else.
	modeInspect = "inspect"
	// onboardingBootingPhase is status.inspection.phase while the run waits for its report.
	onboardingBootingPhase = "Booting"
	// inspectPollInterval is how often the host is read while waiting for its run to boot.
	inspectPollInterval = 3 * time.Second
)

// inspectRun is what an inspect-mode run needs.
type inspectRun struct {
	Dyn       dynamic.Interface
	Typed     kubernetes.Interface
	HTTP      *http.Client
	Namespace string
	HostName  string
	// APIBase is the callback server's scheme, host and port (the manager's --bootstrap-url-base).
	APIBase string
	Timeout time.Duration
}

// runInspect waits for the host's onboarding run to boot, then posts the report with the run's token.
func runInspect(ctx context.Context, run inspectRun) error {
	if run.APIBase == "" {
		return fmt.Errorf("--api-base is required with --mode=%s: an unclaimed host has no bootstrap URL", modeInspect)
	}
	token, err := waitForInspectToken(ctx, run)
	if err != nil {
		return err
	}
	url := strings.TrimSuffix(run.APIBase, "/") + inspectionSeg + run.Namespace + "/" + run.HostName
	return postReport(ctx, run.HTTP, url, token, buildPayload(run.HostName))
}

// waitForInspectToken waits until the run is Booting and powered on, then reads its token from the Secret.
func waitForInspectToken(ctx context.Context, run inspectRun) (string, error) {
	log.Printf("waiting up to %s for the onboarding run of %s/%s to boot", run.Timeout, run.Namespace, run.HostName)
	deadline := time.Now().Add(run.Timeout)
	for {
		ph, err := run.Dyn.Resource(physicalHostGVR).Namespace(run.Namespace).Get(ctx, run.HostName, metav1.GetOptions{})
		if err == nil && onboardingBooted(ph.Object) {
			token, ok := readInspectToken(ctx, run, nestedString(ph.Object, "status", "bootstrap", "tokenHash"))
			if ok {
				return token, nil
			}
		}
		if time.Now().After(deadline) {
			return "", fmt.Errorf("timed out waiting for the onboarding run of %s/%s", run.Namespace, run.HostName)
		}
		time.Sleep(inspectPollInterval)
	}
}

// onboardingBooted reports whether the host is Onboarding, Booting and powered on.
func onboardingBooted(obj map[string]any) bool {
	return nestedString(obj, "status", "state") == "Onboarding" &&
		nestedString(obj, "status", "inspection", "phase") == onboardingBootingPhase &&
		nestedString(obj, "status", "inspection", "startedAt") != ""
}

// readInspectToken returns the token in the host's Secret when it matches storedHash.
func readInspectToken(ctx context.Context, run inspectRun, storedHash string) (string, bool) {
	if storedHash == "" {
		return "", false
	}
	secret, err := run.Typed.CoreV1().Secrets(run.Namespace).Get(ctx, run.HostName+"-bootstrap-token", metav1.GetOptions{})
	if err != nil {
		log.Printf("get the bootstrap-token Secret: %v", err)
		return "", false
	}
	return extractAndVerifyToken(secret, storedHash)
}
