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

package rbac

import (
	"path/filepath"
	"slices"
	"testing"
)

// enableHostPoolsArg is the manager flag the config/host-pools component adds.
const enableHostPoolsArg = "--enable-host-pools=true"

// managerArgs returns the args of the manager container in built.
func managerArgs(t *testing.T, built []byte) []string {
	t.Helper()
	d := managerDeployment(t, built)
	for _, c := range d.Spec.Template.Spec.Containers {
		if c.Name == "manager" {
			return c.Args
		}
	}
	t.Fatalf("Deployment %s has no manager container", managerDeploymentName)
	return nil
}

// TestHostPoolsComponent pins that pools are off in config/default and that the
// config/host-pools component turns them on: the pool ClusterRole with the rules
// of host_pool_role.yaml, bound to the manager, and --enable-host-pools=true.
func TestHostPoolsComponent(t *testing.T) {
	requireKustomize(t)
	root := repoRoot(t)

	plain := kustomizeBuild(t, filepath.Join(root, "config", "default"))
	crs, _ := collectRoles(t, plain)
	for _, cr := range crs {
		if cr.Name == hostPoolClusterScoped[0] {
			t.Errorf("config/default ships ClusterRole %s; pools must be opt-in", cr.Name)
		}
	}
	if slices.Contains(managerArgs(t, plain), enableHostPoolsArg) {
		t.Errorf("config/default starts the manager with %s; pools must be opt-in", enableHostPoolsArg)
	}

	built := buildWithComponent(t, root, "host-pools")

	crs, roles := collectRoles(t, built)
	cr := findClusterRoleBySuffix(t, crs, "-host-pool-role")
	assertTriplesEqual(t, "config/host-pools ClusterRole "+cr.Name, loadHostPoolRole(t, root), triplesFromRules(cr.Rules))
	rbs, crbs := collectBindings(t, built)
	sa := findServiceAccount(t, mustReadFile(t, filepath.Join(root, "config", "rbac", "service_account.yaml")),
		"config/rbac/service_account.yaml")
	assertBindingsWireRolesToSA(t, "config/default + config/host-pools", crs, roles, rbs, crbs, sa)
	if !slices.Contains(managerArgs(t, built), enableHostPoolsArg) {
		t.Errorf("config/host-pools does not start the manager with %s", enableHostPoolsArg)
	}
}
