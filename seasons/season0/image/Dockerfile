# Season 0 image: used for agent containers and judge containers.
# The build context is this directory only, so hidden tests and reference
# patches are never sent to the image builder.
FROM python:3.12-slim
RUN apt-get update \
 && apt-get install -y --no-install-recommends git \
 && rm -rf /var/lib/apt/lists/* \
 && pip install --no-cache-dir pytest==8.3.4 \
 && useradd --create-home --uid 10001 agent
USER agent
WORKDIR /work
