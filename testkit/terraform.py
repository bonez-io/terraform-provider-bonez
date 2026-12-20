"""Exercise the built plugin via Terraform CLI, never a registry or a live workspace."""

import json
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

        def tf(*args, code=0, token='fixture-admin', error=None):
            result = subprocess.run(['terraform', *args], cwd=module, env=dict(cli_env, BONEZ_TOKEN=token),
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

        tf('init')
        tf('validate')
        tf('apply', '-auto-approve')
        tf('plan', '-detailed-exitcode')
        saved = state()
        first = saved[ADDRESS]
        assert first == saved['data.bonez_skill.saved'] and first['revision'] == 1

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
