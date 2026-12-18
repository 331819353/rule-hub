"""Rule Hub topic client. Requires Python 3.9+ and no third-party packages."""

import json
import threading
import time
from urllib.error import HTTPError
from urllib.parse import quote, urlencode, urlsplit
from urllib.request import HTTPRedirectHandler, Request, build_opener


class RuleHubError(Exception):
    def __init__(self, status, message, code, request_id, *, stream_error=False):
        super().__init__(f"{code} (HTTP {status}, request {request_id or 'unknown'}): {message}")
        self.status = status
        self.code = code
        self.request_id = request_id
        self.stream_error = stream_error


class _NoRedirect(HTTPRedirectHandler):
    def redirect_request(self, req, fp, code, msg, headers, newurl):
        return None


class RuleHub:
    def __init__(self, origin, access_token=None, *, username=None, password=None, timeout=120, max_response_bytes=None):
        parsed = urlsplit(origin)
        if (parsed.scheme not in {"http", "https"} or not parsed.netloc
                or parsed.username is not None or parsed.password is not None
                or parsed.query or parsed.fragment or parsed.path not in {"", "/"}):
            raise ValueError("origin must be an HTTP(S) origin")
        if (username is None) != (password is None):
            raise ValueError("both username and password are required")
        if username is None and not access_token:
            raise ValueError("username and password (or access_token) are required")
        if username is not None and (not username or not password):
            raise ValueError("username and password must be non-empty")
        self._origin = origin.rstrip("/")
        self._token_url = self._origin + "/api/v1/auth/token"
        self._base = self._origin + "/api/v1/topics"
        self._username = username
        self._password = password
        self._token = access_token
        self._token_expires_at = None
        self._lock = threading.Lock()
        self._http = build_opener(_NoRedirect())
        self.timeout = timeout
        self.max_response_bytes = max_response_bytes

    def exchange_token(self):
        """Exchange long-lived username/password credentials for a short-lived Bearer ticket."""
        if self._username is None:
            raise ValueError("username and password are required to exchange a ticket")
        with self._lock:
            return self._exchange_locked()

    def _exchange_locked(self):
        encoded = json.dumps({"username": self._username, "password": self._password}, allow_nan=False).encode("utf-8")
        headers = {"Accept": "application/json", "Content-Type": "application/json"}
        try:
            with self._http.open(Request(self._token_url, encoded, headers, method="POST"), timeout=self.timeout) as response:
                payload = self._read_json(response)
        except HTTPError as error:
            raise self._http_error(error) from error
        token = payload.get("accessToken") if isinstance(payload, dict) else None
        if not isinstance(token, str) or not token:
            raise RuleHubError(502, "Ticket exchange response missing accessToken", "INVALID_TICKET_RESPONSE", None)
        expires_in = payload.get("expiresIn", 3600)
        ttl = int(expires_in) if isinstance(expires_in, (int, float)) else 3600
        self._token = token
        self._token_expires_at = time.monotonic() + max(0, ttl - 30)
        return token

    def _get_token(self, *, force_refresh=False):
        with self._lock:
            if self._username is not None:
                expired = self._token_expires_at is not None and time.monotonic() >= self._token_expires_at
                if force_refresh or not self._token or expired:
                    return self._exchange_locked()
            return self._token

    def _http_error(self, error):
        with error:
            try:
                payload = self._read_json(error)
            except (ValueError, UnicodeError):
                payload = {}
            payload = payload if isinstance(payload, dict) else {}
            details = payload.get("error", {})
            return RuleHubError(error.code, details.get("message", error.reason),
                                details.get("code", "HTTP_ERROR"), payload.get("requestId"))

    def topics(self):
        return self._request("")["items"]

    def topic(self, code):
        """Discover versions once and pin subsequent calls to the authorized release of each output."""
        for entry in self.topics():
            if entry["topicCode"] == code:
                return Topic(self, code, entry["outputs"])
        raise KeyError(code)

    def _open(self, path, query=None, body=None, respond_async=False, idempotency_key=None, accept=None):
        encoded = json.dumps(body, allow_nan=False).encode("utf-8") if body is not None else None
        base_headers = {"Accept": accept or "application/json"}
        if idempotency_key:
            if not respond_async:
                raise ValueError("idempotency_key applies to asynchronous submissions")
            base_headers["Idempotency-Key"] = idempotency_key
        if respond_async:
            base_headers["Prefer"] = "respond-async"
        if encoded is not None:
            base_headers["Content-Type"] = "application/json"
        url = self._base + path
        if query:
            url += "?" + urlencode(query)

        retried = False
        while True:
            token = self._get_token(force_refresh=retried)
            headers = {**base_headers, "Authorization": f"Bearer {token}"}
            try:
                return self._http.open(Request(url, encoded, headers), timeout=self.timeout)
            except HTTPError as error:
                if error.code == 401 and self._username is not None and not retried:
                    error.close()
                    retried = True
                    continue
                raise self._http_error(error) from error

    def _request(self, path, query=None, body=None, respond_async=False, idempotency_key=None, accept=None):
        with self._open(path, query, body, respond_async, idempotency_key, accept=accept) as response:
            content_type = (response.headers.get("Content-Type") or "").split(";", 1)[0].strip().lower()
            if content_type == "text/event-stream":
                return self._assemble_conclusion_stream(response)
            return self._read_json(response)

    def _stream_sse(self, path, query=None, body=None):
        with self._open(path, query, body, accept="text/event-stream") as response:
            content_type = (response.headers.get("Content-Type") or "").split(";", 1)[0].strip().lower()
            if content_type != "text/event-stream":
                payload = self._read_json(response)
                raise RuleHubError(response.status, "Expected text/event-stream response",
                                   "UNEXPECTED_CONTENT_TYPE", response.headers.get("X-Request-ID"))
            yield from self._iter_sse_events(response)

    def _iter_sse_events(self, response):
        request_id = response.headers.get("X-Request-ID")
        total_bytes = 0
        event_name = None
        data_lines = []

        def flush():
            nonlocal event_name, data_lines
            if not data_lines:
                event_name = None
                return None
            raw = "\n".join(data_lines)
            line_name = event_name
            event_name = None
            data_lines = []
            try:
                parsed = json.loads(raw)
            except ValueError as exc:
                raise RuleHubError(502, "Malformed JSON payload in SSE event", "INVALID_SSE_EVENT",
                                   request_id, stream_error=True) from exc
            # The event name travels in data.event; an SSE event: line is only a fallback.
            name = parsed.get("event") if isinstance(parsed, dict) and parsed.get("event") else (line_name or "message")
            return (name, parsed)

        while True:
            raw_line = response.readline()
            if not raw_line:
                break
            total_bytes += len(raw_line)
            if self.max_response_bytes is not None and total_bytes > self.max_response_bytes:
                raise RuleHubError(response.status, "Narrow the query or request a smaller page",
                                   "RESPONSE_TOO_LARGE", request_id)
            line = raw_line.decode("utf-8").rstrip("\r\n")
            if line == "":
                event = flush()
                if event is not None:
                    yield event
                continue
            if line.startswith(":"):
                continue
            field, sep, value = line.partition(":")
            if sep and value.startswith(" "):
                value = value[1:]
            if field == "event":
                event_name = value
            elif field == "data":
                data_lines.append(value)

        trailing = flush()
        if trailing is not None:
            yield trailing

    def _assemble_conclusion_stream(self, response):
        """Consume the SSE stream and return {"answer": html}.

        The stream carries only message events; concatenating their answer
        fragments in order gives the complete HTML conclusion. The stream ends
        when the server closes the connection.
        """
        answer = []
        for event_name, data in self._iter_sse_events(response):
            if event_name != "message" or not isinstance(data, dict):
                continue
            answer.append(data.get("answer", ""))
        return {"answer": "".join(answer)}

    def _read_json(self, response):
        if self.max_response_bytes is None:
            return json.load(response)
        data = response.read(self.max_response_bytes + 1)
        if len(data) > self.max_response_bytes:
            raise RuleHubError(response.status, "Narrow the query or request a smaller page",
                               "RESPONSE_TOO_LARGE", response.headers.get("X-Request-ID"))
        return json.loads(data)


# Each output is an independent endpoint: POST /conclusions (SSE), /data and /charts (JSON).
OUTPUTS = ("conclusions", "data", "charts")


def _check_output(output):
    if output not in OUTPUTS:
        raise ValueError("output must be one of " + ", ".join(OUTPUTS))


class Topic:
    def __init__(self, client, code, versions):
        self._client = client
        self._path = "/" + quote(code, safe="")
        self.versions = dict(versions)

    def openapi(self, output=None):
        if output is not None:
            _check_output(output)
        query = {"serviceVersion": self.versions[output]} if output else None
        return self._client._request(self._path + "/openapi.json", query)

    def parameters(self, output="conclusions"):
        _check_output(output)
        return self._call(output, output + "/parameters")

    def stream_conclusions(self, params, **selection):
        """Yield parsed (event_name, data) tuples; the stream only carries "message" events."""
        query = {"serviceVersion": self.versions["conclusions"]} if "conclusions" in self.versions else None
        yield from self._client._stream_sse(self._path + "/conclusions", query=query, body={**selection, "params": params})

    def stream_answer(self, params, **selection):
        """Yield the HTML answer fragments as they are written, token by token."""
        for event_name, data in self.stream_conclusions(params, **selection):
            if event_name == "message":
                yield data.get("answer", "")

    def conclusions(self, params, *, respond_async=False, idempotency_key=None, **selection):
        return self.query("conclusions", params, respond_async=respond_async,
                          idempotency_key=idempotency_key, **selection)

    def data(self, params, *, page=1, page_size=100, result_id=None, respond_async=False, idempotency_key=None, **selection):
        """Process the data and return the requested page of every dataset (or only result_id).

        The complete result is kept for 24 hours under executionId; read further
        pages with data_page so that all pages come from the same result.
        """
        if result_id is not None:
            selection["resultId"] = result_id
        return self.query("data", params, respond_async=respond_async, idempotency_key=idempotency_key,
                          page=page, pageSize=page_size, **selection)

    def data_page(self, execution_id, *, page=1, page_size=100, result_id=None):
        """Read one page of a stored data result without processing the data again."""
        query = {"page": page, "pageSize": page_size}
        if result_id is not None:
            query["resultId"] = result_id
        return self._client._request(self._path + "/data/" + quote(execution_id, safe=""), query)

    def iter_rows(self, params, result_id, *, page_size=1000, **selection):
        """Yield every row of one dataset, page by page, from a single processed result."""
        result = self.data(params, page_size=page_size, result_id=result_id, **selection)
        page = 1
        while True:
            dataset = result["datasets"][0]
            yield from dataset["rows"]
            if page >= dataset["totalPages"]:
                return
            page += 1
            result = self.data_page(result["executionId"], page=page, page_size=page_size, result_id=result_id)

    def charts(self, params, *, respond_async=False, idempotency_key=None, **selection):
        """Return chart specifications generated from the processed data."""
        return self.query("charts", params, respond_async=respond_async, idempotency_key=idempotency_key, **selection)

    def query(self, output, params, *, respond_async=False, idempotency_key=None, **selection):
        _check_output(output)
        accept = "text/event-stream, application/json" if output == "conclusions" and not respond_async else "application/json"
        return self._call(output, output, body={**selection, "params": params},
                          respond_async=respond_async, idempotency_key=idempotency_key, accept=accept)

    def job(self, job_id):
        return self._client._request(self._path + "/jobs/" + quote(job_id, safe=""))

    def execution(self, execution_id):
        payload = self._client._request(self._path + "/executions/" + quote(execution_id, safe=""))
        if isinstance(payload, dict) and "result" in payload:
            return payload["result"]
        return payload

    def _call(self, output, path, query=None, body=None, respond_async=False, idempotency_key=None, accept=None):
        params = dict(query or {})
        if output in self.versions:
            params["serviceVersion"] = self.versions[output]
        return self._client._request(self._path + "/" + path, params or None, body,
                                     respond_async, idempotency_key, accept=accept)
