# Bonez Terraform provider (alpha)

Manage one saved workspace skill or read one by name. This branch builds a [Terraform Plugin Framework](https://developer.hashicorp.com/terraform/plugin/framework) provider from source. It includes a real HTTP client and a disposable Python API fixture. No Bonez account, private modules, or published provider are required.

## Run the proof

Use Go 1.25+, Python 3.10+ and Terraform CLI (tested with 1.13.4). From the repository root:

```sh
go mod download                         # once, public Go modules only
GOPROXY=off python3 testkit/check.py
terraform fmt -check -recursive
go vet ./...
```

`check.py` overrides both Bonez environment variables with fixture settings. It runs the Go client tests, builds the plugin, and installs it through a temporary filesystem mirror. Terraform runs a copy of [the example](examples/skill/main.tf) with fresh local state. The fixture, mirror, plans and state disappear on exit. To run just the client tests: `python3 testkit/check.py go test -count=1 ./internal/client`.

The [CLI checks](testkit/terraform.py) cover create → empty second plan → in-place update → clean import → empty plan, data source reads, permissions, external edits, stale saved updates and deletes, same-name replacement, recreation, rename and destroy.

## Configure and import

`BONEZ_URL` is an API origin without a path. HTTPS is required outside loopback. `BONEZ_TOKEN` is a bearer token selecting one workspace. Provider arguments `url` and sensitive `token` override the environment. Prefer the environment: skill text is stored in Terraform state and explicit configuration can appear in saved plans. Use synthetic content for development.

The resource requires `name` matching `^[a-z0-9][a-z0-9_-]{0,63}$`, `description` (1–1,000 characters) and `body` (1–50,000). Trim both text fields; the example uses `trimspace(file(...))`. Changing `name` replaces the resource. The data source takes only `name` and can read repository-managed skills such as `from-repo`. Both expose `id`, `revision`, `etag` and `read_only`.

To adopt a verified, writable skill in a configured module, import by **name**:

```sh
terraform import bonez_skill.review review-proposal
terraform plan
```

Refresh reads the server definition. An external edit shows up as drift. A missing resource is planned for creation; a missing lookup is an error. If a name now points to a different ID, verify the workspace and replacement before using `terraform state rm bonez_skill.review` and importing again. Repository-owned skills must be edited in Git.

## Extend the alpha

- Start with [the API contract](openapi.json) (`0.1.0-alpha.1`) and [the fixture](testkit/server.py). The fixture models one workspace, not production authentication, tenancy or payload limits. `fixture-admin` can write; `fixture-reader` can only read.
- Keep Terraform schema, state and diagnostics in [internal/provider](internal/provider). Pass request contexts through to [internal/client](internal/client). Replace that temporary client with a **pinned public release** of the independent Go SDK when available.
- Preserve conditional writes: create with `If-None-Match: *`; update and delete with `If-Match` using the exact quoted ETag from planned state. A 412 requires a fresh plan. Never fetch a new tag to replay an old write. Refresh and reconcile uncertain outcomes before retrying.
- Add offline CLI coverage for new behavior. Keep live credentials and publishing out of contributor jobs. Hosted workspace verification and registry release are separate follow-ups.
