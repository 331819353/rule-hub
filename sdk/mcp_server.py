"""Run the read-only Rule Hub MCP adapter with the stdio transport."""

import os
from functools import wraps
from urllib.error import URLError
from typing import Annotated, Any, Literal

from mcp.server import MCPServer
from mcp.server.mcpserver.exceptions import ToolError
from mcp_types import ToolAnnotations
from pydantic import BaseModel, ConfigDict, Field

from rulehub import RuleHub, RuleHubError, Topic

Code = Annotated[str, Field(pattern=r"^[A-Za-z0-9_-]{1,64}$")]
Version = Annotated[int, Field(gt=0)]
Output = Literal["rules", "data", "conclusions"]

client = RuleHub(os.environ["RULEHUB_URL"], os.environ["RULEHUB_API_KEY"], max_response_bytes=256 * 1024)
server = MCPServer("rule-hub", instructions="Discover topics first and pass the advertised output-specific service version. "
                   "Each response is limited to 256 KiB. Narrow the request if it exceeds that size.", log_level="WARNING")
readonly = ToolAnnotations(read_only_hint=True)


def read_tool(function):
    @wraps(function)
    def call(*args, **kwargs):
        try:
            return function(*args, **kwargs)
        except RuleHubError as error:
            raise ToolError(str(error)) from error
        except (URLError, TimeoutError) as error:
            raise ToolError("Rule Hub could not be reached before the request deadline") from error
    return server.tool(annotations=readonly)(call)


class Page(BaseModel):
    model_config = ConfigDict(extra="forbid")
    limit: Annotated[int, Field(ge=1, le=200)] = 50
    sectionCode: Code | None = None
    datasetId: str | None = None
    cursor: str | None = None


@read_tool
def discover_topics() -> dict[str, Any]:
    """List authorized topics, available outputs and their service versions."""
    return {"items": client.topics()}


@read_tool
def get_contract(topic_code: Code, output: Output, service_version: Version) -> dict[str, Any]:
    """Get the OpenAPI contract at the selected version, including query parameter schemas."""
    return Topic(client, topic_code, {output: service_version}).openapi(output)


@read_tool
def list_rules(topic_code: Code, service_version: Version,
               limit: Annotated[int, Field(ge=1, le=100)] = 20, cursor: str | None = None) -> dict[str, Any]:
    """List a page of authorized rule units. Continue using the returned nextCursor and the same limit."""
    topic = Topic(client, topic_code, {"rules": service_version})
    options = {"limit": limit}
    if cursor:
        options["cursor"] = cursor
    return topic.rules(**options)


@read_tool
def read_rule(topic_code: Code, service_version: Version, scene_code: Code, dataset_id: str | None = None) -> dict[str, Any]:
    """Read one rule unit and its published execution contract for an optional dataset."""
    topic = Topic(client, topic_code, {"rules": service_version})
    return topic.rule(scene_code, **({"datasetId": dataset_id} if dataset_id else {}))


@read_tool
def query_output(topic_code: Code, output: Literal["data", "conclusions"], service_version: Version,
                 params: dict[str, Any], section_code: Code | None = None, dataset_id: str | None = None,
                 page: Page | None = None) -> dict[str, Any]:
    """Query authorized facts or conclusions. For raw detail supply page (1–200 rows) with any dataset and section.
    For verified results use section_code and dataset_id to select a dataset.
    The service checks all matching rows. This MCP tool accepts at most 256 KiB of response data."""
    topic = Topic(client, topic_code, {output: service_version})
    selection = {}
    if page is not None:
        if output != "data" or section_code or dataset_id:
            raise ToolError("For detail use output=data and put sectionCode and datasetId inside page")
        selection["page"] = page.model_dump(exclude_none=True)
    else:
        if section_code:
            selection["sectionCode"] = section_code
        if dataset_id:
            selection["datasetId"] = dataset_id
    return topic.query(output, params, **selection)


@read_tool
def get_execution(topic_code: Code, execution_id: Code) -> dict[str, Any]:
    """Retrieve a completed execution by ID, under the current credential and data grants."""
    return Topic(client, topic_code, {}).execution(execution_id)


if __name__ == "__main__":
    server.run(transport="stdio")
