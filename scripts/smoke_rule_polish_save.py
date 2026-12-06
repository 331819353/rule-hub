#!/usr/bin/env python3
"""Run the rule-polish-on-save browser check against a disposable Rule Hub."""

import json
import os
import shutil
import subprocess
import sys
from pathlib import Path
from tempfile import TemporaryDirectory
from uuid import uuid4

from five_source_fixtures import ROOT, command, database_containers, platform_fixture, provision
from smoke import Client, require
from smoke_five_sources import register_fixture_table


def main():
    for program in ("docker", "npm"):
        require(shutil.which(program), f"{program} is required")
    command(["docker", "info"], timeout=15)
    print("Building the Rule Hub frontend", flush=True)
    command(["npm", "run", "build", "--prefix", "frontend"], timeout=300)
    with TemporaryDirectory(prefix="rulehub-polish-save-") as scratch:
        directory = Path(scratch)
        binary = directory / "rulehub"
        # The host may not carry a Go toolchain; build with the pinned image instead.
        command(["docker", "run", "--rm", "-v", f"{ROOT}:/src", "-w", "/src", "-v", f"{directory}:/out",
                 "-e", "GOPROXY=" + os.environ.get("GOPROXY", "https://goproxy.cn,direct"),
                 "docker.io/library/golang:1.26.1-bookworm",
                 "go", "build", "-buildvcs=false", "-tags", "rulehub_testlogin", "-o", "/out/rulehub", "./cmd/rulehub"], timeout=900)
        with database_containers("rulehub-polish-save-" + uuid4().hex[:8], ("postgresql",)) as names:
            ports = provision(names)
            with platform_fixture(directory, binary, ports) as url:
                client = Client(url)
                session = client.login()
                tenant = session["contentScope"]
                _, table = register_fixture_table(client, "/records/" + tenant, session["user"]["userId"],
                                                  "postgresql", ports["postgresql"])
                env = {**os.environ, "RULEHUB_E2E_BASE_URL": url, "RULEHUB_E2E_DATA": json.dumps({
                    "tenantId": tenant, "tableId": table.table_id, "fields": table.fields,
                })}
                subprocess.run(["npm", "exec", "--", "playwright", "test", "e2e/rule-polish-on-save.spec.ts"],
                               cwd=ROOT / "frontend", env=env, check=True, timeout=600)


if __name__ == "__main__":
    try:
        main()
    except (OSError, RuntimeError, subprocess.SubprocessError) as exc:
        print(f"FAIL {exc}", file=sys.stderr)
        sys.exit(1)
