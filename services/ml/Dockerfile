FROM python:3.13-slim@sha256:168d3a5d10f2152f8e8d77b6843ac82c22a846cfefeef7afdf9aa630404e82a7

LABEL org.opencontainers.image.title="Skadia ML"
LABEL org.opencontainers.image.description="Skadia ML service — embeddings, multimodal scoring, analytics"
LABEL org.opencontainers.image.licenses="AGPL-3.0-or-later"
LABEL org.opencontainers.image.source="https://github.com/skadia-app/skadia"

# Keep the software Vulkan driver out, including on package upgrades.
RUN printf '%s\n' 'path-exclude=/usr/share/vulkan/icd.d/lvp*' 'path-exclude=/usr/lib/*/libvulkan_lvp*' > /etc/dpkg/dpkg.cfg.d/no-software-vulkan \
    && apt-get update -qq && apt-get install -y -qq --no-install-recommends \
    ca-certificates \
    ffmpeg \
    poppler-utils \
    libheif-dev \
    libjxl-dev \
    build-essential \
    curl \
    libvulkan1 \
    mesa-vulkan-drivers \
    pci.ids \
    && rm -rf /var/lib/apt/lists/*
RUN test -z "$(find /usr -name 'libvulkan_lvp*' -o -name 'lvp*json')" \
    && test -s /usr/share/misc/pci.ids
WORKDIR /app
COPY requirements.txt .
ARG SKADIA_GIT_COMMIT=unknown
ARG SKADIA_GIT_COMMIT_TIME=unknown
ARG SKADIA_BUILD_TIME=unknown
ARG SKADIA_IMAGE_DIGEST=
ENV SKADIA_GIT_COMMIT=${SKADIA_GIT_COMMIT}
ENV SKADIA_GIT_COMMIT_TIME=${SKADIA_GIT_COMMIT_TIME}
ENV SKADIA_BUILD_TIME=${SKADIA_BUILD_TIME}
ENV SKADIA_IMAGE_DIGEST=${SKADIA_IMAGE_DIGEST}
ENV SKADIA_CONFIG_VERSION=1
RUN pip install --no-cache-dir -r requirements.txt
COPY . .
RUN groupadd -r -g 10001 mluser \
    && useradd -r -u 10001 -g mluser -d /app -s /usr/sbin/nologin mluser \
    && chown -R 10001:10001 /app
USER 10001:10001

HEALTHCHECK --interval=30s --timeout=3s --start-period=60s --retries=3 \
    CMD ["curl", "-fsS", "-o", "/dev/null", "--max-time", "2", "http://localhost:8000/livez"]

# Uvicorn waits for running requests before the service shuts down. Without a
# limit a long speech recognition would use up the time photos and videos need.
CMD ["uvicorn", "main:app", "--host", "0.0.0.0", "--port", "8000", "--timeout-graceful-shutdown", "5"]
