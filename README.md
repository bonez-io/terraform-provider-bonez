# Bonez Terraform provider (alpha)

Read a workspace baseline in one plan, or manage saved skills and rigs. This branch builds a [Terraform Plugin Framework](https://developer.hashicorp.com/terraform/plugin/framework) provider from source. It includes a real HTTP client and a disposable Python API fixture. No Bonez account, private modules, or published provider are required.

## Run the proof

Use Go 1.25+, Python 3.10+ and Terraform CLI (tested with 1.13.4). From the repository root:

```sh
go mod download                         # once, public Go modules only
GOPROXY=off python3 testkit/check.py
terraform fmt -check -recursive
go vet ./...
```

`check.py` overrides both Bonez environment variables with fixture settings. It runs the Go client tests, builds the plugin, and installs it through a temporary filesystem mirror. Terraform runs each example with separate local state. The fixture, mirror, plans and state disappear on exit. To run just the client tests: `python3 testkit/check.py go test -count=1 ./internal/client`.

## Configure the provider

`BONEZ_URL` is an API origin without a path. HTTPS is required outside loopback. `BONEZ_TOKEN` is a bearer token selecting one workspace. Provider arguments `url` and sensitive `token` override the environment. Prefer the environment: skill text and rig specifications are stored in Terraform state and explicit configuration can appear in saved plans. Use synthetic content for development.

Plans and imports pin the authenticated `/workspace` ID. Refresh and apply verify that binding, including saved create, update and destroy plans. Skill and managed rig requests send `X-Bonez-Expected-Org` with the verified ID. A token for another workspace fails the operation; restore credentials for the original workspace and re-plan.

## Discover a workspace in one plan (A/C/D/J)

[examples/discovery/main.tf](examples/discovery/main.tf) combines seven data sources into one `baseline` output. Replace the example selectors with exact names visible to the token. Run `terraform plan` in an initialized copy of the module to inspect the output. The provider only issues GETs for discovery. A loop lookup never starts a run.

| Data source | Required selector | Computed fields |
| --- | --- | --- |
| `bonez_workspace` | None; selected by token | `id`, `slug` (the workspace name in this contract) |
| `bonez_agent` | `handle` | `display_name`, `version` |
| `bonez_loop` | `name` | `state`, `revision` (`null` when unpublished) |
| `bonez_rig` | `name` | `id`, `builtin`, `ready` |
| `bonez_environment` | `name` | `state`, `enabled`, `shared` |
| `bonez_runner` | `name` | `id`, `tag`, `status` (includes removed registrations) |
| `bonez_plugin` | `name` | `active`, `version_count` |

Each lookup requires one case-sensitive match. Agents and loops follow every `next_cursor` to check uniqueness; the other collections return a single list. No match, ambiguous names, repeated cursors and failed API requests produce plan errors. The [CLI checks](testkit/terraform.py) use `fixture-reader` to verify every output, including matches on later pages, then apply the output and require an empty second plan.

## Manage and import a skill

[examples/skill/main.tf](examples/skill/main.tf) pairs the managed skill with its data source. The offline checks cover create → empty second plan → in-place update → clean import → empty plan, permissions, external edits, stale saved updates and deletes, same-name replacement, recreation, rename and destroy.

The resource requires `name` matching `^[a-z0-9][a-z0-9_-]{0,63}$`, `description` (1–1,000 characters) and `body` (1–50,000). Trim both text fields; the example uses `trimspace(file(...))`. Changing `name` replaces the resource. The data source takes only `name` and can read repository-managed skills such as `from-repo`. Both expose `workspace_id`, `id`, `revision`, `etag` and `read_only`.

For older alpha state without `workspace_id`, verify the workspace and skill identity before removing the old state binding and importing again.

To adopt a verified, writable skill in a configured module, import by **name**:

```sh
terraform import bonez_skill.review review-proposal
terraform plan
```

Refresh reads the server definition. An external edit shows up as drift. Only HTTP 404 with `code: skill_not_found` confirms absence during refresh or delete. A gateway 404 preserves state and fails the operation. A missing resource is planned for creation; a missing lookup is an error. If a name now points to a different ID, verify the workspace and replacement before using `terraform state rm bonez_skill.review` and importing again. Repository-owned skills must be edited in Git.

## Manage and import a rig

[examples/rig/main.tf](examples/rig/main.tf) uses the public `0.1.0-alpha.2` rig routes, ahead of the checked-in alpha.1 snapshot. The resource uses `rig_id` (1–63 lowercase letters or digits separated by single hyphens) and `spec_json` (a `RigSpec` encoded with `jsonencode`). Supply a display `name` and `main.model` in `vendor/model` form. The example uses synthetic routes. Changing the display name updates the rig; changing `rig_id` replaces it. Use the data source for built-ins.

```sh
terraform import bonez_rig.review review-rig
terraform plan
```

The provider reads `/rigs/{rig_id}` and exposes `workspace_id`, `etag`, `ready` and `blocked_models`. For proposed changes, plan submits the specification to `POST /rigs/{rig_id}/validate` when inputs are known. This checks routes without writing or calling a model. JSON formatting, key order and omitted slot defaults do not cause drift. Array order matters.

**Any organization settings write can expire the ETag**, including a change to another rig. An update or delete conflict requires a fresh plan, even when multiple rigs changed in one apply. Remove references before destroying a rig. Terraform never retries a failed write with a new tag. The public schema does not enumerate error codes: the [fixture](testkit/rigs.py) uses `404 rig_not_found` for confirmed absence; other 404s fail closed. Verify that code and model routing against a disposable hosted workspace before release.

## Extend the alpha

- Start with [the API contract](openapi.json) (`0.1.0-alpha.1`) and [the fixture](testkit/server.py). `fixture-admin` can write; `fixture-reader` can only read. `fixture-other` selects a second synthetic workspace to test credential changes. The fixture does not model production authentication or payload limits.
- Keep Terraform schema, state and diagnostics in [internal/provider](internal/provider). Pass request contexts through to [internal/client](internal/client). Replace that temporary client with a **pinned public release** of the independent Go SDK when available.
- Preserve conditional writes: create with `If-None-Match: *`; update and delete with `If-Match` using the exact quoted ETag from planned state. A 412 requires a fresh plan. Never fetch a new tag to replay an old write. Refresh and reconcile uncertain outcomes before retrying.
- Add offline CLI coverage for new behavior. Keep live credentials and publishing out of contributor jobs. Hosted workspace verification and registry release are separate follow-ups.
