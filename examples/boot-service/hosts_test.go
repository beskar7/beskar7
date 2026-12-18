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
	"testing"

	"k8s.io/apimachinery/pkg/types"
)

func TestParseHosts(t *testing.T) {
	table, err := parseHosts([]byte(`
hosts:
  - mac: 52:54:00:AA:BB:CC
    namespace: lab
    name: worker-01
  - mac: 52-54-00-dd-ee-ff
    namespace: lab
    name: worker-02
`))
	if err != nil {
		t.Fatal(err)
	}
	want := types.NamespacedName{Namespace: "lab", Name: "worker-01"}
	if table["52:54:00:aa:bb:cc"] != want || len(table) != 2 {
		t.Fatalf("unexpected table %v", table)
	}
}

func TestLoadHostsExampleFile(t *testing.T) {
	if _, err := loadHosts("hosts.example.yaml"); err != nil {
		t.Fatalf("the shipped example does not load: %v", err)
	}
}

func TestParseHostsRejects(t *testing.T) {
	cases := map[string]string{
		"empty list":    "hosts: []\n",
		"invalid MAC":   "hosts:\n  - {mac: nope, namespace: lab, name: worker-01}\n",
		"bad namespace": "hosts:\n  - {mac: '52:54:00:aa:bb:cc', namespace: Lab_1, name: worker-01}\n",
		"bad name":      "hosts:\n  - {mac: '52:54:00:aa:bb:cc', namespace: lab, name: 'worker 01'}\n",
		"unknown field": "hosts:\n  - {mac: '52:54:00:aa:bb:cc', namespace: lab, name: worker-01, ip: 10.0.0.1}\n",
		"duplicate MAC": "hosts:\n  - {mac: '52:54:00:aa:bb:cc', namespace: lab, name: worker-01}\n" +
			"  - {mac: '52-54-00-AA-BB-CC', namespace: lab, name: worker-02}\n",
	}
	for name, doc := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := parseHosts([]byte(doc)); err == nil {
				t.Fatal("parseHosts accepted an invalid file")
			}
		})
	}
}
