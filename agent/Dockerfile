# Rule Hub 智能体服务：DeerFlow harness + Rule Hub 内部契约适配层。
# 使用本机已有的 Python 3.12 与 uv 镜像，依赖按 uv.lock 锁定安装（含 PostgreSQL 驱动）。
ARG UV_IMAGE=ghcr.io/astral-sh/uv:python3.12-bookworm-slim
ARG PYTHON_IMAGE=docker.io/library/python:3.12-slim
FROM ${UV_IMAGE} AS uv
FROM ${PYTHON_IMAGE}
COPY --from=uv /usr/local/bin/uv /usr/local/bin/uv
WORKDIR /app/deerflow
ENV UV_PYTHON_DOWNLOADS=never UV_LINK_MODE=copy PYTHONDONTWRITEBYTECODE=1 PYTHONUNBUFFERED=1
# 内网无法直连 pypi.org，改用国内镜像；镜像命中未缓存包时会回源，超时放宽并冻结锁文件避免重解析。
ARG UV_DEFAULT_INDEX=https://mirrors.aliyun.com/pypi/simple
ENV UV_DEFAULT_INDEX=${UV_DEFAULT_INDEX} UV_HTTP_TIMEOUT=600

# 第三方依赖单独成层，修改适配层或技能时无需重新下载。
COPY agent/deerflow/pyproject.toml agent/deerflow/uv.lock agent/deerflow/README.md ./
COPY agent/deerflow/packages/harness/pyproject.toml packages/harness/
COPY agent/deerflow/packages/extension-api/pyproject.toml packages/extension-api/
RUN --mount=type=cache,target=/root/.cache/uv uv sync --frozen --no-dev --extra postgres --no-install-workspace
COPY agent/deerflow/packages/ packages/
RUN --mount=type=cache,target=/root/.cache/uv uv sync --frozen --no-dev --extra postgres

# 适配层、DeerFlow 配置与 Rule Hub 技能。技能放在 DeerFlow 不扫描的目录，由适配层按名称读取，与 pi 共用同一份来源。
WORKDIR /app
COPY agent/rulehub_agent/ /app/rulehub_agent/
COPY agent/config.yaml agent/extensions_config.json /app/
COPY skills/ /app/rulehub-skills/
COPY agent/tests/ /app/agent_tests/
ENV PATH="/app/deerflow/.venv/bin:${PATH}" PYTHONPATH=/app \
    DEER_FLOW_PROJECT_ROOT=/app DEER_FLOW_HOME=/var/lib/rulehub-agent/home \
    DEER_FLOW_CONFIG_PATH=/app/config.yaml DEER_FLOW_EXTENSIONS_CONFIG_PATH=/app/extensions_config.json
RUN useradd --uid 1000 --create-home agent && install -d -m 0700 -o agent -g agent /var/lib/rulehub-agent
USER agent
EXPOSE 8092
CMD ["python", "-m", "rulehub_agent"]
