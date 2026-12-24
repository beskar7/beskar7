/*
Copyright 2025 The Beskar7 Authors.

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

package redfish

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/stmcginnis/gofish/schemas"
)

const (
	bootBMCServiceRoot = "/redfish/v1/"
	bootBMCSystems     = "/redfish/v1/Systems"
	bootBMCSystem      = "/redfish/v1/Systems/1"
	bootBMCModeLegacy  = "Legacy"
	bootBMCModeUEFI    = "UEFI"
	bootBMCModeField   = "BootSourceOverrideMode"
)

// bootBMC serves one ComputerSystem and records the Boot block of every PATCH to it.
type bootBMC struct {
	mu sync.Mutex
	// storedMode is the BootSourceOverrideMode the system reports; empty leaves the field out.
	storedMode string
	// rejectMode makes a PATCH that sets the mode fail with 400.
	rejectMode bool
	// rejectAll makes every PATCH fail with 400.
	rejectAll bool
	// patchStatus, when set, is the answer to every PATCH.
	patchStatus int
	// systemStatus, when set, is the answer to every GET of the system.
	systemStatus int
	patches      []map[string]any
}

func (b *bootBMC) handler(t *testing.T) http.Handler {
	t.Helper()

	mux := http.NewServeMux()
	mux.HandleFunc(bootBMCServiceRoot, func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(t, w, map[string]any{
			"@odata.id": bootBMCServiceRoot,
			"Systems": map[string]any{
				"@odata.id": bootBMCSystems,
			},
		})
	})
	mux.HandleFunc(bootBMCSystems, func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(t, w, map[string]any{
			"@odata.id": bootBMCSystems,
			"Members": []map[string]any{
				{
					"@odata.id": bootBMCSystem,
				},
			},
		})
	})
	mux.HandleFunc(bootBMCSystem, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPatch {
			b.patch(t, w, r)
			return
		}
		if b.systemStatus != 0 {
			http.Error(w, "system not readable", b.systemStatus)
			return
		}

		boot := map[string]any{
			"BootSourceOverrideTarget":  "None",
			"BootSourceOverrideEnabled": "Disabled",
		}
		if b.storedMode != "" {
			boot[bootBMCModeField] = b.storedMode
		}
		writeJSON(t, w, map[string]any{
			"@odata.id": bootBMCSystem,
			"Id":        "1",
			"Boot":      boot,
		})
	})

	return mux
}

func (b *bootBMC) patch(t *testing.T, w http.ResponseWriter, r *http.Request) {
	t.Helper()

	body, err := io.ReadAll(r.Body)
	if err != nil {
		t.Errorf("read PATCH body: %v", err)
		return
	}

	var req struct {
		Boot map[string]any
	}
	if err := json.Unmarshal(body, &req); err != nil {
		t.Errorf("decode PATCH body %q: %v", body, err)
		return
	}

	b.mu.Lock()
	b.patches = append(b.patches, req.Boot)
	b.mu.Unlock()

	if b.patchStatus != 0 {
		http.Error(w, "boot override not cleared", b.patchStatus)
		return
	}
	if b.rejectAll {
		http.Error(w, "boot override is read-only", http.StatusBadRequest)
		return
	}
	if _, ok := req.Boot[bootBMCModeField]; ok && b.rejectMode {
		http.Error(w, "BootSourceOverrideMode is read-only", http.StatusBadRequest)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func writeJSON(t *testing.T, w http.ResponseWriter, v any) {
	t.Helper()

	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(v); err != nil {
		t.Errorf("encode response: %v", err)
	}
}

func setBootSourcePXEAgainst(t *testing.T, bmc *bootBMC) ([]map[string]any, error) {
	t.Helper()

	return callAgainst(t, bmc, Client.SetBootSourcePXE)
}

func callAgainst(t *testing.T, bmc *bootBMC, call func(Client, context.Context) error) ([]map[string]any, error) {
	t.Helper()

	server := httptest.NewTLSServer(bmc.handler(t))
	defer server.Close()

	httpClient := server.Client()
	httpClient.Timeout = 5 * time.Second

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	client, err := NewClientWithHTTPClient(ctx, server.URL, "u", "p", false, httpClient)
	if err != nil {
		t.Fatalf("NewClientWithHTTPClient: %v", err)
	}
	defer client.Close(ctx)

	err = call(client, ctx)

	bmc.mu.Lock()
	defer bmc.mu.Unlock()

	return bmc.patches, err
}

func TestPXEBootOverride(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		current  schemas.BootSourceOverrideMode
		wantMode schemas.BootSourceOverrideMode
	}{
		{
			name:     "stored legacy is switched to UEFI",
			current:  schemas.LegacyBootSourceOverrideMode,
			wantMode: schemas.UEFIBootSourceOverrideMode,
		},
		{
			name:     "stored UEFI stays UEFI",
			current:  schemas.UEFIBootSourceOverrideMode,
			wantMode: schemas.UEFIBootSourceOverrideMode,
		},
		{
			name:     "no mode support leaves the mode out",
			current:  "",
			wantMode: "",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got := pxeBootOverride(schemas.Boot{BootSourceOverrideMode: tt.current})
			if got.BootSourceOverrideTarget != schemas.PxeBootSource {
				t.Errorf("target: want %q, got %q", schemas.PxeBootSource, got.BootSourceOverrideTarget)
			}
			if got.BootSourceOverrideEnabled != schemas.OnceBootSourceOverrideEnabled {
				t.Errorf("enabled: want %q, got %q", schemas.OnceBootSourceOverrideEnabled, got.BootSourceOverrideEnabled)
			}
			if got.BootSourceOverrideMode != tt.wantMode {
				t.Errorf("mode: want %q, got %q", tt.wantMode, got.BootSourceOverrideMode)
			}
		})
	}
}

func TestSetBootSourcePXE_LegacyBMCGetsUEFI(t *testing.T) {
	t.Parallel()

	patches, err := setBootSourcePXEAgainst(t, &bootBMC{storedMode: bootBMCModeLegacy})
	if err != nil {
		t.Fatalf("SetBootSourcePXE: %v", err)
	}
	if len(patches) != 1 {
		t.Fatalf("want 1 PATCH, got %d: %v", len(patches), patches)
	}
	if got := patches[0][bootBMCModeField]; got != bootBMCModeUEFI {
		t.Errorf("mode: want %q, got %v", bootBMCModeUEFI, got)
	}
}

func TestSetBootSourcePXE_NoModeSupportSendsNoMode(t *testing.T) {
	t.Parallel()

	patches, err := setBootSourcePXEAgainst(t, &bootBMC{})
	if err != nil {
		t.Fatalf("SetBootSourcePXE: %v", err)
	}
	if len(patches) != 1 {
		t.Fatalf("want 1 PATCH, got %d: %v", len(patches), patches)
	}
	if got, ok := patches[0][bootBMCModeField]; ok {
		t.Errorf("mode: want it left out, got %v", got)
	}
}

func TestSetBootSourcePXE_ModeRefusedRetriesWithoutMode(t *testing.T) {
	t.Parallel()

	patches, err := setBootSourcePXEAgainst(t, &bootBMC{storedMode: bootBMCModeLegacy, rejectMode: true})
	if err != nil {
		t.Fatalf("SetBootSourcePXE: %v", err)
	}

	last := patches[len(patches)-1]
	if got, ok := last[bootBMCModeField]; ok {
		t.Errorf("last PATCH: want no mode, got %v", got)
	}
	if got := last["BootSourceOverrideTarget"]; got != string(schemas.PxeBootSource) {
		t.Errorf("last PATCH target: want %q, got %v", schemas.PxeBootSource, got)
	}

	var withMode int
	for _, p := range patches {
		if _, ok := p[bootBMCModeField]; ok {
			withMode++
		}
	}
	if withMode == 0 {
		t.Errorf("want a first PATCH with the UEFI mode, got %v", patches)
	}
}

func TestSetBootSourcePXE_BothPatchesRefusedReturnsError(t *testing.T) {
	t.Parallel()

	patches, err := setBootSourcePXEAgainst(t, &bootBMC{storedMode: bootBMCModeLegacy, rejectAll: true})
	if err == nil {
		t.Fatal("SetBootSourcePXE: want an error when the BMC refuses both PATCHes, got nil")
	}
	if len(patches) != 2 {
		t.Fatalf("want 2 PATCHes, got %d: %v", len(patches), patches)
	}

	if got := patches[0][bootBMCModeField]; got != bootBMCModeUEFI {
		t.Errorf("first PATCH mode: want %q, got %v", bootBMCModeUEFI, got)
	}
	if got, ok := patches[1][bootBMCModeField]; ok {
		t.Errorf("second PATCH: want no mode, got %v", got)
	}
}

func TestClearBootSourceOverride_TellsRefusalFromFailure(t *testing.T) {
	t.Parallel()

	cases := map[string]struct {
		bmc         *bootBMC
		wantRefused bool
	}{
		"400 on the clear":                    {bmc: &bootBMC{patchStatus: http.StatusBadRequest}, wantRefused: true},
		"405 on the clear":                    {bmc: &bootBMC{patchStatus: http.StatusMethodNotAllowed}, wantRefused: true},
		"500 on the clear, as in sushy-tools": {bmc: &bootBMC{patchStatus: http.StatusInternalServerError}, wantRefused: true},
		"501 on the clear":                    {bmc: &bootBMC{patchStatus: http.StatusNotImplemented}, wantRefused: true},
		"401 on the clear":                    {bmc: &bootBMC{patchStatus: http.StatusUnauthorized}},
		"403 on the clear":                    {bmc: &bootBMC{patchStatus: http.StatusForbidden}},
		"408 on the clear":                    {bmc: &bootBMC{patchStatus: http.StatusRequestTimeout}},
		"429 on the clear":                    {bmc: &bootBMC{patchStatus: http.StatusTooManyRequests}},
		"503 on the clear":                    {bmc: &bootBMC{patchStatus: http.StatusServiceUnavailable}},
		"500 on the system lookup":            {bmc: &bootBMC{systemStatus: http.StatusInternalServerError}},
		"404 on the system lookup":            {bmc: &bootBMC{systemStatus: http.StatusNotFound}},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			_, err := callAgainst(t, tc.bmc, Client.ClearBootSourceOverride)
			if err == nil {
				t.Fatal("ClearBootSourceOverride: want an error, got nil")
			}
			if got := errors.Is(err, ErrBootOverrideClearRefused); got != tc.wantRefused {
				t.Errorf("refused: want %v, got %v (%v)", tc.wantRefused, got, err)
			}
		})
	}
}
