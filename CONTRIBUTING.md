# Contributing to Beskar7

Thanks for considering a contribution. Beskar7 is a Cluster API infrastructure
provider for bare-metal hosts, so most changes touch either a reconcile loop, the
controller↔inspector contract, or the operator-facing docs. Each has slightly
different expectations, described below.

This guide covers both repositories, [`beskar7`](https://github.com/beskar7/beskar7) and
[`beskar7-inspector`](https://github.com/beskar7/beskar7-inspector). The inspector's
[CONTRIBUTING.md](https://github.com/beskar7/beskar7-inspector/blob/main/CONTRIBUTING.md)
adds its build and test commands. How the project makes decisions is in
[GOVERNANCE.md](GOVERNANCE.md).

## Scope

Beskar7 keeps a small footprint, and some changes that look useful fall outside it:

- **Redfish only, vendor-agnostic.** No Ironic, no IPMI, no vendor-specific code paths.
- **The controller never touches a host's disk.** The inspector does inspection, disk
  writes and cleaning.
- **A BMC credentials Secret is sent only to the addresses it lists** in its
  `beskar7.infrastructure.cluster.x-k8s.io/bmc-addresses` annotation
  ([docs/security/configuration.md](docs/security/configuration.md)).

If a pattern from another provider clashes with these, raise the clash in an issue
rather than working around it.

## Where to ask and report

| You want to | Do this |
|---|---|
| Ask how to use Beskar7 | Read the [docs](docs/) and [troubleshooting](docs/troubleshooting.md) first, then open an issue in [`beskar7/beskar7`](https://github.com/beskar7/beskar7/issues) or bring it to the [community meeting](README.md#community-meeting). |
| Report a bug | Open an issue in `beskar7/beskar7` (see [Reporting a bug](#reporting-a-bug)). |
| Propose a feature | Open an issue that describes the problem first and the solution second. |
| Discuss an architectural change | Open a proposal issue before writing code (see [GOVERNANCE.md](GOVERNANCE.md#how-decisions-are-made)). |
| Report a vulnerability | Report it privately, as [SECURITY.md](SECURITY.md) describes. Never in a public issue. |
| Raise a conduct concern | Follow the [Code of Conduct](CODE_OF_CONDUCT.md#enforcement). |

### Reporting a bug

A useful bug report says:

- the controller version, the inspector version and, if relevant, the contract version
  (`test/contract/VERSION`);
- the BMC vendor and model, if the bug involves Redfish;
- what you did, what you expected, and what happened instead;
- the relevant controller log lines and the `status` of the `PhysicalHost` and
  `Beskar7Machine` involved.

Remove credentials, tokens, boot nonces, join secrets and any addresses you do not want
to publish before you post logs or YAML.

## Before you start

- **Open an issue first for anything non-trivial.** A bug fix or doc correction can
  go straight to a PR; an API change, a new CRD field, or anything touching the
  wire contract should be discussed first. Some of these carry constraints that
  are not obvious from the code (see *Things that look simple but are not*).
- **Open all issues in [beskar7/beskar7](https://github.com/beskar7/beskar7/issues).**
  This includes issues about the inspector
  ([`beskar7-inspector`](https://github.com/beskar7/beskar7-inspector)), so that
  everything is tracked in one place. PRs still go to the repo that holds the code.
- **Security issues do not belong in public issues.** See [SECURITY.md](SECURITY.md).

## Development setup

```bash
git clone https://github.com/beskar7/beskar7.git
cd beskar7
make build
make test        # unit + envtest; fetches the envtest binaries unless KUBEBUILDER_ASSETS is set
```

`docs/development-setup.md` covers the prerequisites, envtest assets and running the
manager locally. `docs/ci-cd-and-testing.md` describes the test tiers.

## Before you open a PR

```bash
make manifests-and-sync   # ONLY if you touched api/ or a +kubebuilder: marker
make test
golangci-lint run --timeout=5m
```

If you changed anything under `api/v1beta2/` or any `+kubebuilder:` marker you
**must** run `make manifests-and-sync` and commit everything it changes: the regenerated
`config/crd/bases/*.yaml`, `config/rbac/role.yaml`, `config/webhook/manifests.yaml`,
`api/v1beta2/zz_generated.deepcopy.go` and the chart-bundled CRDs in
`charts/beskar7/crds/`. CI fails if they drift.

## Sign off your commits (DCO)

Every commit in a pull request must carry a `Signed-off-by` line. With it you certify
the [Developer Certificate of Origin](https://developercertificate.org/) (DCO) version
1.1: in short, that you wrote the change or otherwise have the right to submit it
under the project's license, and that you understand the contribution and your
sign-off are recorded in public. Read the full text before your first contribution.

Add the line with `--signoff` (or `-s`):

```bash
git commit --signoff -m "docs: fix the cleaning example"
```

Git builds the line from your `user.name` and `user.email`:

```text
Signed-off-by: Jane Doe <jane@example.com>
```

The sign-off must name the commit's author, with an email address that reaches
them. Use your own name and an address you can be contacted at; do not sign off for
someone else. If a commit has more than one author, each of them adds their own
`Signed-off-by` line.

To add a missing sign-off to your own pull request before it merges:

```bash
git commit --amend --signoff --no-edit        # the last commit
git rebase --signoff origin/main              # every commit on your branch
git push --force-with-lease                   # update the pull request
```

Commits you make in the GitHub web interface get the sign-off added for you.

A sign-off is not a cryptographic signature. `git commit -S` signs a commit with a
GPG, SSH or S/MIME key and proves which key made it; `--signoff` records your
certification under the DCO. The project asks for the sign-off. A signature is
welcome but not required.

The sign-off requirement applies to contributions made from the date it was added
to this guide. It does not change the status of earlier commits.

## AI-assisted contributions

You may use AI tools to help with a contribution. The usual rules still apply, and
you remain responsible for what you submit:

- Read, understand and test every line before you open the pull request, and be
  ready to explain it in review.
- Make sure you have the right to contribute the result under the project's license,
  as the DCO asks.
- Generated code, tests and documentation meet the same quality, testing, licensing
  and security standards as anything else.
- Do not paste credentials, private infrastructure details or other confidential
  information into a tool that keeps or shares it.
- The `Signed-off-by` line is your own certification. A tool cannot sign off.

If a substantial part of a change was generated, say so in the pull request
description, so reviewers know where to look closely.

## PR expectations

- **One concern per PR.** Do not bundle a fix with a refactor and a doc update;
  reviewers cannot bisect that later.
- **Tests ship with the change.** New controller logic needs an envtest in
  `controllers/*_test.go`. Adding a new pending (`PIt`) spec is not accepted:
  make it a real `It` or leave it out.
- **A regression test must fail without your fix.** Verify that explicitly. A test
  that passes both with and without the change proves nothing, and it is easier to
  write one of those than it looks.
- **Explain *why* in the commit message.** What changed is visible in the diff;
  the reasoning is not, and it is what a reader needs in six months.
- **Do not document behavior that does not exist yet.** If validation is partial,
  say which part. This project has had to remove overclaims before, and they cost
  more trust than an honest gap.

## Review

A pull request merges once CI passes and a maintainer other than its author has
approved it ([GOVERNANCE.md](GOVERNANCE.md#how-decisions-are-made)). Reviewers check
that the change does what it says, follows the expectations above, keeps the docs
accurate and stays within the [scope](#scope).

When you get review comments:

- Answer every comment, either with a change or with your reasoning. Resolve a
  thread once it is settled.
- Push follow-up commits rather than rewriting the branch while the review is going
  on, so reviewers can see what changed. Squash them before the merge if a reviewer
  asks you to.
- If you disagree, say so and explain why. If the discussion stalls, ask another
  maintainer to weigh in.

Maintainers who squash-merge keep the `Signed-off-by` lines of the squashed commits
in the final commit message.

## Things that look simple but are not

**The controller↔inspector contract.** `docs/inspector-contract.md` is a versioned
wire contract shared with a separate repository
([`beskar7-inspector`](https://github.com/beskar7/beskar7-inspector)). The
golden fixtures in `test/contract/` are the machine-checked half, and the inspector
vendors byte-identical copies pinned to an immutable `contract/<version>` tag.
Changing the cmdline, an endpoint, or the report schema means a coordinated change
in both repos plus a `contract/<version>` tag push. Read `test/contract/README.md`
first.

**Decision identifiers.** Code comments, tests and docs cite technical decisions as
`D-NNN`, for example `D-029`. [docs/decisions/](docs/decisions/README.md) says what
each one refers to and where it is explained. Keep a cited constraint unless the
change is agreed in a proposal issue first.

**Third-party licences.** Every image ships the licence and notice files of what is
linked into its binary under `/licenses`: `LICENSE` for Beskar7 itself and
`third_party/` with `modules.txt`, the Go standard library's licence and one
directory per Go module. The Dockerfiles collect them at build time with
`hack/third-party-licenses.sh`, so nothing needs regenerating by hand, and the
image build fails if a linked module has no licence or notice file at its root.
If that happens, check the module's licence before adding it. `make
third-party-licenses` writes the same bundles to `bin/third-party-licenses/` for
review.

**RBAC.** `config/rbac/role.yaml` is generated from `+kubebuilder:rbac:` markers,
but the Helm chart and the `config/rbac/namespace-scoped/` overlay are
hand-maintained copies. `test/rbac` fails CI if they diverge, so update all three.

**Webhooks.** `config/webhook/manifests.yaml` is generated from the
`+kubebuilder:webhook` markers in `api/*/webhooks/`; the Helm chart's
`webhook-configuration.yaml` is a hand-maintained copy. A webhook declared with
no handler behind it is `failurePolicy: Fail` and blocks every create/update of
that kind with a 404, so `test/contract` fails CI if either file declares a path
with no marker, or leaves a marker undeclared.

**Failure semantics.** `FailureReason`/`FailureMessage` are lifted by CAPI onto the
owning `Machine` and treated as **unrecoverable**. Setting one means "an operator
must intervene", and CAPI may remediate the machine. Do not set them for anything
recoverable.

**Anything destructive.** Provisioning overwrites a whole disk. Retry loops,
remediation, and cleanup paths get scrutiny in review; see
`docs/inspector-contract.md` §12 for why beskar7 owns no retry loop.

## Documentation changes

Docs are verified against the code, not against other docs. If you document a
field, check `api/v1beta2/*_types.go`; if you document behavior, check the
controller. Several docs have drifted from the implementation in the past, so a
plausible-looking existing sentence is not evidence.

A documentation change is a normal pull request against the repository that holds
the page: `docs/` here for the controller, the README in `beskar7-inspector` for the
inspector. A doc-only change needs no issue first.

## Commit and PR hygiene

- Reference the issue you are addressing.
- Note anything you did **not** do and why. An honest gap is easier to review
  than a silent one.
- CI must be green. If a check is unrelated and flaky, say so in the PR rather
  than re-running until it passes.

## Code of conduct

Everyone taking part in this project is expected to follow the
[Code of Conduct](CODE_OF_CONDUCT.md). In short: be decent to other contributors,
assume good faith, keep review comments about the code, and expect the same in return.
