# Titan-Admin: admin-only overview of one machine (read-only).
FROM python:3.12-slim
RUN pip install --no-cache-dir psutil flask gunicorn
WORKDIR /app
COPY app.py collector.py /app/
COPY static /app/static
VOLUME /data
EXPOSE 9800
HEALTHCHECK --interval=30s --timeout=5s --start-period=20s --retries=3 \
  CMD python3 -c "import urllib.request,sys; sys.exit(0 if urllib.request.urlopen('http://127.0.0.1:9800/health',timeout=4).status==200 else 1)"
# One worker: the collector keeps its state in this process.
CMD ["gunicorn", "--bind", "0.0.0.0:9800", "--workers", "1", "--threads", "4", "--timeout", "60", "app:app"]
