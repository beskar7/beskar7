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
	"text/template/parse"

	infrav1 "github.com/beskar7/beskar7/api/v1beta2"
)

const (
	// networkDataTemplateName is what template errors call the template, in front of the line and column.
	networkDataTemplateName = "networkData"
	// maxNetworkDataTemplateBytes repeats the CRD's MaxLength, which counts characters.
	maxNetworkDataTemplateBytes = 16 << 10
)

// networkDataTemplateFuncs are the functions a template may call. The parser refuses any other. It only looks at
// the names, and skips one that has a nil value.
var networkDataTemplateFuncs = map[string]any{"eq": true, "ne": true, "and": true, "or": true, "not": true}

// templateKind is the type of a template value, as far as eq and ne care: comparing two kinds fails the render.
type templateKind int

const (
	kindMixed templateKind = iota // and / or over different kinds: only good as a condition
	kindString
	kindInt
	kindBool
)

var (
	nicTemplateFields = map[string]templateKind{
		"MAC": kindString, "Driver": kindString, "Speed": kindString, "Name": kindString,
	}
	addressTemplateFields = map[string]templateKind{
		"Address": kindString, "Prefix": kindInt, "CIDR": kindString, "Gateway": kindString,
	}
)

// checkNetworkDataTemplate reports what is wrong with the template of
// spec.networkData, before the machine takes a host.
//
// It is an allowlist over the parsed template, because a template that runs
// cannot be stopped: `{{range 1000000000000000}}{{end}}`, or enough nested
// ranges over two NICs, would block a reconcile worker for days. What it allows
// runs in time proportional to the template's length times the number of NICs.
// It also finds unknown fields and addresses, and calls that cannot work, so
// those do not cost an inspection first.
func checkNetworkDataTemplate(networkData *infrav1.MachineNetworkData) error {
	if len(networkData.Template) > maxNetworkDataTemplateBytes {
		return fmt.Errorf("the template is %d bytes long, more than the %d allowed",
			len(networkData.Template), maxNetworkDataTemplateBytes)
	}
	trees := map[string]*parse.Tree{}
	tree, err := parse.New(networkDataTemplateName).Parse(networkData.Template, "", "", trees, networkDataTemplateFuncs)
	if err != nil {
		return err
	}
	// The parser stores a definition next to the template, or in its place if they
	// share the name. It drops an empty one of that name, which then does nothing.
	if len(trees) != 1 || trees[networkDataTemplateName] != tree {
		return errors.New("define and block are not allowed")
	}
	c := networkDataTemplateCheck{tree: tree, addresses: map[string]bool{}}
	for _, address := range networkData.Addresses {
		c.addresses[address.Name] = true
	}
	return c.list(tree.Root, false)
}

type networkDataTemplateCheck struct {
	tree      *parse.Tree
	addresses map[string]bool
}

// list checks the nodes of one level of the template. inRange says that the dot is a NIC.
func (c networkDataTemplateCheck) list(list *parse.ListNode, inRange bool) error {
	if list == nil {
		return nil
	}
	for _, node := range list.Nodes {
		if err := c.node(node, inRange); err != nil {
			return err
		}
	}
	return nil
}

func (c networkDataTemplateCheck) node(node parse.Node, inRange bool) error {
	switch n := node.(type) {
	case *parse.TextNode:
		return nil
	case *parse.ActionNode:
		_, err := c.pipe(n.Pipe, inRange)
		return c.at(n, err)
	case *parse.IfNode:
		if _, err := c.pipe(n.Pipe, inRange); err != nil {
			return c.at(n, err)
		}
		if err := c.list(n.List, inRange); err != nil {
			return err
		}
		return c.list(n.ElseList, inRange)
	case *parse.RangeNode:
		if err := rangeOverNICs(n.Pipe, inRange); err != nil {
			return c.at(n, err)
		}
		// The dot moves to the NIC in the list only, not in the else branch.
		if err := c.list(n.List, true); err != nil {
			return err
		}
		return c.list(n.ElseList, inRange)
	case *parse.WithNode:
		return c.at(n, errors.New("with is not allowed"))
	case *parse.TemplateNode:
		return c.at(n, errors.New("template is not allowed"))
	case *parse.BreakNode, *parse.ContinueNode:
		return c.at(n, errors.New("break and continue are not allowed"))
	default:
		return c.at(n, errors.New("this action is not allowed"))
	}
}

// at puts the line and column of node in front of err.
func (c networkDataTemplateCheck) at(node parse.Node, err error) error {
	if err == nil {
		return nil
	}
	location, _ := c.tree.ErrorContext(node)
	return fmt.Errorf("%s: %w", location, err)
}

// rangeOverNICs allows a range over .NICs, or $.NICs, outside any other.
func rangeOverNICs(pipe *parse.PipeNode, inRange bool) error {
	if inRange {
		return errors.New("a range inside another is not allowed")
	}
	if len(pipe.Decl) == 0 && len(pipe.Cmds) == 1 && len(pipe.Cmds[0].Args) == 1 {
		switch arg := pipe.Cmds[0].Args[0].(type) {
		case *parse.FieldNode:
			if len(arg.Ident) == 1 && arg.Ident[0] == "NICs" {
				return nil
			}
		case *parse.VariableNode:
			if len(arg.Ident) == 2 && arg.Ident[0] == "$" && arg.Ident[1] == "NICs" {
				return nil
			}
		}
	}
	return errors.New("range is only allowed over .NICs, without variables")
}

func (c networkDataTemplateCheck) pipe(pipe *parse.PipeNode, inRange bool) (templateKind, error) {
	if len(pipe.Decl) != 0 {
		return kindMixed, errors.New("variables are not allowed")
	}
	if len(pipe.Cmds) != 1 {
		return kindMixed, errors.New("| is not allowed")
	}
	args := pipe.Cmds[0].Args
	if function, ok := args[0].(*parse.IdentifierNode); ok {
		return c.call(function.Ident, args[1:], inRange)
	}
	if len(args) != 1 {
		return kindMixed, fmt.Errorf("%s is not a function", args[0])
	}
	return c.value(args[0], inRange)
}

func (c networkDataTemplateCheck) call(function string, args []parse.Node, inRange bool) (templateKind, error) {
	least, most := 1, len(args)
	switch function {
	case "eq":
		least = 2
	case "ne":
		least, most = 2, 2
	case "not":
		most = 1
	}
	if len(args) < least || len(args) > most {
		return kindMixed, fmt.Errorf("%s has the wrong number of arguments", function)
	}
	common, err := c.value(args[0], inRange)
	if err != nil {
		return kindMixed, err
	}
	for _, arg := range args[1:] {
		kind, err := c.value(arg, inRange)
		if err != nil {
			return kindMixed, err
		}
		if kind != common {
			common = kindMixed
		}
	}
	switch function {
	case "eq", "ne":
		if common == kindMixed {
			return kindMixed, fmt.Errorf("%s compares values of different types", function)
		}
		return kindBool, nil
	case "not":
		return kindBool, nil
	default: // and, or: the result is one of the arguments
		return common, nil
	}
}

func (c networkDataTemplateCheck) value(node parse.Node, inRange bool) (templateKind, error) {
	switch n := node.(type) {
	case *parse.StringNode:
		return kindString, nil
	case *parse.BoolNode:
		return kindBool, nil
	case *parse.NumberNode:
		// Not 024, which is 20 to the template.
		if v, err := strconv.Atoi(n.Text); err != nil || strconv.Itoa(v) != n.Text {
			return kindMixed, fmt.Errorf("%s: only whole decimal numbers are allowed", n.Text)
		}
		return kindInt, nil
	case *parse.PipeNode:
		return c.pipe(n, inRange)
	case *parse.FieldNode:
		if !inRange {
			return c.field(n.Ident)
		}
		if kind, ok := nicTemplateFields[n.Ident[0]]; ok && len(n.Ident) == 1 {
			return kind, nil
		}
		return kindMixed, fmt.Errorf("%s is not a value of a NIC (inside a range, the other values start with $)", n)
	case *parse.VariableNode:
		if n.Ident[0] == "$" {
			return c.field(n.Ident[1:])
		}
		return kindMixed, errors.New("variables are not allowed")
	default:
		return kindMixed, fmt.Errorf("%s is not allowed here", n)
	}
}

// field finds the kind of a value by its path from the top level.
func (c networkDataTemplateCheck) field(path []string) (templateKind, error) {
	switch {
	case len(path) == 2 && path[0] == "BootNIC":
		if kind, ok := nicTemplateFields[path[1]]; ok {
			return kind, nil
		}
	case len(path) == 2 && path[0] == "Machine" && path[1] == "Name":
		return kindString, nil
	case len(path) == 3 && path[0] == "Addresses":
		if !c.addresses[path[1]] {
			return kindMixed, fmt.Errorf("spec.networkData.addresses has no entry %q", path[1])
		}
		if kind, ok := addressTemplateFields[path[2]]; ok {
			return kind, nil
		}
	}
	return kindMixed, fmt.Errorf(".%s is not one of the values a template can use", strings.Join(path, "."))
}
