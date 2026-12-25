# DataFusion 执行服务。只执行平台生成的查询，不含用户脚本，运行时没有网络。
ARG PYTHON_IMAGE=docker.io/library/python:3.12-slim
FROM ${PYTHON_IMAGE}
ENV PYTHONDONTWRITEBYTECODE=1 PYTHONUNBUFFERED=1
# 分配器在进程启动时就初始化，以下设置不能放到代码里：
# mimalloc 默认各预留约 1GB 虚拟地址，tokio 按核数起线程，glibc 又为每个线程预留分配区。
ENV MIMALLOC_ARENA_RESERVE=32768 TOKIO_WORKER_THREADS=1 MALLOC_ARENA_MAX=2 ARROW_DEFAULT_MEMORY_POOL=system
COPY requirements.txt /app/
RUN pip install --no-cache-dir --disable-pip-version-check --root-user-action=ignore -r /app/requirements.txt
COPY server.py functions.py /app/
# 命名卷首次挂载时沿用此目录的属主，服务因此不需要任何额外权限。
RUN groupadd --gid 1000 rulehub && useradd --uid 1000 --gid rulehub --no-create-home --shell /usr/sbin/nologin rulehub \
    && chmod 0755 /app && chmod 0644 /app/* && install -d -m 0750 -o rulehub -g rulehub /run/rulehub-datafusion
USER rulehub
WORKDIR /tmp
CMD ["python", "-I", "/app/server.py"]
