FROM python:3.14-slim
RUN apt-get update && apt-get install -y --no-install-recommends \
    bash ca-certificates curl git tmux postgresql-client ripgrep \
    && rm -rf /var/lib/apt/lists/* \
    && useradd --create-home --uid 1000 --shell /bin/bash workspace \
    && mkdir -p /workspace /home/workspace/.local/bin \
    && chown -R workspace:workspace /workspace /home/workspace
ENV PATH="/home/workspace/.local/bin:${PATH}" TERM=xterm-256color
WORKDIR /workspace
USER workspace
CMD ["sleep", "infinity"]
