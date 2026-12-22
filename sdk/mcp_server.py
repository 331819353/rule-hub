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
Output = Literal["conclusions", "data", "charts"]
Page = Annotated[int, Field(ge=1)]
PageSize = Annotated[int, Field(ge=1, le=1000)]

client = RuleHub(
    os.environ["RULEHUB_URL"],
    access_token=os.environ.get("RULEHUB_ACCESS_TOKEN"),
    username=os.environ.get("RULEHUB_USERNAME"),
    password=os.environ.get("RULEHUB_PASSWORD"),
    max_response_bytes=256 * 1024,
)
server = MCPServer("rule-hub", instructions="Discover topics first and pass the service version advertised for the chosen output. "
                   "conclusions returns {answer} with the complete HTML conclusion, data returns processed datasets page by page, "
                   "charts returns chart specifications, each with a self-contained HTML card in charts[].html. Read further data pages with get_data_page. "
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
    """List authorized topics and the service version of each output they release."""
    return {"items": client.topics()}


@read_tool
def get_contract(topic_code: Code, output: Output, service_version: Version) -> dict[str, Any]:
    """Get the OpenAPI contract at the selected version, including query parameter schemas."""
    return Topic(client, topic_code, {output: service_version}).openapi(output)


@read_tool
def query_output(topic_code: Code, output: Output, service_version: Version,
                 params: dict[str, Any], section_code: Code | None = None, dataset_id: str | None = None,
                 page_size: PageSize = 100) -> dict[str, Any]:
    """Read the HTML conclusion ({answer}), the first page of the processed data ({executionId, datasets}) or charts ({charts})."""
    topic = Topic(client, topic_code, {output: service_version})
    selection = {}
    if section_code:
        selection["sectionCode"] = section_code
    if dataset_id:
        selection["datasetId"] = dataset_id
    if output == "data":
        selection["pageSize"] = page_size
    return topic.query(output, params, **selection)


@read_tool
def get_data_page(topic_code: Code, execution_id: Code, result_id: str, page: Page, page_size: PageSize = 100) -> dict[str, Any]:
    """Read one page of a dataset from a data result returned by query_output, without processing the data again."""
    return Topic(client, topic_code, {}).data_page(execution_id, page=page, page_size=page_size, result_id=result_id)


@read_tool
def get_execution(topic_code: Code, execution_id: Code) -> dict[str, Any]:
    """Retrieve a completed execution by ID, under the current credential and data grants."""
    return Topic(client, topic_code, {}).execution(execution_id)


if __name__ == "__main__":
    server.run(transport="stdio")
