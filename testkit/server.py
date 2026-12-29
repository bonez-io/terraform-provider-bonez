# Copyright (c) 2026 Bonez and contributors
# SPDX-License-Identifier: MPL-2.0

"""Disposable localhost-only fixture for workspace discovery, skills and rigs."""

import argparse
import base64
import json
import re
import time
from http.server import BaseHTTPRequestHandler, HTTPServer
from pathlib import Path
from urllib.parse import parse_qs, urlsplit
from uuid import uuid4

from rigs import Rigs, detail

# Synthetic service accounts. Each pair exchanges for a live token that acts as the matching fixture bearer.
PAIRS = {
    'svc_11111111111111111111111111111111': ('secret-admin-fixture', 'fixture-admin'),
    'svc_22222222222222222222222222222222': ('secret-reader-fixture', 'fixture-reader'),
    'svc_33333333333333333333333333333333': ('secret-other-fixture', 'fixture-other'),
}


def discovery_pages():
    # Opaque cursors exercise URL encoding. Targets deliberately follow nonmatches.
    return {
        ('workspace', None): dict(id='ws-123', slug='example'),
        ('agents', None): dict(items=[dict(handle='assistant', display_name='reviewer', version=1)],
                               next_cursor='agent+2&more=true'),
        ('agents', 'agent+2&more=true'): dict(items=[dict(handle='reviewer', display_name='Reviewer', version=3)],
                                              next_cursor=None),
        ('loops', None): dict(items=[dict(name='demo-draft', state='draft', revision=None)], next_cursor='loop#2'),
        ('loops', 'loop#2'): dict(items=[dict(name='demo-review', state='active', revision=4)], next_cursor=None),
        ('environments', None): dict(items=[dict(name='ci', state='building', enabled=True, shared=True),
                                            dict(name='dev', state='ready', enabled=True, shared=False)]),
        ('runners', None): dict(items=[dict(id='runner0', name='Old', tag='build', status='removed'),
                                       dict(id='runner1', name='Runner', tag='build', status='online')]),
        ('plugins', None): dict(items=[dict(name='preview', active=False, version_count=1),
                                       dict(name='review', active=True, version_count=2)]),
    }


class Handler(BaseHTTPRequestHandler):
    def log_request(self, *args):
        if not self.server.quiet:
            super().log_request(*args)

    def reply(self, status, value=None, tag=None):
        if self.command == self.server.drop_next:
            # The write was handled before this reply; drop the response so the client never sees it.
            self.server.drop_next = None
            if self.server.drop_edit:
                self.server.drop_edit()
                self.server.drop_edit = None
            self.close_connection = True
            return
        if self.command == self.server.fail_next:
            # The write was handled, but the workspace answers as unavailable.
            self.server.fail_next = None
            status, value, tag = 503, {'code': 'unavailable'}, None
        if self.command == self.server.edit_next:
            self.server.edit_next = None
            value = self.server.edit_reply(value)
        if status == 401:
            self.server.rejected += 1
        raw = json.dumps(value).encode() if value is not None else b''
        self.send_response(status)
        if tag:
            self.send_header('ETag', tag)
        if raw:
            self.send_header('Content-Type', 'application/json')
        self.send_header('Content-Length', str(len(raw)))
        self.end_headers()
        self.wfile.write(raw)

    def read_fault(self):
        """Answer one skill or rig read with an unconfirmed failure. Workspace checks never use it up."""
        if self.command != 'GET' or not self.server.fail_read:
            return False
        if self.server.skip_reads:
            self.server.skip_reads -= 1
            return False
        status, code = self.server.fail_read
        self.server.fail_read = None
        self.reply(status, {'code': code})
        return True

    def hidden(self):
        """Hide a stored object from the next reads, as if its write had not landed yet."""
        if self.command != 'GET' or not self.server.hide_reads:
            return False
        self.server.hide_reads -= 1
        return True

    def exchange(self):
        app = self.server
        app.exchanges += 1
        body = self.rfile.read(min(int(self.headers.get('Content-Length', '0')), 4096))
        if app.token_fault == 'malformed':
            return self.reply(200, 'malformed')
        if app.token_fault:
            return self.reply(int(app.token_fault), {'code': 'unavailable'})
        basic = self.headers.get('Authorization', '')
        try:
            client_id, secret = base64.b64decode(basic.removeprefix('Basic ')).decode().split(':', 1)
        except ValueError:
            client_id = secret = None
        pair = PAIRS.get(client_id)
        if pair is None or pair[0] != secret:
            return self.reply(401, {'error': 'invalid_client', 'ref': uuid4().hex})
        if parse_qs(body.decode(), keep_blank_values=True) != {'grant_type': ['client_credentials']}:
            return self.reply(400, {'error': 'invalid_request', 'ref': uuid4().hex})
        token = f'bws_{uuid4().hex}'
        app.minted[token] = dict(bearer=PAIRS[client_id][1], expires=time.monotonic() + app.token_lifetime)
        app.issued.append(token)
        self.reply(200, dict(access_token=token, token_type='Bearer', expires_in=app.token_lifetime,
                             scope='workspace.terraform'))

    def dispatch(self):
        if urlsplit(self.path).path == '/api/v1alpha1/oauth/token' and self.command == 'POST':
            return self.exchange()
        auth = self.headers.get('Authorization')
        token = (auth or '').removeprefix('Bearer ')
        if token.startswith('bws_'):
            live = self.server.minted.get(token)
            if live is None or live['expires'] < time.monotonic():
                self.server.minted.pop(token, None)
                return self.reply(401, {'code': 'unauthenticated'})
            if self.command == self.server.reject_next:
                # Read the body first so the rejected request leaves no unread bytes on the connection.
                self.rfile.read(int(self.headers.get('Content-Length', '0')))
                self.server.reject_next = None
                del self.server.minted[token]
                return self.reply(401, {'code': 'unauthenticated'})
            auth = f"Bearer {live['bearer']}"
        if auth not in ('Bearer fixture-admin', 'Bearer fixture-reader', 'Bearer fixture-other'):
            return self.reply(401, {'code': 'unauthenticated'})
        other = auth == 'Bearer fixture-other'
        workspace = self.server.other_workspace if other else self.server.pages['workspace', None]
        parts = urlsplit(self.path)
        resource = parts.path.removeprefix('/api/v1alpha1/')
        if self.command == 'GET' and resource == 'workspace':
            return self.reply(200, workspace)
        if resource == 'rigs' or resource.startswith('rigs/'):
            rigs = self.server.other_rigs if other else self.server.rigs
            return rigs.dispatch(self, workspace, auth == 'Bearer fixture-reader')
        if self.command == 'POST':
            return self.reply(404, {'code': 'unknown_path'})
        if self.command == 'GET' and (resource, None) in self.server.pages:
            cursor = parse_qs(parts.query, keep_blank_values=True).get('cursor', [None])[0]
            self.server.page_requests.append((workspace['id'], resource, cursor))
            fault = self.server.page_faults.get((resource, cursor))
            if fault:
                return self.reply(fault[0], {'code': fault[1]})
            pages = self.server.other_pages if other and (resource, None) in self.server.other_pages else self.server.pages
            page = pages.get((resource, cursor))
            if page is None:
                return self.reply(422, {'code': 'invalid_cursor'})
            return self.reply(200, page)
        path = re.fullmatch('/api/v1alpha1/skills/([a-z0-9][a-z0-9_-]{0,63})', self.path)
        if not path:
            return self.reply(404, {'code': 'unknown_path'})
        if other:
            self.server.other_skill_requests += 1
        else:
            self.server.skill_requests.append(self.command)
        if self.headers.get('X-Bonez-Expected-Org') != workspace['id']:
            return self.reply(412, {'code': 'workspace_mismatch'})
        if self.server.gateway_404 == self.command:
            return self.reply(404, {'code': 'unknown_path'})
        if self.read_fault():
            return
        name = path[1]
        rows = self.server.other_rows if other else self.server.rows
        row = None if self.hidden() else rows.get(name)
        tag = f'"{row["id"]}:{row["revision"]}"' if row else None
        if self.command == 'GET':
            return self.reply(200, row, tag) if row else self.reply(404, {'code': 'skill_not_found'})
        if auth == 'Bearer fixture-reader':
            return self.reply(403, {'code': 'forbidden'})
        match = self.headers.get('If-Match')
        create = self.headers.get('If-None-Match')
        if self.command == 'DELETE':
            if match is None:
                return self.reply(422, {'code': 'invalid_input'})
            if not row:
                return self.reply(404, {'code': 'skill_not_found'})
        if create is not None and (create != '*' or match is not None):
            return self.reply(400, {'code': 'invalid_precondition'})
        if not create and (not match or match == '*'):
            return self.reply(428, {'code': 'precondition_required'})
        if (create and row) or (not create and match != tag):
            return self.reply(412, {'code': 'skill_precondition_failed'})
        if row and row['read_only']:
            return self.reply(409, {'code': 'skill_from_repo'})
        if self.command == 'DELETE':
            del rows[name]
            return self.reply(204)
        try:
            length = int(self.headers.get('Content-Length', '0'))
            if not 0 < length <= 1_000_000:
                raise ValueError
            data = json.loads(self.rfile.read(length))
            if not isinstance(data, dict) or set(data) != {'description', 'body'}:
                raise ValueError
            for key, limit in [('description', 1000), ('body', 50000)]:
                if not isinstance(data[key], str) or not 1 <= len(data[key].strip()) <= limit:
                    raise ValueError
                data[key] = data[key].strip()
        except ValueError:
            return self.reply(422, {'code': 'invalid_input'})
        if not row:
            row = rows[name] = dict(id=uuid4().hex, name=name, revision=0, read_only=False)
        if row.get('spec') != data:
            row['revision'] += 1
            row['spec'] = data
        self.reply(200, row, f'"{row["id"]}:{row["revision"]}"')

    do_GET = do_PUT = do_DELETE = do_POST = dispatch


def server(port, quiet=False):
    # Serial requests: precondition check and mutation are atomic for this fixture.
    app = HTTPServer(('127.0.0.1', port), Handler)
    app.quiet = quiet
    app.pages = discovery_pages()
    app.other_pages = {  # what fixture-other lists instead
        ('agents', None): dict(items=[dict(handle='other-agent', display_name='Other agent', version=2)],
                               next_cursor=None),
        ('loops', None): dict(items=[dict(name='other-loop', state='active', revision=1)], next_cursor=None),
    }
    app.page_faults = {}  # (resource, cursor) to (status, code)
    app.page_requests = []  # (organization ID, resource, cursor) of each list read
    app.rigs = Rigs()
    app.other_rigs = Rigs()
    app.other_workspace = dict(id='ws-456', slug='other')
    app.other_rows = {}
    app.other_skill_requests = 0
    app.gateway_404 = None
    app.exchanges = 0
    app.rejected = 0
    app.issued = []
    app.minted = {}
    app.token_lifetime = 3600
    app.token_fault = None  # '503' or 'malformed' answers every token request
    app.reject_next = None  # a method whose next client-credentials request gets 401 and revokes its token
    app.drop_next = None  # a method whose next workspace response is lost after the write is applied
    app.drop_edit = None  # a callable that changes the stored object when a response is dropped
    app.fail_next = None  # a method whose next workspace response is 503 after the write is applied
    app.edit_next = None  # a method whose next workspace response body is passed through edit_reply
    app.edit_reply = None
    app.fail_read = None  # (status, code) for the next skill or rig read
    app.skip_reads = 0  # how many skill or rig reads succeed before fail_read applies
    app.hide_reads = 0  # how many skill or rig reads still answer "not found" for a stored object
    app.skill_requests = []  # methods of skill requests in the bound workspace
    app.rows = {'from-repo': dict(name='from-repo', id='fixture-id', revision=1, read_only=True,
                                  spec=dict(description='Repository example', body='Edit in Git.'))}
    return app


def seed_examples(app):
    """Existing, writable objects matching the two unmodified import examples."""
    body = (Path(__file__).resolve().parents[1] / 'examples/skill/review.md').read_text(encoding='utf-8')
    app.rows['review-proposal'] = dict(name='review-proposal', id=uuid4().hex, revision=1, read_only=False,
                                       spec=dict(description='Review an engineering proposal', body=body.strip()))
    app.rigs.rows['review-rig'] = detail('review-rig', dict(
        name='Review', main=dict(model='fixture/primary', fallback=['fixture/backup'])))


if __name__ == '__main__':
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('port', type=int, nargs='?', default=8787)
    parser.add_argument('--seed', action='store_true', help='include the skill and rig for the import quickstart')
    args = parser.parse_args()
    with server(args.port) as app:
        if args.seed:
            seed_examples(app)
        print(f'Fixture only: http://127.0.0.1:{app.server_port}', flush=True)
        app.serve_forever()
