#!/usr/bin/env python3
"""Check an authorized business watermark in a pinned Rule Hub conclusions output (macOS/Linux, Python 3.9+).

The SSE stream of POST /conclusions carries only HTML answer fragments, so the
check submits the query asynchronously (Prefer: respond-async), polls the job,
and reads the finished execution as structured JSON {"title","sections"},
which watermarkPath addresses.
"""

import ipaddress
import json
import os
from pathlib import Path
import re
import signal
import sys
import time
from datetime import datetime, timezone
from http.client import HTTPException
from urllib.error import URLError
from urllib.parse import urlsplit

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "sdk"))
from rulehub import RuleHub, RuleHubError, Topic

MAX_RESPONSE = 1024 * 1024
REQUEST_TIMEOUT_SECONDS = 20   # one HTTP request (socket timeout)
DEFAULT_TIMEOUT_SECONDS = 600  # the whole check: submit, poll, fetch
MAX_TIMEOUT_SECONDS = 3600
POLL_SECONDS = 2
EXIT = {"fresh": 0, "stale": 1, "unknown": 2, "query_error": 3, "config_error": 4}
CODE = re.compile(r"[A-Za-z0-9][A-Za-z0-9_-]{0,63}")
STAMP = re.compile(r"([0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2})"
                   r"(?:\.([0-9]{1,9}))?(Z|[+-](?:[01][0-9]|2[0-3]):[0-5][0-9])")


def config_file(path):
    """Read and validate the check configuration; raise ValueError when it is invalid."""
    with open(path, "rb") as stream:
        raw = stream.read(65537)
    if len(raw) > 65536:
        raise ValueError
    cfg = json.loads(raw)
    allowed = {"topicCode", "output", "serviceVersion", "watermarkPath", "aggregation", "maxAgeSeconds",
               "params", "sectionCode", "datasetId", "timeoutSeconds"}
    if not isinstance(cfg, dict) or cfg.keys() - allowed:
        raise ValueError
    for name in ("topicCode", "sectionCode"):
        if name == "topicCode" or name in cfg:
            if not isinstance(cfg.get(name), str) or not CODE.fullmatch(cfg[name]):
                raise ValueError
    if "datasetId" in cfg and (not isinstance(cfg["datasetId"], str) or not cfg["datasetId"].strip()):
        raise ValueError
    if (cfg.get("output") != "conclusions"
            or cfg.get("aggregation") not in ("oldest", "latest")
            or type(cfg.get("serviceVersion")) is not int or cfg["serviceVersion"] < 1
            or type(cfg.get("maxAgeSeconds")) is not int or cfg["maxAgeSeconds"] < 0
            or not isinstance(cfg.get("params", {}), dict)):
        raise ValueError
    timeout = cfg.get("timeoutSeconds", DEFAULT_TIMEOUT_SECONDS)
    if type(timeout) is not int or not 1 <= timeout <= MAX_TIMEOUT_SECONDS:
        raise ValueError
    if "datasetId" in cfg and "sectionCode" not in cfg:
        raise ValueError
    path = cfg.get("watermarkPath")
    if (not isinstance(path, str) or not path.startswith("/") or len(path) > 1024
            or re.search(r"~(?![01])", path) or path.split("/")[1] in ("queriedAt", "releaseEvidence")):
        raise ValueError
    return cfg


def _valid_secret(value):
    """Report whether value is a non-empty secret without whitespace or control characters."""
    return bool(value) and value.isascii() and value.isprintable() and not any(ch.isspace() for ch in value)


def client_from_env():
    """Build the SDK client from RULEHUB_URL and the username/password or access token variables."""
    url = os.environ.get("RULEHUB_URL", "")
    parsed = urlsplit(url)
    host = parsed.hostname or ""
    if parsed.scheme != "https" and host != "localhost" and not ipaddress.ip_address(host).is_loopback:
        raise ValueError
    username = os.environ.get("RULEHUB_USERNAME", "")
    password = os.environ.get("RULEHUB_PASSWORD", "")
    access_token = os.environ.get("RULEHUB_ACCESS_TOKEN", "")
    if username or password:
        if not (_valid_secret(username) and _valid_secret(password)):
            raise ValueError
        return RuleHub(url, username=username, password=password, timeout=REQUEST_TIMEOUT_SECONDS, max_response_bytes=MAX_RESPONSE)
    if not _valid_secret(access_token):
        raise ValueError
    return RuleHub(url, access_token=access_token, timeout=REQUEST_TIMEOUT_SECONDS, max_response_bytes=MAX_RESPONSE)


class JobFailed(Exception):
    """The asynchronous conclusion job ended in the failed state."""


class UnexpectedResponse(Exception):
    """A job or execution response did not have the documented shape."""


def fetch(client, cfg):
    """Return the finished conclusion {"title","sections"} for cfg.

    Submits the query asynchronously, polls the job every POLL_SECONDS until
    it succeeds or fails, then reads the execution as JSON. The caller bounds
    the total time with an alarm; each request has its own socket timeout.
    """
    topic = Topic(client, cfg["topicCode"], {"conclusions": cfg["serviceVersion"]})
    selection = {k: cfg[k] for k in ("sectionCode", "datasetId") if k in cfg}
    job = topic.query("conclusions", cfg.get("params", {}), respond_async=True, **selection)
    while True:
        if not isinstance(job, dict) or not isinstance(job.get("jobId"), str) or not job["jobId"]:
            raise UnexpectedResponse
        status = job.get("status")
        if status == "succeeded":
            execution = job.get("executionId")
            if not isinstance(execution, str) or not execution:
                raise UnexpectedResponse
            return topic.execution(execution)
        if status == "failed":
            raise JobFailed
        if status not in ("queued", "running"):
            raise UnexpectedResponse
        time.sleep(POLL_SECONDS)
        job = topic.job(job["jobId"])


def watermarks(payload, path):
    """Yield the UTC instants at the JSON Pointer path (with * over arrays); KeyError if missing, ValueError if malformed."""
    nodes = [payload]
    for part in path[1:].split("/"):
        key = part.replace("~1", "/").replace("~0", "~")
        matched = []
        for node in nodes:
            if isinstance(node, list) and key == "*":
                if not node:
                    raise KeyError
                matched.extend(node)
            elif isinstance(node, list) and re.fullmatch(r"0|[1-9][0-9]*", key) and int(key) < len(node):
                matched.append(node[int(key)])
            elif isinstance(node, dict) and key in node:
                matched.append(node[key])
            else:
                raise KeyError
        nodes = matched
    for node in nodes:
        if node is None:
            raise KeyError
        match = STAMP.fullmatch(node) if isinstance(node, str) else None
        if not match or match[3] == "-00:00":
            raise ValueError
        instant = datetime.fromisoformat(match[1] + "." + (match[2] or "").ljust(6, "0")[:6]
                                         + ("+00:00" if match[3] == "Z" else match[3]))
        yield instant.astimezone(timezone.utc)


def evaluate(payload, cfg, now):
    """Classify the conclusion as fresh, stale or unknown from its watermarks at time now."""
    if not isinstance(payload, dict) or not isinstance(payload.get("sections"), list):
        return {"status": "query_error", "reason": "unexpected_response"}
    if "serviceVersion" in payload and (type(payload.get("serviceVersion")) is not int or payload["serviceVersion"] != cfg["serviceVersion"]):
        return {"status": "query_error", "reason": "unexpected_response"}
    sections = payload["sections"]
    if (payload.get("complete") is False or payload.get("nextCursor")
            or any(isinstance(s, dict) and s.get("nextCursor") for s in sections)):
        return {"status": "unknown", "reason": "incomplete_result"}
    try:
        values = list(watermarks(payload, cfg["watermarkPath"]))
    except KeyError:
        return {"status": "unknown", "reason": "missing_watermark"}
    except (ValueError, OverflowError):
        return {"status": "unknown", "reason": "invalid_watermark"}
    if not values:
        return {"status": "unknown", "reason": "missing_watermark"}
    if max(values) > now:
        return {"status": "unknown", "reason": "future_watermark"}
    watermark = (max if cfg["aggregation"] == "latest" else min)(values)
    delta = now - watermark
    age = delta.days * 86400 + delta.seconds + int(delta.microseconds > 0)
    return {"status": "stale" if age > cfg["maxAgeSeconds"] else "fresh", "lagSeconds": age,
            "sampleCount": len(values), "aggregation": cfg["aggregation"], "serviceVersion": cfg["serviceVersion"]}


def check(path):
    """Run the whole check for the configuration file at path and return the result object."""
    try:
        cfg = config_file(path)
        client = client_from_env()
    except (ValueError, OSError, RecursionError):
        return {"status": "config_error", "reason": "invalid_configuration_or_credentials"}

    # Bound the entire call even if a slow peer keeps the per-read socket timeout alive.
    def timeout(*_):
        raise TimeoutError

    old_handler = signal.signal(signal.SIGALRM, timeout)
    signal.alarm(cfg.get("timeoutSeconds", DEFAULT_TIMEOUT_SECONDS))
    try:
        payload = fetch(client, cfg)
        return evaluate(payload, cfg, datetime.now(timezone.utc))
    except RuleHubError as exc:
        reason = "response_too_large" if exc.code == "RESPONSE_TOO_LARGE" else "http_error"
        return {"status": "query_error", "reason": reason, "httpStatus": exc.status}
    except JobFailed:
        return {"status": "query_error", "reason": "job_failed"}
    except UnexpectedResponse:
        return {"status": "query_error", "reason": "unexpected_response"}
    except TimeoutError:
        return {"status": "query_error", "reason": "timeout"}
    except (URLError, OSError, HTTPException, ValueError, RecursionError, AttributeError):
        return {"status": "query_error", "reason": "invalid_response_or_connection"}
    finally:
        signal.alarm(0)
        signal.signal(signal.SIGALRM, old_handler)


if __name__ == "__main__":
    if sys.argv[1:] == ["--help"]:
        print("Usage: python3 scripts/check_freshness.py CONFIG.json\nSet RULEHUB_URL and RULEHUB_USERNAME/RULEHUB_PASSWORD (or RULEHUB_ACCESS_TOKEN).")
        sys.exit(0)
    result = check(sys.argv[1]) if len(sys.argv) == 2 else {"status": "config_error", "reason": "expected_config_file"}
    print(json.dumps(result, separators=(",", ":")))
    sys.exit(EXIT[result["status"]])
