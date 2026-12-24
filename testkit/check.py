# Copyright (c) 2026 Bonez and contributors
# SPDX-License-Identifier: MPL-2.0

"""Run the client and CLI checks (or a supplied command) on a fresh fixture."""

import os
import subprocess
import sys
import threading

from server import server
from terraform import check_provider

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
    finally:
        app.shutdown()
        worker.join()
