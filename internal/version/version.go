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

// Package version says which build of Beskar7 is running.
package version

import "runtime/debug"

// Unknown stands for a version or commit the build did not record.
const Unknown = "unknown"

// Set by the image build with -ldflags "-X": the build context has no .git, so
// the Go toolchain cannot record them there. Renaming one means changing the
// Dockerfile too, because the linker ignores a name it does not find.
var (
	version string
	commit  string
)

// Get returns the version and the commit this binary was built from.
func Get() (string, string) {
	info, _ := debug.ReadBuildInfo()
	return resolve(version, commit, info)
}

// resolve prefers the values the image build set, then the ones the Go
// toolchain records when it builds inside a git checkout.
func resolve(version, commit string, info *debug.BuildInfo) (string, string) {
	if info != nil {
		if version == "" && info.Main.Version != "(devel)" {
			version = info.Main.Version
		}
		if commit == "" {
			commit = vcsCommit(info)
		}
	}
	if version == "" {
		version = Unknown
	}
	if commit == "" {
		commit = Unknown
	}
	return version, commit
}

func vcsCommit(info *debug.BuildInfo) string {
	var revision, suffix string
	for _, s := range info.Settings {
		switch s.Key {
		case "vcs.revision":
			revision = s.Value
		case "vcs.modified":
			if s.Value == "true" {
				suffix = "-dirty"
			}
		}
	}
	if revision == "" {
		return ""
	}
	return revision + suffix
}
