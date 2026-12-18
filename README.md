<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="docs/images/beskar7-horizontal-color-dark.svg">
    <img src="docs/images/beskar7-horizontal-color-light.svg" alt="Beskar7" width="420">
  </picture>
</p>

<p align="center">
  <b>Bare-metal provisioning for Cluster API, over Redfish.</b>
</p>

<p align="center">
  <a href="https://github.com/beskar7/beskar7/actions/workflows/ci.yml"><img src="https://github.com/beskar7/beskar7/actions/workflows/ci.yml/badge.svg" alt="CI"></a>
  <a href="https://github.com/beskar7/beskar7/releases/latest"><img src="https://img.shields.io/github/v/release/beskar7/beskar7" alt="Release"></a>
  <a href="LICENSE"><img src="https://img.shields.io/github/license/beskar7/beskar7" alt="License"></a>
</p>

Beskar7 is a [Cluster API](https://cluster-api.sigs.k8s.io/) infrastructure provider for bare-metal servers.
It powers a server on through its BMC over Redfish, network boots an inspection image with iPXE, checks the
hardware, then writes a digest-verified OS image to disk and boots the server into your cluster.

- **Vendor agnostic:** one code path for every BMC, through a few standard Redfish operations, without Ironic, IPMI
  or vendor plugins. One server model has passed a full run so far; see
  [Hardware compatibility](docs/hardware-compatibility.md#tested-hardware).
- **Hardware inspection:** the host reports its real CPU, memory, disks and NICs before Beskar7 writes anything to it.
- **Verified images:** the inspector hashes the OS image while it writes it to disk, and configures and reboots the
  host only if it matches the pinned SHA-256 digest. A mismatched write stays on the disk
  ([known limitations](SECURITY.md#known-limitations-by-design-not-vulnerabilities)).
- **Small footprint:** distroless image, no CGO. The default RBAC is cluster-wide, Secrets included; it can be scoped
  to namespaces ([RBAC hardening](docs/security/rbac-hardening.md)).

Beskar7 does not run DHCP, TFTP or the boot server, does not sanitise disks, and uses no Ironic, IPMI or
vendor-specific code; [CONTRIBUTING.md](CONTRIBUTING.md#scope) lists its design limits.

## Getting started

Beskar7 needs Kubernetes v1.31+, Cluster API v1.11+, cert-manager v1.16+ and network boot infrastructure that the
hosts reach: DHCP and TFTP for iPXE, an HTTPS server for the inspector, and a dynamic boot service that looks up each
host's boot nonce ([iPXE setup](docs/ipxe-setup.md), with a [reference boot service](examples/boot-service/README.md)).

```bash
helm repo add beskar7 https://beskar7.github.io/beskar7
helm install beskar7 beskar7/beskar7 --namespace capb7-system --create-namespace
```

- [Installation](docs/installation.md): Helm, clusterctl and release manifests.
- [Quick Start](docs/quick-start.md): register a host and provision your first machine.
- [Cluster templates](docs/cluster-templates.md): ready-made templates for Kairos on k0s and k3s.
- [Examples](examples/): host enrolment, a single-node Kairos k3s cluster, host selection, host pools and cloud images.

## Documentation

The [documentation index](docs/README.md) lists every guide. The docs on `main` can describe changes made after the
latest release; for the release you run, read the docs at its tag, for example [v0.16.0](https://github.com/beskar7/beskar7/tree/v0.16.0/docs). Start with:

- [Concepts](docs/introduction.md) and [Architecture](docs/architecture.md)
- [iPXE setup](docs/ipxe-setup.md) and [Building a target image](docs/building-images.md)
- [API reference](docs/api-reference.md)
- [Hardware compatibility](docs/hardware-compatibility.md)
- [Upgrading](docs/upgrading.md) and the [CHANGELOG](CHANGELOG.md)
- [Roadmap](ROADMAP.md)

## Community

Everyone is welcome at the Beskar7 Planning and Community Meeting:
[add it to your calendar](https://calendar.google.com/calendar/event?action=TEMPLATE&tmeid=N292ZTg3NmpsYWVyYjJtbjIxMmI2YmFjcThfMjAyNjEyMTVUMTM0NTAwWiAyZThhNTc5YTJjNDNhYWU3MzczOTQ3NDcwNDRhMWEyY2Y2MGI3MDdkMWUxZTRmMmYzZmMyOTVlYzAyZTUyZDBiQGc&tmsrc=2e8a579a2c43aae737394747044a1a2cf60b707d1e1e4f2f3fc295ec02e52d0b%40group.calendar.google.com&scp=ALL).

- Questions, bugs and feature requests go to [issues](https://github.com/beskar7/beskar7/issues), for the
  inspector too.
- [Governance](GOVERNANCE.md), [maintainers](MAINTAINERS.md) and the [Code of Conduct](CODE_OF_CONDUCT.md).
- Using Beskar7? Add your organization to [ADOPTERS.md](ADOPTERS.md).

## Contributing

Read [CONTRIBUTING.md](CONTRIBUTING.md) before you open a PR. To report a security issue, follow
[SECURITY.md](SECURITY.md).

## License

Apache License 2.0, see [LICENSE](LICENSE).
