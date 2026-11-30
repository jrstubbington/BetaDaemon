# syntax=docker/dockerfile:1
#
# BetaDaemon ML service (FastAPI + CPU-only PyTorch).
# Build context: services/ml (set by docker compose).
#
# MODEL_DIR: directory where trainer.py persists/loads model.pt.
# Default here is /models; docker-compose overrides it to /data/models so the
# model shares the same persistent volume as the core service's SQLite DB.

FROM python:3.12-slim

ENV PYTHONDONTWRITEBYTECODE=1 \
    PYTHONUNBUFFERED=1 \
    MODEL_DIR=/models

WORKDIR /app

# CPU-only PyTorch first — avoids pulling multi-GB CUDA wheels from PyPI.
RUN pip install --no-cache-dir --index-url https://download.pytorch.org/whl/cpu torch

# Remaining deps. requirements.txt also lists `torch` (unpinned); filter that
# line out so the already-installed CPU wheel is kept.
COPY requirements.txt ./
RUN grep -vi '^torch' requirements.txt > /tmp/reqs.txt \
    && pip install --no-cache-dir -r /tmp/reqs.txt

# Persistent model checkpoint location (overridden to /data/models by compose).
RUN mkdir -p /models

# Application code (features.py, main.py, trainer.py, model/lstm.py, ...).
COPY . .

EXPOSE 8000
CMD ["uvicorn", "main:app", "--host", "0.0.0.0", "--port", "8000"]