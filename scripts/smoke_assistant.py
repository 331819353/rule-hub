#!/usr/bin/env python3
"""Verify conversation workflows without modifying the deployed database or its credentials."""
import json
import os
from pathlib import Path
import subprocess
from tempfile import TemporaryDirectory
from uuid import uuid4

from five_source_fixtures import ROOT, command, database_containers, platform_fixture, provision
from smoke import Client
from smoke_five_sources import register_fixture_table


def main():
    command(['npm', 'run', 'build', '--prefix', 'frontend'], timeout=180)
    with TemporaryDirectory(prefix='rh-assistant-') as scratch:
        directory = Path(scratch)
        binary = directory / 'rulehub'
        command(['go', 'build', '-tags', 'rulehub_testlogin', '-o', str(binary), './cmd/rulehub'], timeout=240)
        with database_containers('rh-assistant-' + uuid4().hex[:8], ('postgresql',)) as names:
            ports = provision(names)
            with platform_fixture(directory, binary, ports, overrides={'RULEHUB_FRONTEND_DIST': str(ROOT / 'frontend/dist')}) as url:
                client = Client(url)
                session = client.login()
                scope = session['contentScope']
                _, table = register_fixture_table(client, '/records/' + scope, session['user']['userId'], 'postgresql', ports['postgresql'])
                env = {**os.environ, 'RULEHUB_E2E_BASE_URL': url, 'RULEHUB_E2E_DATA': json.dumps({
                    'tenantId': scope, 'tableId': table.table_id, 'fields': table.fields})}
                subprocess.run(['npm', 'exec', '--', 'playwright', 'test', 'assistant-', 'project-assistant'],
                               cwd=ROOT / 'frontend', env=env, check=True, timeout=180)


if __name__ == '__main__':
    main()
