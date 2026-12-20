"""Synthetic rig routes. No model calls or production configuration."""

import json
import re


def detail(rig_id, spec, builtin=False):
    # Store a different JSON representation from the input, including API defaults.
    spec = dict(description=None, helpers=[], effort_rules=[]) | spec
    spec['main'] = dict(effort='auto', fallback=[], on_unavailable='fallback', timeout_seconds=None) | spec['main']
    blocked = ['fixture/blocked'] if spec['main']['model'] == 'fixture/blocked' else []
    return dict(id=rig_id, builtin=builtin, read_only=builtin, ready=not blocked, blocked_models=blocked, spec=spec)


class Rigs:
    def __init__(self):
        self.rows = {
            'custom': detail('custom', dict(name='Custom', main=dict(model='fixture/blocked'))),
            'default': detail('default', dict(name='Standard', main=dict(model='fixture/primary')), builtin=True),
        }
        self.config_version = 1
        self.referenced = set()
        self.requests = []

    def dispatch(self, http, workspace, reader):
        method = http.command
        if http.path == '/api/v1alpha1/rigs' and method == 'GET':
            return http.reply(200, dict(items=[dict(id=r['id'], name=r['spec']['name'], builtin=r['builtin'],
                                                     ready=r['ready']) for r in self.rows.values()]))
        path = re.fullmatch('/api/v1alpha1/rigs/([a-z0-9]+(?:-[a-z0-9]+)*)(/validate)?', http.path)
        if not path or len(path[1]) > 63 or (method == 'POST') != bool(path[2]):
            return http.reply(404, {'code': 'unknown_path'})
        self.requests.append(method)
        if http.headers.get('X-Bonez-Expected-Org') != workspace['id']:
            return http.reply(409, {'code': 'workspace_mismatch'})
        if http.server.gateway_404 == method:
            return http.reply(404, {'code': 'unknown_path'})
        rig_id = path[1]
        row = self.rows.get(rig_id)
        tag = f'"config:{self.config_version}"'
        if not row and method in ('GET', 'DELETE'):
            return http.reply(404, {'code': 'rig_not_found'})
        if method == 'GET':
            return http.reply(200, row, tag)
        if reader:
            return http.reply(403, {'code': 'forbidden'})
        if row and row['read_only']:
            return http.reply(409, {'code': 'rig_read_only'})
        if method in ('POST', 'PUT'):
            try:
                spec = json.loads(http.rfile.read(int(http.headers['Content-Length'])))
                if not spec['name'] or not spec['main']['model'].startswith('fixture/'):
                    raise ValueError
                proposed = detail(rig_id, spec)
            except (TypeError, KeyError, ValueError, AttributeError):
                return http.reply(422, {'code': 'invalid_route'})
            if method == 'POST':
                return http.reply(200, proposed)
        match = http.headers.get('If-Match')
        create = http.headers.get('If-None-Match')
        if (row and (match != tag or create is not None)) or (not row and (create != '*' or match is not None)):
            return http.reply(409, {'code': 'rig_precondition_failed'})
        if method == 'DELETE':
            if rig_id in self.referenced:
                return http.reply(409, {'code': 'rig_referenced'})
            del self.rows[rig_id]
            self.config_version += 1
            return http.reply(204)
        self.rows[rig_id] = proposed
        self.config_version += 1
        return http.reply(200, proposed, f'"config:{self.config_version}"')
