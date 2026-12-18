FROM docker.io/library/debian:bookworm-slim@sha256:e67eeead736ff7bbe258ef088bff683635c561b1fcfefad0806c1df4ab49ce0e AS omp-fetch
ARG OMP_VERSION=19.8.2
ARG OMP_SHA256=785fbbe9463831d1e5848def84c1f14d5170698347b7f0bb68900c063fcb3c19
RUN echo fetch

FROM docker.io/library/debian:bookworm-slim@sha256:e67eeead736ff7bbe258ef088bff683635c561b1fcfefad0806c1df4ab49ce0e
COPY --from=omp-fetch /usr/local/bin/omp /usr/local/bin/omp
ENV HOME=/tmp/housekeeper-home \
    GIT_TERMINAL_PROMPT=0
USER 1000:1000
WORKDIR /work
ENTRYPOINT ["python3", "-m", "housekeeper_runner"]
