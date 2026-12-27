# Copyright (c) 2026 Bonez and contributors
# SPDX-License-Identifier: MPL-2.0

"""Check bonez_skill once against a dedicated sandbox organization. Writes only to skills this run creates.

Needs BONEZ_BASE_URL, BONEZ_ORGANIZATION_ID and BONEZ_TOKEN (or BONEZ_CLIENT_ID and BONEZ_CLIENT_SECRET),
plus the name of an existing repository-managed skill. Prints a Markdown report on stdout.
"""

import argparse
import base64
import hashlib
import json
import os
import re
import secrets
import shutil
import signal
import subprocess
import sys
from datetime import date
from http.client import HTTPException
from pathlib import Path
from tempfile import mkdtemp
from urllib.error import HTTPError
from urllib.parse import urlsplit
from urllib.request import HTTPRedirectHandler, ProxyHandler, Request, build_opener

ROOT = Path(__file__).resolve().parents[1]
LOOPBACK = ('127.0.0.1', '::1', 'localhost')
DESCRIPTION = 'Temporary skill for the live provider check'
SIGNALS = (signal.SIGINT, signal.SIGTERM, signal.SIGHUP)
CHECKS = [
    'An unused name returns HTTP 404 `skill_not_found`',
    'Create, then an empty second plan',
    'Update, then an empty second plan',
    'Delete, gone from Bonez and from state',
    'A repository-managed name fails the plan; the skill is unchanged',
    'An editable name warns; apply fails with HTTP 412; the skill is unchanged',
    'A stale saved update fails with HTTP 412 and keeps the edit',
    'A stale saved destroy fails with HTTP 412 and keeps the skill',
    'Temporary skills deleted (revoking the credential is a manual step)',
]


class Failed(Exception):
    """A failed check. The message holds only fixed text, an HTTP status, an error code or an error title."""


class NoRedirect(HTTPRedirectHandler):
    def redirect_request(self, *args):
        return None  # A redirect would carry the token to another host.


def say(message, stream=None, end='\n'):
    """Print without ever raising: a closed pipe or terminal must not skip the cleanup."""
    stream = stream or sys.stderr
    try:
        print(message, file=stream, end=end, flush=True)
        return True
    except (OSError, ValueError):
        try:  # Later writes and the flush at exit then succeed.
            os.dup2(os.open(os.devnull, os.O_WRONLY), stream.fileno())
        except (OSError, ValueError):
            pass
        return False


def ignore_signals():
    for signum in SIGNALS:
        signal.signal(signum, signal.SIG_IGN)


def interrupt(*_):
    ignore_signals()  # Only the first signal counts, so a second one cannot cut off a write or the cleanup.
    raise KeyboardInterrupt


def without_credentials(env):
    return {k: v for k, v in env.items() if not k.startswith(('TF_', 'BONEZ_'))}


def run(args, cwd=ROOT, env=None, timeout=120):
    # A separate session keeps Ctrl-C away from the child, so a write in progress finishes and its outcome is known.
    with subprocess.Popen(args, cwd=cwd, env=env, text=True, stdin=subprocess.DEVNULL, stdout=subprocess.PIPE,
                          stderr=subprocess.PIPE, start_new_session=True) as process:
        try:
            try:
                return process.communicate(timeout=timeout)[0], process.returncode
            except KeyboardInterrupt:
                say('Interrupted: waiting for the running command, then cleaning up.')
                process.communicate(timeout=timeout)
                raise
        except BaseException:
            if process.poll() is None:
                os.killpg(process.pid, signal.SIGKILL)
            raise


def output(*args, optional=None):
    try:
        text, code = run(args, env={**without_credentials(os.environ), 'CHECKPOINT_DISABLE': '1'}, timeout=600)
    except FileNotFoundError:
        sys.exit(f'Refusing to start: `{args[0]}` is not installed or not on PATH.')
    if code and optional is None:
        sys.exit(f'Refusing to start: `{args[0]} {args[1]}` failed.')
    return optional if code else text.strip()


def code_of(data):
    code = data.get('code') if isinstance(data, dict) else None
    return code if isinstance(code, str) and re.fullmatch('[a-z0-9_]{1,64}', code) else 'without a known code'


def absent(reply):
    return reply[0] == 404 and code_of(reply[1]) == 'skill_not_found'


def expect(ok, expected, reply=None):
    if not ok:
        raise Failed(expected if reply is None else f'{expected}; got HTTP {reply[0]} {code_of(reply[1])}')


def refused(status):
    # A 4xx answer means nothing was written, except 408: a proxy can time out after the write landed.
    return 400 <= status < 500 and status != 408


def errors(diagnostics):
    # Warnings quote statuses too, so only an error can prove that something was refused.
    return [d for d in diagnostics if d['severity'] == 'error']


def first_error(diagnostics):
    """The title and HTTP status of the first error, for the report."""
    for error in errors(diagnostics):
        http = re.search(r'HTTP (\d{3})', error['detail'])
        return f'; Terraform: {error["summary"]}' + (f'; HTTP {http[1]}' if http else '')
    return ''


def expect_412(diagnostics, operation):
    title = f'Cannot {operation} Bonez skill'
    expect(any(d['summary'] == title and 'HTTP 412' in d['detail'] for d in errors(diagnostics)),
           'expected HTTP 412 from apply' + first_error(diagnostics))


class Live:
    def __init__(self, env):
        get = lambda name: env.get(name, '').strip()
        self.origin, self.organization = get('BONEZ_BASE_URL').rstrip('/'), get('BONEZ_ORGANIZATION_ID')
        token, client_id, secret = get('BONEZ_TOKEN'), get('BONEZ_CLIENT_ID'), get('BONEZ_CLIENT_SECRET')
        missing = [name for name, value in [('BONEZ_BASE_URL', self.origin), ('BONEZ_ORGANIZATION_ID', self.organization),
                                            ('BONEZ_TOKEN', token or (client_id and secret))] if not value]
        if missing:
            sys.exit(f'Refusing to start: set {", ".join(missing)}.')
        url = urlsplit(self.origin)
        if not url.hostname or url.username is not None or url.path or url.query or url.fragment:
            sys.exit('Refusing to start: BONEZ_BASE_URL must be an API origin without a path.')
        if url.scheme != 'https' and not (url.scheme == 'http' and url.hostname in LOOPBACK):
            sys.exit('Refusing to start: BONEZ_BASE_URL must use https outside loopback.')
        if token and not re.fullmatch(r'[A-Za-z0-9._~+/-]+=*', token):
            sys.exit('Refusing to start: BONEZ_TOKEN is not a bearer token.')
        self.host = url.netloc
        self.opener = build_opener(NoRedirect, *([ProxyHandler({})] if url.hostname in LOOPBACK else []))
        self.secrets = [value for value in (token, secret, self.organization) if value]
        # The provider gets exactly these settings, never its default gateway.
        self.env = without_credentials(env)
        self.env.update(BONEZ_BASE_URL=self.origin, BONEZ_ORGANIZATION_ID=self.organization)
        self.env.update(dict(BONEZ_TOKEN=token) if token else dict(BONEZ_CLIENT_ID=client_id, BONEZ_CLIENT_SECRET=secret))
        self.token, self.static, self.pair = token, bool(token), (client_id, secret)
        self.owned = {}  # name -> IDs returned by this run's creates; recorded before a create is sent
        self.work = None

    def request(self, method, path, body=None, headers=()):
        request = Request(f'{self.origin}/api/v1alpha1/{path}', data=body, method=method,
                          headers={'Authorization': f'Bearer {self.token}', **dict(headers)})
        try:
            try:
                response = self.opener.open(request, timeout=30)
            except HTTPError as error:
                response = error
            with response:
                raw = response.read()
                try:
                    data = json.loads(raw) if raw else None
                except ValueError:
                    data = None
                return response.status, data, response.headers.get('ETag')
        except (OSError, HTTPException):
            return 0, None, None  # No response: the outcome of a write is unknown.

    def exchange(self):
        """Get a fresh client-credentials token for direct calls. Returns the HTTP status if that fails, else None."""
        if self.static:
            return None
        basic = base64.b64encode(':'.join(self.pair).encode()).decode()
        status, data, _ = self.request('POST', 'oauth/token', b'grant_type=client_credentials', {
            'Authorization': f'Basic {basic}', 'Content-Type': 'application/x-www-form-urlencoded'})
        token = data.get('access_token') if status == 200 and isinstance(data, dict) else None
        if not isinstance(token, str) or not re.fullmatch(r'[A-Za-z0-9._~+/-]+=*', token):
            return status
        self.token = token
        self.secrets.append(token)
        return None

    def login(self):
        status = self.exchange()
        if status is not None:
            sys.exit(f'Refusing to start: the token exchange failed with HTTP {status}.')

    def skill(self, method, name, body=None, etag=None):
        """One direct skill request, never resent. A PUT without an ETag is create-only."""
        headers = {'X-Bonez-Expected-Org': self.organization}
        if method == 'PUT':
            headers['Content-Type'] = 'application/json'
            headers.update({'If-Match': etag} if etag else {'If-None-Match': '*'})
            body = json.dumps(dict(description=DESCRIPTION, body=body)).encode()
        elif method == 'DELETE':
            headers['If-Match'] = etag
        return self.request(method, f'skills/{name}', body, headers)

    def read(self, name):
        reply = self.skill('GET', name)
        status, data, etag = reply
        expect(status == 200 and etag and isinstance(data, dict) and {'id', 'revision', 'read_only', 'spec'} <= set(data),
               'expected to read the skill', reply)
        return dict(id=data['id'], revision=data['revision'], etag=etag, read_only=data['read_only'],
                    text=hashlib.sha256(json.dumps(data['spec'], sort_keys=True).encode()).hexdigest(),
                    body=data['spec'].get('body'))

    def edit(self, name, body):
        current = self.read(name)
        expect(current['id'] in self.owned[name], 'the skill no longer has the ID this run created')
        reply = self.skill('PUT', name, body, current['etag'])
        expect(reply[0] == 200, 'expected the API edit to succeed', reply)
        return self.read(name)

    def prepare(self):
        target = output('go', 'env', 'GOOS', 'GOARCH').split()
        self.work = Path(mkdtemp(prefix='bonez-live-'))
        mirror = self.work / 'mirror'
        binary = mirror / 'registry.terraform.io/bonez-io/bonez/0.0.1' / '_'.join(target) / 'terraform-provider-bonez_v0.0.1'
        output('go', 'build', '-o', str(binary), '.')
        config = self.work / 'terraform.rc'
        config.write_text('provider_installation {\n  filesystem_mirror { path = ' + json.dumps(str(mirror)) + ' }\n}\n')
        self.env.update(TF_CLI_CONFIG_FILE=str(config), TF_INPUT='0', CHECKPOINT_DISABLE='1')

    def tf(self, module, *args, code=0):
        """Run Terraform and require an exit code. Returns the diagnostics of a -json run, which are never wrapped."""
        text, status = run(['terraform', *args], cwd=self.work / module, env=self.env)
        diagnostics = []
        for line in text.splitlines():
            try:
                diagnostics.append(json.loads(line)['diagnostic'])
            except (ValueError, KeyError, TypeError):
                pass
        expect(status == code, f'expected `terraform {args[0]}` to exit {code}, got {status}' + first_error(diagnostics))
        return diagnostics

    def module(self, module, name, body):
        path = self.work / module
        fresh = not path.exists()
        path.mkdir(exist_ok=True)
        (path / 'main.tf').write_text(
            'terraform {\n  required_providers {\n    bonez = { source = "bonez-io/bonez" }\n  }\n}\n\n'
            'provider "bonez" {}\n\n'
            f'resource "bonez_skill" "check" {{\n  name        = {json.dumps(name)}\n'
            f'  description = {json.dumps(DESCRIPTION)}\n  body        = {json.dumps(body)}\n}}\n')
        if fresh:
            self.tf(module, 'init', '-json')

    def state_ids(self, module):
        path = self.work / module / 'terraform.tfstate'
        if not path.exists():
            return []
        return [i['attributes']['id'] for r in json.loads(path.read_text())['resources'] for i in r['instances']]

    def apply(self, module, name, *plan, code=0):
        try:
            diagnostics = self.tf(module, 'apply', '-json', *(plan or ['-auto-approve']), code=code)
        finally:
            self.owned[name].update(self.state_ids(module))
        expect(not any(d['summary'] == 'Bonez skill create confirmed by reading it back' for d in diagnostics),
               'the create returned no usable reply and was only confirmed by reading the skill back')
        return diagnostics

    def create(self, module, name, body):
        self.module(module, name, body)
        self.owned[name] = set()
        try:
            self.apply(module, name)
        except Failed as failure:
            http = re.search(r'HTTP (\d{3})', str(failure))
            if not self.owned[name] and http and refused(int(http[1])):
                del self.owned[name]  # Anything else stays uncertain.
            raise
        expect(self.owned[name], 'expected the created skill in state')

    def created(self, name):
        expect(self.owned.get(name), 'not run: the skill was not created')

    def checks(self, names, repository):
        _, managed, editable, stale = names

        def create():
            self.create('managed', managed, 'First version.')
            self.tf('managed', 'plan', '-json', '-detailed-exitcode')
            saved = self.read(managed)
            expect(saved['id'] in self.owned[managed] and saved['body'] == 'First version.', 'Bonez differs from state')

        def update():
            self.created(managed)
            self.module('managed', managed, 'Second version.')
            self.apply('managed', managed)
            self.tf('managed', 'plan', '-json', '-detailed-exitcode')
            expect(self.read(managed)['body'] == 'Second version.', 'expected the new text in Bonez')

        def delete():
            self.created(managed)
            self.tf('managed', 'destroy', '-json', '-auto-approve')
            reply = self.skill('GET', managed)
            expect(absent(reply), 'expected the skill to be gone', reply)
            expect(not self.state_ids('managed'), 'expected an empty state')

        def repository_clash():
            before = self.read(repository)
            self.module('repository', repository, 'Must never be written.')
            diagnostics = self.tf('repository', 'plan', '-json', code=1)
            expect(any(d['summary'] == 'Bonez skill is managed in a repository' for d in errors(diagnostics)),
                   'expected "Bonez skill is managed in a repository"')
            expect(self.read(repository) == before, 'the repository-managed skill changed')

        def editable_clash():
            self.owned[editable] = set()
            # Hold back Ctrl-C until the new ID is recorded, or cleanup could not tell that this run made the skill.
            mask = signal.pthread_sigmask(signal.SIG_BLOCK, SIGNALS)
            try:
                reply = self.skill('PUT', editable, 'Created through the API.')
                if 200 <= reply[0] < 300 and isinstance(reply[1], dict) and reply[1].get('id'):
                    self.owned[editable].add(reply[1]['id'])
                elif refused(reply[0]):
                    del self.owned[editable]
                expect(reply[0] == 200, 'expected the API create to succeed', reply)
            finally:
                signal.pthread_sigmask(signal.SIG_SETMASK, mask)
            before = self.read(editable)
            self.module('editable', editable, 'Must not replace the skill.')
            diagnostics = self.tf('editable', 'plan', '-json', '-out=clash.tfplan')
            warned = any(d['summary'] == 'Bonez skill already exists' and d['severity'] == 'warning' for d in diagnostics)
            expect_412(self.apply('editable', editable, 'clash.tfplan', code=1), 'create')
            expect(self.read(editable) == before, 'the existing skill changed')
            expect(warned, 'expected the "Bonez skill already exists" warning')

        def stale_write(operation, *options):
            self.tf('stale', 'plan', '-json', '-out=stale.tfplan', *options)
            edited = self.edit(stale, f'Edited through the API{" again" if options else ""}.')
            expect_412(self.apply('stale', stale, 'stale.tfplan', code=1), operation)
            expect(self.read(stale) == edited, 'the edit was not kept')

        def stale_update():
            try:
                self.create('stale', stale, 'First version.')
            except Failed as failure:
                raise Failed(f'stale update not tried: {failure}') from None
            self.module('stale', stale, 'Saved in a plan.')
            stale_write('update')

        def stale_destroy():
            self.created(stale)
            stale_write('delete', '-destroy')

        return [create, update, delete, repository_clash, editable_clash, stale_update, stale_destroy]

    def cleanup(self):
        """Delete what this run created, and only that. Returns the names that need a manual look."""
        left = []
        for name, ids in self.owned.items():
            try:
                for path in self.work.glob('*/main.tf'):
                    if json.dumps(name) in path.read_text():
                        ids.update(self.state_ids(path.parent.name))
                reply = self.skill('GET', name)
                if absent(reply):
                    if not ids:
                        left.append(f'{name} (not found, but its uncertain create could still land)')
                    continue
                current = self.read(name)
                expect(current['id'] in ids and current['read_only'] is False, 'not created by this run')
                self.skill('DELETE', name, etag=current['etag'])
                expect(absent(self.skill('GET', name)), 'still present')
            except Exception:
                left.append(name)
        return left


def main():
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument('--repo-skill', required=True, metavar='NAME', help='an existing repository-managed skill')
    parser.add_argument('--yes', action='store_true', help='do not ask for confirmation')
    args = parser.parse_args()
    if not re.fullmatch('[a-z0-9][a-z0-9_-]{0,63}', args.repo_skill):
        sys.exit('Refusing to start: --repo-skill is not a skill name.')
    live = Live(os.environ)
    for signum in SIGNALS:
        signal.signal(signum, interrupt)  # Each one runs the cleanup.

    commit = output('git', 'rev-parse', '--short', 'HEAD')
    dirty = ' (dirty)' if output('git', 'status', '--porcelain') else ''
    tag = output('git', 'describe', '--tags', '--abbrev=0', optional='none')
    terraform = json.loads(output('terraform', 'version', '-json'))['terraform_version']

    results = [None] * len(CHECKS)  # None: not run; '': pass; text: failure
    names = [f'tf-live-check-{secrets.token_hex(4)}' for _ in range(4)]
    left, interrupted = [], False
    try:
        live.prepare()
        (live.work / 'names.txt').write_text('\n'.join(names[1:]) + '\n')  # Kept if the cleanup is incomplete.
        live.login()
        reply = live.request('GET', 'workspace')
        if reply[0] != 200 or not isinstance(reply[1], dict):
            sys.exit(f'Refusing to start: reading the workspace returned HTTP {reply[0]} {code_of(reply[1])}.')
        if reply[1].get('id') != live.organization:
            sys.exit('Refusing to start: the credential selects another organization than BONEZ_ORGANIZATION_ID.')
        try:
            if live.read(args.repo_skill)['read_only'] is not True:
                sys.exit('Refusing to start: --repo-skill is editable, not repository-managed.')
        except Failed as failure:
            sys.exit(f'Refusing to start: --repo-skill: {failure}.')

        try:
            for name in names:
                reply = live.skill('GET', name)
                expect(absent(reply), 'expected HTTP 404 skill_not_found', reply)
            results[0] = ''
        except Failed as failure:
            results[0] = str(failure)  # Without a confirmed absence nothing may be written.
        if results[0] == '':
            say(f'Host:          {live.host}\nOrganization:  {live.organization}\n'
                f'Repository skill (read only): {args.repo_skill}\n'
                f'Skills to create and delete: {", ".join(names[1:])}\nUnused name (read only): {names[0]}\n'
                f'Names are also saved in {live.work / "names.txt"}')
            if not args.yes:
                say('Type the organization ID to continue: ', end='')
                if sys.stdin.readline().strip() != live.organization:
                    sys.exit('Not confirmed; nothing was written.')
            live.login()  # The prompt may have outlasted the first token.
            for number, check in enumerate(live.checks(names, args.repo_skill), start=1):
                say(f'Check {number}: {CHECKS[number]}')
                try:
                    check()
                    results[number] = ''
                except Failed as failure:
                    results[number] = str(failure)
                except Exception as error:
                    results[number] = f'unexpected {type(error).__name__}'
    except KeyboardInterrupt:
        interrupted = True
    finally:
        try:
            ignore_signals()
        except KeyboardInterrupt:  # A first signal that arrived just now; the handler ignores the rest.
            interrupted = True
        if live.owned:
            say('Cleaning up.')
            live.exchange()  # If this fails, the old token is tried and the names are reported.
            left = live.cleanup()
            results[8] = f'check by hand: {", ".join(left)}' if left else ''
        if left:
            say(f'NOT CLEANED UP, check these skills by hand: {", ".join(left)}\nState kept in {live.work}')
        elif live.work:
            shutil.rmtree(live.work, ignore_errors=True)

    rows = []
    for number, (title, result) in enumerate(zip(CHECKS, results)):
        verdict = 'NOT RUN' if result is None else 'PASS' if result == '' else 'FAIL: ' + result.replace('|', '/')
        rows.append(f'| {number} | {title} | {verdict} |')
    report = '\n'.join([
        '## Live `bonez_skill` check', '',
        f'- Provider: commit `{commit}`{dirty}, nearest tag `{tag}`',
        f'- Terraform: {terraform}',
        f'- Date: {date.today().isoformat()}',
        *(['- The run was interrupted.'] if interrupted else []), '',
        '| # | Check | Result |', '|---|---|---|', *rows])
    for value in live.secrets:
        report = report.replace(value, '[redacted]')
    printed = say(report, sys.stdout)
    say('Now revoke the credential used for this run.')
    sys.exit(0 if printed and all(result == '' for result in results) and not interrupted else 1)


if __name__ == '__main__':
    main()
