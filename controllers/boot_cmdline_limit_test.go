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
	"strings"
	"testing"

	"github.com/go-logr/logr"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	infrav1 "github.com/beskar7/beskar7/api/v1beta2"
)

const cmdlineTestDisk = "/dev/disk/by-id/nvme-ACME_SSD_1_S1"

// cmdlineAfterEFIStub is the command line the inspector reads: iPXE puts the
// image's name in front, and past 2047 bytes the kernel's efi_convert_cmdline
// cuts at the last space that fits.
func cmdlineAfterEFIStub(t *testing.T, script string) (cmdline string, cut bool) {
	t.Helper()
	line, found := strings.CutPrefix(strings.Split(script, "\n")[1], "kernel ")
	if !found {
		t.Fatalf("no kernel line in %q", script)
	}
	url, params, _ := strings.Cut(line, " ")
	cmdline = url[strings.LastIndex(url, "/")+1:] + " " + params
	if len(cmdline) < 2048 {
		return cmdline, false
	}
	return cmdline[:strings.LastIndex(cmdline[:2048], " ")], true
}

// renderClaimBoot renders the boot of a machine with a pinned disk, whose image URL is padded by pad bytes.
func renderClaimBoot(t *testing.T, pad int, console []string) (string, error) {
	t.Helper()
	return renderClaimBootWithCA(t, []byte(bootTestCABytes), pad, console)
}

func renderClaimBootWithCA(t *testing.T, ca []byte, pad int, console []string) (string, error) {
	t.Helper()
	scheme := runtime.NewScheme()
	if err := infrav1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	machine := &infrav1.Beskar7Machine{
		ObjectMeta: metav1.ObjectMeta{Name: "m", Namespace: "ns"},
		Spec: infrav1.Beskar7MachineSpec{
			InspectionImageURL: "https://boot.example.com/inspect",
			TargetImageURL:     "https://boot.example.com/" + strings.Repeat("x", pad),
			TargetImageDigest:  bootTestDigest,
			TargetDisk:         cmdlineTestDisk,
		},
	}
	host := &infrav1.PhysicalHost{ObjectMeta: metav1.ObjectMeta{Name: "h", Namespace: "ns"}}
	if console != nil {
		host.Spec.Inspector = &infrav1.InspectorSpec{Console: console}
	}
	handler := &BootHandler{
		Client: fake.NewClientBuilder().WithScheme(scheme).WithObjects(machine).Build(),
		Config: BootHandlerConfig{APIBase: bootTestAPIBase, CA: staticBootCA(ca)},
	}
	return handler.renderBootScript(t.Context(), logr.Discard(), host,
		types.NamespacedName{Namespace: "ns", Name: "m"}, "token", "52:54:00:12:34:56")
}

// renderRunBoot renders the boot of a cleaning run, whose image URL is fixed and whose CA is padded by pad bytes.
func renderRunBoot(t *testing.T, pad int, console []string) (string, error) {
	t.Helper()
	host := &infrav1.PhysicalHost{ObjectMeta: metav1.ObjectMeta{Name: "h", Namespace: "ns"}}
	if console != nil {
		host.Spec.Inspector = &infrav1.InspectorSpec{Console: console}
	}
	handler := &BootHandler{Config: BootHandlerConfig{
		APIBase: bootTestAPIBase,
		CA:      staticBootCA([]byte(strings.Repeat("A", pad))),
	}}
	creds := bootstrapCredentials{token: "token", purpose: credentialPurposeClean, cleaningImage: "https://boot.example.com/inspect"}
	return handler.renderRunBootScript(host, creds, "52:54:00:12:34:56")
}

// The kernel must never cut a script /boot serves: without beskar7.disk the
// inspector writes to the smallest disk, and without loglevel the token is on the console.
func TestServedBootScriptFitsTheKernelCommandLine(t *testing.T) {
	consoles := []string{"tty0", "ttyS0,115200n8"}
	for name, tc := range map[string]struct {
		render func(*testing.T, int, []string) (string, error)
		keep   []string
	}{
		"claim": {renderClaimBoot, []string{"beskar7.disk=" + cmdlineTestDisk, "BOOTIF=01-52-54-00-12-34-56", "loglevel=5"}},
		"run":   {renderRunBoot, []string{"beskar7.mode=clean", "BOOTIF=01-52-54-00-12-34-56", "loglevel=5"}},
	} {
		t.Run(name, func(t *testing.T) {
			var full, withoutConsole, refused, longest int
			for pad := 1; pad <= 2100; pad++ {
				script, err := tc.render(t, pad, consoles)
				if err != nil {
					refused++
					continue
				}
				if refused > 0 {
					t.Fatalf("pad %d is served, but a shorter one was refused", pad)
				}
				cmdline, cut := cmdlineAfterEFIStub(t, script)
				if cut {
					t.Fatalf("pad %d: the kernel cuts the served command line to %q", pad, cmdline[max(0, len(cmdline)-80):])
				}
				longest = max(longest, len(cmdline))
				for _, param := range tc.keep {
					if !strings.Contains(cmdline+" ", " "+param+" ") {
						t.Fatalf("pad %d: the served command line lacks %s", pad, param)
					}
				}
				if strings.Contains(cmdline, "console=") {
					full++
				} else {
					withoutConsole++
				}
			}
			if full == 0 || withoutConsole == 0 || refused == 0 {
				t.Fatalf("want all three outcomes, got full=%d withoutConsole=%d refused=%d", full, withoutConsole, refused)
			}
			// base64 grows in steps of 4, so a padded CA may stop up to 3 bytes short.
			if longest < 2044 {
				t.Errorf("the longest served command line has %d bytes, want one near 2047", longest)
			}
		})
	}
}

func TestBootScriptKeepsTheConsolesThatFit(t *testing.T) {
	script, err := renderClaimBoot(t, 1, []string{"tty0", "ttyS0,115200n8"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(script, " loglevel=5 console=tty0 console=ttyS0,115200n8\n") {
		t.Errorf("a short command line must keep the consoles: %s", script)
	}
}
