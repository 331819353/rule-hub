"""Rule Hub topic client. Requires Python 3.9+ and no third-party packages."""

import json
from urllib.error import HTTPError
from urllib.parse import quote, urlencode, urlsplit
from urllib.request import HTTPRedirectHandler, Request, build_opener


class RuleHubError(Exception):
    def __init__(self, status, message, code, request_id):
        super().__init__(f"{code} (HTTP {status}, request {request_id or 'unknown'}): {message}")
        self.status = status
        self.code = code
        self.request_id = request_id


class _NoRedirect(HTTPRedirectHandler):
    def redirect_request(self, req, fp, code, msg, headers, newurl):
        return None


class RuleHub:
    def __init__(self, origin, api_key, timeout=120, max_response_bytes=None):
        parsed = urlsplit(origin)
        if (parsed.scheme not in {"http", "https"} or not parsed.netloc
                or parsed.username is not None or parsed.password is not None
                or parsed.query or parsed.fragment or parsed.path not in {"", "/"}):
            raise ValueError("origin must be an HTTP(S) origin")
        self._base = origin.rstrip("/") + "/api/v1/topics"
        self._headers = {"X-API-Key": api_key, "Accept": "application/json"}
        self._http = build_opener(_NoRedirect())
        self.timeout = timeout
        self.max_response_bytes = max_response_bytes

    def topics(self):
        return self._request("")["items"]

    def topic(self, code):
        """Discover versions once and pin subsequent calls to the authorized conclusions release."""
        for entry in self.topics():
            if entry["topicCode"] == code:
                return Topic(self, code, entry["outputs"])
        raise KeyError(code)

    def _request(self, path, query=None, body=None, respond_async=False, idempotency_key=None):
        encoded = json.dumps(body, allow_nan=False).encode() if body is not None else None
        headers = dict(self._headers)
        if idempotency_key:
            if not respond_async:
                raise ValueError("idempotency_key applies to asynchronous submissions")
            headers["Idempotency-Key"] = idempotency_key
        if respond_async:
            headers["Prefer"] = "respond-async"
        if encoded is not None:
            headers["Content-Type"] = "application/json"
        url = self._base + path
        if query:
            url += "?" + urlencode(query)
        try:
            with self._http.open(Request(url, encoded, headers), timeout=self.timeout) as response:
                return self._read_json(response)
        except HTTPError as error:
            with error:
                try:
                    payload = self._read_json(error)
                except (ValueError, UnicodeError):
                    payload = {}
                payload = payload if isinstance(payload, dict) else {}
                details = payload.get("error", {})
                raise RuleHubError(error.code, details.get("message", error.reason),
                                   details.get("code", "HTTP_ERROR"), payload.get("requestId")) from error

    def _read_json(self, response):
        if self.max_response_bytes is None:
            return json.load(response)
        data = response.read(self.max_response_bytes + 1)
        if len(data) > self.max_response_bytes:
            raise RuleHubError(response.status, "Narrow the query or request a smaller page",
                               "RESPONSE_TOO_LARGE", response.headers.get("X-Request-ID"))
        return json.loads(data)


class Topic:
    def __init__(self, client, code, versions):
        self._client = client
        self._path = "/" + quote(code, safe="")
        self.versions = dict(versions)

    def openapi(self, output=None):
        if output is not None and output != "conclusions":
            raise ValueError("only conclusions are supported")
        query = {"serviceVersion": self.versions[output]} if output else None
        return self._client._request(self._path + "/openapi.json", query)

    def parameters(self, output="conclusions"):
        if output != "conclusions":
            raise ValueError("only conclusions are queryable")
        return self._call(output, output + "/parameters")

    def conclusions(self, params, *, respond_async=False, idempotency_key=None, **selection):
        return self.query("conclusions", params, respond_async=respond_async,
                          idempotency_key=idempotency_key, **selection)

    def query(self, output, params, *, respond_async=False, idempotency_key=None, **selection):
        if output != "conclusions":
            raise ValueError("only conclusions are queryable")
        return self._call(output, output, body={**selection, "params": params},
                          respond_async=respond_async, idempotency_key=idempotency_key)

    def job(self, job_id):
        return self._client._request(self._path + "/jobs/" + quote(job_id, safe=""))

    def execution(self, execution_id):
        return self._client._request(self._path + "/executions/" + quote(execution_id, safe=""))["result"]

    def _call(self, output, path, query=None, body=None, respond_async=False, idempotency_key=None):
        return self._client._request(self._path + "/" + path,
                                     {**(query or {}), "serviceVersion": self.versions[output]}, body, respond_async, idempotency_key)
