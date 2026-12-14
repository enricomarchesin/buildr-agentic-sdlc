# harness/cluster/

H4's loop with its two sandboxes as Kata pods on a Kubernetes cluster at home: a microVM per sandbox, as before,
on machines and rules of our own. The loop runs on the author's machine (`build.sh`) or, since 2 December 2026, in
a pod of the cluster (`build-in-cluster.sh`). Written from 30 November 2026 for episode 6.

Not a harness version: it has no row in `CHANGELOG.md`, and no counted build of H4's loop ran on it. H5's counted
builds did use its pods, on the Raspberry Pi nodes (`HEATCTL_POD_ARCH=arm64`), through `harness/run-h5/`; ADR 007
says how they stand with a cage that keeps no network log. Ten trial builds ran on it, and
`adr/006-a-cage-of-our-own.md` says what was decided, what was rejected and what it still lacks. The scripts are
as the trials ran them, moved here from where they were written; they have not been run again from this
directory. They assume this cluster: its namespaces, its two network policies, its registry and its addresses.

| File | What it is |
|---|---|
| `kube_backend.py` | the workspace backend: a command runs in a pod through `kubectl exec`, as the user `agent`. Builds on run-h4's `cli_backend.py` |
| `kube_sync.py` | the repository copied into a pod before a session and out after it, as a mirror; host and pod share no file system |
| `kata_loop.py` | run-h4's `loop.py`, imported and given the backend and the copies. No other change to the loop. A session's work is checkpointed to `repo-checkpoint` every five minutes; a pod that is lost ends the run (`pod-lost.txt`, exit 75) |
| `pod.py`, `pod-start.sh` | the pod and its start command: control groups arranged, tools installed, the user, Docker, an init |
| `kube_cage.sh` | the cage: makes and checks the pods, records where the cluster falls short of H4's cage |
| `build.sh` | the run, as run-h4's `build.sh`; archives under `~/heatctl-builds-kata/` |
| `build-in-cluster.sh` | the same run with the loop in an orchestrator pod, see below |
| `images/` | our two images: `sandbox/` (every sandbox pod: builds, reviews, grading steps) and `orchestrator/` (the build loop's pod); `build.sh NAME TAG [FILE...]` builds one in the cluster with kaniko and pushes it to the cluster's registry, a tag never pushed twice. Since 9 December 2026 for amd64 and arm64: each natively, on `k3s-pve` and on the Pi `casetta`, at the same time, pushed as `TAG-amd64` and `TAG-arm64`, then one multi-platform index under `TAG` (`crane index append`), so each node pulls its own; `HEATCTL_PLATFORMS=amd64` builds one only; `images.txt` has each tag with its digest, and a third word on a line whose image was since deleted from the registry (the line stays: its tag is not to be used again) |
| `tests/` | the framework's conformance suite and the copy tests, against real pods |
| `cluster/` | the cluster's rules and services of ours, as manifests: the admission policy (Kata only, no host paths), the network policy that lets an orchestrator pod reach the cluster's API, and the image registry |

    HEATCTL_CHECK_ONLY=1 sh harness/cluster/build.sh     both pods made, checked, removed; no model
    sh harness/cluster/build.sh                          a trial run (HEATCTL_MODEL as for run-h4)
    HEATCTL_CHECK_ONLY=1 sh harness/cluster/build-in-cluster.sh    the same check, the loop's pod included
    sh harness/cluster/build-in-cluster.sh               a trial run with the loop in the cluster

    HEATCTL_KUBE_TESTS=1 HEATCTL_POD_CPUS=2 HEATCTL_POD_MEMORY=3Gi HEATCTL_POD_DOCKER_DATA=1Gi \
      uv run --frozen --project harness/run-h4 python -m pytest harness/cluster/tests \
      -c /dev/null -p no:cacheprovider -o asyncio_mode=auto -o asyncio_default_fixture_loop_scope=function -q

Every `kubectl` call names the kubeconfig, the context and the namespace: the machine's default context is
another cluster.

## The loop in the cluster (`build-in-cluster.sh`)

`build.sh` runs as it is in an orchestrator pod, and the two sandbox pods mount the run's directories from
that pod's own claim. Nothing is copied per session: `kube_sync.py` and the five-minute checkpoints are for
the loop on the host only.

- **The orchestrator pod** runs `images/orchestrator`: Python, git and H4's dependencies as `uv.lock` pins
  them, since the pod has no internet to fetch them. H4's code is not in the image: the launcher copies it
  in, with this directory's files, `kubectl` and the spec, and refuses to start if the image was built from
  another `uv.lock`. The pod has the label `homelab/role: orchestrator` (the API and the model proxy only),
  the `harness` account, uid 1000.
- **The claim** is the orchestrator's own (an ephemeral volume with a claim template), at `/work`. The run's
  archive is `/work/runs/<run>`, the repository in it.
- **The sandbox pods** (`pod.py` with `HEATCTL_CLAIM`) mount the repository at the same absolute path, the
  review's read-only, and the review its scratch directory too. Root in the review pod cannot write to the
  repository even after remounting it: the mount is read-only outside the guest (tried, 2 December 2026).
  Both run `images/sandbox`, so nothing is installed at start; `pod-start.sh` arranges the control groups
  and starts Docker. Both have the internet label, as before.
- **The key** is read on the Mac and kept in memory in the orchestrator (`/dev/shm/build-key`); the loop
  reads it from there. No sandbox pod has it. A check-only run reads no key.
- **The record** is written on the claim and copied to `~/heatctl-builds-kata/<run>` at the end, with the
  run's log (`cluster-build.log`); then the pods are deleted and the claim goes with them.
  `HEATCTL_DETACH=1` returns once the run has started; `--collect POD` fetches it later.
- **Inside a pod `kubectl` takes no `--request-timeout`**: with it, it leaves the pod's account aside and
  asks `localhost:8080`.

What is lost with the orchestrator pod is the run: nothing is on the Mac until it is collected. A sandbox pod
that is lost no longer takes its session's files with it. Not carried into the cluster yet:
`HEATCTL_FROM_REPO` and `HEATCTL_INSTRUCTIONS_FILE`.

## Grading in the cluster

The hidden checks run in the cluster too: the grading script as it is, in an orchestrator pod, with each of its
sandbox calls turned into a Kata pod of the same image. That wrapper stays with the checks, which are held out, so
it is not in this directory. One build was graded both ways, under the old sandbox and in the cluster, and all 37
checks came out the same. That is one build: the method counts for nothing more until builds with known results
are regraded and compared check by check.

## What this cage does not do

Written to `<label>-known-gaps.txt` in every archive. Any public host answers, this project's repository and site
among them, so a run made this way is a trial and never a counted build. There is no network log. What it needs
next is an egress proxy in the cluster.

## What differs from an sbx sandbox, for a session

Go 1.27.4 on linux/amd64 from the official image, not the kit's 1.27.3 on arm64. No kit files: no `CLAUDE.md`
above the repository, no git identity. 2 CPUs and 4 GiB a pod (4 and 8 until 2 December 2026), not 10 and 16 GiB; the orchestrator pod has 1 and 2 GiB. Those are limits: every pod of ours requests 250m and 512 Mi, which is what the scheduler reserves.
The repository is a copy, not a mount: the host does not see a session's files until it ends. A review's copy is
bound read-only, which root in the pod can undo; nothing a review does to it is copied back.

## The cluster

`CLUSTER.md`: why every Kata pod was killed a minute after the cluster's reconcile job ran (an ordinary pod stopping
on the node, and Kata keeping its VM outside the pod's control group), the three settings changed on 1 December
2026, and what a new node needs. `node-kata-settings.sh NODE` puts the per-node setting in place or checks it;
`kill-step-test.sh` is the test that found the trigger, its logs in `records/`. The reconcile job no longer needs
suspending before a run.
