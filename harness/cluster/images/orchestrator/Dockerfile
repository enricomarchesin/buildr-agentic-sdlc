# The image of the pod a build's loop runs in: Python, H4's dependencies as its lock file pins
# them, git. The pod has no internet, so nothing can be fetched when a run starts; H4's own
# code is not here, the launcher copies it in at each run.
# Built in the cluster by ../build.sh with H4's pyproject.toml and uv.lock beside this file;
# a change to the lock file needs a new tag.
FROM python:3.13-slim
ENV DEBIAN_FRONTEND=noninteractive PYTHONDONTWRITEBYTECODE=1 UV_PROJECT_ENVIRONMENT=/opt/h4-venv
RUN apt-get update -q \
 && apt-get install -y -q --no-install-recommends git tini ca-certificates procps \
 && rm -rf /var/lib/apt/lists/* \
 && pip install --no-cache-dir -q uv==0.12.18
COPY pyproject.toml uv.lock /opt/h4/
RUN uv sync --frozen --no-dev --no-cache --project /opt/h4 \
 && /opt/h4-venv/bin/python -c "import pydantic_ai, pydantic_ai_harness, anyio"
RUN useradd -m -u 1000 -s /bin/bash harness
RUN { echo "os:          $(. /etc/os-release && echo "$PRETTY_NAME")"; \
      echo "python:      $(/opt/h4-venv/bin/python --version)"; \
      echo "uv:          $(uv --version)"; \
      echo "git:         $(git --version)"; \
      echo "lock sha256: $(sha256sum /opt/h4/uv.lock | cut -d' ' -f1)"; \
      /opt/h4-venv/bin/python -c "from importlib.metadata import version as v; [print(f'{p}: {v(p)}') for p in ('pydantic-ai-slim', 'pydantic-ai-harness')]"; } >/image-facts
USER 1000
CMD ["tini", "--", "sleep", "infinity"]
