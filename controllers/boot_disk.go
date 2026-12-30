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
	"errors"
	"fmt"
	"strconv"
	"strings"

	infrav1 "github.com/beskar7/beskar7/api/v1beta2"
)

// Kernel parameters that describe the target disk (contract section 5.1).
const (
	bootParamDiskMinGB = "beskar7.disk-min-gb"
	bootParamDiskMaxGB = "beskar7.disk-max-gb"
	bootParamDiskType  = "beskar7.disk-type"
	bootParamDiskModel = "beskar7.disk-model"
)

const (
	// maxDiskModelLen is the longest model pattern rendered, matching the CRD's MaxLength.
	maxDiskModelLen = 64
	// diskModelPlainSymbols are the symbols of a model that need no percent-encoding.
	diskModelPlainSymbols = "._-*"

	firstPrintableASCII = 0x20
	lastPrintableASCII  = 0x7E
)

// validateBootDiskRequirements checks what /boot renders for the target disk again, on top of the CRD (SEC-7).
func validateBootDiskRequirements(spec *infrav1.Beskar7MachineSpec) error {
	reqs := spec.TargetDiskRequirements()
	if reqs == nil {
		return nil
	}
	if spec.TargetDisk != "" {
		return errors.New("targetDisk and hardwareRequirements.targetDisk are both set")
	}
	if *reqs == (infrav1.TargetDiskRequirements{}) {
		return errors.New("hardwareRequirements.targetDisk sets no field")
	}
	if reqs.MinSizeGB < 0 || reqs.MaxSizeGB < 0 {
		return errors.New("hardwareRequirements.targetDisk has a negative size")
	}
	if reqs.MaxSizeGB > 0 && reqs.MinSizeGB > reqs.MaxSizeGB {
		return errors.New("hardwareRequirements.targetDisk has minSizeGB above maxSizeGB")
	}

	switch reqs.Type {
	case "", infrav1.DiskTypeHDD, infrav1.DiskTypeSSD, infrav1.DiskTypeNVMe:
	default:
		return fmt.Errorf("hardwareRequirements.targetDisk has an unknown type %q", reqs.Type)
	}

	if len(reqs.Model) > maxDiskModelLen || strings.ContainsFunc(reqs.Model, notPrintableASCII) {
		return fmt.Errorf("hardwareRequirements.targetDisk.model is not at most %d printable ASCII characters",
			maxDiskModelLen)
	}

	return nil
}

func notPrintableASCII(r rune) bool {
	return r < firstPrintableASCII || r > lastPrintableASCII
}

// bootDiskParams renders one parameter per field set, each with a leading space.
func bootDiskParams(reqs *infrav1.TargetDiskRequirements) string {
	if reqs == nil {
		return ""
	}

	var b strings.Builder
	write := func(key, value string) {
		b.WriteString(" " + key + "=" + value)
	}
	if reqs.MinSizeGB > 0 {
		write(bootParamDiskMinGB, strconv.Itoa(int(reqs.MinSizeGB)))
	}
	if reqs.MaxSizeGB > 0 {
		write(bootParamDiskMaxGB, strconv.Itoa(int(reqs.MaxSizeGB)))
	}
	if reqs.Type != "" {
		write(bootParamDiskType, string(reqs.Type))
	}
	if reqs.Model != "" {
		write(bootParamDiskModel, encodeDiskModel(reqs.Model))
	}

	return b.String()
}

// encodeDiskModel percent-encodes model for the kernel command line and keeps its wildcards.
func encodeDiskModel(model string) string {
	var b strings.Builder
	for _, c := range []byte(model) {
		if plainDiskModelByte(c) {
			b.WriteByte(c)
			continue
		}
		fmt.Fprintf(&b, "%%%02X", c)
	}

	return b.String()
}

func plainDiskModelByte(c byte) bool {
	switch {
	case c >= 'A' && c <= 'Z', c >= 'a' && c <= 'z', c >= '0' && c <= '9':
		return true
	default:
		return strings.IndexByte(diskModelPlainSymbols, c) >= 0
	}
}
