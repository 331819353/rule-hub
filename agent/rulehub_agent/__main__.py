"""进程入口：读取配置后用 uvicorn 启动服务。"""

import logging

import uvicorn

from .server import create_app
from .settings import load_settings


def main() -> None:
    """加载配置并监听；日志只记录事件与错误类型，不含请求内容和机密。"""
    logging.basicConfig(level=logging.INFO, format="%(asctime)s %(levelname)s %(name)s %(message)s")
    # 本服务的日志用独立处理器且不再向上传递：DeerFlow 运行时会给根日志器追加处理器，否则每条记两遍。
    own = logging.getLogger("rulehub_agent")
    handler = logging.StreamHandler()
    handler.setFormatter(logging.Formatter("%(asctime)s %(levelname)s %(name)s %(message)s"))
    own.addHandler(handler)
    own.setLevel(logging.INFO)
    own.propagate = False
    settings = load_settings()
    if not settings.model_ready:
        logging.getLogger("rulehub_agent").warning("model not configured; /run will answer 503")
    uvicorn.run(create_app(settings), host=settings.host, port=settings.port, log_level="warning", timeout_graceful_shutdown=230)


if __name__ == "__main__":
    main()
