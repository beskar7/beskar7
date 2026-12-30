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

	"github.com/go-logr/logr"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	infrav1 "github.com/beskar7/beskar7/api/v1beta2"
	"github.com/beskar7/beskar7/internal/auth"
)

// cutTokenParams is the input of cutBootstrapTokenSecret.
type cutTokenParams struct {
	Client client.Client
	Scheme *runtime.Scheme
	Logger logr.Logger
	Host   *infrav1.PhysicalHost
	Now    time.Time
	// IssuedTo accepts the credentials the caller may cut.
	IssuedTo func(bootstrapCredentials) bool
}

// cutBootstrapTokenSecret records that the token's run is over (runEnded) and moves its expiry forward to
// Now + auth.TokenReadyGrace, never later. It reports whether it wrote the Secret.
func cutBootstrapTokenSecret(ctx context.Context, params cutTokenParams) (bool, error) {
	host := params.Host
	secret := &corev1.Secret{}
	key := types.NamespacedName{Namespace: host.Namespace, Name: bootstrapTokenSecretName(host.Name)}
	if err := params.Client.Get(ctx, key, secret); err != nil {
		if apierrors.IsNotFound(err) {
			return false, nil
		}
		return false, fmt.Errorf("get bootstrap-token Secret %s: %w", key.Name, err)
	}
	if !bootstrapSecretOwnedBy(secret, host) {
		return false, nil
	}

	creds := readBootstrapCredentials(secret)
	limit := params.Now.Add(auth.TokenReadyGrace)
	cut := creds.tokenExpiresAt.After(limit)
	if !params.IssuedTo(creds) || !creds.tokenValid(params.Now) || (!cut && creds.runEnded()) {
		return false, nil
	}

	if cut {
		creds.tokenExpiresAt = limit
	}
	creds.runEndedHash = auth.Hash(creds.token)
	if err := writeBootstrapCredentialsSecret(ctx, writeCredentialsParams{
		Client:   params.Client,
		Scheme:   params.Scheme,
		Host:     host,
		Existing: secret,
		Creds:    creds,
	}); err != nil {
		return false, fmt.Errorf("shorten bootstrap token: %w", err)
	}
	params.Logger.Info("Stored bootstrap credentials", "host", host.Name, "secret", key.Name, "consumer", creds.consumer)

	return true, nil
}
