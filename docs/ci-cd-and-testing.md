# CI/CD Pipeline and Hardware Emulation Testing

> **Audience:** Developers

This document describes the comprehensive CI/CD pipeline and hardware emulation testing framework for Beskar7, enabling development and testing without access to real BMC hardware.

## CI/CD Pipeline Overview

Beskar7 uses GitHub Actions for automated testing, building, and releasing. The pipeline consists of several workflows designed to ensure code quality and release readiness.

### Main Workflows

#### 1. CI Workflow (`.github/workflows/ci.yml`)
Runs on every push and pull request to `main` and `develop` branches.

**Jobs:**
- **Lint and Code Quality**: Go linting, formatting checks, and code quality analysis
- **Security Scanning**: dependency vulnerability scanning with OSV-Scanner (a pull request fails only on vulnerabilities it introduces)
- **Security Scanning (full)**: on pushes, a full dependency scan that feeds the Security tab
- **Unit Tests**: Go 1.27 with the race detector; a Codecov upload step runs but fails without a token, so no coverage is published
- **Integration Tests**: the `test/integration` suite, run on envtest
- **Container Build and Test**: builds the manager image for `linux/amd64`
- **Image Scan** (one job each for the manager, mock-redfish and mock-inspector images): OSV-Scanner on the built image
- **Generate and Validate Manifests**: regenerates the manifests and fails if they differ from the committed ones, builds the kustomize overlays and produces the release manifests
- **E2E Setup Validation**: end-to-end deployment testing in kind cluster
- **E2E clusterctl install**: installs the provider with `clusterctl` in a kind cluster
- **Performance Benchmarks**: runs `go test -bench`; the repository has no `Benchmark*` functions today, so the artifact it uploads has no results
- **CI Success**: the single check that depends on the jobs above

#### 2. Release Workflow (`.github/workflows/release.yml`)
Triggered on Git tags starting with `v*`.

**Jobs:**
- **Release Gate**: `hack/release-gate.sh` decides whether the tag may publish. It accepts only `vX.Y.Z` and `vX.Y.Z-rc.N` (or `-alpha.N`, `-beta.N`), pushed in this repository, on a commit that is on `main` or on the tag's own `release-X.Y` branch and has a successful `CI Success` check from the CI workflow's push run there. It refuses a tag whose GitHub release is already published, so a re-run cannot replace it. It moves `latest`, the major tag and the minor tag only when no newer stable release exists in each, so a prerelease or a maintenance release never moves them backwards. It also picks the starting point for "What's Changed" in the release notes: the newest published stable release with a lower version. `v0.9.1` is compared with `v0.9.0` even if `v0.10.0` is already out. `hack/release-gate-test.sh` covers these cases
- **Build and Scan**: builds the three images for `linux/amd64` and scans each one; no registry or signing access
- **Publish Images**: runs only when every scan passed, then pushes the scanned images, signs them and attests the manager SBOM
- **Publish Helm Chart**: `helm-publish.yml`, called by `release.yml` after the images are published (a manual run with `workflow_dispatch` publishes only on a release tag, with that tag as the version)
- **Release Artifact Generation**: Kubernetes manifests and checksums
- **GitHub Release**: signs `checksums.txt` (`checksums.txt.cosign.bundle`), creates the release as a draft, attaches every artifact and only then publishes it, so it works with GitHub's immutable releases; it marks the release Latest only when the gate allows

### Pipeline Features

- **Image builds** for `linux/amd64` only
- **Security scanning** with SARIF reports
- **Helm chart publishing** by `helm-publish.yml`
- **SBOM generation**: the manager image carries a signed SPDX SBOM attestation, and the SBOM is attached to the GitHub release
- **Automated releases** from `v*` tags

## Hardware Emulation Testing Framework

Since real BMC hardware isn't always available, Beskar7 includes a comprehensive hardware emulation framework that simulates different vendor BMCs and failure scenarios.

### Mock Redfish Server

The `MockRedfishServer` in `internal/redfishmock` simulates realistic BMC behavior. `NewMockRedfishServerWithHTTPTest` starts it behind an `httptest` TLS server; `NewMockRedfishServer` returns only a handler (`Handler()`), which is what `cmd/mock-redfish` serves. The default credentials are `admin` / `password123`; change them with `SetCredentials` or turn authentication off with `DisableAuth`.

```go
import "github.com/beskar7/beskar7/internal/redfishmock"

// Create a Dell server emulation (an httptest TLS server)
mockServer := redfishmock.NewMockRedfishServerWithHTTPTest(redfishmock.VendorDell)
defer mockServer.Close()

// Configure failure scenarios
mockServer.SetFailureMode(redfishmock.FailureConfig{
    SlowResponses: true,
})

// Point the code under test at the server's URL (the certificate is self-signed)
url := mockServer.GetURL()

// Inspect what the code under test sent
for _, req := range mockServer.GetRequestLog() {
    t.Logf("%s %s -> %d", req.Method, req.URL, req.Response)
}
```

### Supported Vendor Emulations

#### Dell PowerEdge
- Manufacturer: "Dell Inc."
- Model: "PowerEdge R750"
- BIOS Attributes: `KernelArgs`, `BootMode`, `SecureBoot`
- Vendor-specific boot parameter handling

#### HPE ProLiant
- Manufacturer: "HPE"
- Model: "ProLiant DL380 Gen10"
- BIOS Attributes: `UefiOptimizedBoot`, `BootOrderPolicy`
- UEFI target boot override support

#### Lenovo ThinkSystem
- Manufacturer: "Lenovo"
- Model: "ThinkSystem SR650"
- BIOS Attributes: `SystemBootSequence`, `SecureBootEnable`
- Intelligent BIOS fallback mechanisms

#### Supermicro
- Manufacturer: "Supermicro"
- Model: "X12DPi-NT6"
- BIOS Attributes: `BootFeature`, `QuietBoot`
- Multiple fallback mechanisms

### Failure Scenario Testing

`FailureConfig` has seven fields. Four change the mock's behavior:

```go
// Network connectivity failures: every request except the service root fails
failureConfig := redfishmock.FailureConfig{
    NetworkErrors: true,
}

// Authentication failures: every request is rejected with 401
failureConfig := redfishmock.FailureConfig{
    AuthFailures: true,
}

// Slow response simulation
failureConfig := redfishmock.FailureConfig{
    SlowResponses: true, // 5-second delays
}

// Power operation failures
failureConfig := redfishmock.FailureConfig{
    PowerFailures: true,
}
```

`PartialFailures`, `VendorQuirks` and `MediaFailures` are accepted but not read by the mock yet.

### envtest and the Cluster API CRDs

The controller and integration suites run against envtest with beskar7's CRDs from
`config/crd/bases/` and the **real Cluster API CRDs** (`Cluster`, `Machine`, `ClusterClass`) copied from the
`sigs.k8s.io/cluster-api` module into `config/test-external-crds/` by `make test-external-crds`.
Re-run that target and commit the result whenever the cluster-api dependency is bumped: the suites
decode those objects with the module's Go types, so the two must match.

### Integration Testing

The test suites under `test/` are `contract`, `examples`, `integration`, `rbac` and `templates`. Only `test/integration` carries the `integration` build tag; the others run with the unit tests. The integration suite and the controller specs need envtest assets. Install them the way CI does and point `KUBEBUILDER_ASSETS` at them:

```bash
go install sigs.k8s.io/controller-runtime/tools/setup-envtest@release-0.20
export KUBEBUILDER_ASSETS=$(setup-envtest use 1.31.x -p path)

# Integration suite (envtest, no real hardware)
go test -v -tags=integration ./test/integration/... -timeout=30m

# Everything else, as CI runs it
go test -v -race $(go list ./... | grep -v /test/integration)
```

## Code Quality & Security

### Linting Configuration

The project uses `golangci-lint` v2 with the `standard` linter set (`errcheck`, `govet`, `ineffassign`, `staticcheck`, `unused`), configured in `.golangci.yml`:

```bash
# Run linting locally with the version CI pins
make lint

# Auto-fix issues where possible
golangci-lint run --fix
```

### Security Scanning

Vulnerability scanning uses [OSV-Scanner](https://google.github.io/osv-scanner/) against the [OSV](https://osv.dev) database:

- **Pull requests**: the dependency scan is diffed against the base branch, so a PR fails only when it introduces a vulnerability (`Security Scanning` job). The images built for the PR are scanned as well: any finding fails `Image Scan`, even one the PR did not introduce. A re-run reuses the PR's old merge commit, so after a fix lands on `main`, update the PR (rebase or merge `main`) to pick it up.
- **Pushes to `main`**: a full dependency scan feeds the Security tab.
- **Daily schedule** (`.github/workflows/osv-scanner-scheduled.yml`): the dependency scan of `main` fails on any advisory, and the images of the latest release are scanned again. A finding there opens an issue, "Released images have known vulnerabilities", or comments on the open one.
- **Releases**: all three images are built and scanned before any is pushed. A finding or a scanner error in any image fails the release, so nothing is pushed, signed, released or published as a chart. `osv-scanner-report.txt` is attached to the GitHub release.
- **Accepted advisories**: list them in `osv-scanner.toml` at the repo root, each with an `id`, a `reason` and an `effectiveUntil` date; the lint job checks that all three are set. Every scan reads the file, an entry stops counting after its date, and the release report lists the accepted ones with their reasons.

```toml
[[IgnoredVulns]]
id = "GO-2026-7051"
effectiveUntil = 2027-01-31
reason = "No Go patch release yet; the Redfish transport only talks to BMCs on the management network."
```

Dependency and base-image updates are proposed weekly by Dependabot
(`.github/dependabot.yml`). It is deliberately scoped to the updates that are safe to take
routinely, so anything that changes a contract stays a human decision:

| Entry | Proposes | Left to a person |
|---|---|---|
| `gomod` | patch and minor updates, Kubernetes and Cluster API grouped because they must move together | all majors; and minors of `k8s.io/*`, `cluster-api` and `controller-runtime`, which are pre-1.0 so a minor is the breaking bump |
| `docker` | digest refreshes for the pinned `golang` and `distroless` images in all three Dockerfiles | the Go minor version, which has to move with `go`/`toolchain` in `go.mod` and CI's `go-version` |
| `github-actions` | minor and patch updates to the actions, all of which are pinned by commit SHA | majors, since several of these actions carry the release assets and images |

Image scanning covers **every image the repository publishes**, not just the manager: `Image Scan
(manager)`, `Image Scan (mock-redfish)` and `Image Scan (mock-inspector)` run on each pull request,
and the release workflow's `Build and Scan` jobs repeat them before anything is pushed. OSV-Scanner
takes one image per archive, so each image is a separate matrix leg with its own SARIF category. The release attaches a single
`osv-scanner-report.txt` with a section per image.

```bash
# Run the same scans locally
go install github.com/google/osv-scanner/v2/cmd/osv-scanner@latest
osv-scanner scan source -r .
osv-scanner scan image --config=osv-scanner.toml ghcr.io/beskar7/manager:latest
```

## Development Workflow

### Local Development

1. **Setup Environment**
   ```bash
   # Install development dependencies
   make install-controller-gen
   go install github.com/golangci/golangci-lint/v2/cmd/golangci-lint@v2.14.0  # the version CI pins
   ```

2. **Run Tests**
   ```bash
   # Unit tests
   make test
   
   # Integration tests (envtest; see Integration Testing above)
   go test -v -tags=integration ./test/integration/...
   ```

3. **Code Quality Checks**
   ```bash
   # Linting
   make lint
   
   # Dependency scan (see Security Scanning above)
   osv-scanner scan source -r .
   
   # Generate manifests
   make manifests
   ```

4. **Local Container Build**
   ```bash
   # Build the manager image for linux/amd64 (IMG defaults to ghcr.io/beskar7/manager:<VERSION>)
   make docker-build
   ```

### Pull Request Workflow

1. **Create Feature Branch**
   ```bash
   git checkout -b feature/my-feature
   ```

2. **Make Changes** and ensure all tests pass locally

3. **Push Branch** - CI pipeline automatically runs:
   - Code quality checks
   - Security scanning
   - Unit and integration tests
   - Container builds and image scans

4. **Review Process** - Automated checks must pass before merge

### Release Process

1. **Create Release Tag**: the current release line is `v0.17.x`. Before 1.0, bump the minor for a release that changes operator-visible behaviour and the patch for the rest; a new minor also needs its `releaseSeries` entry in `metadata.yaml`. Use `vX.Y.Z`, or `vX.Y.Z-rc.N`, `-alpha.N` or `-beta.N` for a prerelease; the release gate refuses any other form. Tag a commit on `main`, or on `release-X.Y` for a maintenance release of that line, and push the tag only after `CI Success` has passed on that commit, or the gate refuses it.
   ```bash
   git tag v0.17.0
   git push origin v0.17.0
   ```

2. **Automated Release** - GitHub Actions automatically:
   - Builds and scans the container images, then pushes and signs them only if every scan passed
   - Generates Kubernetes manifests
   - Publishes the Helm chart
   - Publishes GitHub release

3. **If the gate refuses the tag**, nothing is built. Fix the cause (wait for CI, tag the right commit) and push a
   new tag. A tag whose release is already published cannot be released again; cut the next patch.

4. **If the scan fails**, nothing is published. Leave the tag where it is and cut the next patch or
   release candidate once the fix (or an `osv-scanner.toml` entry) is merged. Don't move a published tag:
   the Go module proxy and checksum database keep the first commit they saw for a version.

## Testing Without Real Hardware

### Complete Testing Strategy

The mocks enable testing without real BMCs:

1. **Unit Tests**: Test individual components with mocks (`internal/redfish/mock_client.go`)
2. **Integration Tests**: the manager wiring against the `internal/redfish` mock client (`test/integration`)
3. **Vendor-Specific Tests**: The fake emulates Dell, HPE, Lenovo and Supermicro system data; BIOS attributes are set in the fake but not served
4. **Failure Scenario Tests**: `FailureConfig` makes the fake fail, slow down or reject requests
5. **Smoke Tests**: `make smoke` runs the layered rig against a live cluster (see [Smoke testing](smoke-testing.md))
6. **Smoke tests in kind**: the `E2E` CI jobs install the chart and the clusterctl components and run `make smoke` against `mock-redfish` and `mock-inspector`. No real inspector boots in CI.

### Example: Asserting on the requests the code sent

```go
func TestSendsRedfishRequests(t *testing.T) {
    mockServer := redfishmock.NewMockRedfishServerWithHTTPTest(redfishmock.VendorDell)
    defer mockServer.Close()

    // Run the code under test against mockServer.GetURL() here.

    for _, req := range mockServer.GetRequestLog() {
        t.Logf("%s %s -> %d", req.Method, req.URL, req.Response)
    }
}
```

### Example: Simulating a failing BMC

```go
func TestPowerFailureIsReported(t *testing.T) {
    mockServer := redfishmock.NewMockRedfishServerWithHTTPTest(redfishmock.VendorGeneric)
    defer mockServer.Close()

    // Power operations now fail
    mockServer.SetFailureMode(redfishmock.FailureConfig{
        PowerFailures: true,
    })

    // Run the code under test against mockServer.GetURL() and assert that it
    // surfaces the error instead of treating the host as powered.
}
```

## Monitoring & Observability

### CI/CD Metrics

The pipeline reports:
- **Security Vulnerabilities**: OSV-Scanner results, as SARIF in the Security tab and as a failing check

### Integration with External Services

- **GitHub Security**: SARIF report integration
- **Dependabot**: Automated dependency updates

## Configuration & Customization

### CI/CD Configuration

Key configuration files:
- `.github/workflows/ci.yml`: Main CI pipeline
- `.github/workflows/release.yml`: Release automation
- `.github/workflows/helm-publish.yml`: Helm chart publishing
- `.github/workflows/osv-scanner-scheduled.yml`: daily scan of `main` and of the latest release images
- `.golangci.yml`: Code quality rules
- `Dockerfile`: Container build configuration

### Emulation Configuration

Customize emulation behavior:
- Vendor-specific configurations
- Failure scenario parameters
- Performance characteristics
- Authentication requirements

### Environment Variables

The `env` block of `ci.yml` sets:

| Variable | Description | Value |
|----------|-------------|-------|
| `REGISTRY` | Container registry | `ghcr.io` |
| `IMAGE_NAME` | Image repository | `${{ github.repository_owner }}/manager` |
| `DOCKER_BUILD_RECORD_UPLOAD` | Whether `build-push-action` uploads a build record artifact | `"false"` |

The Go version (`1.27`) is set per job in `go-version`, not through an environment variable.

## Best Practices

### Development
- Write tests first (TDD approach)
- Use emulation for development without real hardware
- Run full test suite before committing

### Testing
- Test vendor-specific behaviors separately
- Include failure scenario testing
- Use realistic data in tests
- Test concurrent operations

### CI/CD
- Keep builds fast
- Fail fast on critical errors
- Automate security scanning

### Releases
- Use semantic versioning
- Keep `CHANGELOG.md` current
- Test upgrade paths

## Troubleshooting

### Common CI Issues

1. **Test Timeouts**
   ```bash
   # Increase timeout in test
   go test -timeout=30m ./test/integration/...
   ```

2. **Coverage Failures**
   ```bash
   # Check coverage locally
   go test -coverprofile=coverage.out ./...
   go tool cover -html=coverage.out
   ```

3. **Linting Errors**
   ```bash
   # Fix auto-fixable issues
   golangci-lint run --fix
   ```

   Don't add a `//nolint` comment without a one-line reason.

### Emulation Issues

1. **Mock Server Connection**: the `httptest` TLS server uses a self-signed certificate, so the client in your test must skip verification or trust it. The mock answers 401 to wrong credentials; the defaults are `admin` / `password123`.

2. **Vendor Behavior**: check which vendor the mock was created with.
   ```go
   if mockServer.Vendor() != redfishmock.VendorDell {
       t.Fatalf("unexpected vendor %q", mockServer.Vendor())
   }
   ``` 