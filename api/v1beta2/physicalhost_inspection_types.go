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

package v1beta2

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// OnboardingPolicy selects when a host is onboarded.
// +kubebuilder:validation:Enum=OnDemand;OnRegistration
type OnboardingPolicy string

const (
	// OnboardingPolicyOnDemand onboards the host only when spec.inspection.request changes.
	OnboardingPolicyOnDemand OnboardingPolicy = "OnDemand"
	// OnboardingPolicyOnRegistration onboards the host on its own once it is Available with no onboarding run.
	OnboardingPolicyOnRegistration OnboardingPolicy = "OnRegistration"
)

// InspectionSpec configures onboarding: inspecting an Available, unclaimed host
// before any claim, so its report is there when a machine with
// hardwareRequirements `matchAt: Claim` looks for a host.
type InspectionSpec struct {
	// ImageURL is the base URL of the inspector image an onboarding run boots,
	// in the same form as Beskar7Machine spec.inspectionImageURL: the host boots
	// "<ImageURL>/vmlinuz" with "<ImageURL>/initrd.img". Anyone who can write
	// the PhysicalHost chooses this inspector and so the report it produces:
	// give write access to PhysicalHosts to operators only.
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:Pattern="^https?://[^\\s]+$"
	ImageURL string `json:"imageURL"`

	// Request is an opaque string that starts one onboarding run. A new
	// non-empty value starts one run if the host is Available and unclaimed.
	// Otherwise it is recorded in status.inspection.observedRequest and
	// ignored, so it never starts a run later on its own.
	// +kubebuilder:validation:MaxLength=253
	// +optional
	Request string `json:"request,omitempty"`

	// Policy selects when the host is onboarded. OnDemand (the default) runs
	// only on a new request. OnRegistration also starts one run on its own once
	// the host is Available, unclaimed and has no onboarding run in
	// status.inspection.runID: when it is registered, when the policy is set,
	// and again after a cleaning run drops its report. A run that times out or
	// fails is not retried on its own. An OnRegistration host is claimable only
	// once a run has applied its report (HardwareInventoried=True). Runs wait
	// for a free slot under the manager's --max-concurrent-host-inspections cap.
	// +kubebuilder:default=OnDemand
	// +optional
	Policy OnboardingPolicy `json:"policy,omitempty"`
}

// InspectionStatus is the state of a host's onboarding runs. It describes the
// host, not a claim, so releasing a claim leaves it as it is; only a cleaning
// run clears its runID.
type InspectionStatus struct {
	// Phase is the phase of the last onboarding run: Booting while the host
	// boots the inspector and the controller waits for its report, then
	// Complete, Timeout, or Failed when the controller could not run it.
	// +optional
	Phase InspectionPhase `json:"phase,omitempty"`

	// ObservedRequest is the last spec.inspection.request the controller has
	// seen, whether or not it started a run.
	// +kubebuilder:validation:MaxLength=253
	// +optional
	ObservedRequest string `json:"observedRequest,omitempty"`

	// StartedAt is when the controller booted the host into the last
	// onboarding run. The onboarding timeout is measured from it.
	// +optional
	StartedAt *metav1.Time `json:"startedAt,omitempty"`

	// CompletedAt is when the last onboarding run ended, with or without a
	// report.
	// +optional
	CompletedAt *metav1.Time `json:"completedAt,omitempty"`

	// Message explains the last phase change, or why a request was ignored.
	// +optional
	Message string `json:"message,omitempty"`

	// RunID identifies the last onboarding run. The controller sets a new one
	// when a run starts, and the run's callback credentials are bound to it.
	// A cleaning run clears it together with the report, so a host with policy
	// OnRegistration is onboarded again. It is a label, not a secret.
	// +kubebuilder:validation:MaxLength=64
	// +kubebuilder:validation:Pattern=`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`
	// +optional
	RunID string `json:"runID,omitempty"`
}

// OnboardingPhase returns status.inspection.phase.
func (h *PhysicalHost) OnboardingPhase() InspectionPhase {
	if h.Status.Inspection == nil {
		return ""
	}
	return h.Status.Inspection.Phase
}

// InspectionRunID returns status.inspection.runID.
func (h *PhysicalHost) InspectionRunID() string {
	if h.Status.Inspection == nil {
		return ""
	}
	return h.Status.Inspection.RunID
}

// SetInspectionRunID records id in status.inspection.runID.
func (h *PhysicalHost) SetInspectionRunID(id string) {
	h.EnsureInspectionStatus().RunID = id
}

// InspectionImageURL returns spec.inspection.imageURL, or "" when onboarding is not configured.
func (h *PhysicalHost) InspectionImageURL() string {
	if h.Spec.Inspection == nil {
		return ""
	}
	return h.Spec.Inspection.ImageURL
}

// OnboardingPolicy returns spec.inspection.policy, or OnDemand when unset.
func (h *PhysicalHost) OnboardingPolicy() OnboardingPolicy {
	if h.Spec.Inspection == nil || h.Spec.Inspection.Policy == "" {
		return OnboardingPolicyOnDemand
	}
	return h.Spec.Inspection.Policy
}

// InspectionRequest returns spec.inspection.request.
func (h *PhysicalHost) InspectionRequest() string {
	if h.Spec.Inspection == nil {
		return ""
	}
	return h.Spec.Inspection.Request
}

// ObservedInspectionRequest returns status.inspection.observedRequest.
func (h *PhysicalHost) ObservedInspectionRequest() string {
	if h.Status.Inspection == nil {
		return ""
	}
	return h.Status.Inspection.ObservedRequest
}

// SetObservedInspectionRequest records request in status.inspection.observedRequest.
func (h *PhysicalHost) SetObservedInspectionRequest(request string) {
	h.EnsureInspectionStatus().ObservedRequest = request
}

// OnboardingStartedAt returns status.inspection.startedAt.
func (h *PhysicalHost) OnboardingStartedAt() *metav1.Time {
	if h.Status.Inspection == nil {
		return nil
	}
	return h.Status.Inspection.StartedAt
}

// EnsureInspectionStatus returns status.inspection, creating it when unset.
func (h *PhysicalHost) EnsureInspectionStatus() *InspectionStatus {
	if h.Status.Inspection == nil {
		h.Status.Inspection = &InspectionStatus{}
	}
	return h.Status.Inspection
}

// Onboarding condition and reasons. The condition is present only on a host
// with spec.inspection set.
const (
	// HardwareInventoriedCondition reports whether the host holds an inspection
	// report from an onboarding run.
	HardwareInventoriedCondition = "HardwareInventoried"

	// InventoryCompleteReason marks HardwareInventoried=True: the report of an
	// onboarding run was applied to status.inspectionReport.
	InventoryCompleteReason string = "InventoryComplete"
	// OnboardingInProgressReason marks a host booted into an onboarding run.
	OnboardingInProgressReason string = "OnboardingInProgress"
	// OnboardingTimedOutReason marks a host whose onboarding run did not report
	// in time, for example because its inspector is older than contract v4.5.
	OnboardingTimedOutReason string = "OnboardingTimedOut"
	// OnboardingFailedReason marks a host the controller could not take through
	// an onboarding run, for example because the BMC refused to power it on.
	OnboardingFailedReason string = "OnboardingFailed"
	// ReportClearedReason marks a host whose report was dropped after it was
	// inventoried, for example by a cleaning run.
	ReportClearedReason string = "ReportCleared"
)
