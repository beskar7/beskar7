# Technical decisions

Code comments, tests, the [CHANGELOG](../../CHANGELOG.md) and some documents cite technical decisions by an
identifier such as `D-029`. This page says what each identifier refers to, where it is explained, and how new
decisions are recorded.

The notes in which these decisions were first written down were kept outside the repository and are not published.
Some code comments still point to them as `PROJECT_CONTEXT.md`; this page takes their place. The summaries below are
taken from the code and documents that cite each identifier, and add no rationale, date or participant those
sources do not give. Where another document explains a decision, it is linked, and that document is authoritative.

## Recording a new decision

A decision that sets a lasting technical constraint, one that later changes must respect, is recorded on this page
once it is accepted. It is proposed and accepted as [GOVERNANCE.md](../../GOVERNANCE.md#how-decisions-are-made)
describes. Then:

1. Take the next free identifier, from `D-039` on. Identifiers are never reused.
2. Add a row to the table below: a one-line summary and a link to the issue or pull request where it was decided.
   A decision that needs more explanation gets it in the document it affects, for example
   [docs/inspector-contract.md](../inspector-contract.md) for the contract or [SECURITY.md](../../SECURITY.md) for a
   security boundary, and the row links there.
3. Cite the identifier in code comments and tests where the constraint applies.

A decision that replaces an earlier one says so, and the earlier row is marked as superseded.

## Decisions cited today

| ID | What the citing code and documents describe | Explained in |
| -- | ------------------------------------------- | ------------ |
| D-001 | Removal of unused packages under `internal/coordination/` and `internal/security/`. | CHANGELOG, `v0.4.0-alpha` |
| D-003 | The bootstrap endpoint `GET /api/v1/bootstrap/{namespace}/{hostName}`, behind the same bearer token as the inspection report. | [Contract §4.3](../inspector-contract.md#43-get-apiv1bootstrapnamespacehostname--capi-bootstrap-user-data) |
| D-004 | A per-host bearer token on the callback endpoint (`:8082`): 32 random bytes, kept as a SHA-256 hash. Where it is stored and how long it lives changed later (D-029, D-031). | [Contract §3](../inspector-contract.md#3-trust-model-overview) |
| D-005 | HTTP handlers never write `PhysicalHost` status. They leave an annotation, and the `PhysicalHost` reconciler turns it into state. D-010 is the one exception. | [Contract §4.2](../inspector-contract.md#42-post-apiv1inspectionnamespacehostname--hardware-report) |
| D-006 | The plaintext token is kept in the per-host Secret `<host>-bootstrap-token`. Extended by D-029. | CHANGELOG, `v0.4.0-alpha` |
| D-007 | Secrets are read by name; the cluster-wide `list` and `watch` on Secrets is the remaining scope, kept for the credentials informer. Tracked with SEC-2. | [RBAC hardening](../security/rbac-hardening.md) |
| D-009 | The boot nonce and the bearer token are separate per-host secrets: a short-lived, single-use nonce gates `/boot`, the token gates the other callbacks. | [Contract §3](../inspector-contract.md#3-trust-model-overview) |
| D-010 | `/boot` records the first use of a nonce itself, in one status patch under an optimistic lock. It is the one exception to D-005. | [Contract §7](../inspector-contract.md#7-single-use-semantics-boot-nonce) |
| D-011 | Whole-disk image handoff pinned by digest: `targetImageDigest` is required, and the inspector checks the SHA-256 as it writes. | [Contract §8.1](../inspector-contract.md#81-target-image-integrity-digest-pinning-not-tls) |
| D-012 | The inspector loads a curated set of kernel modules, with dependencies and load order resolved at build time. Cited in the inspector only. | Inspector [`src/modules.rs`](https://github.com/beskar7/beskar7-inspector/blob/main/src/modules.rs) |
| D-013 | The inspector brings up its own provisioning network: `BOOTIF`, DHCP across several NICs, `resolv.conf` and static addressing. | [Contract §8.2](../inspector-contract.md#82-network-bring-up-the-inspector-configures-its-own-networking), inspector [`src/net.rs`](https://github.com/beskar7/beskar7-inspector/blob/main/src/net.rs) |
| D-014 | ProviderID and Node association, including the per-host `beskar7.provider-id` parameter (contract v4.2). Also cited for passing bootstrap data through byte for byte. | [Contract §10.1](../inspector-contract.md#101-version-history), [§11](../inspector-contract.md#11-deferred-and-open-items) |
| D-015 | The contract v4 provisioning-complete flow: the `Deploying` state, `POST /provisioned` and `--deployment-timeout`. Inspector comments also cite it for the v4.1 provision-failed callback. | [Contract §4.4](../inspector-contract.md#44-post-apiv1provisionednamespacehostname--provisioning-complete-signal) |
| D-016 | Not cited in text. A controller test file, its fixtures and commit messages use it for the contract v4.1 provision-failed callback. | [Contract §4.5](../inspector-contract.md#45-post-apiv1provision-failednamespacehostname--deploy-failure-signal) |
| D-017 | Cited once, together with D-014, for per-host ProviderID delivery. | [Contract §5](../inspector-contract.md#5-kernel-cmdline-parameters) |
| D-018 | The `v1beta1` API frozen and additive only until a `v1beta2`. Superseded in part: `v0.5.0` moved to `v1beta2` without a conversion webhook. | CHANGELOG, `v0.5.0` |
| D-019 | `test/contract/` in this repository is the source of truth for the contract. The inspector keeps byte copies pinned to a `contract/<version>` tag and checks them for drift. | [test/contract/README.md](../../test/contract/README.md) |
| D-023 | The move to Cluster API `v1beta2`: building against Cluster API v1.13, the CRD contract label and the `events.k8s.io` recorder. | CHANGELOG, `v0.4.4` to `v0.12.0` |
| D-024 | Cited as a defect: a second credential mint from a stale view could replace the token an inspector already held. | Comments in `controllers/beskar7machine_provisioning.go` |
| D-026 | Cited once, as the risk in restoring status verbatim after a move when the target's status schema is stricter. | Comment in `controllers/physicalhost_callbacks.go` |
| D-027 | The control-plane endpoint: `Cluster.spec.controlPlaneEndpoint` wins when it is set, otherwise the `Beskar7Cluster` spec. Beskar7 does not discover one. | [Beskar7Cluster](../beskar7cluster.md) |
| D-028 | `clusterctl move`: a moved host's state comes from the claim that provisioned it, and deletion for a move never powers off or releases the host. | [Installation, `clusterctl move`](../installation.md#clusterctl-move) |
| D-029 | The per-host `<host>-bootstrap-token` Secret is the only source of the token and the nonce, bound to the claiming `Beskar7Machine`. `status.bootstrap` is a mirror. | [Contract §3](../inspector-contract.md#3-trust-model-overview), [§10.2](../inspector-contract.md#102-clarifications-no-version-bump), [SECURITY.md](../../SECURITY.md#security-relevant-design) |
| D-030 | The BMC credentials Secret lists where its credentials may be sent (`bmc-addresses`), and opts in to insecure transport (`bmc-insecure-transport`). | [SECURITY.md](../../SECURITY.md#security-relevant-design), [Security configuration](../security/configuration.md) |
| D-031 | Credential lifecycle: a used nonce is served again only to the same client for 2 minutes, the token is cut at `Ready`, a token with too little life left is not handed out again, and the Secret counts only if the host owns it. | [Contract §3](../inspector-contract.md#3-trust-model-overview), [§7](../inspector-contract.md#7-single-use-semantics-boot-nonce), [SECURITY.md](../../SECURITY.md#security-relevant-design) |
| D-032 | BMC host names are resolved as absolute DNS names, never through the pod's search path. | [SECURITY.md](../../SECURITY.md#security-relevant-design), [Security configuration](../security/configuration.md) |
| D-033 | A BMC is verified against the CA Secret that its credentials Secret names in `bmc-ca-secret`. | [SECURITY.md](../../SECURITY.md#security-relevant-design) |
| D-034 | Annotations written by callbacks carry an HMAC-SHA256 binding keyed by the bearer token, and the reconciler acts only on bound ones. | [Contract §3](../inspector-contract.md#3-trust-model-overview), [§10.2](../inspector-contract.md#102-clarifications-no-version-bump) |
| D-035 | BMC connections ignore `HTTP_PROXY`, `HTTPS_PROXY` and `NO_PROXY`; `--bmc-proxy` is the only proxy setting. | [Security configuration](../security/configuration.md#reaching-bmcs-through-a-proxy) |
| D-036 | The bearer token is cut to 5 minutes once the claiming machine has failed terminally, as at `Ready`. | [Contract §3](../inspector-contract.md#3-trust-model-overview), [§10.2](../inspector-contract.md#102-clarifications-no-version-bump) |
| D-037 | The `inspection-request` annotation written by the `Beskar7Machine` controller carries a D-034 binding. | CHANGELOG, `v0.10.0` |
| D-038 | `spec.targetImageDigestURL`: the digest is read from a checksum file and pinned before a host is claimed. | [Security overview §10](../security/README.md#10-image-digest-from-a-checksum-url-targetimagedigesturl) |

D-002, D-008, D-020, D-021, D-022 and D-025 are not cited in the code or documents.
