# The codex runtime layer, built FROM the season's project image (Gauntlet
# passes it as BASE_IMAGE). Pin the CLI version you checked the runtime's
# flags against (gauntlet.yaml → runtimes.codex).
ARG BASE_IMAGE
FROM ${BASE_IMAGE}
ARG CODEX_VERSION=latest
USER root
RUN if ! command -v npm >/dev/null; then \
      apt-get update && apt-get install -y --no-install-recommends nodejs npm && rm -rf /var/lib/apt/lists/*; \
    fi \
 && npm install -g "@openai/codex@${CODEX_VERSION}" \
 && npm cache clean --force
