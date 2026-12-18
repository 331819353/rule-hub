"""Run the read-only Rule Hub MCP adapter with the stdio transport."""

import os
from functools import wraps
from urllib.error import URLError
from typing import Annotated, Any, Literal

from mcp.server import MCPServer
from mcp.server.mcpserver.exceptions import ToolError
from mcp_types import ToolAnnotations
from pydantic import Field

from rulehub import RuleHub, RuleHubError, Topic

Code = Annotated[str, Field(pattern=r"^[A-Za-z0-9_-]{1,64}$")]
Version = Annotated[int, Field(gt=0)]
Output = Literal["conclusions"]

client = RuleHub(
    os.environ["RULEHUB_URL"],
    access_token=os.environ.get("RULEHUB_ACCESS_TOKEN"),
    username=os.environ.get("RULEHUB_USERNAME"),
    password=os.environ.get("RULEHUB_PASSWORD"),
    max_response_bytes=256 * 1024,
)
server = MCPServer("rule-hub", instructions="Discover topics first and pass the advertised conclusions service version. "
                   "Conclusions are streamed via SSE and returned as {answer} with the complete HTML conclusion. "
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


@read_tool
def discover_topics() -> dict[str, Any]:
    """List authorized topics and their conclusions service versions."""
    return {"items": client.topics()}


@read_tool
def get_contract(topic_code: Code, output: Output, service_version: Version) -> dict[str, Any]:
    """Get the conclusions OpenAPI contract at the selected version, including query parameter schemas."""
    return Topic(client, topic_code, {output: service_version}).openapi(output)


@read_tool
def query_output(topic_code: Code, output: Output, service_version: Version,
                 params: dict[str, Any], section_code: Code | None = None, dataset_id: str | None = None,
                 result_type: Literal["conclusion", "data", "chart"] = "conclusion") -> dict[str, Any]:
    """Read the HTML conclusion ({answer}), or with result_type the processed data ({datasets}) or charts ({charts})."""
    topic = Topic(client, topic_code, {output: service_version})
    selection = {}
    if section_code:
        selection["sectionCode"] = section_code
    if dataset_id:
        selection["datasetId"] = dataset_id
    if result_type != "conclusion":
        selection["type"] = result_type
    return topic.query(output, params, **selection)


@read_tool
def get_execution(topic_code: Code, execution_id: Code) -> dict[str, Any]:
    """Retrieve a completed conclusion execution by ID, under the current credential and data grants."""
    return Topic(client, topic_code, {}).execution(execution_id)


if __name__ == "__main__":
    server.run(transport="stdio")
