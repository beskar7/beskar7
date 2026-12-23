# Security Policy

## Reporting a vulnerability

**Please do not open a public issue for a security vulnerability.**

Report it privately through
[GitHub Security Advisories](https://github.com/beskar7/beskar7/security/advisories/new),
which creates a private channel visible only to the maintainers. Use this route for
`beskar7-inspector` as well.

Please include:

- what an attacker can do, and what access they need to start;
- affected version(s) — `beskar7` and, if relevant, `beskar7-inspector` and the
  contract version (`test/contract/VERSION`);
- reproduction steps or a proof of concept;
- any suggested fix or mitigation you already have.

### What to expect

Beskar7 is maintained by a small team, so please treat these as intentions rather
than a contractual SLA:

| Stage | Target |
|---|---|
| Acknowledgement | within 3 working days |
| Initial assessment (severity, affected versions) | within 10 working days |
| Fix or documented mitigation for a confirmed high/critical issue | as a priority over feature work |

We will keep you updated as the assessment progresses, credit you in the advisory
unless you ask us not to, and coordinate disclosure timing with you.

### How a report is handled

The maintainers listed in [MAINTAINERS.md](MAINTAINERS.md) receive every report. The
first maintainer to pick it up acknowledges it and coordinates the work; a maintainer
with a conflict of interest steps aside
([GOVERNANCE.md](GOVERNANCE.md#conflicts-of-interest)).

1. We confirm the issue and assess its severity and the versions it affects.
2. We prepare the fix in private, in the advisory's temporary private fork, and agree
   the disclosure date with you.
3. We release the fixed version of each affected component and publish the advisory.
   It names the affected and fixed versions. The fix is described in the
   [CHANGELOG](CHANGELOG.md) for `beskar7` and in the release notes for
   `beskar7-inspector`.

You can find published advisories under the **Security** tab of
[`beskar7`](https://github.com/beskar7/beskar7/security/advisories) and
[`beskar7-inspector`](https://github.com/beskar7/beskar7-inspector/security/advisories).

## Supported versions

Each component supports its latest stable release only:

- `beskar7`: the release marked **Latest** on its
  [releases page](https://github.com/beskar7/beskar7/releases/latest).
- `beskar7-inspector`: the release marked **Latest** on its
  [releases page](https://github.com/beskar7/beskar7-inspector/releases/latest).

Fixes are made on `main` and ship in the next release of the affected component. The
maintainers may also cut a patch release from a release branch, as they did for
`v0.15.1` and `v0.16.1`, but older releases get no fixes as a rule.

Release candidates and other prereleases (`-rc.N`, `-alpha.N`) are for testing and
get no fixes of their own. Their fixes come in the next release.

An older inspector can keep working with a newer controller:
[Upgrading](docs/upgrading.md#matching-the-inspector-to-the-controller) and the contract's
[backward-compatibility policy](docs/inspector-contract.md#14-backward-compatibility-policy)
say which. A compatible inspector release is not a supported one: fixes go into the
latest inspector release only.

To move to a supported version, follow [docs/upgrading.md](docs/upgrading.md), which
lists the steps of every release in between, and read the [CHANGELOG](CHANGELOG.md).
Upgrades within the `v0.4.x` line are additive; `v0.5.0` renames the API to `v1beta2`
without conversion.

### Older releases with known problems

Move off these releases first, whatever version you upgrade to:

- **`v0.6.0`** cannot patch objects written by `v0.5.0` ([CHANGELOG](CHANGELOG.md)).
- **`v0.4.0`, `v0.4.1` and `v0.4.2`**: a released host cannot be provisioned again.
  `v0.4.0` and `v0.4.1` also make `kubectl apply` upgrades impossible, and `v0.4.0`
  also breaks `helm upgrade --reuse-values` ([CHANGELOG](CHANGELOG.md)).
- **The `v0.4.0-alpha.*` releases** contain breaking API changes: upgrade to a
  release first.
- **`v0.3.x`** is end of life and not compatible with `v0.4` ([CHANGELOG](CHANGELOG.md)).

### Security fixes in earlier releases

**Every release before `v0.9.0`** lets anyone who can create or patch a `PhysicalHost` forge that
host's callback credentials, and send a same-namespace Secret's `username`/`password` to an
endpoint of their choosing (fixed in `v0.9.0`, see the [CHANGELOG](CHANGELOG.md)). Until you can
upgrade, grant `create`/`patch` on `physicalhosts` only to people who may also read the Secrets in
that namespace.

**Every release before `v0.10.0`** lets anyone who can patch a `PhysicalHost` mark it provisioned
without an inspector, replace its hardware report, fail or stall its run, and delete any ConfigMap
in its namespace. It also lets anyone who can write a `PhysicalHost` choose the CA its BMC is
verified against, and lets anyone who can create a Service in the right namespace receive a BMC
connection meant for a short host name (and, over `http://`, its credentials). All are fixed in
`v0.10.0`, see the [CHANGELOG](CHANGELOG.md). Until you can upgrade, grant `patch` on
`physicalhosts` only to people trusted to provision those hosts, and write BMC addresses as IP
addresses or fully qualified names.

**Every release before `v0.10.2`** is built with Go 1.27.1 or older and `golang.org/x/net` 0.59.0 or
older (`v0.10.0` and `v0.10.1`: Go 1.27.1 and x/net 0.59.0), so it carries 13 Go standard library
advisories published on 2026-10-08, five of them also in x/net. The serious ones are four HTTP/2
server bugs (GO-2026-6603, GO-2026-6611, GO-2026-6612 and GO-2026-6617: memory exhaustion, CPU
exhaustion, a double flow-control refund and a crash) that the callback endpoint (`:8082`) reaches
before it checks any bearer token. All are fixed in `v0.10.2`, which also stops the callback, webhook
and metrics servers from serving HTTP/2 at all; see the [CHANGELOG](CHANGELOG.md). Until you can
upgrade, let only the provisioning network reach `:8082`, on a callback-only instance as well:
firewall the port, or limit the source ranges of the load balancer or Ingress in front of it.

**Every release before `v0.11.0`** is built with a Go standard library and `golang.org/x/net` that
carry four advisories published after `v0.10.2` shipped (`v0.10.2`: Go 1.27.2 and x/net 0.60.0).
GO-2026-6859 is an HTTP/1 server crash in `net/http` (a `MaxBytesReader` header
race); `govulncheck` reports it reachable through the callback endpoint (`:8082`), the webhook server
and the metrics server, which serve HTTP/1.1 only since `v0.10.2`. GO-2026-6809 is `crypto/x509` trusting compromised intermediate
certificates, reachable through `Certificate.Verify` on the BMC and API-server TLS paths. GO-2026-6860
and GO-2026-6866 are in `golang.org/x/net/html`, which is in the dependency graph, and `govulncheck`
finds no call path to them. They are fixed in Go 1.27.3 and x/net 0.62.0 (`v0.11.0` is built with Go
1.27.4, which also fixes GO-2026-6859); see the [CHANGELOG](CHANGELOG.md). `v0.11.0` also moves the
OpenTelemetry core modules from 1.45.0 (what `v0.10.0` to `v0.10.2` link) to 1.47.0
(GHSA-q7gw-24fr-5p69, an `AttributeValueLengthLimit` bypass in `otel/sdk` and `otel/trace`; the
manager configures no tracer provider). Until you can upgrade, let
only the provisioning network reach `:8082`, on a callback-only instance as well: firewall the port,
or limit the source ranges of the load balancer or Ingress in front of it.

**Every release before `v0.15.1`** is built with Go 1.27.4 or older and `golang.org/x/net` 0.63.0 or
older, so it carries Go advisories published on 2026-12-08: GO-2026-7037, GO-2026-7039, GO-2026-7049,
GO-2026-7051 and GO-2026-7052, and in builds with Go 1.27 also GO-2026-7038. All but GO-2026-7049 are
excessive CPU or memory use; GO-2026-7049 is an HTTP/2 connection-pooling bug for clients behind an
HTTPS proxy. `govulncheck` finds a call path from the manager to each. The one a host on the
provisioning network reaches directly is GO-2026-7038, in the JSON decoding of an inspection report:
the callback endpoint (`:8082`) checks the host's bearer token and caps the body first. They are fixed
in Go 1.27.5 and x/net 0.64.0; see the [CHANGELOG](CHANGELOG.md).

## Verifying what you run

Container images published from `v0.4.0` onward are signed with
[cosign](https://docs.sigstore.dev/) keyless signing, and the controller image
carries a signed SPDX SBOM attestation. Verification commands are in
[docs/installation.md](docs/installation.md#verify-release-artifacts-supply-chain).
Releases from `v0.17.0` on also sign `checksums.txt`, which covers the manifests,
`metadata.yaml` and the cluster templates. `beskar7-inspector` releases ship
`sha256sums.txt` plus a cosign bundle.

A verification failure means the artifact was not produced by this project's
release workflow — do not deploy it, and please report it.

## Security-relevant design

Context that may help when assessing a finding:

- **BMC credentials** live in namespaced Secrets referenced by
  `PhysicalHost.spec.redfishConnection.credentialsSecretRef`. The Secret, not
  the host, decides where they may be sent: it must list the BMC addresses in
  `beskar7.infrastructure.cluster.x-k8s.io/bmc-addresses`, and opt in with
  `beskar7.infrastructure.cluster.x-k8s.io/bmc-insecure-transport` before they
  travel over `http://` or unverified TLS (D-030). A host's `caBundleSecretRef`
  must be the CA Secret the credentials Secret names in
  `beskar7.infrastructure.cluster.x-k8s.io/bmc-ca-secret` (D-033). A listed
  name is resolved as an absolute DNS name, never through the pod's search path
  (D-032), and the Redfish client sends nothing outside the authorised
  address's scheme, host and port, redirects and BMC-supplied links included.
  The credentials are never logged; the controller logs a BMC address without
  them.
- **The host callback endpoint** (`:8082`) is bearer-gated per host. The per-host
  `<host>-bootstrap-token` Secret is the only credential: every route compares
  the caller's token, in constant time, against the one in that Secret, with an
  expiry the manager wrote, and only while the host's `consumerRef` names the
  machine the Secret was minted for, in the host's own namespace (D-029). The
  Secret counts only if its controller owner reference names that
  `PhysicalHost` by UID; the manager never takes over a Secret someone else
  created under that name (D-031). `status.bootstrap` shows the hashes as a
  mirror and is never used to authenticate.
- **The bearer token** is minted for 60 minutes (longer if `--inspection-timeout`
  is raised above its default, by the same amount). Once the host is `Ready`, or
  its `Beskar7Machine` has failed terminally, its expiry is brought forward to
  at most 5 minutes later, which covers the inspector's retries of its
  `/provisioned` or `/provision-failed` report and nothing else (D-031, D-036).
  The failure cut waits while the host is in an Error about its BMC, because a
  `/provisioned` report still lands there (PROV-1) and needs the token. A token
  is handed out again only while it has more life left than a boot nonce plus an
  inspection (D-031).
- **The `/boot` endpoint** is gated by a boot nonce, distinct from the bearer
  token and held in the same Secret. Its first fetch is recorded together with
  the client address that made it. After that, the same nonce renders the same
  script only for that address and only for 2 minutes; every other fetch gets
  the same `404` as a wrong nonce, even though the nonce is valid for 10 minutes
  from its mint. A new claim always gets a new one (D-031). The client address
  is the peer, or the `X-Forwarded-For` entry a configured trusted proxy added,
  so an attacker who can send from the host's own address within those 2
  minutes, or who fetches the nonce before the host does, still gets the
  script. The boot service's MAC lookup is one way to get the nonce first:
  the MAC is not a secret, so anything on the provisioning network can ask
  for another host's nonce URL. Keep that network trusted (see step 2 of
  `docs/ipxe-setup.md`).
- **OS image integrity** is anchored by `targetImageDigest` (SHA-256), verified by
  the inspector during the write. The image may be served over plain HTTP: the
  digest, not TLS, is the trust anchor. The digest decides what happens after the
  write, not what reaches the disk: see "A failed image write stays on the disk"
  below.
  `targetImageDigestURL` reads that digest from a checksum file over verified HTTPS
  instead; the trust anchor is then whoever controls that file, so use a versioned,
  never-overwritten one. The controller reads it once per machine, before it claims
  a host, and pins the result; see
  [docs/security/README.md](docs/security/README.md#10-image-digest-from-a-checksum-url-targetimagedigesturl).
- **RBAC** can be narrowed from cluster-wide to per-namespace with
  `--watch-namespaces` (or `--namespace` for one namespace, mutually exclusive with it);
  see [docs/security/rbac-hardening.md](docs/security/rbac-hardening.md).

### Known limitations (by design, not vulnerabilities)

Please do not report these as vulnerabilities — but do tell us if you can escalate
one beyond what is described:

- **No disk sanitization on host release.** Releasing a `PhysicalHost` clears the
  boot override and powers the host off. With the default `spec.cleaning.mode:
  Disabled` it leaves the disks as they are: the previous claim's OS and data,
  including the injected bootstrap config, which may carry a cluster join secret at
  `/oem/99_beskar7.yaml`, remain until the host is re-provisioned.
  `spec.cleaning.mode: Metadata` zeroes the first and last 8 MiB of every eligible
  disk and of every partition on it before the host is `Available` again. That
  removes partition tables, their GPT backups and filesystem, RAID and LVM
  signatures, so nothing stale boots or assembles, and a failed or timed-out run
  holds the host in `Error`
  ([docs/physicalhost.md](docs/physicalhost.md#disk-cleaning-on-release)). It is
  **not** sanitization: the data blocks, including the previous join secret, stay on
  the disks, and whoever next chooses what the host boots can read them. Removable
  and read-only disks are not touched. Use `Metadata` for reuse within one trust
  domain, including between cooperating namespaces through a `PhysicalHostPool`
  ([docs/physicalhostpool.md](docs/physicalhostpool.md#what-a-pool-does-not-protect)).
  Beskar7 does not make hosts safe to reuse between mutually untrusted tenants or to
  decommission. For those, take the host out of use and sanitize its disks out of
  band, with a method suited to the media, before it is registered again.
- **A failed image write stays on the disk.** The inspector writes the image to the
  disk while it downloads it, and compares the digest at the end. After a mismatch,
  or an error while it fetches or writes the image, it reports the failure, injects
  no bootstrap config, registers no boot entry and stops without rebooting, and the
  controller holds the host in `Error` until it is released. The bytes already written stay on the disk.
  The disk is not made unbootable: if the host later boots from it, for example after
  a power cycle once the one-time PXE boot has been used, the firmware can start
  what was written. Release such a host with `spec.cleaning.mode: Metadata`, or
  provision it again, before it boots from its disk.
- **The `Generic` config drive has no file modes.** A machine with
  `targetImageLayout: Generic` gets its join secret in `user-data` on a vfat
  partition labelled `CIDATA` at the end of its disk (contract v5 §9.5). vfat has
  no owner or mode, so the file cannot be `0600` as it is on `COS_OEM`: whoever can
  mount the partition can read it, which on the installed OS is root, and anyone
  with the disk. The drive stays after the first boot. It is 8 MiB, so a
  `Metadata` wipe on release, which zeroes 8 MiB at each end of every partition,
  zeroes it whole.
- **`insecureSkipVerify`** on `redfishConnection` disables BMC TLS verification.
  It is opt-in, mutually exclusive with `caBundleSecretRef`, and intended for labs.
