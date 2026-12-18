# 自订算子的脚本执行器。标准库之外的模块由 requirements.txt 声明，仅在构建时安装；运行时没有网络，无法再安装。
ARG PYTHON_IMAGE=docker.io/library/python:3.12-slim
FROM ${PYTHON_IMAGE}
ENV PYTHONDONTWRITEBYTECODE=1 PYTHONUNBUFFERED=1
COPY requirements.txt /app/
RUN pip install --no-cache-dir --disable-pip-version-check --root-user-action=ignore -r /app/requirements.txt && python -m compileall -q /usr/local/lib/python3.12/site-packages
COPY runner.py child.py /app/
RUN chmod 0755 /app && chmod 0644 /app/*.py /app/requirements.txt
WORKDIR /
CMD ["python", "-I", "/app/runner.py"]
