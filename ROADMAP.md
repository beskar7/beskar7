# Roadmap

This page gives an overview of where Beskar7 is heading. It has no dates and makes no commitments: plans change
through the process in [GOVERNANCE.md](GOVERNANCE.md). The detailed plan lives in the epics and issues of
[`beskar7/beskar7`](https://github.com/beskar7/beskar7/issues?q=is%3Aissue+is%3Aopen+label%3Aepic), which also track
inspector work. Where this page and an issue disagree, the issue is current.

## Available today

The [latest release](https://github.com/beskar7/beskar7/releases/latest) and the
[CHANGELOG](CHANGELOG.md) list what is available today and what each release added.

## In progress

Work with an open pull request:

- **Target images from an OCI registry** (contract v5.3): [#372](https://github.com/beskar7/beskar7/issues/372),
  with draft pull requests in both repositories
  ([#471](https://github.com/beskar7/beskar7/pull/471),
  [beskar7-inspector#106](https://github.com/beskar7/beskar7-inspector/pull/106)).
- **PCI devices in the inspection report** (contract v5.1): [#345](https://github.com/beskar7/beskar7/issues/345),
  in [#421](https://github.com/beskar7/beskar7/pull/421).
- **Holding boots while a pre-boot hook annotation is set**: [#466](https://github.com/beskar7/beskar7/issues/466),
  in [#470](https://github.com/beskar7/beskar7/pull/470).
- **A kubeadm ClusterClass shipped with the release**: draft
  [#423](https://github.com/beskar7/beskar7/pull/423).

## Planned

Each theme is an open epic with its tasks listed in the issue.

- **A stable `v1` API and a frozen inspector contract for `1.0.0`**
  ([#454](https://github.com/beskar7/beskar7/issues/454)): a review of every CRD and of every contract surface,
  then `api/v1/` with conversion from `v1beta2` and an in-place upgrade.
- **Images other than Kairos** ([#402](https://github.com/beskar7/beskar7/issues/402)): qcow2 images, images from an
  OCI registry and per-machine meta-data, on top of the `Generic` layout that ships today.
- **Per-host network data rendered per machine** ([#300](https://github.com/beskar7/beskar7/issues/300)): the second
  step, after the per-host Secret that ships today.
- **Host onboarding** ([#284](https://github.com/beskar7/beskar7/issues/284)): choosing the target disk by size, type
  and model ([#334](https://github.com/beskar7/beskar7/issues/334)).
- **Hardware inventory and health** ([#404](https://github.com/beskar7/beskar7/issues/404)): PCI devices, firmware
  and RAID details on the `PhysicalHost`, and keeping hosts with failing hardware out of claims. Read only.
- **BMC host operations** ([#403](https://github.com/beskar7/beskar7/issues/403)): choosing a Redfish system on a
  multi-system BMC, power and reboot from the `PhysicalHost`, boot mode and Secure Boot, and validation on a
  physical BMC ([#387](https://github.com/beskar7/beskar7/issues/387)).
- **Cluster lifecycle** ([#405](https://github.com/beskar7/beskar7/issues/405)): giving a replaced machine its old
  host back, registering hosts that already run an OS, a runtime extension in a separate repository, and the
  upstream Cluster API provider lists ([#355](https://github.com/beskar7/beskar7/issues/355)).

## Open questions

These are proposals or design questions that have not been decided:

- **Booting hosts without a hand-written boot service**
  ([#365](https://github.com/beskar7/beskar7/issues/365)).
- **Which hardware management features fit Beskar7's design**, such as firmware, BIOS and RAID changes
  ([#395](https://github.com/beskar7/beskar7/issues/395)).

## Taking part

Comment on the issue for a theme, or open one if what you need is missing. A change to the API, a CRD, the
inspector contract or the project's scope starts as a proposal, as [GOVERNANCE.md](GOVERNANCE.md) describes.
Roadmap questions are also welcome at the [community meeting](README.md#community).
