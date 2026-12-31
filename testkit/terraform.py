# Copyright (c) 2026 Bonez and contributors
# SPDX-License-Identifier: MPL-2.0

"""Exercise the built plugin via Terraform CLI, never a registry or a live workspace."""

import base64
import json
import os
import stat
from copy import deepcopy
from functools import partial
from pathlib import Path
import shutil
import subprocess
from tempfile import TemporaryDirectory
from urllib.error import HTTPError
from urllib.request import ProxyHandler, Request, build_opener
import zipfile

from server import PAIRS, seed_examples

ROOT = Path(__file__).resolve().parents[1]
ADDRESS = 'bonez_skill.review'
NAME = 'review-proposal'


def copy_example(kind, module):
    module.mkdir()
    source = ROOT / 'examples' / kind
    shutil.copy(source / 'main.tf', module)
    if kind == 'skill':
        shutil.copy(source / 'review.md', module)
    return module


def endless_pages(app, kind):
    """Give kind exactly 1,000 empty pages with distinct cursors, where the last page still names a next one."""
    cursor = None
    for number in range(1000):
        following = f'page-{number}'
        app.pages[kind, cursor] = dict(items=[], next_cursor=following)
        cursor = following


def check_provider(app, env):
    with TemporaryDirectory() as tmp:
        work = Path(tmp)
        module = copy_example('skill', work / 'skill')

        # Install only the local binary. Isolate CLI flags, state, credentials and plugins.
        target = subprocess.check_output(['go', 'env', 'GOOS', 'GOARCH'], text=True).split()
        mirror = work / 'mirror'
        binary = mirror / 'registry.terraform.io/bonez-io/bonez/0.0.1' / '_'.join(target) / 'terraform-provider-bonez_v0.0.1'
        subprocess.run(['go', 'build', '-o', binary, '.'], cwd=ROOT, check=True)
        config = work / 'terraform.rc'
        config.write_text('provider_installation {\n  filesystem_mirror { path = ' + json.dumps(str(mirror)) + ' }\n}\n')
        cli_env = {k: v for k, v in env.items() if not k.startswith('TF_')}
        cli_env.update(TF_CLI_CONFIG_FILE=str(config), TF_INPUT='0', CHECKPOINT_DISABLE='1')

        def tf(*args, code=0, token='fixture-admin', error=None, cwd=module, env=None):
            result = subprocess.run(['terraform', *args], cwd=cwd, env={**cli_env, 'BONEZ_TOKEN': token, **(env or {})},
                                    text=True, stdout=subprocess.PIPE, stderr=subprocess.STDOUT, timeout=60)
            if result.returncode != code or (error and error not in result.stdout):
                raise AssertionError(f'terraform {args}: exit {result.returncode}\n{result.stdout}')
            return result.stdout

        def state():
            raw = tf('show', '-json')
            assert 'fixture-admin' not in raw
            return {r['address']: r['values'] for r in json.loads(raw)['values']['root_module']['resources']}

        def plan(*options):
            tf('plan', '-detailed-exitcode', '-out=change.tfplan', *options, code=2)
            changes = json.loads(tf('show', '-json', 'change.tfplan'))['resource_changes']
            return next(c['change'] for c in changes if c['address'] == ADDRESS)

        rig = copy_example('rig', work / 'rig')
        check_rig(app, rig, partial(tf, cwd=rig))

        discovery = copy_example('discovery', work / 'discovery')
        check_discovery(app, discovery, partial(tf, cwd=discovery, token='fixture-reader'))

        inventory = copy_example('inventory', work / 'inventory')
        check_inventory(app, inventory, partial(tf, cwd=inventory, token='fixture-reader'))

        check_provider_workspace(app, work, tf)
        check_client_credentials(app, work, tf)

        tf('init')
        tf('validate')
        assert plan()['after']['organization_id'] == 'ws-123'
        output = tf('apply', 'change.tfplan', token='fixture-other', code=1, error='Provider produced inconsistent final plan')
        assert '.organization_id' in output, output
        # Terraform plans again during apply, so the name lookup may read the other workspace. Nothing is written.
        assert not app.other_rows and NAME not in app.rows and app.other_skill_requests == 1
        app.other_skill_requests = 0
        app.other_rows[NAME] = dict(name=NAME, id='other-id', revision=1, read_only=False,
                                    spec=dict(description='Other workspace', body='Owned elsewhere'))
        other = deepcopy(app.other_rows)
        plan()
        output = tf('apply', 'change.tfplan', token='fixture-other', code=1, error='Provider produced inconsistent final plan')
        assert '.organization_id' in output, output
        assert app.other_rows == other and NAME not in app.rows
        del app.other_rows[NAME]
        app.other_skill_requests = 0
        # A read-only token can plan a create. The write is refused once, and nothing is created or saved.
        remote, sent = deepcopy(app.rows), len(app.skill_requests)
        tf('apply', '-auto-approve', token='fixture-reader', code=1, error='HTTP 403')
        assert app.skill_requests[sent:].count('PUT') == 1 and app.rows == remote
        assert not tf('state', 'list').strip()
        tf('apply', '-auto-approve')
        tf('plan', '-detailed-exitcode')
        saved = state()
        first = saved[ADDRESS]
        assert first == saved['data.bonez_skill.saved'] and first['revision'] == 1
        assert first['organization_id'] == 'ws-123'

        body = module / 'review.md'
        body.write_text('Review the rollout plan.')
        change = plan()
        assert change['actions'] == ['update']
        assert change['after_unknown']['etag'] and change['after_unknown']['revision']
        tf('apply', 'change.tfplan')
        updated = state()[ADDRESS]
        assert updated['id'] == first['id'] and updated['revision'] == 2
        assert updated['etag'] != first['etag'] and updated['body'] == body.read_text()
        print('ok: create a new skill, and update an existing skill in place')

        # Use just the resource for the fault-injection checks below. The quickstart
        # exercises import with the original data source and output as well.
        main = module / 'main.tf'
        resource_config = main.read_text().split('data "bonez_skill"')[0]
        main.write_text(resource_config.replace(NAME, 'Invalid Name'))
        tf('validate', code=1, error='Invalid skill attribute')
        main.write_text(resource_config.replace('Review an engineering proposal', ' untrimmed'))
        tf('validate', code=1, error='Invalid skill attribute')
        # The skill has become repository-managed (read-only). A removed block stops managing it and keeps it in Bonez.
        main.write_text(resource_config.split('resource "')[0]
                        + f'removed {{\n  from = {ADDRESS}\n  lifecycle {{\n    destroy = false\n  }}\n}}\n')
        app.rows[NAME]['read_only'] = True
        remote, sent = deepcopy(app.rows), len(app.skill_requests)
        tf('apply', '-auto-approve')
        assert set(app.skill_requests[sent:]) <= {'GET'} and app.rows == remote and not tf('state', 'list').strip()
        app.rows[NAME]['read_only'] = False
        print('ok: a removed block drops a read-only skill from state, sends no write and keeps it in Bonez')
        main.write_text(resource_config)
        tf('import', ADDRESS, 'from-repo', code=1, error='Read-only Bonez skill')
        tf('import', ADDRESS, NAME)
        assert state()[ADDRESS] == updated
        check_workspace_binding(app, tf, plan, state, body, updated)
        tf('plan', '-detailed-exitcode')
        tf('plan', token='invalid', code=1, error='HTTP 401')
        tf('destroy', '-auto-approve', token='fixture-reader', code=1, error='HTTP 403')
        assert state()[ADDRESS] == updated
        body.write_text('Read-only token check.')
        remote, sent = deepcopy(app.rows), len(app.skill_requests)
        tf('apply', '-auto-approve', token='fixture-reader', code=1, error='HTTP 403')
        assert app.skill_requests[sent:].count('PUT') == 1 and app.rows == remote and state()[ADDRESS] == updated
        body.write_text(updated['body'])
        lookup = module / 'lookup.tf'
        lookup.write_text('data "bonez_skill" "repo" { name = "from-repo" }')
        tf('apply', '-auto-approve', token='fixture-reader')
        assert state()['data.bonez_skill.repo']['read_only']
        lookup.write_text('data "bonez_skill" "repo" { name = "missing" }')
        tf('plan', code=1, error='HTTP 404')
        lookup.unlink()
        print('ok: import, empty plan, permissions, repository and missing lookups')

        body.write_text('Check the migration.')
        plan()
        # Simulate an edit in the UI after the plan was saved.
        row = app.rows[NAME]
        row['spec']['body'] = 'External edit'
        row['revision'] += 1
        tf('apply', 'change.tfplan', code=1, error='HTTP 412')
        assert row['spec']['body'] == 'External edit' and state()[ADDRESS] == updated
        body.write_text(updated['body'])
        change = plan()
        assert change['actions'] == ['update'] and change['before']['body'] == 'External edit'
        tf('apply', 'change.tfplan')
        tf('plan', '-detailed-exitcode')
        assert row['spec']['body'] == updated['body']
        print('ok: saved-plan conflict, refresh and drift reconciliation')

        prior = state()[ADDRESS]
        plan('-destroy')
        row['read_only'] = True
        tf('apply', 'change.tfplan', code=1, error='HTTP 409')
        assert state()[ADDRESS] == prior and NAME in app.rows
        row['read_only'] = False
        # A managed skill that turns read-only fails a saved update, a saved destroy and fresh plans.
        body.write_text('Read-only check.')
        plan()
        row['read_only'] = True
        snapshot, prior = deepcopy(row), state()[ADDRESS]
        tf('apply', 'change.tfplan', code=1, error='HTTP 409')
        assert app.rows[NAME] == snapshot and state()[ADDRESS] == prior
        tf('plan', code=1, error='Read-only Bonez skill')
        tf('destroy', '-auto-approve', code=1, error='Read-only Bonez skill')
        assert app.rows[NAME] == snapshot and state()[ADDRESS] == prior
        row['read_only'] = False
        body.write_text(updated['body'])
        print('ok: update or delete a repository-managed skill fails when it turns read-only, and nothing changes')
        # Once it is editable again, the same state works: no diff until the text changes, then an in-place update.
        tf('plan', '-detailed-exitcode')
        body.write_text('Editable again.')
        assert plan()['actions'] == ['update']
        tf('apply', 'change.tfplan')
        prior = state()[ADDRESS]
        assert prior['id'] == snapshot['id'] and prior['body'] == row['spec']['body'] == 'Editable again.'
        print('ok: a skill that turns editable again plans without a reimport and updates in place')
        plan('-destroy')
        row['id'] = 'replacement-id'
        tf('apply', 'change.tfplan', code=1, error='HTTP 412')
        tf('plan', code=1, error='Bonez skill was replaced')
        assert state()[ADDRESS] == prior and app.rows[NAME]['id'] == 'replacement-id'
        tf('state', 'rm', ADDRESS)
        assert 'Bonez skill already exists' in tf('plan')
        tf('apply', '-auto-approve', code=1, error='HTTP 412')
        tf('import', ADDRESS, NAME)
        assert state()[ADDRESS]['id'] == 'replacement-id'
        del app.rows[NAME]
        assert plan()['actions'] == ['create']
        tf('apply', 'change.tfplan')
        tf('destroy', '-auto-approve')
        assert NAME not in app.rows and not tf('state', 'list').strip()
        print('ok: delete a skill, with stale delete, identity guard, create conflict and reimport')

        names = copy_example('skill', work / 'names')
        check_skill_names(app, partial(tf, cwd=names), names)

        for kind in ('skill', 'rig'):
            lost = copy_example(kind, work / f'lost-{kind}')
            check_lost_create(app, partial(tf, cwd=lost), kind)

        incomplete = copy_example('skill', work / 'incomplete')
        check_incomplete_skill(app, partial(tf, cwd=incomplete), incomplete)

        seed_examples(app)
        for kind in ('skill', 'rig'):
            module_copy = copy_example(kind, work / f'import-{kind}')
            check_migration(app, partial(tf, cwd=module_copy), module_copy, mirror, kind)
        for kind in ('skill', 'rig'):
            seed_examples(app)
            module_upgrade = copy_example(kind, work / f'upgrade-{kind}')
            check_upgrade(app, partial(tf, cwd=module_upgrade), module_upgrade, kind)


CREDENTIALS_HEADER = """terraform {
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
  client_id     = var.bonez_client_id
  client_secret = var.bonez_client_secret

  organization_id = "@WORKSPACE@"
}
"""

CREDENTIALS_SKILL = """
resource "bonez_skill" "a" {
  name        = "creds-a"
  description = "Client credentials check"
  body        = "Created with a service account."
}
"""

CREDENTIALS_WAIT = """
resource "bonez_skill" "a" {
  name        = "creds-a"
  description = "Renew during apply"
  body        = "Created before the wait."
}

resource "terraform_data" "wait" {
  input = bonez_skill.a.id
  provisioner "local-exec" {
    command = "sleep 4"
  }
}

resource "bonez_skill" "b" {
  name        = "creds-b"
  description = "Renew during apply"
  body        = "Created after ${terraform_data.wait.output}."
}
"""


def pair(bearer):
    """The synthetic service account that exchanges for a fixture bearer."""
    return next((client_id, secret) for client_id, (secret, fixture) in PAIRS.items() if fixture == bearer)


def check_client_credentials(app, work, tf):
    admin_id, admin_secret = pair('fixture-admin')
    reader_id, reader_secret = pair('fixture-reader')
    other_id, other_secret = pair('fixture-other')
    workspace = app.pages['workspace', None]['id']
    module = work / 'credentials'
    module.mkdir()
    main, tfvars = module / 'main.tf', module / 'terraform.tfvars'
    run = partial(tf, cwd=module, token='')
    # Check the Basic header form of each pair as well as the bare secret.
    secrets = [secret for secret, _ in PAIRS.values()]
    secrets += [base64.b64encode(f'{client_id}:{secret}'.encode()).decode() for client_id, (secret, _) in PAIRS.items()]

    def write_config(resources):
        main.write_text(CREDENTIALS_HEADER.replace('@WORKSPACE@', workspace) + resources)

    def set_pair(client_id, secret):
        tfvars.unlink(missing_ok=True)
        fd = os.open(tfvars, os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o600)
        with os.fdopen(fd, 'w') as file:
            file.write(f'bonez_client_id = "{client_id}"\nbonez_client_secret = "{secret}"\n')
        assert stat.S_IMODE(os.stat(tfvars).st_mode) == 0o600

    def plan(*options, code=2):
        run('plan', '-detailed-exitcode', '-out=creds.tfplan', *options, code=code)

    def no_leaks(data):
        for secret in secrets + app.issued:
            assert secret.encode() not in data, 'a credential or token leaked'

    write_config(CREDENTIALS_SKILL)
    set_pair(admin_id, admin_secret)
    run('init')
    plan()
    run('apply', 'creds.tfplan')
    run('plan', '-detailed-exitcode')
    run('plan', '-detailed-exitcode', token='invalid')  # the block pair beats a stale BONEZ_TOKEN
    assert app.rows['creds-a']['spec']['description'] == 'Client credentials check'

    with zipfile.ZipFile(module / 'creds.tfplan') as archive:
        members = [archive.read(name) for name in archive.namelist()]
    for data in members + [run('show', '-json').encode(), run('show', '-json', 'creds.tfplan').encode(),
                           run('plan', '-detailed-exitcode', env=dict(TF_LOG='TRACE')).encode()]:
        no_leaks(data)
    print('ok: client credentials plan, apply and empty plans without BONEZ_TOKEN, with no leaks')

    run('destroy', '-auto-approve')
    write_config(CREDENTIALS_WAIT)
    app.token_lifetime = 3
    plan()
    exchanges, rejected = app.exchanges, app.rejected
    run('apply', 'creds.tfplan')
    app.token_lifetime = 3600
    assert app.exchanges - exchanges >= 2 and app.rejected == rejected, 'the token was not renewed before use'
    run('destroy', '-auto-approve')
    print('ok: client credentials renew during a long apply without rejected requests')

    write_config(CREDENTIALS_SKILL)
    app.reject_next = 'PUT'
    plan()
    exchanges = app.exchanges
    run('apply', 'creds.tfplan')
    assert app.exchanges - exchanges == 2 and app.reject_next is None and 'creds-a' in app.rows
    print('ok: client credentials retry one rejected PUT with one renewal and one object')

    plan('-destroy')
    set_pair(other_id, other_secret)
    run('apply', 'creds.tfplan', code=1, error='Bonez organization mismatch')
    run('plan', '-detailed-exitcode', code=1, error='Bonez organization mismatch')
    assert app.other_skill_requests == 0 and not app.other_rows and 'creds-a' in app.rows
    set_pair(admin_id, admin_secret)
    print('ok: client credentials for another workspace fail at Configure and write nothing')

    set_pair(admin_id, 'wrong-secret')
    run('plan', '-detailed-exitcode', code=1, error='rejected the client ID and secret pair')
    set_pair(reader_id, reader_secret)
    out = run('destroy', '-auto-approve', '-no-color', code=1, error='HTTP 403')
    assert 'Writes need a terraform key' in ' '.join(out.replace('\u2502', ' ').split())
    assert 'creds-a' in app.rows
    set_pair(admin_id, admin_secret)
    app.token_fault = '503'
    run('plan', '-detailed-exitcode', code=1, error='The gateway is unavailable')
    app.token_fault = 'malformed'
    run('plan', '-detailed-exitcode', code=1, error='invalid token response')
    app.token_fault = None
    run('destroy', '-auto-approve')
    assert 'creds-a' not in app.rows and not run('state', 'list').strip()
    print('ok: client credentials report wrong secrets, read-only grants, gateway faults and malformed responses')


def check_provider_workspace(app, work, tf):
    pinned = copy_example('skill', work / 'pinned')
    tf = partial(tf, cwd=pinned)
    main = pinned / 'main.tf'
    original = main.read_text()
    admin = app.pages['workspace', None]['id']
    other = app.other_workspace['id']
    assert f'provider "bonez" {{}}' in original
    pinned_config = original.replace('provider "bonez" {}', f'provider "bonez" {{\n  organization_id = "{admin}"\n}}')
    tf('init')
    main.write_text(pinned_config)
    tf('plan', '-detailed-exitcode', '-out=pinned.tfplan', code=2)
    changes = json.loads(tf('show', '-json', 'pinned.tfplan'))['resource_changes']
    assert next(c['change'] for c in changes if c['address'] == ADDRESS)['after']['organization_id'] == admin

    # Each rejected run must fail at Configure, before any request reaches the other workspace.
    tf('plan', '-detailed-exitcode', token='fixture-other', code=1, error='Bonez organization mismatch')
    tf('apply', 'pinned.tfplan', token='fixture-other', code=1, error='Bonez organization mismatch')
    assert app.other_skill_requests == 0 and not app.other_rows and not app.other_rigs.requests
    assert NAME not in app.rows

    main.write_text(original)
    tf('plan', '-detailed-exitcode', env=dict(BONEZ_ORGANIZATION_ID=other), code=1, error='Bonez organization mismatch')
    main.write_text(pinned_config)
    tf('plan', '-detailed-exitcode', env=dict(BONEZ_ORGANIZATION_ID=other), code=2)
    tf('plan', '-detailed-exitcode', token='invalid', code=1, error='HTTP 401')
    assert app.other_skill_requests == 0 and not app.other_rows and NAME not in app.rows
    print('ok: provider organization_id pins and verifies the token workspace before any request, argument wins over environment')


def check_migration(app, tf, module, mirror, kind):
    if kind == 'skill':
        key, occupied, rows = NAME, 'from-repo', app.rows
    else:
        key, occupied, rows = 'review-rig', 'custom', app.rigs.rows
    address = f'bonez_{kind}.review'
    tf('init', f'-plugin-dir={mirror}')
    tf('import', address, key)
    tf('plan', '-detailed-exitcode')
    main = module / 'main.tf'
    original = main.read_text()
    before = deepcopy(rows)
    prior = tf('show', '-json')
    for replacement in [f'"{occupied}"', '"available"', 'terraform_data.pending.output']:
        config = original.replace(f'"{key}"', replacement)
        if replacement == 'terraform_data.pending.output':
            config += '\nresource "terraform_data" "pending" { input = "available" }\n'
        main.write_text(config)
        tf('plan', code=1, error='Cannot change Bonez identifier')
        assert rows == before and tf('show', '-json') == prior

    # Stage a second address. Another writer can win the destination after plan.
    resource = original[original.index('resource "'):].split('\ndata "')[0]
    second = resource.replace('"review" {', '"next" {').replace(key, 'available')
    main.write_text(original + '\n' + second)
    tf('plan', '-out=stage.tfplan')
    winner = deepcopy(rows[key])
    winner['id'] = 'available'
    if kind == 'skill':
        winner['name'] = 'available'
        winner['spec']['body'] = 'Written outside Terraform'
    else:
        winner['spec']['name'] = 'Written outside Terraform'
        app.rigs.config_version += 1
    rows['available'] = deepcopy(winner)
    tf('apply', 'stage.tfplan', code=1, error='HTTP 412')
    assert rows == {**before, 'available': winner}
    assert address in tf('state', 'list').splitlines()

    # Simulate the other writer vacating the name, then complete two separate applies.
    del rows['available']
    if kind == 'rig':
        app.rigs.config_version += 1
    tf('apply', '-auto-approve')
    assert rows[key] == before[key] and 'available' in rows
    main.write_text(original.split('resource "')[0] + second)
    tf('apply', '-auto-approve')
    assert key not in rows and 'available' in rows
    tf('plan', '-detailed-exitcode')
    tf('destroy', '-auto-approve')
    print(f'ok: {kind} seeded import, immutable identifier (occupied, free, unknown), raced create and staged migration')


def check_upgrade(app, tf, module, kind):
    # Version 0 state pinned the binding as workspace_id. Terraform upgrades it on refresh.
    key = NAME if kind == 'skill' else 'review-rig'
    address = f'bonez_{kind}.review'
    others = app.other_skill_requests
    tf('init')
    tf('import', address, key)
    tf('plan', '-detailed-exitcode')

    def downgrade(keep):
        path = module / 'terraform.tfstate'
        document = json.loads(path.read_text())
        for resource in document['resources']:
            if resource['mode'] != 'managed':
                continue
            for instance in resource['instances']:
                attributes = instance['attributes']
                if 'organization_id' in attributes:
                    attributes['workspace_id'] = attributes.pop('organization_id')
                if not keep:
                    del attributes['workspace_id']
                instance['schema_version'] = 0
        path.write_text(json.dumps(document))

    downgrade(keep=True)
    tf('plan', '-detailed-exitcode')
    tf('plan', '-detailed-exitcode', token='fixture-other', code=1, error='Bonez organization changed')
    assert app.other_skill_requests == others and not app.other_rows and not app.other_rigs.requests

    downgrade(keep=False)
    tf('plan', '-detailed-exitcode', code=1, error='Missing Bonez organization binding')
    print(f'ok: {kind} version 0 state upgrades its binding, and a missing binding fails before any write')


def check_lost_create(app, tf, kind):
    address, key = (f'bonez_{kind}.review', NAME) if kind == 'skill' else ('bonez_rig.review', 'review-rig')
    rows = app.rows if kind == 'skill' else app.rigs.rows
    writes = app.skill_requests if kind == 'skill' else app.rigs.requests
    # A skill name is looked up at plan and again when apply plans, before the create reads it. Rigs have no such lookup.
    lookups = 2 if kind == 'skill' else 0
    tf('init')

    def puts():
        return writes.count('PUT')

    before = puts()
    app.drop_next = 'PUT'
    tf('apply', '-auto-approve', error=f'Bonez {kind} create confirmed by reading it back')
    assert app.drop_next is None and puts() - before == 1 and address in tf('state', 'list').splitlines()
    tf('plan', '-detailed-exitcode')
    created = deepcopy(rows[key])
    before = puts()
    tf('apply', '-auto-approve')
    assert rows[key] == created and puts() == before

    # A takeover is not a recovery: the object existed before the write, so its lost response must stay an error.
    tf('state', 'rm', address)
    before = puts()
    app.drop_next = 'PUT'
    tf('apply', '-auto-approve', code=1, error='No valid response received')
    assert app.drop_next is None and puts() - before == 1 and rows[key] == created
    assert address not in tf('state', 'list').splitlines()
    tf('import', address, key)
    tf('destroy', '-auto-approve')
    assert key not in rows

    # The write lands, then the readback differs from the plan, is not at revision 1, or is not writable.
    if kind == 'skill':
        edits = [
            lambda: rows[key]['spec'].update(body='Changed after the write'),
            lambda: rows[key].update(revision=2),
            lambda: rows[key].update(read_only=True),
        ]
    else:
        edits = [
            lambda: rows[key]['spec'].update(name='Changed after the write'),
            lambda: rows[key].update(builtin=True),
            lambda: rows[key].update(read_only=True),
        ]
    for edit in edits:
        before = puts()
        app.drop_edit = edit
        app.drop_next = 'PUT'
        tf('apply', '-auto-approve', code=1, error='No valid response received')
        assert app.drop_next is None and app.drop_edit is None and puts() - before == 1
        assert key in rows and address not in tf('state', 'list').splitlines()
        del rows[key]

    # The write lands, but its response is a 503: the readback still confirms it once.
    before = puts()
    app.fail_next = 'PUT'
    tf('apply', '-auto-approve', error=f'Bonez {kind} create confirmed by reading it back')
    assert app.fail_next is None and puts() - before == 1 and address in tf('state', 'list').splitlines()
    tf('plan', '-detailed-exitcode')
    tf('destroy', '-auto-approve')
    assert key not in rows and not tf('state', 'list').strip()

    # The write lands after the first readbacks, or never.
    def reads():
        return writes.count('GET')

    app.drop_edit = lambda: setattr(app, 'hide_reads', 2)
    app.drop_next = 'PUT'
    before, read = puts(), reads()
    tf('apply', '-auto-approve', error=f'Bonez {kind} create confirmed by reading it back')
    assert app.hide_reads == 0 and puts() - before == 1 and reads() - read >= lookups + 4
    tf('plan', '-detailed-exitcode')
    tf('destroy', '-auto-approve')
    app.drop_edit = lambda: rows.pop(key)
    app.drop_next = 'PUT'
    before, read = puts(), reads()
    tf('apply', '-auto-approve', code=1, error='verify it and import it')
    assert puts() - before == 1 and reads() - read == lookups + 5
    assert key not in rows and address not in tf('state', 'list').splitlines()

    # Only a confirmed absence before the write allows recovery, not a first read that failed for another reason.
    for fault in [(503, 'unavailable'), (404, 'unknown_path')]:
        app.skip_reads, app.fail_read = lookups, fault
        app.drop_next = 'PUT'
        before, read = puts(), reads()
        tf('apply', '-auto-approve', code=1, error='No valid response received')
        assert app.fail_read is None and app.drop_next is None and puts() - before == 1 and reads() - read == lookups + 1
        assert key in rows and address not in tf('state', 'list').splitlines()
        del rows[key]

    # A create response that is incomplete is read back. An incomplete readback is never saved.
    def incomplete(value):
        return {**value, 'spec': {}} if kind == 'rig' else {k: v for k, v in value.items() if k != 'read_only'}

    app.edit_next, app.edit_reply = 'PUT', incomplete
    before = puts()
    tf('apply', '-auto-approve', error=f'Bonez {kind} create confirmed by reading it back')
    assert app.edit_next is None and puts() - before == 1
    tf('plan', '-detailed-exitcode')
    tf('destroy', '-auto-approve')
    app.drop_edit = lambda: setattr(app, 'edit_next', 'GET')
    app.drop_next = 'PUT'
    tf('apply', '-auto-approve', code=1, error='No valid response received')
    assert app.edit_next is None and key in rows and address not in tf('state', 'list').splitlines()
    del rows[key]
    print(f'ok: {kind} lost create is read back and never resent, refused on a takeover or a differing, revised, '
          'read-only, built-in or incomplete readback, and recovered after a 503, an incomplete response or a late write')


def without_field(row, field):
    """A copy of a stored skill without one field, such as spec or spec.body."""
    row = deepcopy(row)
    *parents, key = field.split('.')
    del (row[parents[0]] if parents else row)[key]
    return row


def check_incomplete_skill(app, tf, module):
    main, body = module / 'main.tf', module / 'review.md'
    config = main.read_text().split('data "bonez_skill"')[0]
    text = body.read_text()
    fields = ('spec', 'spec.description', 'spec.body')
    empty = dict(description='', body='')
    main.write_text(config)
    tf('init')
    before = deepcopy(app.rows)

    def names(field, *args):
        # Terraform wraps long diagnostics, so compare without line breaks and color codes.
        output = ' '.join(tf(*args, '-no-color', code=1).replace('\u2502', ' ').split())
        assert f'The API returned the skill without the required `{field}` field.' in output, output
        return output

    def puts():
        return app.skill_requests.count('PUT')

    def data_source():
        main.write_text(config.split('resource "')[0] + 'data "bonez_skill" "repo" { name = "from-repo" }\n')
        row = app.rows['from-repo']
        for field in fields:
            app.rows['from-repo'] = without_field(row, field)
            assert 'Cannot look up Bonez skill' in names(field, 'plan')
        app.rows['from-repo'] = {**row, 'spec': empty}
        tf('apply', '-auto-approve')
        [saved] = json.loads(tf('show', '-json'))['values']['root_module']['resources']
        assert saved['address'] == 'data.bonez_skill.repo'
        assert saved['values']['description'] == saved['values']['body'] == ''
        app.rows['from-repo'] = row
        main.write_text(config)

    def refresh():
        main.write_text(config)
        tf('apply', '-auto-approve')
        row, saved = app.rows[NAME], tf('state', 'pull')
        for field in fields:
            app.rows[NAME] = without_field(row, field)
            assert 'Cannot read Bonez skill' in names(field, 'apply', '-refresh-only', '-auto-approve')
            assert tf('state', 'pull') == saved
            app.rows[NAME] = row
            tf('plan', '-detailed-exitcode')
        app.rows[NAME] = {**row, 'spec': empty}
        tf('plan', '-detailed-exitcode', code=2)
        app.rows[NAME] = row
        tf('destroy', '-auto-approve')

    def create():
        main.write_text(config)
        for field in fields:
            sent = puts()
            app.edit_next, app.edit_reply = 'PUT', partial(without_field, field=field)
            tf('apply', '-auto-approve', error='Bonez skill create confirmed by reading it back')
            assert app.edit_next is None and puts() - sent == 1
            tf('plan', '-detailed-exitcode')
            tf('destroy', '-auto-approve')

            def revised(row):
                row['revision'] = 2  # The stored row, so the readback cannot confirm the create.
                return without_field(row, field)

            sent = puts()
            app.edit_next, app.edit_reply = 'PUT', revised
            assert 'verify it and import it' in names(field, 'apply', '-auto-approve')
            assert app.edit_next is None and puts() - sent == 1 and not tf('state', 'list').strip()
            del app.rows[NAME]

    def update():
        main.write_text(config)
        for field in fields:
            tf('apply', '-auto-approve')
            saved, sent = tf('state', 'pull'), puts()
            body.write_text('Check the rollout plan.')
            app.edit_next, app.edit_reply = 'PUT', partial(without_field, field=field)
            output = names(field, 'apply', '-auto-approve')
            assert 'Cannot update Bonez skill' in output and 'The write may have succeeded.' in output, output
            assert app.edit_next is None and puts() - sent == 1 and tf('state', 'pull') == saved
            assert app.rows[NAME]['spec']['body'] == 'Check the rollout plan.'
            tf('plan', '-detailed-exitcode')
            tf('destroy', '-auto-approve')
            body.write_text(text)

    def destroy():
        main.write_text(config)
        for field in fields:
            tf('apply', '-auto-approve')
            row = without_field(app.rows[NAME], field)
            app.rows[NAME] = deepcopy(row)
            saved, sent = tf('state', 'pull'), len(app.skill_requests)
            assert 'Cannot read Bonez skill' in names(field, 'destroy', '-auto-approve')
            assert app.rows[NAME] == row and tf('state', 'pull') == saved
            assert 'DELETE' not in app.skill_requests[sent:]
            # The documented way out: skip the refresh and delete with the saved ETag.
            tf('destroy', '-auto-approve', '-refresh=false')
            assert app.skill_requests[sent:].count('DELETE') == 1
            assert NAME not in app.rows and not tf('state', 'list').strip()

    for case in (data_source, refresh, create, update, destroy):
        case()
    assert app.rows == before
    print('ok: an incomplete skill fails by field name in the data source, refresh, create, update and destroy, '
          'a sent empty string is accepted, and destroy without a refresh deletes the skill')


def skill_block(address, name):
    return (f'resource "bonez_skill" "{address}" {{\n  name = "{name}"\n  description = "Review an engineering proposal"\n'
            '  body = trimspace(file("${path.module}/review.md"))\n}\n')


def editable(name, skill_id):
    return dict(name=name, id=skill_id, revision=1, read_only=False,
                spec=dict(description='Review an engineering proposal', body=(ROOT / 'examples/skill/review.md').read_text().strip()))


def check_skill_names(app, tf, module):
    main = module / 'main.tf'
    config = main.read_text().split('data "bonez_skill"')[0]
    main.write_text(config)
    exists = 'Bonez skill already exists'
    tf('init')

    before = deepcopy(app.rows)
    main.write_text(config.replace(NAME, 'from-repo'))
    assert 'ws-123' in tf('plan', code=1, error='Bonez skill is managed in a repository')
    assert app.rows == before

    # An unknown name is checked when Terraform plans again during apply.
    main.write_text(config.replace(f'"{NAME}"', 'terraform_data.name.output')
                    + '\nresource "terraform_data" "name" { input = "from-repo" }\n')
    tf('plan', '-out=names.tfplan')
    tf('apply', 'names.tfplan', code=1, error='Bonez skill is managed in a repository')
    assert app.rows == before
    main.write_text(config)

    # A failed lookup only warns. The conditional create still decides, for a free name and for a taken one.
    unchecked = 'Bonez skill name not checked'
    app.gateway_404 = 'GET'
    tf('plan', '-out=names.tfplan', error=unchecked)
    tf('apply', 'names.tfplan', error=unchecked)
    app.gateway_404 = None
    assert NAME in app.rows and tf('state', 'list').split() == [ADDRESS]
    tf('destroy', '-auto-approve')
    app.rows[NAME] = editable(NAME, 'taken-id')
    taken = deepcopy(app.rows)
    app.gateway_404 = 'GET'
    tf('apply', '-auto-approve', code=1, error='HTTP 412')
    app.gateway_404 = None
    assert app.rows == taken and not tf('state', 'list').strip()
    del app.rows[NAME]
    assert app.rows == before

    # The same name in another workspace warns, and the warning names that workspace.
    app.other_rows[NAME] = editable(NAME, 'other-id')
    other = deepcopy(app.other_rows)
    assert 'exists in organization ws-456' in tf('plan', token='fixture-other', error=exists)
    assert app.other_rows == other and app.rows == before
    del app.other_rows[NAME]

    # A saved plan applied with another workspace's credentials names the mismatch, even if the name is taken there.
    tf('plan', '-out=names.tfplan')
    app.other_rows[NAME] = editable(NAME, 'other-id') | dict(read_only=True)
    other = deepcopy(app.other_rows)
    mismatch = ' '.join(tf('apply', 'names.tfplan', token='fixture-other', code=1).replace('│', ' ').split())
    assert 'in organization ws-456' in mismatch and 'restore the original credentials' in mismatch
    assert app.other_rows == other and app.rows == before
    del app.other_rows[NAME]

    # An editable clash plans with a warning. Apply fails with HTTP 412 and leaves the remote skill alone.
    app.rows[NAME] = editable(NAME, 'editable-id')
    before = deepcopy(app.rows)
    assert 'exists in organization ws-123' in tf('plan', '-out=names.tfplan', error=exists)
    tf('apply', 'names.tfplan', code=1, error='HTTP 412')
    assert app.rows == before and not tf('state', 'list').strip()

    # A skill created after planning fails the write with HTTP 412.
    competing = app.rows.pop(NAME)
    tf('plan', '-out=names.tfplan')
    app.rows[NAME] = competing
    tf('apply', 'names.tfplan', code=1, error='HTTP 412')
    assert app.rows == before

    # A name from a data source is known during plan, so the same warning appears there.
    main.write_text(config.replace(f'"{NAME}"', 'data.bonez_skill.lookup.name')
                    + f'\ndata "bonez_skill" "lookup" {{ name = "{NAME}" }}\n')
    assert exists in tf('plan', error=exists)
    tf('apply', '-auto-approve', code=1, error='HTTP 412')
    assert app.rows == before
    main.write_text(config)

    imported = module / 'import.tf'
    imported.write_text(f'import {{\n  to = {ADDRESS}\n  id = "{NAME}"\n}}\n')
    assert exists not in tf('apply', '-auto-approve', token='fixture-reader')
    imported.unlink()
    assert exists not in tf('plan', '-detailed-exitcode')
    assert app.rows == before

    body = module / 'review.md'
    body.write_text('Check the rollout plan.')
    assert exists not in tf('plan', '-detailed-exitcode', code=2)
    tf('apply', '-auto-approve')
    assert app.rows[NAME]['spec']['body'] == 'Check the rollout plan.'

    # A lookup failure after the delete half of a replacement must not stop the create.
    prior = app.rows[NAME]['id']
    tf('plan', f'-replace={ADDRESS}', '-out=names.tfplan')
    app.gateway_404 = 'GET'
    tf('apply', 'names.tfplan')
    app.gateway_404 = None
    assert app.rows[NAME]['id'] != prior and tf('state', 'list').split() == [ADDRESS]
    tf('plan', '-detailed-exitcode')

    # -replace shows no warning, because Terraform Core drops warnings from the replacement plan call.
    # A tainted skill warns, and both succeed.
    for option in ('-refresh=true', '-refresh=false'):
        prior = app.rows[NAME]['id']
        assert exists not in tf('apply', '-auto-approve', f'-replace={ADDRESS}', option)
        assert app.rows[NAME]['id'] != prior
    for option in ('-refresh=true', '-refresh=false'):
        prior = app.rows[NAME]['id']
        tf('taint', ADDRESS)
        assert exists in tf('plan', option, error=exists)
        tf('apply', '-auto-approve', option)
        assert app.rows[NAME]['id'] != prior
    tf('plan', '-detailed-exitcode')

    moved = module / 'moved.tf'
    moved.write_text('moved {\n  from = bonez_skill.review\n  to   = bonez_skill.moved\n}\n')
    main.write_text(config.replace('"review" {', '"moved" {'))
    tf('apply', '-auto-approve')
    tf('taint', 'bonez_skill.moved')
    tf('destroy', '-auto-approve')
    assert NAME not in app.rows
    moved.unlink()
    main.write_text(config)

    # create_before_destroy: the new create fails with HTTP 412 and the old object stays current.
    tf('apply', '-auto-approve')
    main.write_text(config.rstrip().removesuffix('}') + '  lifecycle {\n    create_before_destroy = true\n  }\n}\n')
    # That also holds when the name lookup fails during apply.
    prior = app.rows[NAME]
    for fault in (None, 'GET'):
        tf('plan', f'-replace={ADDRESS}', '-out=names.tfplan')
        app.gateway_404 = fault
        tf('apply', 'names.tfplan', code=1, error='HTTP 412')
        app.gateway_404 = None
        assert app.rows[NAME] == prior
        resources = json.loads((module / 'terraform.tfstate').read_text())['resources']
        instances = [i for r in resources for i in r['instances']]
        assert [(i.get('deposed'), i['attributes']['id']) for i in instances] == [(None, prior['id'])]
        tf('plan', '-detailed-exitcode')
    main.write_text(config)
    tf('destroy', '-auto-approve')
    assert NAME not in app.rows

    # An editable clash in config does not block destroy. A repository-managed name still does.
    tf('apply', '-auto-approve')
    app.rows['other-skill'] = editable('other-skill', 'other-skill-id')
    main.write_text(config + skill_block('dup', 'other-skill'))
    tf('destroy', '-auto-approve')
    assert NAME not in app.rows and 'other-skill' in app.rows
    main.write_text(config)
    tf('apply', '-auto-approve')
    main.write_text(config + skill_block('dup', 'from-repo'))
    tf('destroy', '-auto-approve', code=1, error='Bonez skill is managed in a repository')
    assert NAME in app.rows

    # Both documented ways out work: skip the refresh, or remove the block.
    managed = deepcopy(app.rows['from-repo'])
    tf('destroy', '-auto-approve', '-refresh=false')
    assert NAME not in app.rows and app.rows['from-repo'] == managed
    main.write_text(config)
    tf('apply', '-auto-approve')
    main.write_text(config + skill_block('dup', 'from-repo'))
    tf('destroy', '-auto-approve', code=1, error='Bonez skill is managed in a repository')
    main.write_text(config)
    tf('destroy', '-auto-approve')
    assert NAME not in app.rows
    del app.rows['other-skill']

    # Two blocks with one name both pass the lookup at plan. The second create fails with HTTP 412.
    main.write_text(config + skill_block('twin', NAME))
    tf('apply', '-auto-approve', '-parallelism=1', code=1, error='HTTP 412')
    main.write_text(config)
    tf('destroy', '-auto-approve')
    assert NAME not in app.rows and not tf('state', 'list').strip()
    print('ok: create a skill with a repository-managed name fails at plan, and an editable clash warns and fails with HTTP 412')


def check_rig_schema(app):
    # Verify both endpoints, including direct writes that never went through plan.
    main = dict(model='fixture/primary')
    helper = dict(name='helper', model='fixture/secondary', use_when='Review')
    bad_slots = [dict(timeout_seconds=0), dict(timeout_seconds=True), dict(timeout_seconds=3601),
                 dict(typo=True), dict(effort='invalid'), dict(fallback=['bad/route'])]
    invalid = [dict(main=main | extra) for extra in bad_slots]
    invalid += [dict(name='x' * 81), dict(helpers=[helper | dict(name='Bad Name')]),
                dict(helpers=[helper | dict(model='bad/route')]), dict(helpers=[helper] * 9),
                dict(effort_rules=[dict(effort='auto', use_when='Review')])]
    local = build_opener(ProxyHandler({}))
    url = f'http://127.0.0.1:{app.server_port}/api/v1alpha1/rigs/schema-check'
    headers = {'Authorization': 'Bearer fixture-admin', 'X-Bonez-Expected-Org': 'ws-123',
               'Content-Type': 'application/json'}
    baseline = dict(name='Review', main=main, helpers=[helper], effort_rules=[dict(effort='high', use_when='Review')])
    version = app.rigs.config_version
    with local.open(Request(url + '/validate', json.dumps(baseline).encode(), headers), timeout=5) as response:
        assert response.status == 200
    for patch in invalid:
        data = json.dumps(baseline | patch).encode()
        for method, endpoint in [('POST', url + '/validate'), ('PUT', url)]:
            request = Request(endpoint, data, headers, method=method)
            if method == 'PUT':
                request.add_header('If-None-Match', '*')
            try:
                with local.open(request, timeout=5):
                    raise AssertionError(f'{method} accepted {patch}')
            except HTTPError as error:
                assert error.code == 422, (patch, error.code)
    assert 'schema-check' not in app.rigs.rows and app.rigs.config_version == version
    print('ok: rig schema constraints and synthetic routes on validate and write')


def check_rig(app, module, tf):
    rigs = app.rigs
    key = 'review-rig'
    address = 'bonez_rig.review'
    main = module / 'main.tf'
    original = main.read_text()

    def state():
        return json.loads(tf('show', '-json'))['values']['root_module']['resources'][0]['values']

    def plan(*options):
        tf('plan', '-detailed-exitcode', '-out=rig.tfplan', *options, code=2)
        return json.loads(tf('show', '-json', 'rig.tfplan'))['resource_changes'][0]['change']

    tf('init')
    tf('validate')
    main.write_text(original.replace('fixture/primary', 'invalid/route'))
    tf('plan', code=1, error='HTTP 422')
    main.write_text(original)
    create = plan()
    assert create['after']['organization_id'] == 'ws-123' and create['actions'] == ['create']
    assert rigs.requests == ['POST', 'POST'] and key not in rigs.rows
    rows, other = deepcopy(rigs.rows), deepcopy(app.other_rigs.rows)
    output = tf('apply', 'rig.tfplan', token='fixture-other', code=1, error='Provider produced inconsistent final plan')
    assert '.organization_id' in output, output
    # Terraform plans again during apply, so the other organization only validates the specification. Nothing is written.
    assert rigs.rows == rows and app.other_rigs.rows == other and app.other_rigs.requests == ['POST']
    app.other_rigs.requests.clear()
    plan()
    check_rig_schema(app)
    tf('apply', 'rig.tfplan')
    first = state()
    assert first['rig_id'] == key and first['ready'] and first['blocked_models'] == []
    tf('plan', '-detailed-exitcode')
    tf('plan', token='fixture-other', code=1, error='Bonez organization changed')
    main.write_text(original.replace('fixture/primary', 'fixture/secondary'))
    assert plan()['actions'] == ['update']
    tf('apply', 'rig.tfplan', token='fixture-other', code=1, error='Bonez organization changed')
    assert not app.other_rigs.requests and state() == first
    plan()
    rigs.config_version += 1  # unrelated Settings edit expires the planned ETag
    puts = rigs.requests.count('PUT')
    tf('apply', 'rig.tfplan', code=1, error='HTTP 412')
    assert rigs.requests.count('PUT') == puts + 1 and state() == first
    assert rigs.rows[key]['spec']['main']['model'] == 'fixture/primary'
    tf('apply', '-auto-approve')
    updated = state()
    assert updated['etag'] != first['etag'] and rigs.rows[key]['spec']['main']['model'] == 'fixture/secondary'
    print('ok: rig validation, create, empty plan, workspace binding, stale plan and update')

    tf('state', 'rm', address)
    tf('import', address, 'default', code=1, error='Read-only Bonez rig')
    tf('apply', '-auto-approve', code=1, error='HTTP 412')
    tf('import', address, key)
    assert state()['etag'] == updated['etag'] and state()['organization_id'] == 'ws-123'
    tf('plan', '-detailed-exitcode')  # import includes expanded defaults and different JSON ordering
    rigs.rows[key]['spec']['name'] = 'Changed outside Terraform'
    rigs.config_version += 1
    change = plan()
    assert change['actions'] == ['update']
    assert json.loads(change['before']['spec_json'])['name'] == 'Changed outside Terraform'
    tf('apply', 'rig.tfplan')
    assert rigs.rows[key]['spec']['name'] == 'Review'
    tf('plan', '-detailed-exitcode')
    prior = state()
    app.gateway_404 = 'GET'
    tf('apply', '-refresh-only', '-auto-approve', code=1, error='HTTP 404')
    app.gateway_404 = None
    assert state() == prior
    plan('-destroy')
    rigs.config_version += 1
    tf('apply', 'rig.tfplan', code=1, error='HTTP 412')
    assert state() == prior and rigs.requests.count('DELETE') == 1
    rigs.referenced.add(key)
    tf('destroy', '-auto-approve', code=1, error='existing references')
    assert state()['rig_id'] == key and key in rigs.rows and rigs.requests.count('DELETE') == 2
    rigs.referenced.clear()
    tf('destroy', '-auto-approve')
    assert key not in rigs.rows and not tf('state', 'list').strip()
    print('ok: rig import, built-in protection, drift, gateway 404, stale and referenced deletes, destroy')


def check_workspace_binding(app, tf, plan, state, body, prior):
    tf('plan', token='fixture-other', code=1, error='Bonez organization changed')
    assert state()[ADDRESS] == prior
    body.write_text('Do not apply in another workspace.')
    plan()
    tf('apply', 'change.tfplan', token='fixture-other', code=1, error='Bonez organization changed')
    assert state()[ADDRESS] == prior
    body.write_text(prior['body'])
    plan('-destroy')
    tf('apply', 'change.tfplan', token='fixture-other', code=1, error='Bonez organization changed')
    assert state()[ADDRESS] == prior and app.other_skill_requests == 0
    assert not app.other_rows and app.rows[NAME]['spec']['body'] == prior['body']

    app.gateway_404 = 'GET'
    tf('apply', '-refresh-only', '-auto-approve', code=1, error='did not confirm skill absence')
    assert state()[ADDRESS] == prior
    app.gateway_404 = 'DELETE'
    plan('-destroy')
    tf('apply', 'change.tfplan', code=1, error='did not confirm skill absence')
    assert state()[ADDRESS] == prior and NAME in app.rows
    app.gateway_404 = None
    print('ok: workspace-bound refresh and saved create/update/delete, gateway 404 preserves state')


def check_discovery(app, module, tf):
    tf('init')
    tf('validate')
    tf('plan', '-out=baseline.tfplan')
    plan = json.loads(tf('show', '-json', 'baseline.tfplan'))
    assert not plan.get('resource_changes')
    assert plan['planned_values']['outputs']['baseline']['value'] == {
        'workspace': dict(id='ws-123', slug='example'),
        'agent': dict(handle='reviewer', display_name='Reviewer', version=3),
        'loop': dict(name='demo-review', state='active', revision=4),
        'rig': dict(id='default', name='Standard', builtin=True, ready=True),
        'env': dict(name='dev', state='ready', enabled=True, shared=False),
        'runner': dict(id='runner1', name='Runner', tag='build', status='online'),
        'plugin': dict(name='review', active=True, version_count=2),
    }
    tf('apply', 'baseline.tfplan')
    tf('plan', '-detailed-exitcode')
    print('ok: reader-only workspace, paginated agent and loop, rig, environment, runner and plugin')

    (module / 'draft.tf').write_text('data "bonez_loop" "draft" { name = "demo-draft" }')
    tf('apply', '-auto-approve')
    resources = json.loads(tf('show', '-json'))['values']['root_module']['resources']
    assert next(r for r in resources if r['address'] == 'data.bonez_loop.draft')['values']['revision'] is None
    tf('plan', token='invalid', code=1, error='HTTP 401')
    plugin = app.pages['plugins', None]['items'][1]
    plugin['name'] = 'Review'
    tf('plan', code=1, error='No visible match')
    plugin['name'] = 'review'
    agents = app.pages['agents', None]
    agents['items'].append(dict(handle='reviewer', display_name='Duplicate', version=1))
    tf('plan', code=1, error='Multiple visible matches')
    agents['items'].pop()
    last = app.pages['agents', agents['next_cursor']]
    last['next_cursor'] = agents['next_cursor']
    tf('plan', code=1, error='repeated cursor')
    last['next_cursor'] = None
    pages = deepcopy(app.pages)
    # One source per module, so that the single API read is the one that the fixture edits.
    for kind, key, name, fields in (
            ('agent', 'handle', 'reviewer', ('display_name', 'version')),
            ('loop', 'name', 'demo-review', ('state',)),
            ('rig', 'name', 'Standard', ('id', 'builtin', 'ready')),
            ('environment', 'name', 'dev', ('state', 'enabled', 'shared')),
            ('runner', 'name', 'Runner', ('id', 'tag', 'status')),
            ('plugin', 'name', 'review', ('active', 'version_count'))):
        single = module.parent / f'discovery-{kind}'
        single.mkdir()
        (single / 'main.tf').write_text((module / 'main.tf').read_text().split('# Read one')[0]
                                        + f'data "bonez_{kind}" "one" {{ {key} = "{name}" }}\n')
        run = partial(tf, cwd=single)
        run('init')

        def edit(match, change):
            def reply(value):
                value = deepcopy(value)
                for item in value['items']:
                    if (item[key] == name) == match:
                        change(item)
                return value
            # Put the target on the first page, because only the next reply is edited.
            if (f'{kind}s', None) in app.pages:
                app.pages[f'{kind}s', None] = dict(
                    items=[i for (r, _), page in pages.items() if r == f'{kind}s' for i in page['items']],
                    next_cursor=None)
            app.edit_next, app.edit_reply = 'GET', reply

        for field in fields:
            edit(True, lambda item: item.pop(field))
            # Terraform wraps long diagnostics, so compare without line breaks.
            output = ' '.join(run('plan', code=1, error=f'Cannot read Bonez {kind}').replace('\u2502', ' ').split())
            assert f'The API returned the {kind} without the required `{field}` field.' in output, output
            edit(False, lambda item: item.pop(field))
            run('plan')
        app.pages = deepcopy(pages)
    print('ok: each lookup names a required field that its match omits, and ignores other items')
    del app.pages['loops', None]['items'][0]['revision']
    tf('plan', code=1, error='without the required')
    app.pages = deepcopy(pages)
    for kind in ('agents', 'loops'):
        endless_pages(app, kind)
        tf('plan', code=1, error='limit of 1,000 pages')
        app.pages = deepcopy(pages)
    print('ok: unpublished and missing revision, denied reads, exact matching, cross-page ambiguity, cursor loop '
          'and page limit')


def check_inventory(app, module, tf):
    main = module / 'main.tf'
    example = main.read_text()
    # The example outputs maps, which hide order. Output the lists too, so that order and emptiness show.
    (module / 'lists.tf').write_text('output "lists" {\n  value = {\n    agents = data.bonez_agents.all.agents\n'
                                     '    loops  = data.bonez_loops.all.loops\n  }\n}\n')
    agents = [dict(handle='assistant', display_name='reviewer', version=1),
              dict(handle='reviewer', display_name='Reviewer', version=3)]
    loops = [dict(name='demo-draft', state='draft', revision=None),
             dict(name='demo-review', state='active', revision=4)]
    pages = deepcopy(app.pages)
    cursors = {kind: app.pages[kind, None]['next_cursor'] for kind in ('agents', 'loops')}

    def planned(*options, **kwargs):
        tf('plan', '-out=inventory.tfplan', *options, **kwargs)
        plan = json.loads(tf('show', '-json', 'inventory.tfplan'))
        assert not plan.get('resource_changes')
        return {name: output['value'] for name, output in plan['planned_values']['outputs'].items()}

    def expected(organization, agents, loops):
        return dict(inventory=dict(organization_id=organization, agents={a['handle']: a for a in agents},
                                   loops={l['name']: l for l in loops}),
                    lists=dict(agents=agents, loops=loops))

    tf('init')
    tf('validate')
    sent = len(app.page_requests)
    assert planned() == expected('ws-123', agents, loops)
    for kind, cursor in cursors.items():
        assert {('ws-123', kind, None), ('ws-123', kind, cursor)} <= set(app.page_requests[sent:])
    tf('apply', 'inventory.tfplan')
    tf('plan', '-detailed-exitcode')
    for kind, cursor in cursors.items():
        first, last = app.pages[kind, None], app.pages[kind, cursor]
        first['items'], last['items'] = last['items'], first['items']
    tf('plan', '-detailed-exitcode')
    app.pages.update(deepcopy(pages))
    print('ok: agent and loop inventory follows pages, sorts and plans no changes when pages are reordered')

    for kind in cursors:
        app.pages[kind, None] = dict(items=[], next_cursor=None)
    assert planned() == expected('ws-123', [], [])
    app.pages.update(deepcopy(pages))

    assert planned(token='fixture-other') == expected(
        'ws-456', app.other_pages['agents', None]['items'], app.other_pages['loops', None]['items'])
    print('ok: empty inventory is an empty list, and another organization lists only its own objects')

    for kind, cursor in cursors.items():
        # One source per module, so that one error cannot hide the other.
        single = module.parent / f'inventory-{kind}'
        single.mkdir()
        config = example.split('data "bonez_agents"')[0] + f'data "bonez_{kind}" "all" {{}}\n'
        (single / 'main.tf').write_text(config)
        run = partial(tf, cwd=single)
        failed = f'Cannot read Bonez {kind}'
        run('init')
        run('plan')
        run('plan', token='invalid', code=1, error='HTTP 401')
        for fault, status in (((kind, None), 403), ((kind, cursor), 403), ((kind, None), 404)):
            app.page_faults = {fault: (status, 'denied')}
            output = run('plan', code=1, error=failed)
            assert f'HTTP {status}' in output, output
        app.page_faults = {}
        app.pages[kind, cursor]['next_cursor'] = cursor
        output = run('plan', code=1, error=failed)
        assert 'repeated cursor' in output, output
        app.pages.update(deepcopy(pages))
        endless_pages(app, kind)
        sent = len(app.page_requests)
        output = run('plan', code=1, error=failed)
        assert 'limit of 1,000 pages' in output, output
        assert len(app.page_requests) - sent == 1000
        app.pages = deepcopy(pages)
        if kind == 'loops':
            del app.pages[kind, cursor]['items'][0]['revision']
            output = run('plan', code=1, error=failed)
            assert 'without the required' in output, output
            app.pages = deepcopy(pages)
        assert 'provider "bonez" {}' in config
        (single / 'main.tf').write_text(
            config.replace('provider "bonez" {}', 'provider "bonez" {\n  organization_id = "ws-123"\n}'))
        run('plan')
        sent = len(app.page_requests)
        run('plan', token='fixture-other', code=1, error='Bonez organization mismatch')
        assert len(app.page_requests) == sent
    print('ok: denied reads, a repeated cursor, the page limit, a missing revision and another organization fail '
          'the inventory instead of emptying it')
