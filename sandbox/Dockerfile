# 自订算子的脚本执行器。只含 Python 标准库，不安装第三方依赖，运行时没有网络。
ARG PYTHON_IMAGE=docker.io/library/python:3.12-slim
FROM ${PYTHON_IMAGE}
ENV PYTHONDONTWRITEBYTECODE=1 PYTHONUNBUFFERED=1
COPY runner.py child.py /app/
RUN chmod 0755 /app && chmod 0644 /app/*.py
WORKDIR /
CMD ["python", "-I", "/app/runner.py"]
