# Bonez Terraform provider (alpha)

Read a workspace baseline in one plan, or manage saved skills and rigs. This branch builds a [Terraform Plugin Framework](https://developer.hashicorp.com/terraform/plugin/framework) provider from source. It includes a real HTTP client and a disposable Python API fixture. Contributors can build and test in this repository alone.

## Start a contribution

Create a branch with `git switch -c my-provider-change`. Run the tests below, change the relevant resource or data source, and include a test for the observed plan or state in your pull request. For mutations check import, a second empty plan, external edits, stale plans and cleanup. Use only synthetic data in the PR.

## Connect to a pilot workspace

For an authorized live check, use a dedicated sandbox. Follow [Connect to your workspace](https://github.com/bonez-io/bonez-api#connect-to-your-workspace) from the API checkout with `issue terraform` instead of `issue read`. Confirm the ID before planning, then run `export BONEZ_WORKSPACE_ID=<confirmed ID>` (or set `workspace_id` in the provider block) so the provider rejects a token for any other workspace. Return here in the same shell and run `export BONEZ_BASE_URL="$BONEZ_URL"`: the API checkout uses `BONEZ_URL`, which this provider does not read. Then build the mirror using Terminal 2 below, **skipping the fixture environment export and seeded imports**. Start with a new state directory and an unused skill name. Plan, review, apply and verify an empty second plan. Destroy only the temporary resource you created. Revoke the key by ID. Never reuse local test state with a live workspace.

## Run contributor tests

Use Go 1.25+, Python 3.10+ and Terraform CLI (tested with 1.13.4). From the repository root:

```sh
go mod download                         # once, public Go modules only
GOPROXY=off python3 testkit/check.py
terraform fmt -check -recursive
go vet ./...
```

`check.py` overrides both Bonez environment variables with fixture settings and clears `BONEZ_WORKSPACE_ID`. It runs the Go client tests, builds the plugin, and installs it through a temporary filesystem mirror. Terraform runs each example with separate local state. The fixture, mirror, plans and state disappear on exit. To run just the client tests: `python3 testkit/check.py go test -count=1 ./internal/client`.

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
plugin="$work/mirror/registry.terraform.io/bonez-io/bonez/0.0.1/$platform"
mkdir -p "$plugin" "$work/skill" "$work/rig"
GOPROXY=off go build -o "$plugin/terraform-provider-bonez_v0.0.1" .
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

## Configure the provider

The provider resolves the API origin in this order:

1. The `base_url` argument.
2. `BONEZ_BASE_URL`.
3. `https://gateway.bonez.io`.

An empty or whitespace-only `BONEZ_BASE_URL`, `token` or `BONEZ_TOKEN` counts as unset. An empty `base_url` argument is an error; omit it or set it to `null` to use the next source. `BONEZ_BASE_URL` is an API origin without a path. HTTPS is required outside loopback. `BONEZ_TOKEN` is a bearer token selecting one workspace and is always required.

`url` was renamed to `base_url`, and `BONEZ_URL` to `BONEZ_BASE_URL`. The old names are not read. If only `BONEZ_URL` is set, the provider returns an error instead of using the default gateway.

Provider arguments `base_url` and sensitive `token` override the environment. Prefer the environment: skill text and rig specifications are stored in Terraform state and explicit configuration can appear in saved plans. Use synthetic content for development.

Plans and imports pin the authenticated `/workspace` ID. Refresh and apply verify that binding, including saved create, update and destroy plans. Skill and managed rig requests send `X-Bonez-Expected-Org` with the verified ID. A token for another workspace fails the operation; restore credentials for the original workspace and re-plan.

To check the workspace in configuration, set the optional `workspace_id` argument or `BONEZ_WORKSPACE_ID`. The argument wins over the environment, and an empty or whitespace-only value counts as unset:

```hcl
provider "bonez" {
  workspace_id = "your-workspace-id"
}
```

The token still chooses the workspace; this setting only checks it. If the token selects a different workspace, configuration fails with "Bonez workspace mismatch" before any resource request. When unset, the provider keeps token-only behaviour.

`BONEZ_WORKSPACE_ID` applies to every `bonez` provider block that does not set its own `workspace_id`. With aliases for several workspaces, set the argument in each block.

## Discover a workspace in one plan (A/C/D/J)

[examples/discovery/main.tf](examples/discovery/main.tf) combines seven data sources into one `baseline` output. Replace the example selectors with exact names visible to the token. Run `terraform plan` in an initialized copy of the module to inspect the output. The provider only issues GETs for discovery. A loop lookup never starts a run.

| Data source | Required selector | Computed fields |
| --- | --- | --- |
| `bonez_workspace` | None; selected by token (can be pinned with provider `workspace_id`) | `id`, `slug` (the workspace name in this contract) |
| `bonez_agent` | `handle` | `display_name`, `version` |
| `bonez_loop` | `name` | `state`, `revision` (`null` when unpublished) |
| `bonez_rig` | `name` | `id`, `builtin`, `ready` |
| `bonez_environment` | `name` | `state`, `enabled`, `shared` |
| `bonez_runner` | `name` | `id`, `tag`, `status` (includes removed registrations) |
| `bonez_plugin` | `name` | `active`, `version_count` |

Each lookup requires one case-sensitive match. Agents and loops follow every `next_cursor` to check uniqueness; the other collections return a single list. No match, ambiguous names, repeated cursors and failed API requests produce plan errors. The [CLI checks](testkit/terraform.py) use `fixture-reader` to verify every output, including matches on later pages, then apply the output and require an empty second plan.

## Manage and import a skill

[examples/skill/main.tf](examples/skill/main.tf) pairs the managed skill with its data source. The offline checks cover create → empty second plan → in-place update → clean import → empty plan, permissions, external edits, stale saved updates and deletes, same-name replacement, recreation, staged migration and destroy.

The resource requires an immutable `name` matching `^[a-z0-9][a-z0-9_-]{0,63}$`, `description` (1–1,000 characters) and `body` (1–50,000). Trim both text fields; the example uses `trimspace(file(...))`. The data source takes only `name` and can read repository-managed skills such as `from-repo`. Both expose `workspace_id`, `id`, `revision`, `etag` and `read_only`.

For older alpha state without `workspace_id`, verify the workspace and skill identity before removing the old state binding and importing again.

To adopt a verified, writable skill in a configured module, import by **name**:

```sh
terraform import bonez_skill.review review-proposal
terraform plan
```

Refresh reads the server definition. An external edit shows up as drift. Only HTTP 404 with `code: skill_not_found` confirms absence during refresh or delete. A gateway 404 preserves state and fails the operation. A missing resource is planned for creation; a missing lookup is an error. If a name now points to a different ID, verify the workspace and replacement before using `terraform state rm bonez_skill.review` and importing again. Repository-owned skills must be edited in Git.

## Manage and import a rig

[examples/rig/main.tf](examples/rig/main.tf) uses the `0.1.0-alpha.5` rig routes in the checked-in snapshot. The resource uses an immutable `rig_id` (1–63 lowercase letters or digits separated by single hyphens) and `spec_json` (a `RigSpec` encoded with `jsonencode`). Supply a display `name` and `main.model` in `vendor/model` form. The fixture checks the pinned `RigSpec` constraints and accepts synthetic `fixture/...` routes for the main model, helpers and fallbacks. Changing the display name updates the rig in place. Use the data source for built-ins.

```sh
terraform import bonez_rig.review review-rig
terraform plan
```

The provider reads `/rigs/{rig_id}` and exposes `workspace_id`, `etag`, `ready` and `blocked_models`. For proposed changes, plan submits the specification to `POST /rigs/{rig_id}/validate` when inputs are known. This checks routes without writing or calling a model. JSON formatting, key order and omitted slot defaults do not cause drift. Array order matters.

**Any organization settings write can expire the ETag**, including a change to another rig. An update or delete conflict requires a fresh plan, even when multiple rigs changed in one apply. Remove references before destroying a rig. Terraform never retries a failed write with a new tag. The public schema does not enumerate error codes: the [fixture](testkit/rigs.py) uses `404 rig_not_found` for confirmed absence; other 404s fail closed. Verify that code and model routing against a disposable hosted workspace before release.

## Change a skill name or rig ID safely

For an existing resource, `name` (skill) or `rig_id` (rig) must be known and unchanged at plan time. A replacement could delete the original before discovering that the new key is taken. Even an available key can be claimed after planning. If a dependency makes the current key unknown, resolve that dependency first or supply the existing key explicitly.

1. **Keep the old resource.** Add a second resource at a new Terraform address, for example `bonez_skill.next` or `bonez_rig.next`, with the desired key. Review the plan: it should create only the new object. Apply, or import a verified existing destination at that new address instead. If creation conflicts, inspect the destination before proceeding.
2. Verify the new object and switch its consumers. Check references outside Terraform too. For rigs, confirm model readiness.
3. Only then remove the old block and run a **fresh** plan and apply to retire it. Rig creation changes the settings ETag, so the delete needs a new plan.

The guard compares keys at the same resource address. Removing the old block and adding another in one apply, changing a `for_each` key, or explicitly forcing replacement can still schedule destruction. To rename only a Terraform address, keep the remote key and use a `moved` block.

## Extend the alpha

- Start with [the API contract](openapi.json) (`0.1.0-alpha.5`) and [the fixture](testkit/server.py). `fixture-admin` can write; `fixture-reader` can only read. `fixture-other` selects a second synthetic workspace to test credential changes. The fixture does not model production authentication or payload limits.
- Keep Terraform schema, state and diagnostics in [internal/provider](internal/provider). Pass request contexts through to [internal/client](internal/client). Replace that temporary client with a **pinned public release** of the independent Go SDK when available.
- Preserve conditional writes: create with `If-None-Match: *`; update and delete with `If-Match` using the exact quoted ETag from planned state. A 412 requires a fresh plan. Never fetch a new tag to replay an old write. Refresh and reconcile uncertain outcomes before retrying.
- Add offline CLI coverage for new behavior. Keep live credentials and publishing out of contributor jobs. Hosted workspace verification and registry release are separate follow-ups.

## License

[Mozilla Public License 2.0](LICENSE). The license does not grant rights to the Bonez name or logo. See [CONTRIBUTING.md](CONTRIBUTING.md) to contribute and [SECURITY.md](SECURITY.md) to report a vulnerability.
