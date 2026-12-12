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
	"encoding/base64"
	"fmt"

	"k8s.io/apimachinery/pkg/types"

	infrav1 "github.com/beskar7/beskar7/api/v1beta2"
)

// beskar7.mode values of the boots that carry none of a claim's parameters.
const (
	// bootModeClean is the beskar7.mode value of a cleaning boot.
	bootModeClean = "clean"
	// bootModeInspect is the beskar7.mode value of an onboarding boot.
	bootModeInspect = "inspect"
)

// bootCredentials returns the credentials /boot checks a nonce against: the
// cleaning run's on a Cleaning host, the onboarding run's on an Onboarding
// host, and the claim's on any other.
func bootCredentials(ctx context.Context, c claimReader, ph *infrav1.PhysicalHost) (bootstrapCredentials, types.NamespacedName, error) {
	switch ph.Status.State {
	case infrav1.StateCleaning:
		creds, err := boundCleaningCredentials(ctx, c, ph)
		return creds, types.NamespacedName{}, err
	case infrav1.StateOnboarding:
		creds, err := boundInspectCredentials(ctx, c, ph)
		return creds, types.NamespacedName{}, err
	default:
		return boundBootstrapCredentials(ctx, c, ph)
	}
}

// runBootMode returns the beskar7.mode and image URL of a cleaning or onboarding run's credentials.
func runBootMode(creds bootstrapCredentials) (mode, imageURL string, err error) {
	switch {
	case creds.forCleaning():
		return bootModeClean, creds.cleaningImage, nil
	case creds.forInspection():
		return bootModeInspect, creds.inspectImage, nil
	default:
		return "", "", fmt.Errorf("credentials of purpose %q do not boot a run", creds.purpose)
	}
}

// renderRunBootScript renders the boot of a cleaning or onboarding run, with its
// beskar7.mode and none of a claim's parameters. The image comes from the
// run's credentials, so it is the one the run was started with.
func (h *BootHandler) renderRunBootScript(ph *infrav1.PhysicalHost, creds bootstrapCredentials, macParam string) (string, error) {
	log := h.Log.WithValues("namespace", ph.Namespace, "host", ph.Name)
	mode, imageURL, err := runBootMode(creds)
	if err != nil {
		return "", err
	}
	if err := validateBootURL(mode+" image URL", imageURL); err != nil {
		return "", err
	}
	if creds.token == "" {
		return "", fmt.Errorf("%s credentials of %s/%s hold no token", mode, ph.Namespace, ph.Name)
	}
	console := ph.InspectorConsole()
	if err := validateConsole(console); err != nil {
		return "", err
	}
	if h.Config.CA == nil {
		return "", fmt.Errorf("no callback CA configured")
	}
	caBytes, err := h.Config.CA()
	if err != nil {
		log.Error(err, "boot GET: cannot read the callback CA from the cert dir")
		return "", fmt.Errorf("read callback CA: %w", err)
	}
	bootif, _ := formatBootif(macParam)
	script := buildRunIPXEScript(runScriptParams{
		InspectionImageURL: imageURL,
		APIBase:            h.Config.APIBase,
		Namespace:          ph.Namespace,
		HostName:           ph.Name,
		Token:              creds.token,
		Mode:               mode,
		CABase64:           base64.StdEncoding.EncodeToString(caBytes),
		Bootif:             bootif,
		Console:            console,
	})
	if len(script) > bootScriptMaxBytes {
		log.Info("boot GET: rendered run script exceeds maximum allowed size; operator must shorten CA or URL fields",
			"mode", mode, "scriptBytes", len(script), "maxBytes", bootScriptMaxBytes)
		return "", fmt.Errorf("rendered boot script (%d bytes) exceeds bootScriptMaxBytes (%d)",
			len(script), bootScriptMaxBytes)
	}
	return script, nil
}

// runScriptParams are the inputs of buildRunIPXEScript.
type runScriptParams struct {
	InspectionImageURL string
	APIBase            string
	Namespace          string
	HostName           string
	Token              string
	Mode               string
	CABase64           string
	Bootif             string
	Console            []string
}

// buildRunIPXEScript renders api, namespace, host, token, mode, ca, the optional
// BOOTIF, loglevel=5 and the console= params, in that order.
func buildRunIPXEScript(p runScriptParams) string {
	bootifParam := ""
	if p.Bootif != "" {
		bootifParam = " BOOTIF=" + p.Bootif
	}
	return fmt.Sprintf(
		"#!ipxe\nkernel %s/vmlinuz beskar7.api=%s beskar7.namespace=%s beskar7.host=%s beskar7.token=%s "+
			"beskar7.mode=%s beskar7.ca=%s%s%s\ninitrd %s/initrd.img\nboot\n",
		p.InspectionImageURL,
		p.APIBase,
		p.Namespace,
		p.HostName,
		p.Token,
		p.Mode,
		p.CABase64,
		bootifParam,
		kernelConsoleParams(p.Console),
		p.InspectionImageURL,
	)
}
