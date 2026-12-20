"""Exercise the built plugin via Terraform CLI, never a registry or a live workspace."""

import json
from functools import partial
from pathlib import Path
import shutil
import subprocess
from tempfile import TemporaryDirectory

ROOT = Path(__file__).resolve().parents[1]
ADDRESS = 'bonez_skill.review'
NAME = 'review-proposal'


def check_provider(app, env):
    with TemporaryDirectory() as tmp:
        work = Path(tmp)
        module = work / 'skill'
        module.mkdir()
        for file in ('main.tf', 'review.md'):
            shutil.copy(ROOT / 'examples/skill' / file, module)

        # Install only the local binary. Isolate CLI flags, state, credentials and plugins.
        target = subprocess.check_output(['go', 'env', 'GOOS', 'GOARCH'], text=True).split()
        mirror = work / 'mirror'
        binary = mirror / 'registry.terraform.io/bonez-io/bonez/0.0.1' / '_'.join(target) / 'terraform-provider-bonez_v0.0.1'
        subprocess.run(['go', 'build', '-o', binary, '.'], cwd=ROOT, check=True)
        config = work / 'terraform.rc'
        config.write_text('provider_installation {\n  filesystem_mirror { path = ' + json.dumps(str(mirror)) + ' }\n}\n')
        cli_env = {k: v for k, v in env.items() if not k.startswith('TF_')}
        cli_env.update(TF_CLI_CONFIG_FILE=str(config), TF_INPUT='0', CHECKPOINT_DISABLE='1')

        def tf(*args, code=0, token='fixture-admin', error=None, cwd=module):
            result = subprocess.run(['terraform', *args], cwd=cwd, env=dict(cli_env, BONEZ_TOKEN=token),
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

        rig = work / 'rig'
        rig.mkdir()
        shutil.copy(ROOT / 'examples/rig/main.tf', rig)
        check_rig(app, rig, partial(tf, cwd=rig))

        discovery = work / 'discovery'
        discovery.mkdir()
        shutil.copy(ROOT / 'examples/discovery/main.tf', discovery)
        check_discovery(app, discovery, partial(tf, cwd=discovery, token='fixture-reader'))

        tf('init')
        tf('validate')
        assert plan()['after']['workspace_id'] == 'ws-123'
        tf('apply', 'change.tfplan', token='fixture-other', code=1)
        assert not app.other_rows and NAME not in app.rows and app.other_skill_requests == 0
        tf('apply', '-auto-approve')
        tf('plan', '-detailed-exitcode')
        saved = state()
        first = saved[ADDRESS]
        assert first == saved['data.bonez_skill.saved'] and first['revision'] == 1
        assert first['workspace_id'] == 'ws-123'

        body = module / 'review.md'
        body.write_text('Review the rollout plan.')
        change = plan()
        assert change['actions'] == ['update']
        assert change['after_unknown']['etag'] and change['after_unknown']['revision']
        tf('apply', 'change.tfplan')
        updated = state()[ADDRESS]
        assert updated['id'] == first['id'] and updated['revision'] == 2
        assert updated['etag'] != first['etag'] and updated['body'] == body.read_text()
        print('ok: CLI create, lookup, empty plan and in-place update')

        # Import into empty state. Omit the example output: CLI import only writes resources.
        main = module / 'main.tf'
        resource_config = main.read_text().split('data "bonez_skill"')[0]
        main.write_text(resource_config.replace(NAME, 'Invalid Name'))
        tf('validate', code=1, error='Invalid skill attribute')
        main.write_text(resource_config.replace('Review an engineering proposal', ' untrimmed'))
        tf('validate', code=1, error='Invalid skill attribute')
        main.write_text(resource_config)
        (module / 'terraform.tfstate').unlink()
        tf('import', ADDRESS, 'from-repo', code=1, error='Read-only Bonez skill')
        tf('import', ADDRESS, NAME)
        assert state()[ADDRESS] == updated
        check_workspace_binding(app, tf, plan, state, body, updated)
        tf('plan', '-detailed-exitcode')
        tf('plan', token='invalid', code=1, error='HTTP 401')
        tf('destroy', '-auto-approve', token='fixture-reader', code=1, error='HTTP 403')
        assert state()[ADDRESS] == updated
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
        assert state()[ADDRESS] == prior
        row['read_only'] = False
        plan('-destroy')
        row['id'] = 'replacement-id'
        tf('apply', 'change.tfplan', code=1, error='HTTP 412')
        tf('plan', code=1, error='Bonez skill was replaced')
        assert state()[ADDRESS] == prior and app.rows[NAME]['id'] == 'replacement-id'
        tf('state', 'rm', ADDRESS)
        tf('apply', '-auto-approve', code=1, error='HTTP 412')
        tf('import', ADDRESS, NAME)
        assert state()[ADDRESS]['id'] == 'replacement-id'
        del app.rows[NAME]
        assert plan()['actions'] == ['create']
        tf('apply', 'change.tfplan')
        main.write_text(resource_config.replace(NAME, 'renamed'))
        assert plan()['actions'] == ['delete', 'create']
        tf('apply', 'change.tfplan')
        assert NAME not in app.rows and 'renamed' in app.rows
        tf('destroy', '-auto-approve')
        assert 'renamed' not in app.rows and not tf('state', 'list').strip()
        print('ok: stale delete, identity guard, create conflict, reimport, missing resource, rename and destroy')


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
    assert create['after']['workspace_id'] == 'ws-123' and create['actions'] == ['create']
    assert rigs.requests == ['POST', 'POST'] and key not in rigs.rows
    tf('apply', 'rig.tfplan')
    first = state()
    assert first['rig_id'] == key and first['ready'] and first['blocked_models'] == []
    tf('plan', '-detailed-exitcode')
    tf('plan', token='fixture-other', code=1, error='Bonez workspace changed')
    main.write_text(original.replace('fixture/primary', 'fixture/secondary'))
    assert plan()['actions'] == ['update']
    tf('apply', 'rig.tfplan', token='fixture-other', code=1, error='Bonez workspace changed')
    assert not app.other_rigs.requests and state() == first
    plan()
    rigs.config_version += 1  # unrelated Settings edit expires the planned ETag
    puts = rigs.requests.count('PUT')
    tf('apply', 'rig.tfplan', code=1, error='HTTP 409')
    assert rigs.requests.count('PUT') == puts + 1 and state() == first
    assert rigs.rows[key]['spec']['main']['model'] == 'fixture/primary'
    tf('apply', '-auto-approve')
    updated = state()
    assert updated['etag'] != first['etag'] and rigs.rows[key]['spec']['main']['model'] == 'fixture/secondary'
    print('ok: rig validation, create, empty plan, workspace binding, stale plan and update')

    tf('state', 'rm', address)
    tf('import', address, 'default', code=1, error='Read-only Bonez rig')
    tf('apply', '-auto-approve', code=1, error='HTTP 409')
    tf('import', address, key)
    assert state()['etag'] == updated['etag'] and state()['workspace_id'] == 'ws-123'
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
    tf('apply', 'rig.tfplan', code=1, error='HTTP 409')
    assert state() == prior and rigs.requests.count('DELETE') == 1
    rigs.referenced.add(key)
    tf('destroy', '-auto-approve', code=1, error='existing references')
    assert state()['rig_id'] == key and key in rigs.rows and rigs.requests.count('DELETE') == 2
    rigs.referenced.clear()
    tf('destroy', '-auto-approve')
    assert key not in rigs.rows and not tf('state', 'list').strip()
    print('ok: rig import, built-in protection, drift, gateway 404, stale and referenced deletes, destroy')


def check_workspace_binding(app, tf, plan, state, body, prior):
    tf('plan', token='fixture-other', code=1, error='Bonez workspace changed')
    assert state()[ADDRESS] == prior
    body.write_text('Do not apply in another workspace.')
    plan()
    tf('apply', 'change.tfplan', token='fixture-other', code=1, error='Bonez workspace changed')
    assert state()[ADDRESS] == prior
    body.write_text(prior['body'])
    plan('-destroy')
    tf('apply', 'change.tfplan', token='fixture-other', code=1, error='Bonez workspace changed')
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
    print('ok: unpublished revision, denied reads, exact matching, cross-page ambiguity and cursor loop')
