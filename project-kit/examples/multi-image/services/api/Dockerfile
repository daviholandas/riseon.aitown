FROM python:3.14.11-alpine3.24@sha256:648478d95d4e8bc6962522ad90027fbef3ffce2cfe17f964138dfab8f2c5b6c7
RUN apk upgrade --no-cache && python -m pip uninstall --yes pip
WORKDIR /app
COPY api.py .
USER 65532:65532
EXPOSE 8080
HEALTHCHECK --interval=1s --timeout=2s --retries=10 CMD ["python", "-c", "from urllib.request import urlopen; urlopen('http://localhost:8080/jobs/next', timeout=1).close()"]
CMD ["python", "api.py"]
