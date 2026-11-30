"""Compare the published budget template to Oracle across more than 1,000 authorized rows."""
import json
import os
from pathlib import Path
import secrets
import socket
import subprocess
import tempfile
from urllib.error import URLError
from urllib.request import Request, urlopen

from five_source_fixtures import (
    DB_NAME, DB_PASSWORD, PORTS, READER, ROOT, command, database_containers,
    ready_database, sql_command, wait_for,
)


def main():
    assistant = ROOT / "assistant"
    subprocess.run(["npm", "run", "build"], cwd=assistant, check=True)
    prefix = f"rulehub-budget-{secrets.token_hex(4)}"
    with tempfile.TemporaryDirectory() as directory, database_containers(prefix, ("oracle", "postgresql")) as names:
        ports = {}
        for kind, name in names.items():
            wait_for(f"{kind} fixture", lambda: ready_database(kind, name), timeout=180)
            address = command(["docker", "port", name, f"{PORTS[kind]}/tcp"]).stdout.strip()
            ports[kind] = int(address.split(":")[-1])
        seed = (ROOT / "scripts/oracle-operations.sql").read_text()
        command(sql_command("oracle", names["oracle"]), stdin=(
            "WHENEVER SQLERROR EXIT SQL.SQLCODE\nALTER SESSION SET CONTAINER=FREEPDB1;\n"
            f'CREATE USER OPS_DEMO IDENTIFIED BY "{DB_PASSWORD}" QUOTA 32M ON USERS;\n'
            f'CREATE USER {READER} IDENTIFIED BY "{DB_PASSWORD}";\nGRANT CREATE SESSION TO {READER};\n'
            "ALTER SESSION SET CURRENT_SCHEMA=OPS_DEMO;\n" + seed +
            f"\nGRANT SELECT ON OPS_DEMO.OP_SALES_DETAIL_WIDE TO {READER};\nEXIT\n"
        ))
        template = Path(directory) / "budget-template.js"
        with socket.socket() as sock:
            sock.bind(("127.0.0.1", 0))
            pi_port = sock.getsockname()[1]
        pi_url = f"http://127.0.0.1:{pi_port}"
        token = secrets.token_hex(32)
        clean = {k: v for k, v in os.environ.items() if not k.startswith("RULEHUB_PI_")}
        proc = subprocess.Popen(["node", "dist/index.js"], cwd=assistant, env={
            **clean, "RULEHUB_PI_TOKEN": token, "RULEHUB_PI_PORT": str(pi_port), "RULEHUB_PI_ALLOW_NO_MODEL": "1",
        })

        def ready_pi():
            if proc.poll() is not None:
                raise RuntimeError("the budget Pi service exited")
            try:
                with urlopen(pi_url + "/healthz", timeout=1) as response:
                    return response.status == 200
            except (URLError, TimeoutError):
                return False

        try:
            wait_for("Pi", ready_pi, timeout=30)
            dataset = {"id": "budget", "grain": "day", "rule": {
                "presentation": {"views": ["overview", "periods", "channels"], "gapColors": False},
            }}
            request = Request(pi_url + "/internal/v1/rules/generate-package",
                              data=json.dumps({"datasets": [dataset], "correction": ""}).encode(),
                              headers={"Content-Type": "application/json", "Authorization": "Bearer " + token})
            with urlopen(request, timeout=20) as response:
                script, = json.load(response)["scripts"]
            if script["datasetId"] != dataset["id"]:
                raise RuntimeError("generated script is for a different budget dataset")
            template.write_text(script["source"])
            config = dict(connectorType="oracle", host="127.0.0.1", port=ports["oracle"],
                          database="FREEPDB1", username=READER, schema="OPS_DEMO")
            env = {
                **os.environ, "RULEHUB_TEST_BUDGET_ORACLE": json.dumps(config),
                "RULEHUB_TEST_BUDGET_PASSWORD": DB_PASSWORD, "RULEHUB_TEST_BUDGET_SCRIPT": str(template),
                "RULEHUB_TEST_BUDGET_PI": pi_url, "RULEHUB_TEST_BUDGET_PI_TOKEN": token,
                "RULEHUB_TEST_DATABASE_URL": f"postgres://postgres:{DB_PASSWORD}@127.0.0.1:{ports['postgresql']}/{DB_NAME}?sslmode=disable",
            }
            subprocess.run(["go", "test", "./internal/platform", "-count=1", "-run", "^TestOraclePublishedBudgetStream$", "-v"],
                           cwd=ROOT, env=env, check=True)
        finally:
            proc.terminate()
            proc.wait(timeout=10)


if __name__ == "__main__":
    main()
