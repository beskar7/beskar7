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

package main

import (
	"errors"
	"fmt"
	"net"
	"os"

	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/validation"
	"sigs.k8s.io/yaml"
)

// hostsFile is the MAC-to-host mapping the operator maintains.
type hostsFile struct {
	Hosts []hostEntry `json:"hosts"`
}

// hostEntry maps one NIC MAC address to the PhysicalHost it belongs to.
type hostEntry struct {
	MAC       string `json:"mac"`
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
}

// hostTable is keyed by the MAC in net.HardwareAddr.String() form.
type hostTable map[string]types.NamespacedName

// loadHosts reads and validates the mapping file at path.
func loadHosts(path string) (hostTable, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return parseHosts(data)
}

// parseHosts validates every entry and rejects unknown fields and duplicate MACs.
func parseHosts(data []byte) (hostTable, error) {
	var file hostsFile
	if err := yaml.UnmarshalStrict(data, &file); err != nil {
		return nil, fmt.Errorf("parsing hosts file: %w", err)
	}
	if len(file.Hosts) == 0 {
		return nil, errors.New("hosts file lists no hosts")
	}
	table := hostTable{}
	for i, entry := range file.Hosts {
		mac, err := entry.validate()
		if err != nil {
			return nil, fmt.Errorf("hosts[%d]: %w", i, err)
		}
		if existing, ok := table[mac]; ok {
			return nil, fmt.Errorf("hosts[%d]: MAC %s is already mapped to %s", i, mac, existing)
		}
		table[mac] = types.NamespacedName{Namespace: entry.Namespace, Name: entry.Name}
	}
	return table, nil
}

// validate returns the entry's normalised MAC, or why the entry is unusable.
func (e hostEntry) validate() (string, error) {
	hw, err := net.ParseMAC(e.MAC)
	if err != nil {
		return "", fmt.Errorf("mac %q: %w", e.MAC, err)
	}
	if errs := validation.IsDNS1123Label(e.Namespace); len(errs) > 0 {
		return "", fmt.Errorf("namespace %q: %v", e.Namespace, errs)
	}
	if errs := validation.IsDNS1123Subdomain(e.Name); len(errs) > 0 {
		return "", fmt.Errorf("name %q: %v", e.Name, errs)
	}
	return hw.String(), nil
}
