# Contributing

Run the offline checks before opening a pull request. They need no Bonez account. See [Run contributor tests](README.md#run-contributor-tests) for the tool versions:

```sh
go mod download
go -C tools mod download
go vet ./...
terraform fmt -check -recursive
GOPROXY=off python3 testkit/check.py
GOPROXY=off python3 testkit/docs.py --check
```

After changing a schema, template or example, run `python3 testkit/docs.py` and commit the updated `docs/`. Do not edit `docs/` by hand.

## This repository is public

Files, commit messages, branch names, issues, pull requests and their history are public. Leave out credentials, customer names, internal ticket links and private repository details. Use synthetic data in tests and examples.

## License of contributions

This project is licensed under the [Mozilla Public License 2.0](LICENSE). By contributing, you agree that your contribution is licensed under the same terms. You keep the copyright to your work.

Sign off each commit with `git commit -s` to certify the [Developer Certificate of Origin](https://developercertificate.org/): you wrote the change, or have the right to submit it under this license.

Start new source files with:

```text
Copyright (c) 2026 Bonez and contributors
SPDX-License-Identifier: MPL-2.0
```

Report security problems as described in [SECURITY.md](SECURITY.md), not in an issue.
