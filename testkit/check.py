# Copyright (c) 2026 Bonez and contributors
# SPDX-License-Identifier: MPL-2.0

"""Run the client and CLI checks (or a supplied command) on a fresh fixture."""

import os
import subprocess
import sys
import threading
from copy import deepcopy
from pathlib import Path

from server import server
from terraform import check_provider


def check_live_script(app, env):
    """Run live_skill.py against the fixture only: a full pass, then a failed check that still cleans up."""
    assert env['BONEZ_BASE_URL'].startswith('http://127.0.0.1:')
    script = Path(__file__).with_name('live_skill.py')
    env = dict(env, BONEZ_ORGANIZATION_ID='ws-123', GOPROXY='off')
    before = deepcopy(app.rows)

    def run(code):
        result = subprocess.run([sys.executable, str(script), '--repo-skill', 'from-repo', '--yes'], env=env,
                                text=True, stdout=subprocess.PIPE, stderr=subprocess.STDOUT, timeout=600)
        assert result.returncode == code and app.rows == before, result.stdout
        return result.stdout

    run(0)
    app.fail_next = 'PUT'  # The first create is stored but answered 503.
    report = run(1)
    assert '| FAIL: the create returned no usable reply' in report, report
    assert 'Temporary skills deleted (revoking the credential is a manual step) | PASS |' in report, report
    print('ok: live skill script passes, and cleans up after a failed check')


with server(0, quiet=True) as app:
    worker = threading.Thread(target=app.serve_forever, daemon=True)
    worker.start()
    try:
        env = dict(os.environ, BONEZ_BASE_URL=f'http://127.0.0.1:{app.server_port}',
                   BONEZ_TOKEN='fixture-admin', BONEZ_TEST='1')
        env.pop('BONEZ_WORKSPACE_ID', None)  # The renamed variable would fail Configure.
        env.pop('BONEZ_ORGANIZATION_ID', None)  # Checks set organization pins explicitly.
        env.pop('BONEZ_CLIENT_ID', None)  # Client credential checks supply their own pair.
        env.pop('BONEZ_CLIENT_SECRET', None)
        if sys.argv[1:]:
            raise SystemExit(subprocess.call(sys.argv[1:], env=env))
        subprocess.run(['go', 'test', '-count=1', './...'], env=env, check=True)
        check_provider(app, env)
        check_live_script(app, env)
    finally:
        app.shutdown()
        worker.join()
