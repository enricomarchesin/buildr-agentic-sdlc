# The pod's own start command, as root in the Kata guest. It makes the pod the machine a session had under sbx:
# a user `agent` with passwordless sudo and Docker, the tools the kit's image had, a Docker daemon.
# Order matters: the control groups are arranged before Docker starts (arranged after it, the same change left the pod unable to start any command; `README.md`).
if [ "${ARRANGE_CGROUPS:-yes}" = yes ]; then
  mkdir -p /sys/fs/cgroup/init
  for p in $(cat /sys/fs/cgroup/cgroup.procs); do echo "$p" > /sys/fs/cgroup/init/cgroup.procs 2>/dev/null; done
  sed -e 's/ / +/g' -e 's/^/+/' < /sys/fs/cgroup/cgroup.controllers > /sys/fs/cgroup/cgroup.subtree_control
fi

export DEBIAN_FRONTEND=noninteractive
# An image of ours (images/sandbox) has the packages and the user already, and says so with /image-facts.
if [ -f /image-facts ]; then
  cp /image-facts /var/log/pod-setup.log
elif ! { apt-get update -qq && apt-get install -y -qq --no-install-recommends tini sudo docker.io docker-cli docker-buildx python3 python3-venv python3-pip \
    curl ca-certificates jq procps iproute2 bubblewrap file less make gcc libc6-dev unzip xz-utils; } > /var/log/pod-setup.log 2>&1; then
  echo 'packages' > /setup-failed
fi
if [ ! -f /image-facts ]; then
  useradd -m -u 1000 -s /bin/bash agent && usermod -aG sudo,docker agent || echo 'user' >> /setup-failed
  echo 'agent ALL=(ALL) NOPASSWD:ALL' > /etc/sudoers.d/agent
  mkdir -p /home/agent/go && chown -R agent:agent /home/agent /go
fi
mkdir -p "$WORK_ROOT" && chown agent:agent "$WORK_ROOT"
nohup dockerd > /var/log/dockerd.log 2>&1 &
for i in 1 2 3 4 5 6 7 8 9 10 11 12 13 14 15; do docker info > /dev/null 2>&1 && break; sleep 1; done
docker info > /dev/null 2>&1 || echo 'docker' >> /setup-failed
# The guest kernel's messages on the container's own output, so that `kubectl logs` still has them after a pod
# dies: the first trial's build pod was killed with nothing to say why (30 November 2026).
dmesg --follow --level=emerg,alert,crit,err,warn 2>/dev/null &
touch /ready
# An init as process 1, to reap what sessions kill: with `sleep` there, a killed command whose parent was killed
# too stayed as a zombie, and `kill -0` still found it (the framework's cancellation test, 30 November 2026).
exec tini -- sleep infinity
