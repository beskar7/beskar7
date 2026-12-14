# AGENTS.md

Beskar7 is a Cluster API infrastructure provider for bare-metal hosts, driven over Redfish (no Ironic).
Read `CONTRIBUTING.md` before any non-trivial change: it holds the PR rules and the traps listed below in full.

## Design limits

- Redfish only, vendor-agnostic: no Ironic, no IPMI, no vendor-specific code paths.
- The controller never touches a host's disk. The inspector does inspection, disk writes and cleaning.
- A BMC credentials Secret is sent only to the addresses its `beskar7.infrastructure.cluster.x-k8s.io/bmc-addresses`
  annotation lists (`docs/security/configuration.md`).
- Patterns from metal3 or other providers often clash with these. Flag the clash instead of copying the pattern.

## Layout

- `api/v1beta2/`: CRD types; webhooks in `api/v1beta2/webhooks/`.
- `controllers/`: reconcilers, boot/inspection/callback HTTP handlers, envtests (`*_test.go`).
- `internal/`: Redfish client and mock, auth, metrics.
- `cmd/`: `manager`, plus `mock-redfish` and `mock-inspector` for tests and smoke runs.
- `charts/beskar7/`: Helm chart; `config/`: kustomize.
- `test/`: `contract` (inspector wire contract), `rbac`, `integration`, `examples`.

## Checks

```bash
make test                      # unit + envtest; resolves envtest assets itself
golangci-lint run --timeout=5m
go test -tags=integration ./test/integration/... -timeout=30m
```

After any change to `api/` or a `+kubebuilder:` marker run `make manifests-and-sync` and commit everything it changes.
CI fails when generated files or the chart CRDs drift.

## Hand-kept copies

Some files are copies that no generator updates. Change them together with their source:

- RBAC: `+kubebuilder:rbac:` markers -> `config/rbac/role.yaml` (generated), the Helm chart RBAC and
  `config/rbac/namespace-scoped/` (by hand). `test/rbac` checks all three.
- Webhooks: `+kubebuilder:webhook` markers -> `config/webhook/manifests.yaml` (generated) and the chart's
  `webhook-configuration.yaml` (by hand). `test/contract` checks every path has a handler.

## Inspector contract

The controller and `beskar7/beskar7-inspector` (Rust, runs on the host) talk over a versioned wire contract.
beskar7 owns it; the inspector only vendors byte-copies of `test/contract/` pinned to a `contract/<version>` tag.

- Spec: `docs/inspector-contract.md`. Fixtures and sync rules: `test/contract/README.md`. Read both before a change.
- Surfaces: the `/api/v1/` endpoints, the `beskar7.*` kernel cmdline params, the inspection report JSON and the
  `/oem/beskar7/*` artifacts. A change to any of them is a contract change.
- Inside `v4.x` changes are additive only: a new endpoint, optional cmdline param or optional report field.
  Removing or retyping a field, changing endpoint meaning, the ProviderID format or the digest algorithm is
  breaking and needs `v5` (spec section 14).
- A contract change, in one PR: update the spec and its version history (section 10.1), bump
  `test/contract/VERSION` and `contract.Version` together, update the fixtures and `controllers/contract_test.go`.
  A wording fix with no wire change goes in section 10.2 with no bump.
- After merge, push the `contract/<version>` tag at the merge commit. No CI catches a missing tag.
- Then the inspector re-vendors the files and bumps its `CONTRACT_VERSION`; its CI fails on any byte drift.

## Host lifecycle

`docs/state-management.md` has every `PhysicalHost` state, which code moves it and how to recover. Read it before
changing a transition, and update its table in the same PR.

- `Spec.ConsumerRef` is the claim lock. Only the `Beskar7Machine` reconciler writes it.
- HTTP callbacks never write status. They leave an annotation plus an HMAC binding, and the `PhysicalHost`
  reconciler turns it into state.
- A claimed host keeps its state through BMC faults; the inspector and the installed OS do not need the BMC.
- The `Error` of a failed run is held until the host is released.

## Security

Spec section 3 (`docs/inspector-contract.md`) and `docs/security/` describe the model. Keep every check in place;
when a test fails on one, fix the test setup.

- The boot nonce is single-use and is the only thing that hands out the bearer token.
- The per-host Secret `<host>-bootstrap-token` is the only thing a token or nonce is checked against, and only
  while the host's `ConsumerRef` names the machine it was minted for.
- The target image is trusted by its pinned digest, not by TLS.

## Testing without hardware

- `cmd/mock-redfish` is a fake BMC; `cmd/mock-inspector` plays the inspector's callbacks.
- `make smoke` (`docs/smoke-testing.md`) runs both against the current kubectl context and installs into it.
  Confirm with the user which cluster to use before running it.

## Rules

- `FailureReason` / `FailureMessage` mean "unrecoverable, operator must act"; CAPI may remediate the machine.
  Use conditions for anything that can recover.
- Provisioning wipes a whole disk. Keep retry, remediation and cleanup paths minimal; beskar7 owns no retry loop
  (`docs/inspector-contract.md` section 12).
- New controller logic ships with an envtest in `controllers/`. Write real `It` specs, never `PIt`.
- A regression test must fail without the fix: run it both ways.
- Docs are checked against code (`api/v1beta2/*_types.go`, the controllers), never against other docs.
  Describe only behavior that exists today.
- Issues for this repo and for the inspector go to `beskar7/beskar7`.

## Coding style

Applies to new code and to every line you touch or move.

- Name every literal that means something beyond its call site (resource name, namespace, URL, label, annotation
  key, condition reason, env var) as a `const`, even when used once. Group them by component. Log and error text
  stay inline.
- A function that needs more than 3 arguments takes a params struct (`CreateUserParams`) and validates it first.
- Comments are one short sentence, only where the code is not clear on its own, with no issue numbers.
- Import a type from its own module (CAPI, client-go, kubeadm, gofish) before writing a local one.
- Build structured data (YAML, JSON, cloud-init, config) by filling a typed struct and marshalling it, never with
  `fmt.Sprintf` or string joins.
- Split a file at ~300-400 lines or when it has more than one job: one file per concern (`reconcile.go`,
  `manifests.go`, `constants.go`).
- Events go through `events.EventRecorder` (`k8s.io/client-go/tools/events`), one per reconcile struct.
- A field chain of 3+ levels gets an accessor named after the field (`Level3()`, or `EffectiveX()` when it defaults
  or nil-checks).
- Keep control flow flat: invert the condition and `return` or `continue` early, one level of nesting at most.
- Lines stay under 120 columns, with one nested call or builder step per line. A call with up to 4 simple
  arguments stays on one line; with 5 or more, fill each line and wrap.
- A struct literal goes on one line only when it is flat with at most 2 simple fields. Nested literals, and slices
  or maps of structs, get one field or element per line.
