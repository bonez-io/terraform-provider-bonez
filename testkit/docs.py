# Copyright (c) 2026 Bonez and contributors
# SPDX-License-Identifier: MPL-2.0

"""Generate docs/ from the provider schema, templates/ and examples/.

Usage: python3 testkit/docs.py [--check]
--check writes nothing to the repository and fails if docs/ is stale.
"""

import difflib
import json
import os
import shutil
import subprocess
import sys
from pathlib import Path
from tempfile import TemporaryDirectory

from terraform import ROOT, copy_example

SOURCE = 'registry.terraform.io/bonez-io/bonez'


def run(*args, cwd=ROOT, env=None):
    result = subprocess.run([str(a) for a in args], cwd=cwd, env=env, text=True, stdout=subprocess.PIPE,
                            stderr=subprocess.PIPE, timeout=600)
    if result.returncode:
        raise SystemExit(f'{" ".join(map(str, args))}: exit {result.returncode}\n{result.stdout}{result.stderr}')
    return result.stdout


def export_schema(work, env):
    """Build the provider into a temporary filesystem mirror and ask Terraform for its schema."""
    target = run('go', 'env', 'GOOS', 'GOARCH').split()
    mirror = work / 'mirror'
    binary = mirror / SOURCE / '0.0.1' / '_'.join(target) / 'terraform-provider-bonez_v0.0.1'
    run('go', 'build', '-o', binary, '.')
    config = work / 'terraform.rc'
    config.write_text('provider_installation {\n  filesystem_mirror { path = ' + json.dumps(str(mirror)) + ' }\n}\n')
    env = dict(env, TF_CLI_CONFIG_FILE=str(config), TF_INPUT='0', CHECKPOINT_DISABLE='1')
    module = copy_example('skill', work / 'module')
    run('terraform', 'init', cwd=module, env=env)
    schema = json.loads(run('terraform', 'providers', 'schema', '-json', cwd=module, env=env))
    # tfplugindocs looks the provider up by its short name.
    schema['provider_schemas'] = {'bonez': schema['provider_schemas'][SOURCE]}
    path = work / 'schema.json'
    path.write_text(json.dumps(schema))
    return path


def generate(work):
    """Return the freshly generated docs directory inside work."""
    env = {k: v for k, v in os.environ.items() if not k.startswith(('TF_', 'BONEZ_'))}
    schema = export_schema(work, env)
    tool = work / 'tfplugindocs'
    run('go', '-C', 'tools', 'build', '-o', tool, 'github.com/hashicorp/terraform-plugin-docs/cmd/tfplugindocs')
    site = work / 'site'
    for name in ('templates', 'examples'):
        shutil.copytree(ROOT / name, site / name, ignore=shutil.ignore_patterns('.*'))
    for command in ('generate', 'validate'):
        run(tool, command, '--provider-name', 'bonez', '--providers-schema', schema, cwd=site, env=env)
    return site / 'docs'


def read_tree(root):
    """Map each file under root to its contents, ignoring dotfiles such as .DS_Store."""
    files = {p.relative_to(root): p for p in root.rglob('*') if p.is_file()}
    return {name.as_posix(): p.read_bytes() for name, p in files.items()
            if not any(part.startswith('.') for part in name.parts)}


def replace_docs(fresh):
    """Copy next to docs/ first, then swap by rename, so that a failure keeps the old docs/."""
    docs = ROOT / 'docs'
    with TemporaryDirectory(dir=ROOT, prefix='.docs-') as tmp:
        new, old = Path(tmp) / 'new', Path(tmp) / 'old'
        shutil.copytree(fresh, new)
        if docs.exists():
            docs.rename(old)
        try:
            new.rename(docs)
        except BaseException:
            if old.exists():
                old.rename(docs)
            raise


def check(fresh):
    want, have = read_tree(fresh), read_tree(ROOT / 'docs')
    stale = []
    for name in sorted(want.keys() | have.keys()):
        if want.get(name) == have.get(name):
            continue
        state = 'missing' if name not in have else 'extra' if name not in want else 'changed'
        stale.append(f'{state}: docs/{name}')
        old, new = (tree.get(name, b'').decode('utf-8', 'replace').splitlines(True) for tree in (have, want))
        sys.stdout.writelines(difflib.unified_diff(old, new, f'docs/{name}', f'generated/{name}'))
    if stale:
        raise SystemExit('stale docs, run python3 testkit/docs.py:\n' + '\n'.join(stale))
    print(f'ok: {len(want)} files in docs/ are up to date')


def main():
    if sys.argv[1:] not in ([], ['--check']):
        raise SystemExit('usage: python3 testkit/docs.py [--check]')
    with TemporaryDirectory() as tmp:
        fresh = generate(Path(tmp))
        if sys.argv[1:]:
            check(fresh)
            return
        replace_docs(fresh)
    print(f'ok: wrote {len(read_tree(ROOT / "docs"))} files to docs/')


if __name__ == '__main__':
    main()
