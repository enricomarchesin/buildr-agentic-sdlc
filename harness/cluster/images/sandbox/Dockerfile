# The image of every sandbox pod: a build's, a review's and each step of a grading. What the
# sbx kit's image gave them, as far as it is known: Go, Docker, the grader at the version the
# kit had, the programs the checks call, the user. One image, as under sbx one template, so a
# program is graded with the tools it was built and reviewed with.
# Built in the cluster by ../build.sh and pushed to the cluster's registry under a tag that is
# never pushed twice. (Until 2 December 2026 this was the grading step image, without Docker.)
FROM golang:1.27
ARG CLAUDE_CODE_VERSION=2.1.306
ENV DEBIAN_FRONTEND=noninteractive
RUN apt-get update -q \
 && apt-get install -y -q --no-install-recommends tini sudo git ca-certificates curl procps python3 python3-pip \
      nodejs npm util-linux bubblewrap mosquitto mosquitto-clients iproute2 python3-yaml tcpdump \
      docker.io docker-cli docker-buildx python3-venv jq file less make gcc libc6-dev unzip xz-utils \
 && pip3 install --break-system-packages -q paho-mqtt \
 && npm install -g --no-fund --no-audit "@anthropic-ai/claude-code@${CLAUDE_CODE_VERSION}" \
 && npm cache clean --force && rm -rf /var/lib/apt/lists/*
# grade.sh still runs `apt-get update` in a pod that has no internet: fail fast, do not wait.
RUN printf 'Acquire::http::Timeout "5";\nAcquire::https::Timeout "5";\nAcquire::Retries "0";\n' >/etc/apt/apt.conf.d/99-no-waiting
RUN useradd -m -u 1000 -s /bin/bash agent && usermod -aG sudo,docker agent \
 && mkdir -p /home/agent/go && chown -R agent:agent /home/agent /go \
 && echo 'agent ALL=(ALL) NOPASSWD:ALL' >/etc/sudoers.d/agent \
 && echo 'Defaults secure_path="/usr/local/go/bin:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"' >/etc/sudoers.d/path \
 && chmod 1777 /tmp
# Every program the checks call must be here, or the build of the image fails.
RUN for t in mosquitto mosquitto_sub ip tcpdump bwrap runuser pgrep zic tini sudo git claude python3 docker dockerd jq make gcc; do \
      command -v "$t" >/dev/null || { echo "missing tool: $t"; exit 1; }; done \
 && python3 -c "import paho.mqtt, yaml"
RUN { echo "os:          $(. /etc/os-release && echo "$PRETTY_NAME")"; \
      echo "go:          $(go version)"; \
      echo "claude:      $(claude --version)"; \
      echo "node:        $(node --version)"; \
      echo "bwrap:       $(bwrap --version)"; \
      echo "mosquitto:   $(dpkg-query -W -f='${Version}' mosquitto)"; \
      echo "python:      $(python3 --version)"; \
      echo "docker:      $(docker --version)"; } >/image-facts
# The Docker daemon is not started here: a build or review pod starts it (../../pod-start.sh), a
# grading step has no use for it.
CMD ["sh", "-c", "{ echo \"kernel:      $(uname -r)\"; cat /image-facts; } >/ready; exec tini -- sleep infinity"]
