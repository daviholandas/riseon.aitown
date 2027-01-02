FROM python:3.15.3-alpine3.24@sha256:8dd93c7c85ffa0a934cdbc771f47a0ed90866abb0a0a06ecc3a158764db1d9f1
RUN apk upgrade --no-cache && python -m pip uninstall --yes pip
WORKDIR /app
COPY api.py .
USER 65532:65532
EXPOSE 8080
HEALTHCHECK --interval=1s --timeout=2s --retries=10 CMD ["python", "-c", "from urllib.request import urlopen; urlopen('http://localhost:8080/jobs/next', timeout=1).close()"]
CMD ["python", "api.py"]
