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
	"fmt"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"

	infrav1 "github.com/beskar7/beskar7/api/v1beta2"
)

// expireClaimNonce clears the claim's boot nonce from host's Secret, if it is still minted's, and keeps the token.
func (r *Beskar7MachineReconciler) expireClaimNonce(ctx context.Context, host *infrav1.PhysicalHost, minted bootstrapCredentials) error {
	if minted.nonce == "" {
		return nil
	}

	secret := &corev1.Secret{}
	key := types.NamespacedName{Namespace: host.Namespace, Name: bootstrapTokenSecretName(host.Name)}
	if err := r.liveReader().Get(ctx, key, secret); err != nil {
		if apierrors.IsNotFound(err) {
			return nil
		}
		return fmt.Errorf("get bootstrap-token Secret %s: %w", key.Name, err)
	}
	if !bootstrapSecretOwnedBy(secret, host) {
		return nil
	}

	creds := readBootstrapCredentials(secret)
	if !creds.forProvision() || creds.nonce != minted.nonce {
		return nil
	}

	creds.nonce = ""
	creds.nonceExpiresAt = minTime(creds.nonceExpiresAt, time.Now())
	if err := writeBootstrapCredentialsSecret(ctx, writeCredentialsParams{
		Client:   r.Client,
		Scheme:   r.Scheme,
		Host:     host,
		Existing: secret,
		Creds:    creds,
	}); err != nil {
		return fmt.Errorf("expire the claim's boot nonce: %w", err)
	}

	return nil
}
