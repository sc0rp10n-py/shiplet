FROM python:3.13-slim
WORKDIR /app
COPY worker.py .
USER nobody
CMD ["python", "worker.py"]
