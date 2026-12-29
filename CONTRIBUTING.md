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

## Release

For maintainers. A `v*` tag publishes a signed GitHub release through [release.yml](.github/workflows/release.yml), and the Terraform Registry reads it from there. A release needs two people: one tags and another approves.

Before the first release, in this order:

1. Set up the `release` environment:
   - at least one required reviewer who is not the person tagging, with **Prevent self-review** on;
   - **Allow administrators to bypass configured protection rules** off;
   - **Deployment branches and tags** limited to a `v*` tag rule, with no branch rule.
2. Restrict who can create `v*` tags, with a short bypass list.
3. Turn on **Enable release immutability** in the repository settings.
4. Only then add the secrets to the environment, never to the repository or organization. `GPG_PRIVATE_KEY` is the output of `gpg --armor --export-secret-keys <KEY_ID>`, and `PASSPHRASE` unlocks it. Use an RSA key: the registry rejects the ECC type that GnuPG creates by default.

The order matters. A tag push runs the workflow file from the tagged commit, so its check that the commit is on `main` stops mistakes, not a person with push access. If an early tag created the environment automatically, it has no protection: check its settings before you add the secrets.

To release:

1. Choose a commit on `main` with green CI. The first version is `v0.1.0-rc.1`.
2. Tag it and push that single tag to the `bonez-io` repository. GitHub sends no event when more than three tags are pushed at once. No branch may have the same name as the tag. A tag cannot be moved or deleted.

   ```sh
   git tag v0.1.0-rc.1 <commit>
   git push https://github.com/bonez-io/terraform-provider-bonez.git refs/tags/v0.1.0-rc.1
   ```

3. Before approving the `publish` job, the reviewer checks in their own clone that the commit is on `main`. Green jobs do not prove it, because they run the tagged commit's own workflow. This is the deciding check; `<remote>` is the `bonez-io` repository:

   ```sh
   git fetch <remote> main tag v0.1.0-rc.1 &&
     git merge-base --is-ancestor 'refs/tags/v0.1.0-rc.1^{commit}' refs/remotes/<remote>/main && echo 'on main'
   ```

   Approve only if it prints `on main`.
4. Check that the release has eight files: five zips, the manifest, `SHA256SUMS` and `SHA256SUMS.sig`. Once the provider is published in the registry, check that the registry lists the version.

After the first signed release, add the output of `gpg --armor --export <KEY_ID>` under **Signing Keys** in the Terraform Registry for the `bonez-io` namespace, then choose **Publish** > **Provider**.

If something goes wrong:

- **Failed before publishing.** For a temporary fault or a wrong secret, use "Re-run failed jobs". If the code or workflow must change, merge the fix and use a new version. Delete any leftover draft release.
- **Failed while publishing.** Check the Releases page and the registry. Delete any leftover draft release before you re-run. If the registry already has the version, release a new one.
- **Published but wrong.** Never edit, replace or delete it. Release a new version.
- **Not in the registry.** Delete the `registry.terraform.io` webhook in the repository settings, then use **Resync** in the provider's settings in the registry.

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
