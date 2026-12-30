# Inspector contract fixtures (contract: v5.5)

This directory holds the **canonical golden fixtures** for the controller ↔
inspector wire contract — the inbound inspection-report body and the outbound
deploy-path artifacts. They are the anti-drift guardrail between this repo and
[`beskar7-inspector`](https://github.com/beskar7/beskar7-inspector).

The authoritative prose spec is [`docs/inspector-contract.md`](../../docs/inspector-contract.md);
these fixtures are the machine-checked half of it.

## `golden_inspection_report.json`

The exact JSON body a `beskar7-inspector` run POSTs to
`POST {callbackBase}/api/v1/inspection/{namespace}/{hostName}`
(`namespace`/`hostName` are path parameters, not body fields, so they do **not**
appear here). It models one representative dual-socket host. Since v4.5 it
also carries the optional `contractVersion`, `systemUUID`, `bootMACAddress` and
`targetDisk` fields (§6), each satisfying its §6.1 rule. Since v5.1 it also
carries the `pciDevices` list (§6): nine PCI functions, sorted by address,
consistent with the host's two NVMe disks and three NICs (two `ixgbe` ports and
one `mlx5_core` port of a ConnectX-6 Dx), plus two NVIDIA H100 PCIe GPUs behind
their root ports (bridges). It has no SR-IOV virtual function, since the
ramdisk never creates one; `controllers/contract_test.go` covers a VF entry
instead. It is a sample, not the full list such a host has. The host is a Dell
PowerEdge R750xa, which takes the H100 PCIe.

Both repos assert against the **same bytes**:

- **Beskar7** — `controllers/contract_test.go` (`go test ./controllers/...`)
  decodes it into `InspectionReportRequest`, both leniently (production parity)
  and strictly (`DisallowUnknownFields`, forward-drift catch), round-trips it to
  prove the struct is lossless, runs `buildInspectionReport`, and runs the real
  `parseMemoryCapacityGB` over the memory entries to lock the hardware-aggregate
  math.
- **beskar7-inspector** — a Rust serde round-trip test deserializes the same file
  into its `Report` type and re-serializes it, asserting byte-equality.

If the inspector adds, renames, or retypes a field, one side's test goes red.
**Keep the two copies identical.** When the contract changes, bump the version in
`docs/inspector-contract.md` **and** this directory's `VERSION` file, update this
fixture, and see "Cross-repo sync contract" below for how the inspector picks up
the change.

## Documented aggregates

The controller's hardware-requirements validation sums these from the fixture
(kept in sync with the constants in `contract_test.go`):

| Aggregate | Value | Derivation |
|---|---|---|
| Total CPU cores | 64 | 2 sockets × 32 cores |
| Memory per DIMM | 34 GB | `"32GiB"` → 32 × 2³⁰ bytes ÷ 1e9, **truncated** |
| Total memory | 136 GB | 4 × 34 |
| Total disk | 1920 GB | 2 × 960 |
| PCI devices | 9 | 2 root ports, 2 GPUs, 2 NVMe controllers, 2 X550 ports, 1 ConnectX-6 Dx port |
| PCI devices with `classCode` `06*` | 2 | the two root ports (`060400`) |
| PCI devices with `vendorID` `10de`, `classCode` `0302*` | 2 | the two GPUs (`030200`) |

> **IEC vs decimal:** `parseMemoryCapacityGB` treats `GiB`/`MiB`/`TiB` as binary
> (×1024) and `GB`/`MB`/`TB` as SI (×1000), then converts to **decimal GB**
> (÷1e9) and truncates. So a `"32GiB"` DIMM counts as **34** GB toward
> `MinMemoryGB`, not 32. Inspector authors emitting capacity strings must expect
> this. Accepted suffixes: `GB`, `GiB`, `MB`, `MiB`, `TB`, `TiB` — a bare number
> with no unit is rejected.

## `golden_boot_cmdline.txt` (contract v4.2, deploy-path)

The byte-exact iPXE `/boot` script the controller renders for a host — pinning
the kernel cmdline param order and values, including `beskar7.provider-id=b7://{ns}/{host}`
(D-014 P2, added in v4.2, immediately after `beskar7.target-digest`). Beskar7's
`controllers/contract_test.go` regenerates the render from the real
`buildBootIPXEScript`/`providerID()` and asserts byte-equality; the inspector's
cmdline parser must accept every param present here. Since v4.6 the kernel line
ends with the kernel's own `loglevel=5`, which the inspector ignores as an
unknown key, and so do the inspect and Generic fixtures below. Since v5.2 it
carries `beskar7.handoff=power-off` right before `beskar7.ca`. The Generic
and OCI fixtures carry it too; the inspect fixture does not, since it is a
claim-only parameter.

## `golden_inspect_boot_cmdline.txt` (contract v4.5, inspect mode)

The byte-exact `/boot` script for an inspect boot (`beskar7.mode=inspect`): the
inputs of `golden_boot_cmdline.txt` without a claim's parameters
(`beskar7.target`, `beskar7.target-digest`, `beskar7.provider-id`,
`beskar7.disk`, `beskar7.ip`), with `beskar7.mode=inspect` right after
`beskar7.token`. That is the shape of a cleaning boot with the other mode: both
come from `buildRunIPXEScript`. The inspector's cmdline parser must accept it
in inspect mode. Beskar7's `controllers/contract_test.go`
(`TestBuildRunIPXEScript_GoldenInspectCmdline`) renders it with the real
`buildRunIPXEScript` and asserts byte-equality, and
`TestGoldenInspectBootCmdline_MatchesProvisioningRender`
(`inspect_boot_cmdline_test.go`) also derives it from the provisioning fixture,
so the two fixtures stay on the same inputs. There is no fixture for the v4.4
clean boot.

## `golden_generic_boot_cmdline.txt` (contract v5, Generic layout)

The byte-exact `/boot` script for a machine with
`spec.targetImageLayout: Generic`: the inputs of `golden_boot_cmdline.txt` with
a generic target URL, plus `beskar7.layout=generic beskar7.hostname=machine-01`
right after `beskar7.ca`. A `Kairos` machine still renders
`golden_boot_cmdline.txt` byte for byte. The inspector's cmdline parser must
accept it and pick the config drive path. Two tests pin it:
`TestBuildBootIPXEScript_GoldenGenericCmdline` (`controllers/contract_test.go`)
asserts the controller's Generic render matches it byte for byte, and
`TestGoldenGenericBootCmdline_MatchesProvisioningRender`
(`generic_boot_cmdline_test.go`) asserts it differs from the provisioning
fixture only by the target URL and the layout params, so the two fixtures
cannot drift apart.

## `golden_oci_boot_cmdline.txt` (contract v5.3, OCI image source)

The byte-exact `/boot` script for a machine whose `spec.targetImageURL` is an
`oci://` reference: the inputs of `golden_boot_cmdline.txt` with only the target
changed. `beskar7.target-digest` is the manifest digest there (§8.3), which the
script does not show. The inspector's cmdline parser must accept it.
`TestBuildBootIPXEScript_GoldenOCICmdline` (`controllers/contract_test.go`) pins
the controller's render to it byte for byte, and
`TestGoldenOCIBootCmdline_MatchesProvisioningRender`
(`oci_boot_cmdline_test.go`) asserts it differs from the provisioning fixture
only by the target URL.

## `golden_disk_requirements_boot_cmdline.txt` (contract v5.4, disk requirements)

The byte-exact `/boot` script for a machine that describes its target disk
(section 5.1 of the spec): the inputs of `golden_boot_cmdline.txt` with all four
`beskar7.disk-*` parameters in place of `beskar7.disk`. The model `ACME SSD*`
shows the encoding: the space is `%20` and the wildcard stays as it is. The
inspector's cmdline parser must accept it.
`TestGoldenDiskRequirementsBootCmdline_MatchesProvisioningRender`
(`disk_requirements_test.go`) derives it from the provisioning fixture, and
`TestBuildBootIPXEScript_GoldenDiskRequirementsCmdline`
(`controllers/contract_disk_test.go`) pins the controller's render to it.

## `golden_disk_match.json` (contract v5.4, disk requirements)

A list of cases, each with a `requirement`, a `disk` and `match`, which says
whether the disk meets the requirement by the rules of section 5.1. The disk has
the fields of a `disks[]` report entry, and the requirement those of
`hardwareRequirements.targetDisk`, with the model already decoded. The controller
and the inspector each have their own matcher, and both must give `match` for
every case. `TestGoldenDiskMatch_IsWellFormed` (`disk_requirements_test.go`)
checks that the cases follow the rules for valid values and that every field has
a case that matches and one that does not. `TestMatchesTargetDisk_GoldenCases`
(`controllers/contract_disk_test.go`) runs them on the controller's matcher.

## `golden_ca_der_boot_cmdline.txt` and `golden_callback_ca.pem` (contract v5.5, shorter CA)

The byte-exact `/boot` script with the callback CA as `beskar7.ca-der` (section 5
of the spec): the inputs of `golden_boot_cmdline.txt`, with the CA bundle
`golden_callback_ca.pem` in place of the placeholder in `beskar7.ca`. The bundle
has two certificates, so the script also shows the comma between them. They are
made for these tests, and nobody has their keys. The inspector must read the same
two certificates from the script as from the PEM file.
`TestGoldenCADERBootCmdline_MatchesProvisioningRender`
(`ca_der_boot_cmdline_test.go`) derives the script from the provisioning fixture
and the bundle, and `TestBuildBootIPXEScript_GoldenCADERCmdline`
(`controllers/boot_ca_test.go`) pins the controller's render to it.

## `golden_config_drive_artifact.json` (contract v5, Generic layout)

A language-neutral descriptor of the `CIDATA` config drive the inspector adds
at the end of the target disk for a `Generic` machine (§9.5): partition
placement, size and types, filesystem and label, mount options, and the three
files, with the exact `meta-data` keys and values. Guarded on the beskar7 side
by `TestGoldenConfigDriveArtifact_MatchesComputedValue`
(`controllers/contract_test.go`), which checks the `meta-data`
values against the real `providerID()`. The inspector's own test writes a
drive from it.

## `golden_provider_id_artifact.json` (contract v4.2, deploy-path)

The descriptor for the `COS_OEM` artifact the inspector writes for P2: path
`/oem/beskar7/provider-id`, `content` = the `beskar7.provider-id` value verbatim
with **no trailing newline**, mode `0600`, owner `root`. The inspector writes it
in the same mount session as `99_beskar7.yaml`; a shared bootstrap stage reads it
to set a per-host kubelet `--provider-id`. Beskar7 asserts the `content` equals
the computed `providerID(ns, host)`; the inspector asserts it writes exactly this.

## `golden_network_data_artifact.json` (contract v4.3, deploy-path)

The descriptor for per-host network data: the endpoint
`GET /api/v1/network-data/{ns}/{host}`, the Secret key (`networkData`), the opt-in
annotation, the 64 KiB cap, the status for each case (`200` served, `404` no
network data, `401` resolution failure, `409` Secret refused), and the `COS_OEM`
artifact the inspector writes on `200`: path `/oem/beskar7/network-data`,
`content` byte for byte, mode `0600`, owner `root`. Beskar7's
`controllers/contract_test.go` drives the real handler with the
fixture and asserts the constants, the served bytes and each status; the
inspector asserts it fetches before the disk write, writes exactly `content` on
`200`, writes no file and removes a stale one from the image on `404`, aborts
on `401`, and fails the deploy on `409`.

## `VERSION`

A one-line plain-text marker: the contract version this checkout implements
(currently `v5.5`). It is the root of truth for the version: beskar7 pins a
Go const to it (`contract.Version`, `version.go` in this directory), and
`beskar7-inspector` pins its own Rust `CONTRACT_VERSION` to a vendored copy of
the same bytes. `TestContractVersion` (`version_test.go`) is the intra-repo
guard: it fails if the Go const and this file ever say different things.

## Cross-repo sync contract

**beskar7 is the single source of truth for everything in this directory.**
`beskar7-inspector` never edits these files directly; it **vendors
byte-copies** into its own tree and **pins an immutable `contract/<version>`
git tag** in this repo as the ref those copies were taken from. The two repos
stay in sync through one CI job that lives entirely on the inspector's side:

1. The inspector's CI fetches beskar7's canonical files (`VERSION`,
   `golden_inspection_report.json`, and any other file added to this
   directory) at its pinned `contract/<version>` tag.
2. It `diff`s the fetched bytes against its own vendored copies. Any
   difference — a single byte — fails the job.
3. It asserts its Rust `CONTRACT_VERSION` equals the vendored `VERSION`
   contents.

beskar7's own CI does **not** reach across repos. It stays hermetic: the only
new obligation on this side is `TestContractVersion`, which just proves the
`contract.Version` Go const and this directory's `VERSION` file agree with
each other — a self-consistency check, not a cross-repo one. Whether the
inspector has caught up to whatever beskar7 currently ships is visible only in
the inspector's own CI.

### Release checklist — the one manual step

**Every time a file in this directory changes (a fixture edit or a `VERSION`
bump), beskar7 must push a new immutable `contract/<version>` tag** at the
commit that lands the change, e.g. `contract/v4.1`. This is not automated by
anything in this repo — add it to the release checklist.

**Known blind spot:** if the tag push is forgotten, nothing in either repo's
CI catches it. The inspector's drift `diff` only ever compares its vendored
copies against whatever tag it has pinned — if that pin is stale, both sides
still match each other byte-for-byte, and the job stays green while the
inspector silently falls behind the contract beskar7 actually ships. The CI
diff detects *byte drift against the pinned ref*; it cannot detect *a ref that
was never advanced*. Treat the tag push as a hard requirement of any PR that
touches this directory, not an optional follow-up.

### What is and isn't covered

This mechanism keeps the **fixture bytes and the version marker** identical
across repos. It says nothing about whether the inspector's Rust code
actually parses or emits those bytes correctly — that is the inspector's own
behavioral test suite, run against its vendored copies (no network required
for those tests; only the drift `diff` step needs to reach GitHub).

Detection is intentionally one-directional: beskar7's hermetic CI cannot tell
whether the inspector has caught up, and does not try to. The party that must
react to a contract change is the inspector, so its CI is the one that gates
on drift.
