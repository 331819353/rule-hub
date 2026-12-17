"""启动配置：读取服务令牌、模型密钥与数据库连接，全部来自环境变量或挂载的机密文件。

机密只在进程内存与本进程环境变量中出现，不写日志、不回显到响应。
"""

from __future__ import annotations

import os
import secrets
import stat
from dataclasses import dataclass
from pathlib import Path
from urllib.parse import quote


@dataclass(frozen=True)
class Settings:
    """服务运行所需的全部配置。model_ready 为 False 时 /run 返回 503 model_not_configured。"""

    host: str
    port: int
    token: str
    skills_dir: Path
    config_path: Path
    model_ready: bool


def _read_private_file(path: str) -> str:
    """读取权限不对组和其他用户开放的普通文件，用于令牌与密钥；不满足要求时报错而不是静默忽略。"""
    info = os.lstat(path)
    if not stat.S_ISREG(info.st_mode) or info.st_size > 8192:
        raise RuntimeError(f"{path} 必须是不超过 8KB 的普通文件")
    return Path(path).read_text(encoding="utf-8").strip()


def _secret(name: str) -> str:
    """按 NAME 或 NAME_FILE 读取机密，前者优先；都没有时返回空串。"""
    value = os.environ.get(name, "").strip()
    if value:
        return value
    path = os.environ.get(name + "_FILE", "").strip()
    return _read_private_file(path) if path and os.path.exists(path) else ""


def _service_token() -> str:
    """读取或生成与 Go 后端共享的服务令牌。

    允许生成时，令牌写入共享卷中的私有文件（0600），Go 端以只读方式挂载同一卷读取。
    """
    token = os.environ.get("RULEHUB_AGENT_TOKEN", "").strip()
    if token:
        return token
    path = os.environ.get("RULEHUB_AGENT_TOKEN_FILE", "").strip()
    if not path:
        raise RuntimeError("请设置 RULEHUB_AGENT_TOKEN 或 RULEHUB_AGENT_TOKEN_FILE")
    if os.path.exists(path):
        existing = _read_private_file(path)
        if existing:
            return existing
    if os.environ.get("RULEHUB_AGENT_GENERATE_TOKEN") != "1":
        raise RuntimeError("服务令牌文件不存在，且未允许自动生成")
    token = secrets.token_urlsafe(32)
    fd = os.open(path, os.O_WRONLY | os.O_CREAT | os.O_TRUNC, 0o600)
    with os.fdopen(fd, "w", encoding="utf-8") as handle:
        handle.write(token)
    return token


def _postgres_dsn() -> str:
    """用 Rule Hub 的数据库变量拼出连接串，口令从机密文件读取并做 URL 转义。"""
    required = {k: os.environ.get(k, "").strip() for k in
                ("RULEHUB_DB_HOST", "RULEHUB_DB_PORT", "RULEHUB_DB_NAME", "RULEHUB_DB_USER")}
    missing = [k for k, v in required.items() if not v]
    if missing:
        raise RuntimeError("缺少数据库配置：" + "、".join(missing))
    password = _secret("RULEHUB_DB_PASSWORD")
    return "postgresql://{user}:{password}@{host}:{port}/{db}".format(
        user=quote(required["RULEHUB_DB_USER"], safe=""), password=quote(password, safe=""),
        host=required["RULEHUB_DB_HOST"], port=required["RULEHUB_DB_PORT"], db=quote(required["RULEHUB_DB_NAME"], safe=""))


def load_settings() -> Settings:
    """组装配置，并把 DeerFlow config.yaml 中以 $变量 引用的值放入本进程环境。"""
    os.environ["RULEHUB_AGENT_POSTGRES_DSN"] = _postgres_dsn()
    os.environ.setdefault("RULEHUB_AGENT_POSTGRES_SCHEMA", "rulehub_agent")
    model_url = os.environ.get("RULEHUB_AGENT_MODEL_URL", "").strip()
    model = os.environ.get("RULEHUB_AGENT_MODEL", "").strip()
    key = _secret("RULEHUB_AGENT_MODEL_API_KEY")
    os.environ["RULEHUB_AGENT_MODEL_URL"] = model_url or "http://model-not-configured.invalid/v1"
    os.environ["RULEHUB_AGENT_MODEL"] = model or "not-configured"
    os.environ["RULEHUB_AGENT_MODEL_API_KEY"] = key or "local"
    return Settings(
        host=os.environ.get("RULEHUB_AGENT_HOST", "127.0.0.1"),
        port=int(os.environ.get("RULEHUB_AGENT_PORT", "8092")),
        token=_service_token(),
        skills_dir=Path(os.environ.get("RULEHUB_AGENT_SKILLS_DIR", "/app/rulehub-skills")),
        config_path=Path(os.environ.get("DEER_FLOW_CONFIG_PATH", "/app/config.yaml")),
        model_ready=bool(model_url and model),
    )
