FROM python:3.14.11-slim-trixie@sha256:6d1ef73b35eb9aa9e2e268517bc82e2e8ec7a74dbac397b46c70b020331084d0
WORKDIR /app
COPY app.py .
USER 65532:65532
EXPOSE 8080
CMD ["python", "app.py"]
