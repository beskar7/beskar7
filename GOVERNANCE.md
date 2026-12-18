# Governance

This document describes how the Beskar7 project is run: the roles people take, how decisions are made, and how
maintainers join and leave. It is meant to stay short and to work with however many maintainers the project has.

Some of it records practice that [MAINTAINERS.md](MAINTAINERS.md), [CONTRIBUTING.md](CONTRIBUTING.md) and
[SECURITY.md](SECURITY.md) already describe. The rest is new. [Where these rules come from](#where-these-rules-come-from)
says which is which. The new rules take effect when this document is merged with the approval of a majority of the
maintainers.

## Scope

Beskar7 is a Cluster API infrastructure provider for bare-metal hosts, driven over Redfish. Its design limits are
listed in [CONTRIBUTING.md](CONTRIBUTING.md#scope). This document covers two repositories:

- [`beskar7/beskar7`](https://github.com/beskar7/beskar7): the controller, its API, the inspector contract and the
  documents that apply to the whole project, including this one.
- [`beskar7/beskar7-inspector`](https://github.com/beskar7/beskar7-inspector): the ramdisk the controller boots on a
  host to inspect and provision it.

## Roles

### Contributors

Anyone who opens an issue, writes code or documentation, reviews a pull request or tests Beskar7 on hardware is a
contributor. Contributors:

- follow the [Code of Conduct](CODE_OF_CONDUCT.md);
- follow [CONTRIBUTING.md](CONTRIBUTING.md), including the DCO sign-off on every commit;
- understand every change they submit and can explain it in review, whatever tools helped them write it;
- report vulnerabilities privately, as [SECURITY.md](SECURITY.md) describes.

### Reviewers

Anyone can review a pull request, and reviews from contributors are welcome. A reviewer:

- checks that the change does what it says, is tested, keeps the documentation accurate and stays within the
  project's scope;
- approves only what they have read and understood;
- keeps comments about the change, and says which comments must be resolved before merge and which are suggestions.

Contributors who review regularly and well can be listed as reviewers in [MAINTAINERS.md](MAINTAINERS.md). A
maintainer proposes this with a pull request to that file, decided as an ordinary change. Listed reviewers are asked
to review in the areas they know, and they are the first people the maintainers consider when looking for a new
maintainer. A pull request still needs a maintainer's approval to merge.

### Maintainers

Maintainers are listed in [MAINTAINERS.md](MAINTAINERS.md), and each one maintains both repositories. Maintainers:

- review and merge pull requests, and triage issues;
- cut releases;
- handle security reports ([SECURITY.md](SECURITY.md)) and conduct reports ([CODE_OF_CONDUCT.md](CODE_OF_CONDUCT.md));
- keep the documentation accurate to the code;
- make the decisions described below, and keep the project's accounts and permissions in order.

Maintainers act as individuals. They do not represent their employers in project decisions.

## How decisions are made

Decisions are made in public, in issues and pull requests, and by consensus wherever possible.

**Ordinary changes.** A pull request merges once CI passes and a maintainer other than its author has approved it.
The approval covers the change the approver saw: if the pull request changes in substance afterwards, it needs a
fresh approval. Any maintainer can ask for more time or another reviewer before a merge.

**Significant changes** start with a proposal: an issue in [`beskar7/beskar7`](https://github.com/beskar7/beskar7/issues)
that states the problem, the proposed change and the alternatives considered. A change is significant when it:

- changes the API, a CRD or the inspector contract;
- changes the project's scope or design limits;
- adds a repository or a new component the project ships;
- removes something operators rely on.

A proposal stays open for at least one week, so that maintainers and contributors in other time zones can comment.
It is accepted when the maintainers agree in the issue and no maintainer objects. A proposal that sets a lasting
technical constraint is then recorded in [docs/decisions/](docs/decisions/README.md).

**When there is no consensus.** The people involved first look for a solution everyone can accept, in the issue or at
the [community meeting](README.md#community-meeting). If that fails, any maintainer can call a vote in the issue. Each
maintainer has one vote. The vote stays open for one week, or until every maintainer has voted, and passes with the
votes of a majority of all maintainers, not only of those who voted. A tie keeps things as they are.

**With a single maintainer,** that maintainer decides alone and asks contributors to review where possible.

## Emergency decisions

Some problems cannot wait for review: a vulnerability that is being exploited, a leaked credential, a compromised
workflow, or a release that breaks hosts. In those cases any maintainer may act alone, with the smallest change that
contains the problem, for example merging a fix without review, revoking a token, disabling a workflow, or marking a
release as one not to use.

The maintainer tells the other maintainers at once, and within one week opens an issue or pull request that explains
what was done and why, so the action can be reviewed afterwards. Details of a vulnerability stay private until they
are disclosed under [SECURITY.md](SECURITY.md).

## Maintainers joining and leaving

### Becoming a maintainer

Maintainers are drawn from people who contribute over time, through code, reviews, documentation or testing on real
hardware. When considering someone, the maintainers look for:

- contributions sustained over several months;
- reviews that show judgment about the parts that carry risk: disk writes, credentials and the inspector contract;
- constructive work with other people, in line with the Code of Conduct;
- willingness to take on the whole role, including security reports and releases.

You can ask to become a maintainer by opening an issue or asking an existing maintainer. Once the candidate agrees, a
maintainer opens a pull request that adds them to [MAINTAINERS.md](MAINTAINERS.md) and
[.github/CODEOWNERS](.github/CODEOWNERS). It stays open for one week and is accepted with the approval of a majority
of the maintainers and no unresolved objection. Otherwise the vote described above decides.

### Stepping down

A maintainer can step down at any time with a pull request that moves their entry to the emeritus list. Before they
go, or as soon as they can, they hand over the work and the access they hold.

### Inactivity

If a maintainer has taken no part in the project (reviews, commits, issues or meetings) for six months, another
maintainer asks them whether they want to continue. If they do not answer within a month, or would rather step back,
a pull request moves them to the emeritus list.

### Removal

A maintainer can be removed for a serious or repeated breach of the Code of Conduct, or for misusing the access the
role gives. The other maintainers first discuss it in private and hear the maintainer concerned, who does not vote.
Removal needs the votes of a majority of the other maintainers.

### Emeritus maintainers

Former maintainers are listed as emeritus in [MAINTAINERS.md](MAINTAINERS.md), to recognize their work. When a
maintainer leaves the role, the elevated access they held to repositories and project accounts is removed. An emeritus
maintainer can return through the usual decision to add a maintainer.

## Conflicts of interest

- Maintainers say so when a decision affects them, their employer or a customer of theirs in a way the others might
  not see, and step back from it if another maintainer asks.
- Nobody approves their own pull request, or votes on their own appointment or removal.
- A maintainer who is the subject of a conduct report takes no part in handling it.

## Administrative continuity

- Administrative rights to the GitHub organization, and to any registry, domain or website account the project uses,
  are held by at least two maintainers, so the project does not depend on a single account.
- The maintainers keep a private record of the project's accounts and who holds them, and review it whenever a
  maintainer joins or leaves.
- Maintainers do not use administrative rights to bypass required reviews or checks, except in an emergency as
  described above.

## Changing this document

A change to this document is a pull request that stays open for at least two weeks and needs the approval of a
majority of the maintainers. Corrections that do not change a rule, such as typos and broken links, are ordinary
changes.

## Where these rules come from

| Rule | Source |
| ---- | ------ |
| Maintainers come from long-term contributors; the maintainers decide; a pull request to MAINTAINERS.md adds them | Existing, [MAINTAINERS.md](MAINTAINERS.md) |
| Maintainer duties: reviews and merges, releases, security reports, conduct reports | Existing, [MAINTAINERS.md](MAINTAINERS.md) |
| Emeritus list; maintainers keep their own affiliation current | Existing, [MAINTAINERS.md](MAINTAINERS.md) |
| Non-trivial changes are discussed in an issue first; all issues go to `beskar7/beskar7` | Existing, [CONTRIBUTING.md](CONTRIBUTING.md) |
| Vulnerabilities are reported privately | Existing, [SECURITY.md](SECURITY.md) |
| Everything else in this document | New |
