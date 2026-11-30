FROM python:3.12-slim
RUN apt-get update && apt-get install -y --no-install-recommends ffmpeg && rm -rf /var/lib/apt/lists/*
# Unpinned on purpose: Microsoft changes the endpoint; rebuild to pick up fixes.
RUN pip install --no-cache-dir "edge-tts>=7.4.2"
COPY server.py /app/server.py
USER nobody
EXPOSE 5050
CMD ["python", "/app/server.py"]
