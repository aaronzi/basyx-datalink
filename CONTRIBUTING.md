<!--
SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors

SPDX-License-Identifier: MIT
-->

# Contributing to BaSyx DataLink

Thanks for your interest in this project. BaSyx DataLink is part of
[Eclipse BaSyx](https://projects.eclipse.org/projects/dt.basyx).

## Eclipse Contributor Agreement

Before your contribution can be accepted, you need to sign the
[Eclipse Contributor Agreement (ECA)](https://www.eclipse.org/legal/eca/).
Sign it with the same email address that you use as the author of your
commits. The `eclipsefdn/eca` check on each pull request verifies this.

## Design

Read the [design document](docs/design.md) before you change DataLink. It
explains how a mapping configuration becomes running code, where the
boundaries of trust are, and which choices the code relies on. Changes to
these choices start as a change of the design document.

## Running the Checks Locally

Run the same checks as CI:

```bash
gofmt -l .
go vet ./...
go test -race ./...
golangci-lint run
govulncheck ./...
```

`gofmt` should print nothing. The CI workflow pins the versions of
golangci-lint and govulncheck.

## Licensing

The code is licensed under the [MIT License](LICENSE), see
[NOTICE.md](NOTICE.md).

The repository follows the [REUSE](https://reuse.software/) specification.
Every new file needs either an SPDX header or an entry in
[REUSE.toml](REUSE.toml). Check it with:

```bash
pip install reuse
reuse lint
```

## Dependencies

Do not add a dependency without discussing it in an issue first. Every
third-party dependency has to be cleared through the Eclipse Foundation's
intellectual property process and listed in [NOTICE.md](NOTICE.md). The
planned ones are in the [design document](docs/design.md#dependencies).

## Pull Requests

1. Open an issue for larger changes so the approach can be discussed first.
2. Create a feature branch (in your fork, or in this repository if you are a
   committer).
3. Write commit messages with a short subject in the imperative mood ("Add
   …", "Fix …") and use the body to explain why the change is needed.
4. Open a pull request against `main` and link the related issue.
5. Make sure the CI, REUSE and ECA checks pass.

## Reporting Security Issues

Do not report vulnerabilities in public issues. Follow [SECURITY.md](SECURITY.md)
instead.

## Questions

Open an [issue](https://github.com/eclipse-basyx/basyx-datalink/issues) if you
have a question or want to discuss a change.
