FROM python:3.14.11-slim-trixie@sha256:6d1ef73b35eb9aa9e2e268517bc82e2e8ec7a74dbac397b46c70b020331084d0
WORKDIR /app
COPY api.py .
USER 65532:65532
EXPOSE 8080
HEALTHCHECK --interval=1s --timeout=2s --retries=10 CMD ["python", "-c", "from urllib.request import urlopen; urlopen('http://localhost:8080/jobs/next', timeout=1).close()"]
CMD ["python", "api.py"]
