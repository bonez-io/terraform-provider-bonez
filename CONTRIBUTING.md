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

For maintainers. Start [release.yml](.github/workflows/release.yml) by hand to publish a signed GitHub release of `main`. The Terraform Registry reads it from there.

Before the first release, in this order:

1. Set up the `release` environment:
   - at least one maintainer as a required reviewer;
   - **Allow administrators to bypass configured protection rules** off;
   - **Deployment branches and tags** limited to the `main` branch, with no tag rule.
2. Turn on **Enable release immutability** in the repository settings.
3. Only then add the secrets to the environment, never to the repository or organization. `GPG_PRIVATE_KEY` is the output of `gpg --armor --export-secret-keys <KEY_ID>`, and `PASSPHRASE` unlocks it. Use an RSA key: the registry rejects the ECC type that GnuPG creates by default.

The branch limit protects the key. A run uses the workflow file of the branch it starts from, so only a workflow merged to `main` can reach the secrets.

To release:

1. Check that CI is green on `main`. The first version is `v0.1.0-rc.1`.
2. Open **Actions** > **Release** > **Run workflow**, keep the `main` branch and enter the version. Or run:

   ```sh
   gh workflow run release.yml --repo bonez-io/terraform-provider-bonez --ref main -f tag=v0.1.0-rc.1
   ```

   Do not create the tag yourself: the release creates it on the commit that was checked, and the workflow refuses a tag that exists. A tag cannot be moved or deleted.
3. When the checks pass, a reviewer checks the version and the commit, then approves the `publish` job.
4. Check that the release has eight files: five zips, the manifest, `SHA256SUMS` and `SHA256SUMS.sig`. Once the provider is published in the registry, check that the registry lists the version.

After the first signed release, add the output of `gpg --armor --export <KEY_ID>` under **Signing Keys** in the Terraform Registry for the `bonez-io` namespace, then choose **Publish** > **Provider**.

If something goes wrong:

- **Failed before publishing.** For a temporary fault or a wrong secret, use "Re-run failed jobs". If the code or workflow must change, merge the fix and start a new run. The version is still free, because the tag is created last.
- **Failed while publishing.** Check the Releases page and the registry. Delete any leftover draft release before you re-run. If the tag exists or the registry already has the version, release a new one.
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
