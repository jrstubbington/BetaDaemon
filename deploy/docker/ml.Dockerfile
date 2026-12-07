# syntax=docker/dockerfile:1
#
# BetaDaemon ML service (FastAPI + CPU-only PyTorch).
# Build from the REPOSITORY ROOT so the shared root .dockerignore applies:
#   docker build -f deploy/docker/ml.Dockerfile -t betadaemon-ml:latest .
#
# MODEL_DIR: directory where trainer.py persists/loads model.pt.
# Default here is /models; docker-compose overrides it to /data/models so the
# model shares the same persistent volume as the core service's SQLite DB.

FROM python:3.12-slim

ENV PYTHONDONTWRITEBYTECODE=1 \
    PYTHONUNBUFFERED=1 \
    MODEL_DIR=/models

WORKDIR /app

# Install dependencies from pinned requirements.txt as the single source of truth.
# Install the pinned CPU-only PyTorch wheel first to avoid pulling multi-GB CUDA wheels.
COPY services/ml/requirements.txt ./
RUN torch_spec="$(grep -i '^torch==' requirements.txt)" \
    && pip install --no-cache-dir --index-url https://download.pytorch.org/whl/cpu "$torch_spec" \
    && grep -vi '^torch' requirements.txt > /tmp/reqs.txt \
    && pip install --no-cache-dir -r /tmp/reqs.txt \
    && rm -f /tmp/reqs.txt

# Persistent model checkpoint location (overridden to /data/models by compose).
RUN mkdir -p /models

# Application code (features.py, main.py, trainer.py, model/lstm.py, ...).
COPY services/ml/ ./

EXPOSE 8000
CMD ["uvicorn", "main:app", "--host", "0.0.0.0", "--port", "8000"]
