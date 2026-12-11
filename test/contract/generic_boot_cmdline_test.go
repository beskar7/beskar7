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

package contract

import (
	"os"
	"strings"
	"testing"
)

const (
	genericFixtureTargetParam  = "beskar7.target=http://images.example.invalid/generic.raw"
	genericFixtureLayoutParams = "beskar7.layout=generic beskar7.hostname=machine-01"
	cmdlineKeyTarget           = "beskar7.target"
	cmdlineKeyCA               = "beskar7.ca"
)

// TestGoldenGenericBootCmdline_MatchesProvisioningRender keeps the Generic fixture on the provisioning fixture's inputs.
func TestGoldenGenericBootCmdline_MatchesProvisioningRender(t *testing.T) {
	provisioning, err := os.ReadFile("golden_boot_cmdline.txt")
	if err != nil {
		t.Fatalf("read golden_boot_cmdline.txt: %v", err)
	}
	generic, err := os.ReadFile("golden_generic_boot_cmdline.txt")
	if err != nil {
		t.Fatalf("read golden_generic_boot_cmdline.txt: %v", err)
	}

	lines := strings.Split(string(provisioning), "\n")
	for i, line := range lines {
		if !strings.HasPrefix(line, "kernel ") {
			continue
		}
		var fields []string
		for _, field := range strings.Split(line, " ") {
			key, _, _ := strings.Cut(field, "=")
			switch key {
			case cmdlineKeyTarget:
				fields = append(fields, genericFixtureTargetParam)
			case cmdlineKeyCA:
				fields = append(fields, field, genericFixtureLayoutParams)
			default:
				fields = append(fields, field)
			}
		}
		lines[i] = strings.Join(fields, " ")
	}

	if want := strings.Join(lines, "\n"); string(generic) != want {
		t.Errorf("golden_generic_boot_cmdline.txt is not the provisioning render with a generic target and "+
			"beskar7.layout=generic beskar7.hostname after beskar7.ca (contract v5 §4.1)\n got: %q\nwant: %q",
			generic, want)
	}
}
