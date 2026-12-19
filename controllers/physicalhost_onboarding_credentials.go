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
	"errors"
	"fmt"
	"time"

	"github.com/go-logr/logr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	infrav1 "github.com/beskar7/beskar7/api/v1beta2"
	"github.com/beskar7/beskar7/internal/auth"
)

// DefaultOnboardingTimeout bounds an onboarding run from boot to report.
const DefaultOnboardingTimeout = DefaultInspectionTimeout

// errOnboardingClaimedHost is returned by mintInspectCredentials for a claimed host.
var errOnboardingClaimedHost = errors.New("a claimed host gets no inspect credentials")

// errOnboardingNoRunID is returned by mintInspectCredentials without a run ID to bind to.
var errOnboardingNoRunID = errors.New("inspect credentials need a run ID")

// inspectReportGrace is how long after a run's token expired a report the handler accepted is still applied.
const inspectReportGrace = 2 * time.Minute

// errInspectReportTooLate is why a report is refused once inspectReportGrace has passed.
var errInspectReportTooLate = errors.New("the onboarding run's token expired too long ago")

// errInspectRunComplete is why a report is refused once the run's report has been applied.
var errInspectRunComplete = errors.New("the onboarding run has applied its report already")

// inspectReportTooLate reports whether a report signed with creds comes too late; an unknown expiry counts as too late.
func inspectReportTooLate(creds bootstrapCredentials, now time.Time) bool {
	return !now.Before(creds.tokenExpiresAt.Add(inspectReportGrace))
}

// onboardingTimeout returns OnboardingTimeout, or DefaultOnboardingTimeout when unset.
func (r *PhysicalHostReconciler) onboardingTimeout() time.Duration {
	if r.OnboardingTimeout > 0 {
		return r.OnboardingTimeout
	}
	return DefaultOnboardingTimeout
}

// mintInspectCredentials stores inspect credentials bound to runID in the
// host's bootstrap-token Secret and returns them. It returns the Secret's own
// when they are already runID's and still usable, so a restart in the middle
// of a run never locks out the host it booted; anything else is replaced. The
// token lives for the boot nonce's lifetime plus the onboarding timeout, and
// the Secret keeps spec.inspection.imageURL, so /boot renders the image the run
// was started with.
func (r *PhysicalHostReconciler) mintInspectCredentials(ctx context.Context, host *infrav1.PhysicalHost, runID string) (bootstrapCredentials, error) {
	if host.Spec.ConsumerRef != nil {
		return bootstrapCredentials{}, fmt.Errorf("%w: %s/%s", errOnboardingClaimedHost, host.Namespace, host.Name)
	}
	if runID == "" {
		return bootstrapCredentials{}, errOnboardingNoRunID
	}
	// host may be a stale read; a claim that landed since must keep its credentials.
	live := &infrav1.PhysicalHost{}
	if err := r.bindingReader().Get(ctx, client.ObjectKeyFromObject(host), live); err != nil {
		return bootstrapCredentials{}, fmt.Errorf("read the PhysicalHost before minting inspect credentials: %w", err)
	}
	if live.Spec.ConsumerRef != nil {
		return bootstrapCredentials{}, fmt.Errorf("%w: %s/%s", errOnboardingClaimedHost, host.Namespace, host.Name)
	}
	existing, err := r.bootstrapTokenSecret(ctx, host)
	if err != nil {
		return bootstrapCredentials{}, err
	}
	if existing != nil && !bootstrapSecretOwnedBy(existing, host) {
		return bootstrapCredentials{}, fmt.Errorf("%w: %s", errBootstrapSecretNotOwned, existing.Name)
	}
	now := time.Now()
	current := readBootstrapCredentials(existing)
	if inspectCredentialsReusable(current, runID, now) {
		return current, nil
	}
	token, _, err := auth.MintToken()
	if err != nil {
		return bootstrapCredentials{}, fmt.Errorf("mint inspect token: %w", err)
	}
	nonce, _, err := auth.MintToken()
	if err != nil {
		return bootstrapCredentials{}, fmt.Errorf("mint inspect boot nonce: %w", err)
	}
	creds := bootstrapCredentials{
		token:          token,
		tokenIssuedAt:  now,
		tokenExpiresAt: now.Add(auth.BootNonceLifetime + r.onboardingTimeout()),
		nonce:          nonce,
		nonceExpiresAt: auth.NonceLifetimeFor(now).Time,
		purpose:        credentialPurposeInspect,
		runID:          runID,
		inspectImage:   host.InspectionImageURL(),
	}
	if err := writeBootstrapCredentialsSecret(ctx, writeCredentialsParams{
		Client:   r.Client,
		Scheme:   r.Scheme,
		Host:     host,
		Existing: existing,
		Creds:    creds,
	}); err != nil {
		return bootstrapCredentials{}, err
	}
	return creds, nil
}

// inspectCredentialsReusable reports whether creds are runID's inspect credentials
// with an unexpired token and nonce, so retired ones are never handed out again.
func inspectCredentialsReusable(creds bootstrapCredentials, runID string, now time.Time) bool {
	return creds.forInspection() && creds.consumer == "" && creds.runID == runID &&
		creds.tokenValid(now) && creds.nonceValid(now)
}

// retireInspectCredentials removes the inspect token and boot nonce of the
// host's current run from its Secret when the run ends, and expires them, so
// nothing can sign with them afterwards. Credentials of another purpose or
// another run are left alone.
func (r *PhysicalHostReconciler) retireInspectCredentials(ctx context.Context, logger logr.Logger, host *infrav1.PhysicalHost) error {
	existing, err := r.liveBootstrapTokenSecret(ctx, host)
	if err != nil || existing == nil {
		return err
	}
	creds := readBootstrapCredentials(existing)
	if !bootstrapSecretOwnedBy(existing, host) || !creds.forInspection() || creds.runID != host.InspectionRunID() {
		return nil
	}
	if creds.token == "" && creds.nonce == "" {
		return nil
	}
	now := time.Now()
	creds.token, creds.nonce = "", ""
	creds.tokenExpiresAt = minTime(creds.tokenExpiresAt, now)
	creds.nonceExpiresAt = minTime(creds.nonceExpiresAt, now)
	if err := writeBootstrapCredentialsSecret(ctx, writeCredentialsParams{
		Client:   r.Client,
		Scheme:   r.Scheme,
		Host:     host,
		Existing: existing,
		Creds:    creds,
	}); err != nil {
		return fmt.Errorf("retire the onboarding run's credentials: %w", err)
	}
	setBootstrapMirror(host, creds)
	logger.V(1).Info("Expired the onboarding run's credentials", "runID", creds.runID)
	return nil
}

// minTime returns the earlier of a and b.
func minTime(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}
