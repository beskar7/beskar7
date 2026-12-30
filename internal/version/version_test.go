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

package version

import (
	"os"
	"reflect"
	"runtime/debug"
	"strings"
	"testing"
)

func TestResolve(t *testing.T) {
	build := func(version string, settings ...debug.BuildSetting) *debug.BuildInfo {
		return &debug.BuildInfo{Main: debug.Module{Version: version}, Settings: settings}
	}
	revision := debug.BuildSetting{Key: "vcs.revision", Value: "abc123"}
	clean := debug.BuildSetting{Key: "vcs.modified", Value: "false"}
	modified := debug.BuildSetting{Key: "vcs.modified", Value: "true"}

	for _, tc := range []struct {
		name            string
		version, commit string
		info            *debug.BuildInfo
		wantVersion     string
		wantCommit      string
	}{
		{"image build", "v1.2.3", "def456", build("(devel)"), "v1.2.3", "def456"},
		{"image build wins over the toolchain", "v1.2.3", "def456", build("v9.9.9", revision, modified), "v1.2.3", "def456"},
		{"clean checkout", "", "", build("v1.2.3", revision, clean), "v1.2.3", "abc123"},
		{"modified checkout", "", "", build("v1.2.3+dirty", revision, modified), "v1.2.3+dirty", "abc123-dirty"},
		{"image build without arguments", "", "", build("(devel)"), Unknown, Unknown},
		{"modified without a revision", "", "", build("(devel)", modified), Unknown, Unknown},
		{"no build information", "", "", nil, Unknown, Unknown},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gotVersion, gotCommit := resolve(tc.version, tc.commit, tc.info)
			if gotVersion != tc.wantVersion || gotCommit != tc.wantCommit {
				t.Errorf("resolve() = %q, %q; want %q, %q", gotVersion, gotCommit, tc.wantVersion, tc.wantCommit)
			}
		})
	}
}

// The linker silently ignores -X for a variable that does not exist, so a moved
// package would only show as "unknown" in a released image.
func TestDockerfileSetsTheseVariables(t *testing.T) {
	dockerfile, err := os.ReadFile("../../Dockerfile")
	if err != nil {
		t.Fatal(err)
	}
	type here struct{}
	pkg := reflect.TypeOf(here{}).PkgPath()
	for _, flag := range []string{"-X " + pkg + ".version=${VERSION}", "-X " + pkg + ".commit=${COMMIT}"} {
		if !strings.Contains(string(dockerfile), flag) {
			t.Errorf("the Dockerfile does not pass %q", flag)
		}
	}
}
