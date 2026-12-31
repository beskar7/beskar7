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

	infrav1 "github.com/beskar7/beskar7/api/v1beta2"
)

func TestCheckNetworkDataTemplate(t *testing.T) {
	tests := []struct {
		name     string
		template string
		// wantErr is a part of the error; empty means the template is fine.
		wantErr string
	}{
		{"no actions", "network:\n  version: 2\n", ""},
		{"every value", `{{.BootNIC.MAC}}{{.BootNIC.Driver}}{{.BootNIC.Speed}}{{.BootNIC.Name}}{{.Machine.Name}}` +
			`{{.Addresses.node.Address}}{{.Addresses.node.Prefix}}{{.Addresses.node.CIDR}}{{.Addresses.node.Gateway}}`, ""},
		{"every NIC", `{{range .NICs}}{{.MAC}}{{.Driver}}{{.Speed}}{{.Name}}{{end}}`, ""},
		{"the top level from inside a range", `{{range $.NICs}}{{$.Machine.Name}}{{$.Addresses.node.CIDR}}{{end}}`, ""},
		{"every NIC but the boot one", `{{range .NICs}}{{if ne .MAC $.BootNIC.MAC}}{{.MAC}}{{end}}{{end}}`, ""},
		{"NICs by driver", `{{range .NICs}}{{if or (eq .Driver "ice" "mlx5_core") (not (eq .Speed "1Gbps"))}}{{.MAC}}{{end}}{{end}}`, ""},
		{"else, else if, and a range with else", `{{if .Addresses.node.Gateway}}a{{else if eq .Addresses.node.Prefix 24}}b{{else}}c{{end}}` +
			`{{range .NICs}}{{.MAC}}{{else}}{{.Machine.Name}}{{end}}`, ""},
		{"two ranges, one after the other", `{{range .NICs}}{{.MAC}}{{end}}{{range .NICs}}{{.MAC}}{{end}}`, ""},
		{"a default value", `{{or .Addresses.node.Gateway "192.0.2.1"}}`, ""},
		{"trim markers and comments", "{{- /* the boot NIC */ -}}\n{{- .BootNIC.MAC -}}\n", ""},
		{"an address with the name of a keyword", `{{.Addresses.range.CIDR}}`, ""},

		{"range over a number", `{{range 1000000000000000}}{{end}}`, "networkData:1:8: range is only allowed over .NICs"},
		{"range over a string", `{{range "abc"}}{{end}}`, "range is only allowed over .NICs"},
		{"range over another value", `{{range .Addresses}}{{end}}`, "range is only allowed over .NICs"},
		{"range over a call", `{{range (or .NICs .NICs)}}{{end}}`, "range is only allowed over .NICs"},
		{"range over a field of the NICs", `{{range .NICs.MAC}}{{end}}`, "range is only allowed over .NICs"},
		{"range with a variable", `{{range $i, $n := .NICs}}{{end}}`, "range is only allowed over .NICs"},
		{"nested range", `{{range .NICs}}{{range $.NICs}}{{end}}{{end}}`, "a range inside another"},
		{"nested range below an if", `{{range .NICs}}{{if .MAC}}{{range $.NICs}}{{end}}{{end}}{{end}}`, "a range inside another"},
		{"nested range below an else", `{{range .NICs}}{{if .MAC}}{{else}}{{range $.NICs}}{{end}}{{end}}{{end}}`, "a range inside another"},
		{"a bad range in the else of a range", `{{range .NICs}}{{else}}{{range 9}}{{end}}{{end}}`, "range is only allowed over .NICs"},
		{"break", `{{range .NICs}}{{break}}{{end}}`, "break and continue"},
		{"continue", `{{range .NICs}}{{continue}}{{end}}`, "break and continue"},

		{"printf", `{{printf "%1000000000d" 1}}`, `function "printf" not defined`},
		{"call", `{{call .Machine.Name}}`, `function "call" not defined`},
		{"index", `{{index .NICs 0}}`, `function "index" not defined`},
		{"len", `{{len .NICs}}`, `function "len" not defined`},
		{"define", `{{define "a"}}{{range 9}}{{end}}{{end}}x`, "define and block"},
		{"define under the name of the template", `{{define "networkData"}}{{range 9}}{{end}}{{end}}`, "define and block"},
		{"block", `{{block "a" .}}{{end}}`, "define and block"},
		{"template", `{{template "networkData"}}`, "template is not allowed"},
		{"with", `{{with .BootNIC}}{{.MAC}}{{end}}`, "with is not allowed"},
		{"variable", `{{$x := .Machine.Name}}{{$x}}`, "variables are not allowed"},
		{"variable in an if", `{{if $x := .Machine.Name}}{{$x}}{{end}}`, "variables are not allowed"},
		{"pipeline", `{{.Machine.Name | not}}`, "| is not allowed"},

		{"unknown field", "a\n{{.Machine.Nmae}}", "networkData:2:2: .Machine.Nmae is not one of the values"},
		{"unknown top-level field", `{{.Host}}`, ".Host is not one of the values"},
		{"unknown NIC field", `{{range .NICs}}{{.Mac}}{{end}}`, ".Mac is not a value of a NIC"},
		{"unknown NIC field on the boot NIC", `{{.BootNIC.IP}}`, ".BootNIC.IP is not one of the values"},
		{"unknown address field", `{{.Addresses.node.IP}}`, ".Addresses.node.IP is not one of the values"},
		{"unknown address", `{{.Addresses.storage.CIDR}}`, `no entry "storage"`},
		{"a top-level value inside a range without $", `{{range .NICs}}{{.Machine.Name}}{{end}}`, "start with $"},
		{"a NIC value outside a range", `{{.MAC}}`, ".MAC is not one of the values"},
		{"a whole struct", `{{.BootNIC}}`, ".BootNIC is not one of the values"},
		{"everything", `{{.}}`, "is not allowed here"},
		{"everything, from a range", `{{range .NICs}}{{$}}{{end}}`, "is not one of the values"},
		{"nil", `{{if eq .Machine.Name nil}}{{end}}`, "nil is not allowed here"},
		{"a field of a call", `{{(or .BootNIC .BootNIC).MAC}}`, "is not allowed here"},

		{"eq over two types", `{{if eq .Addresses.node.Prefix "24"}}{{end}}`, "eq compares values of different types"},
		{"eq over a mixed or", `{{if eq (or .Machine.Name 1) "a"}}{{end}}`, "eq compares values of different types"},
		{"eq with one argument", `{{if eq .Machine.Name}}{{end}}`, "eq has the wrong number of arguments"},
		{"ne with three arguments", `{{if ne 1 2 3}}{{end}}`, "ne has the wrong number of arguments"},
		{"not with two arguments", `{{if not true false}}{{end}}`, "not has the wrong number of arguments"},
		{"and without arguments", `{{if and}}{{end}}`, "and has the wrong number of arguments"},
		{"a function as an argument", `{{if and not true}}{{end}}`, "is not allowed here"},
		{"a value with an argument", `{{.Machine.Name "x"}}`, "is not a function"},
		{"a fraction", `{{if eq .Addresses.node.Prefix 24.5}}{{end}}`, "only whole decimal numbers"},
		{"an exponent", `{{if eq .Addresses.node.Prefix 1e1}}{{end}}`, "only whole decimal numbers"},

		{"an octal number, which is not what it looks like", `{{if eq .Addresses.node.Prefix 024}}{{end}}`, "only whole decimal numbers"},
		{"a negative number", `{{if eq .Addresses.node.Prefix -1}}{{end}}`, ""},

		{"not closed", `{{if .Machine.Name}}`, "unexpected EOF"},
		{"at the size limit", strings.Repeat("a", maxNetworkDataTemplateBytes), ""},
		{"over the size limit in bytes, not in characters", strings.Repeat("é", maxNetworkDataTemplateBytes/2+1), "more than the 16384 allowed"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := checkNetworkDataTemplate(&infrav1.MachineNetworkData{
				Addresses: []infrav1.MachineNetworkAddress{{Name: "node"}, {Name: "range"}},
				Template:  tt.template,
			})
			switch {
			case tt.wantErr == "" && err != nil:
				t.Fatalf("a valid template was refused: %v", err)
			case tt.wantErr != "" && err == nil:
				t.Fatalf("the template was accepted; want an error with %q", tt.wantErr)
			case tt.wantErr != "" && !strings.Contains(err.Error(), tt.wantErr):
				t.Fatalf("error = %q, want it to contain %q", err, tt.wantErr)
			}
		})
	}
}
