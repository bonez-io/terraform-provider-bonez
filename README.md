# Bonez Terraform provider (alpha)

Read a workspace baseline in one plan, or manage saved skills and rigs. This branch builds a [Terraform Plugin Framework](https://developer.hashicorp.com/terraform/plugin/framework) provider from source. It includes a real HTTP client and a disposable Python API fixture. Contributors can build and test in this repository alone.

## Start a contribution

Create a branch with `git switch -c my-provider-change`. Run the tests below, change the relevant resource or data source, and include a test for the observed plan or state in your pull request. For mutations check import, a second empty plan, external edits, stale plans and cleanup. Use only synthetic data in the PR.

## Connect to a pilot workspace

For an authorized live check, use a dedicated sandbox. Follow [Connect to your workspace](https://github.com/bonez-io/bonez-api#connect-to-your-workspace) from the API checkout with `issue terraform` instead of `issue read`. Confirm the ID before planning, then run `export BONEZ_ORGANIZATION_ID="${BONEZ_EXPECTED_ORG:?set the confirmed organization ID}"` (or set `organization_id` in the provider block) so the provider rejects a token for any other organization. Return here in the same shell and run `export BONEZ_BASE_URL="$BONEZ_URL"`: the API checkout uses `BONEZ_URL`, which this provider does not read. Then build the mirror using Terminal 2 below, **skipping the fixture environment export and seeded imports**. Start with a new state directory and an unused skill name. Plan, review, apply and verify an empty second plan. Destroy only the temporary resource you created. Revoke the key by ID. Never reuse local test state with a live workspace.

To run the skill checks in one go, set `BONEZ_BASE_URL`, `BONEZ_ORGANIZATION_ID` and `BONEZ_TOKEN` (or the client pair), then run `python3 testkit/live_skill.py --repo-skill NAME`, where `NAME` is a repository-managed skill in the sandbox. It asks for confirmation, writes only to temporary `tf-live-check-*` skills that it creates and deletes, and prints a Markdown report. It needs Linux or macOS, Git, Go and Terraform. `check.py` also runs it, offline against the fixture only and never against a live organization.

## Run contributor tests

Use Go 1.26+, Python 3.10+ and Terraform CLI (tested with 1.13.4). From the repository root:

```sh
go mod download                         # once, public Go modules only
GOPROXY=off python3 testkit/check.py
terraform fmt -check -recursive
go vet ./...
```

`check.py` overrides both Bonez environment variables with fixture settings, clears `BONEZ_WORKSPACE_ID` and `BONEZ_ORGANIZATION_ID`, and removes `BONEZ_CLIENT_ID` and `BONEZ_CLIENT_SECRET` from the inherited environment. Its client credential checks use their own synthetic service accounts. It runs the Go client tests, builds the plugin, and installs it through a temporary filesystem mirror. Terraform runs each example with separate local state. The fixture, mirror, plans and state disappear on exit. To run just the client tests: `python3 testkit/check.py go test -count=1 ./internal/client`.

## Try a local import from scratch

Use the tools above and a clean checkout. Start in the repository root in **both terminals**. This uses the provider's own fixture, synthetic credentials and local state. No registry account or other Bonez repository is needed.

**Terminal 1** — start an in-memory workspace with a writable skill and rig matching the checked-in examples. Keep it running for the whole exercise:

```sh
python3 testkit/server.py 8787 --seed
```

**Terminal 2** — in a fresh POSIX shell, build an unpacked provider mirror and copy the modules into a private temporary directory:

```sh
go mod download
work=$(mktemp -d)
platform="$(go env GOOS)_$(go env GOARCH)"
plugin="$work/mirror/registry.terraform.io/bonez-io/bonez/0.0.3/$platform"
mkdir -p "$plugin" "$work/skill" "$work/rig"
GOPROXY=off go build -o "$plugin/terraform-provider-bonez_v0.0.3" .
cp examples/skill/main.tf examples/skill/review.md "$work/skill/"
cp examples/rig/main.tf "$work/rig/"
export BONEZ_BASE_URL=http://127.0.0.1:8787 BONEZ_TOKEN=fixture-admin CHECKPOINT_DISABLE=1
terraform -chdir="$work/skill" init -plugin-dir="$work/mirror"
terraform -chdir="$work/skill" import bonez_skill.review review-proposal
terraform -chdir="$work/skill" plan -detailed-exitcode
terraform -chdir="$work/rig" init -plugin-dir="$work/mirror"
terraform -chdir="$work/rig" import bonez_rig.review review-rig
terraform -chdir="$work/rig" plan -detailed-exitcode
```

Both plans should say **No changes** (exit 0). `-plugin-dir` selects the local build; keep the mirror alongside the modules. Try editing `"$work/skill/review.md"`, then run `terraform -chdir="$work/skill" plan` to see an in-place update. When finished, stop the fixture with Ctrl-C, close the test shell and discard the temporary directory. Each server restart creates new identities: repeat with fresh state. Omit `--seed` to try creating the example resources instead of importing them.

## Build and install a release candidate

This builds the provider archives and checksums without publishing credentials. The packages are unsigned and nothing is published. Besides the tools above you need Git, [GoReleaser](https://goreleaser.com/install/) 2.20.7 and a clean checkout (commit or stash your changes):

```sh
go mod download
python3 testkit/package.py v0.1.0
```

The `v`-prefixed tag is the only version input; no Git tag is needed. The script writes to `dist/`:

- `terraform-provider-bonez_0.1.0_<os>_<arch>.zip` for `darwin_amd64`, `darwin_arm64`, `linux_amd64`, `linux_arm64` and `windows_amd64`, each with the binary, `LICENSE` and `README.md`;
- `terraform-provider-bonez_0.1.0_manifest.json`, a copy of [the registry manifest](terraform-registry-manifest.json);
- `terraform-provider-bonez_0.1.0_SHA256SUMS`, which covers the zips and the manifest.

It then builds again from a fresh clone and compares checksums, installs from a temporary filesystem mirror with no development override, imports the skill and rig examples against the offline fixture, checks that a second plan is empty and that a changed archive is refused. It never contacts a Bonez workspace.

To install the packages yourself, copy the zips into `<mirror>/registry.terraform.io/bonez-io/bonez/`, select that directory with a [`filesystem_mirror`](https://developer.hashicorp.com/terraform/cli/config/config-file#explicit-installation-method-configuration) or `terraform init -plugin-dir=<mirror>`, and set `version = "0.1.0"`. A `provider_installation` block that has only a `filesystem_mirror` stops every other provider from installing (so does `-plugin-dir` for that `init`), so write the block to a temporary file and select it with `TF_CLI_CONFIG_FILE` instead of editing your own CLI configuration. A pre-release such as `v0.1.0-rc.1` is only selected by an exact version constraint (`version = "0.1.0-rc.1"`).

## Configure the provider

The provider resolves the API origin in this order:

1. The `base_url` argument.
2. `BONEZ_BASE_URL`.
3. `https://gateway.bonez.io`.

An empty or whitespace-only `BONEZ_BASE_URL`, `token` or `BONEZ_TOKEN` counts as unset. An empty `base_url` argument is an error; omit it or set it to `null` to use the next source. `BONEZ_BASE_URL` is an API origin without a path. HTTPS is required outside loopback. Authentication needs one source: a bearer token (`token` or `BONEZ_TOKEN`), or a service account pair (`client_id` with `client_secret`, or `BONEZ_CLIENT_ID` with `BONEZ_CLIENT_SECRET`).

`url` was renamed to `base_url`, and `BONEZ_URL` to `BONEZ_BASE_URL`. The old names are not read. If only `BONEZ_URL` is set, the provider returns an error instead of using the default gateway.

Provider arguments `base_url`, `token`, `client_id` and `client_secret` override the environment. Prefer the environment or ephemeral variables for `token` and `client_secret`, because explicit literals can appear in saved plans. Skill text and rig specifications are stored in Terraform state, so use synthetic content for development.

Plans and imports pin the organization ID returned by `/workspace`. Refresh and apply verify that binding, including saved create, update and destroy plans. Skill and managed rig requests send `X-Bonez-Expected-Org` with the verified ID. A token for another organization fails the operation; restore credentials for the original organization and re-plan.

A saved create plan applied with another organization's credentials writes nothing, but Terraform reports "Provider produced inconsistent final plan" for `.organization_id` instead of a Bonez error, because it does not show the provider the saved value of a create. Checks that run first can report their own error instead: a repository-managed skill with the same name in the other organization ([details](#manage-and-import-a-skill)), or a rig that is read-only or fails validation there.

Restore the original credentials and make a fresh plan. To get a clear error in this case, set `organization_id` in the provider block before you plan, or set `BONEZ_ORGANIZATION_ID` in the environment that runs apply (see below). Apply then stops with "Bonez organization mismatch" before any skill or rig request.

To check the organization in configuration, set the optional `organization_id` argument or `BONEZ_ORGANIZATION_ID`. The argument wins over the environment, and an empty or whitespace-only value counts as unset:

```hcl
provider "bonez" {
  organization_id = "org_example"
}
```

The credentials still choose the organization; this setting only checks it. If they select a different organization, configuration fails with "Bonez organization mismatch" before any resource request. When unset, the provider accepts whichever organization the credentials select.

`BONEZ_ORGANIZATION_ID` applies to every `bonez` provider block that does not set its own `organization_id`. With aliases for several organizations, set the argument in each block. If `BONEZ_WORKSPACE_ID` is set and no `organization_id` argument is set, configuration fails unless `BONEZ_ORGANIZATION_ID` has the same value, and no request is sent.

### Credential precedence

The provider block beats the environment. Within one level, a token beats a client pair. A null argument is omitted. A blank environment variable or blank `token` counts as unset. A `client_id` or `client_secret` argument that is set but blank is an error, and it never falls through to the environment:

- `token` or `BONEZ_TOKEN` sets a static bearer token. `BONEZ_CLIENT_ID` and `BONEZ_CLIENT_SECRET` are ignored.
- `client_id` or `client_secret` in the block selects client credentials. A missing half comes from its own environment variable. A stale `BONEZ_TOKEN` is never used as a fallback.
- With neither in the block, `BONEZ_TOKEN` selects a static token. Otherwise `BONEZ_CLIENT_ID` and `BONEZ_CLIENT_SECRET` select client credentials, and a missing half is an error.
- Setting `token` together with `client_id` or `client_secret` in the block is an error. Setting no credentials at all is an error that names both options.

A static token behaves as before. Client credentials exchange the pair at `POST /api/v1alpha1/oauth/token` (HTTP Basic, form body `grant_type=client_credentials`) for a bearer token that lasts about an hour. Configure always verifies the organization when client credentials are used. Each new token is verified before it is published, against `organization_id` when set and against the first token's organization. The provider renews a token at `expires_in` minus the smaller of 5 minutes or 10%, measured from before the exchange was sent. Concurrent requests share one renewal.

If a renewal fails before the token expires, the provider keeps using the unexpired token and tries again after at most 30 seconds (less for short lifetimes). It does not do this when the organization changed, when a pinned `organization_id` does not match, when the token route refuses the grant with 400 or 401, or when a request was rejected with 401. A workspace request that fails during renewal (other than an organization mismatch or change), or a caller that gave up while waiting, is reported as "not accepted": the request was not sent or was rejected, so nothing was changed. Other failures keep their usual reporting.

If a workspace request gets a 401 with client credentials, the provider renews once and sends the identical request again, including its body and precondition headers. A second 401 is an error, and the token route is never retried. Timeouts, transport errors, 403, 409, 412, 429 and 5xx responses are not retried.

### Client credentials

Put the pair in `terraform.tfvars` and declare the variables as ephemeral, so Terraform keeps them out of state and plans. Mark the secret sensitive too. Set `base_url` to the origin that issued the pair, so the secret is only ever sent there:

```hcl
terraform {
  required_version = ">= 1.10" # ephemeral variables need Terraform 1.10 or later
  required_providers {
    bonez = { source = "bonez-io/bonez" }
  }
}

variable "bonez_client_id" {
  type      = string
  ephemeral = true
}

variable "bonez_client_secret" {
  type      = string
  ephemeral = true
  sensitive = true
}

provider "bonez" {
  base_url      = "https://workspace.example"
  client_id     = var.bonez_client_id
  client_secret = var.bonez_client_secret

  organization_id = "org_example"
}
```

Storage:

- Keep `terraform.tfvars` in the module directory, Git-ignored. This repository ignores `*.tfvars` and `*.tfvars.json`; confirm with `git check-ignore -v terraform.tfvars`. Make it readable only by you: `chmod 600 terraform.tfvars`.
- If the file lives elsewhere, pass it with `-var-file` at both plan and apply. A saved plan needs the same file at apply time, because ephemeral values are not stored in it. Avoid `-var`, which can expose values in shell history and process lists.
- Never remove `ephemeral` to make an older Terraform work. That would write the secret to state and plans.
- Remote runs (HCP Terraform or another remote backend) upload the working directory, including any `terraform.tfvars`. The example's variables have no defaults, so for remote runs remove the `client_id` and `client_secret` arguments from the provider block and remove both variables. Set `BONEZ_CLIENT_ID` and `BONEZ_CLIENT_SECRET` as sensitive environment variables in the remote workspace instead, and keep the file out of the uploaded directory.
- The client secret does not expire, so treat it like a password: store it in a password manager, rotate it on a schedule, and revoke it when it is no longer needed.
- The `workspace.read` grant is enough for data sources only. Writes need `workspace.terraform`.

### Create and rotate the pair

An administrator creates the pair with `auth.py client` from a [bonez-api](https://github.com/bonez-io/bonez-api#create-a-terraform-service-account) checkout, after `auth.py login`. Set `BONEZ_API_DIR` to that checkout. The commands need Linux or macOS. They write `bonez_client_id` and `bonez_client_secret` to a new file with mode 0600 and never show the secret:

```sh
python3 "$BONEZ_API_DIR/auth.py" client create terraform-ci --scope terraform --out terraform.tfvars
```

Run it in the module directory, and only where Git ignores the file. Use `--scope read` for an account that only needs data sources. `create` never overwrites a file and refuses a name that an active account already uses.

Rotate in this order, and never skip a step:

1. Add a second secret while the first still works, written to a new file. An account holds at most two secrets, so revoke one you no longer need first if it already has two.

   ```sh
   python3 "$BONEZ_API_DIR/auth.py" client rotate svc_ACCOUNT_ID --name terraform-ci --scope terraform --out new.tfvars
   ```

2. Point the module at the new file: replace `terraform.tfvars` with it, or pass `-var-file` at both plan and apply. Run a plan that succeeds.
3. Revoke the old secret with the `client revoke` command that `rotate` printed. This also stops its live tokens, so no apply may be running on it.

`client list` shows the account and secret IDs. Deleting `terraform.tfvars` or any other file revokes nothing. The pair keeps working until it is revoked.

## Discover a workspace in one plan (A/C/D/J)

[examples/discovery/main.tf](examples/discovery/main.tf) combines seven data sources into one `baseline` output. Replace the example selectors with exact names visible to the token. Run `terraform plan` in an initialized copy of the module to inspect the output. The provider only issues GETs for discovery. A loop lookup never starts a run.

| Data source | Required selector | Computed fields |
| --- | --- | --- |
| `bonez_workspace` | None; selected by token (can be pinned with provider `organization_id`) | `id`, `slug` (the workspace name in this contract) |
| `bonez_agent` | `handle` | `display_name`, `version` |
| `bonez_loop` | `name` | `state`, `revision` (`null` when unpublished) |
| `bonez_rig` | `name` | `id`, `builtin`, `ready` |
| `bonez_environment` | `name` | `state`, `enabled`, `shared` |
| `bonez_runner` | `name` | `id`, `tag`, `status` (includes removed registrations) |
| `bonez_plugin` | `name` | `active`, `version_count` |

Each lookup requires one case-sensitive match. Agents and loops follow every `next_cursor` to check uniqueness; the other collections return a single list. No match, ambiguous names, repeated cursors, more than 1,000 pages, a match that omits a required field or sets it to `null` (a loop's `revision` may be `null`, but not omitted) and failed API requests produce plan errors. Incomplete objects that do not match are ignored. The [CLI checks](testkit/terraform.py) use `fixture-reader` to verify every output, including matches on later pages, then apply the output and require an empty second plan.

### List agents and loops

`bonez_agents` and `bonez_loops` list every agent and loop visible to the credentials, without selectors. [examples/inventory/main.tf](examples/inventory/main.tf) reads both into one `inventory` output:

```terraform
data "bonez_agents" "all" {}

data "bonez_loops" "all" {}
```

| Data source | List attribute | Fields of each item | Sorted by |
| --- | --- | --- | --- |
| `bonez_agents` | `agents` | `handle`, `display_name`, `version` | `handle` |
| `bonez_loops` | `loops` | `name`, `state`, `revision` (`null` when unpublished) | `name` |

Both also expose `organization_id`, the organization the credentials select. Set the provider `organization_id` to fail the plan if they select another one.

The sort is case-sensitive, so the order in which the API returns objects does not change the plan. An empty list means that there is no visible object. A denied or failed read, an invalid or duplicate item, a loop without `revision`, a repeated cursor and more than 1,000 pages are errors, never an empty or partial list. The page limit also applies to the `bonez_agent` and `bonez_loop` lookups.

The provider has no managed resource for agents or loops, so they cannot be imported. Skill listing waits for [bonez-io/bonez-api#8](https://github.com/bonez-io/bonez-api/issues/8).

## Manage and import a skill

[examples/skill/main.tf](examples/skill/main.tf) pairs the managed skill with its data source. The offline checks cover create → empty second plan → in-place update → clean import → empty plan, permissions, create and update with a read-only token, external edits, name checks, `removed` blocks, skills that turn editable again, stale saved updates and deletes, same-name replacement, recreation, staged migration and destroy.

The resource requires an immutable `name` matching `^[a-z0-9][a-z0-9_-]{0,63}$`, `description` (1–1,000 characters) and `body` (1–50,000). Trim both text fields; the example uses `trimspace(file(...))`. The data source takes only `name` and can read repository-managed skills such as `from-repo`. Both expose `organization_id`, `id`, `revision`, `etag` and `read_only`.

For state without an `organization_id` binding, set `organization_id` in the provider block to the organization that owns the skill, so import fails if the token selects another one. Confirm the skill identity, then run `terraform state rm` and import again.

To adopt a verified, writable skill in a configured module, import by **name**:

```sh
terraform import bonez_skill.review review-proposal
terraform plan
```

Before a plan creates a skill, the provider looks up its name. Terraform plans again during apply, so the lookup runs again then. The lookup does not reserve the name. The conditional create with `If-None-Match: *` is the guard that decides the write.

- No skill has the name: the create goes ahead.
- A repository-managed skill has the name: planning fails. Edit it in Git, or read it with the data source. The error names the organization the credentials select. The same error can appear when you apply a saved plan with another organization's credentials, because Terraform does not show the provider the saved organization at that point. Restore the original credentials, or set `organization_id` in the provider block to stop earlier.
- An editable skill has the name: planning warns with `Bonez skill already exists`. The warning names the organization. The create stays planned. Apply then fails with HTTP 412 and changes nothing, unless the old skill is deleted earlier in the same run, as with a tainted skill. `-replace` shows no warning, because Terraform Core drops warnings from the replacement plan call. To adopt the existing skill, verify it and check that nothing else manages it, then import it by name.
- The lookup fails for any other reason: planning warns with `Bonez skill name not checked`, and the create stays planned. The conditional create still fails with HTTP 412 if the name is taken. This is a warning because the same lookup runs again during apply, where an error could stop a replacement halfway.

Limits:

- An editable skill that appears after planning fails the apply with HTTP 412. A repository-managed one fails with the planning error.
- `terraform destroy` plans first. While state holds any object, a new block whose name is repository-managed also blocks destroy. Remove the block, or run `terraform destroy -refresh=false`, which uses saved ETags. An editable name or a failed lookup only warns, so destroy goes ahead.
- A name that is unknown at plan time is checked only during apply, after other resources may have changed.
- Two blocks with one name: the plan may warn, and the second create fails with HTTP 412. If another block already manages the name, remove the new block. Do not remove the block in state, because that plans a delete of the skill.
- Do not use `create_before_destroy` to replace a skill. The new create fails with HTTP 412 while the old skill exists, and the old object stays in state. If the skill also becomes repository-managed between plan and apply, the lookup error leaves the old object in state as a deposed object. While the skill stays repository-managed, every new plan fails with `Read-only Bonez skill` and `Bonez skill is managed in a repository`. If the skill becomes editable again, the next plan proposes a new create and a delete of the existing skill. Do not apply that plan.

Refresh reads the server definition. An external edit shows up as drift. Only HTTP 404 with `code: skill_not_found` confirms absence during refresh or delete. A gateway 404 preserves state and fails the operation. A missing resource is planned for creation; a missing lookup is an error. If a create response is lost or unusable (for example HTTP 503), the same apply reads the skill back before it fails, and the write is never resent. While the skill is confirmed absent, it reads again for a few seconds in case the write is still in progress. Recovery does not run when the request was never sent, or when an HTTP/2 retry could not connect and hid what happened to the first attempt. The skill is saved to state with a warning only when it was absent before the write, is writable, is at revision 1 and matches the plan exactly. If the read-back fails or does not match, the apply fails: check whether the skill exists, because a slow write can still appear later, then verify it and import it by name. A name conflict also needs an import. One remaining risk: an identical skill that someone else creates between the first read and the last read-back can be adopted. If a name now points to a different ID, note the old ID, verify the organization and replacement, then use `terraform state rm bonez_skill.review` and import by name. Check that the imported ID is the one you verified, and review the plan before applying. Repository-owned skills must be edited in Git.

If a skill you manage becomes repository-managed, plans for its resource fail with `Read-only Bonez skill`. To stop managing it and keep it in Bonez, replace the resource block with a `removed` block (Terraform 1.7 or later), then apply:

```hcl
removed {
  from = bonez_skill.review

  lifecycle {
    destroy = false
  }
}
```

Update any references to the resource too. The data source can still read the skill by name.

With `count` or `for_each`, a `removed` block drops every instance, because `from` cannot name just one. To drop one `for_each` instance, skip the `removed` block: remove its key from the configuration, then, before you plan or apply, run `terraform state rm 'bonez_skill.review["name"]'` with that key.

## Manage and import a rig

[examples/rig/main.tf](examples/rig/main.tf) uses the `0.1.0-alpha.6` rig routes in the checked-in snapshot. The resource uses an immutable `rig_id` (1–63 lowercase letters or digits separated by single hyphens) and `spec_json` (a `RigSpec` encoded with `jsonencode`). Supply a display `name` and `main.model` in `vendor/model` form. The fixture checks the pinned `RigSpec` constraints and accepts synthetic `fixture/...` routes for the main model, helpers and fallbacks. Changing the display name updates the rig in place. Use the data source for built-ins.

```sh
terraform import bonez_rig.review review-rig
terraform plan
```

The provider reads `/rigs/{rig_id}` and exposes `organization_id`, `etag`, `ready` and `blocked_models`. For proposed changes, plan submits the specification to `POST /rigs/{rig_id}/validate` when inputs are known. This checks routes without writing or calling a model. JSON formatting, key order and omitted slot defaults do not cause drift. Array order matters.

If a create response is lost or unusable (for example HTTP 503), the same apply reads the rig back before it fails, and the write is never resent. While the rig is confirmed absent, it reads again for a few seconds in case the write is still in progress. Recovery does not run when the request was never sent, or when an HTTP/2 retry could not connect and hid what happened to the first attempt. The rig is saved to state with a warning only when it was absent before the write, is neither built-in nor read-only, and its specification matches the plan exactly. If the read-back fails or does not match, the apply fails: check whether the rig exists, because a slow write can still appear later, then verify it and import it by ID. A rig ID conflict also needs an import. One remaining risk: an identical rig that someone else creates between the first read and the last read-back can be adopted.

**Any organization settings write can expire the ETag**, including a change to another rig. An update or delete conflict requires a fresh plan, even when multiple rigs changed in one apply. Remove references before destroying a rig. Terraform never retries a failed write with a new tag. The public schema does not enumerate error codes: the [fixture](testkit/rigs.py) uses `404 rig_not_found` for confirmed absence; other 404s fail closed. Verify that code and model routing against a disposable hosted workspace before release.

## Change a skill name or rig ID safely

For an existing resource, `name` (skill) or `rig_id` (rig) must be known and unchanged at plan time. A replacement could delete the original before discovering that the new key is taken. Even an available key can be claimed after planning. If a dependency makes the current key unknown, resolve that dependency first or supply the existing key explicitly.

1. **Keep the old resource.** Add a second resource at a new Terraform address, for example `bonez_skill.next` or `bonez_rig.next`, with the desired key. Review the plan: it should create only the new object. Apply, or import a verified existing destination at that new address instead. If creation conflicts, inspect the destination before proceeding.
2. Verify the new object and switch its consumers. Check references outside Terraform too. For rigs, confirm model readiness.
3. Only then remove the old block and run a **fresh** plan and apply to retire it. Rig creation changes the settings ETag, so the delete needs a new plan.

The guard compares keys at the same resource address. Removing the old block and adding another in one apply, changing a `for_each` key, or explicitly forcing replacement can still schedule destruction. For a skill, an address change without a `moved` block can fail during apply after the old skill was deleted. Always use a `moved` block to rename only a Terraform address, and keep the remote key unchanged.

## Upgrade from 0.0.2

Version 0.0.2 called the organization ID `workspace_id`. This release removes that name with no deprecation period. Follow these steps in order:

1. Back up the state of every configuration that uses 0.0.2. The state upgrade is one-way: 0.0.2 cannot read state after this provider upgrades it.
2. Install this release. The provider is built from source and is not in the Terraform Registry, so build the `0.0.3` mirror from the new checkout with the first six commands under Terminal 2 [above](#try-a-local-import-from-scratch). In each configuration, set the matching version constraint:

   ```hcl
   terraform {
     required_providers {
       bonez = {
         source  = "bonez-io/bonez"
         version = "0.0.3"
       }
     }
   }
   ```

   Then, in the same shell, run this from the configuration's directory. `-upgrade` lets Terraform replace the version recorded in `.terraform.lock.hcl`:

   ```sh
   terraform init -upgrade -plugin-dir="$work/mirror"
   ```

3. Rename the provider argument `workspace_id` to `organization_id`, and rename the environment variable `BONEZ_WORKSPACE_ID` to `BONEZ_ORGANIZATION_ID`. Terraform rejects `workspace_id` as unsupported. The bonez-api auth.py still reads `BONEZ_EXPECTED_ORG` and does not read `BONEZ_ORGANIZATION_ID`, so if you set only `BONEZ_WORKSPACE_ID` for both tools, set both names: `BONEZ_ORGANIZATION_ID` for this provider and `BONEZ_EXPECTED_ORG` for bonez-api.
4. Rename references such as `bonez_skill.review.workspace_id`, `data.bonez_skill.review.workspace_id` and `bonez_rig.review.workspace_id` to `organization_id`.
5. Discard saved plans, because the old provider made them.
6. Run a fresh plan. Saved skill and rig state upgrades automatically and keeps its binding. The provider never fills a missing binding from the current token. If a resource's binding is missing, set `organization_id` in the provider block to the organization that owns the resource, so import fails if the token selects another one. Confirm the skill or rig identity, then run `terraform state rm` for that resource and import it again.

## Extend the alpha

- Start with [the API contract](openapi.json) (`0.1.0-alpha.6`) and [the fixture](testkit/server.py). `fixture-admin` can write; `fixture-reader` can only read. `fixture-other` selects a second synthetic workspace to test credential changes. The fixture does not model production authentication or payload limits.
- Keep Terraform schema, state and diagnostics in [internal/provider](internal/provider). Pass request contexts through to [internal/client](internal/client). Replace that temporary client with a **pinned public release** of the independent Go SDK when available.
- Preserve conditional writes: create with `If-None-Match: *`; update and delete with `If-Match` using the exact quoted ETag from planned state. A 412 requires a fresh plan. Never fetch a new tag to replay an old write. Refresh and reconcile uncertain outcomes before retrying. Skill and rig create is the one built-in reconciliation: after a lost response it reads the object back, but it never resends the write.
- Add offline CLI coverage for new behavior. Keep live credentials and publishing out of contributor jobs. Hosted workspace verification and registry release are separate follow-ups.

## License

[Mozilla Public License 2.0](LICENSE). The license does not grant rights to the Bonez name or logo. See [CONTRIBUTING.md](CONTRIBUTING.md) to contribute and [SECURITY.md](SECURITY.md) to report a vulnerability.
