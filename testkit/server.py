"""Disposable localhost-only fixture for the published skill HTTP contract. No vendor dependencies."""

import json
import re
import sys
from http.server import BaseHTTPRequestHandler, HTTPServer
from uuid import uuid4


class Handler(BaseHTTPRequestHandler):
    def reply(self, status, value=None, tag=None):
        raw = json.dumps(value).encode() if value is not None else b''
        self.send_response(status)
        if tag:
            self.send_header('ETag', tag)
        if raw:
            self.send_header('Content-Type', 'application/json')
        self.send_header('Content-Length', str(len(raw)))
        self.end_headers()
        self.wfile.write(raw)

    def dispatch(self):
        auth = self.headers.get('Authorization')
        if auth not in ('Bearer fixture-admin', 'Bearer fixture-reader'):
            return self.reply(401, {'code': 'unauthenticated'})
        path = re.fullmatch('/api/v1alpha1/skills/([a-z0-9][a-z0-9_-]{0,63})', self.path)
        if not path:
            return self.reply(404, {'code': 'unknown_path'})
        name = path[1]
        rows = self.server.rows
        row = rows.get(name)
        tag = f'"{row["id"]}:{row["revision"]}"' if row else None
        if self.command == 'GET':
            return self.reply(200, row, tag) if row else self.reply(404, {'code': 'skill_not_found'})
        if auth != 'Bearer fixture-admin':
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

    do_GET = do_PUT = do_DELETE = dispatch


def server(port):
    # Serial requests: precondition check and mutation are atomic for this fixture.
    app = HTTPServer(('127.0.0.1', port), Handler)
    app.rows = {'from-repo': dict(name='from-repo', id='fixture-id', revision=1, read_only=True,
                                  spec=dict(description='Repository example', body='Edit in Git.'))}
    return app


if __name__ == '__main__':
    with server(int(sys.argv[1]) if len(sys.argv) > 1 else 8787) as app:
        print(f'Fixture only: http://127.0.0.1:{app.server_port}', flush=True)
        app.serve_forever()
