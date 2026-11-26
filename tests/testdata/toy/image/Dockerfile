# Test image for integration tests: Python, pinned pytest, git (used as a
# patch tool by the fake provider) and coreutils timeout.
FROM python:3.12-slim
RUN apt-get update \
 && apt-get install -y --no-install-recommends git \
 && rm -rf /var/lib/apt/lists/* \
 && pip install --no-cache-dir pytest==8.3.4 \
 && useradd --create-home --uid 10001 agent
USER agent
WORKDIR /work
