# 006 A cage of our own: the same microVM per sandbox, on a cluster at home

Version: none. Trial builds only, so no row in `CHANGELOG.md`
Axis: neither. The sandbox changes, and the loop and the models are H4's
Date: 2026-12-07
Status: accepted for trials. No counted build has run on it

## Context

`process-fit.md` is unchanged, and so is the worst case: a build that reaches the house reaches real
relays. ADR 001 adopted the cage before any build existed, as a safe default: a small virtual machine
per sandbox, from a vendor's sandbox tool on the author's Mac, with a list of hosts a build may fetch
from. It said the choice was to be justified later from what the runs showed. This is that look, and
what followed from it. It is not a harness version: one ADR per version is the rule, and this one is
the exception, written because the code is worth showing before a version uses it.

## Symptom

Two things, read from the records of episodes 0 to 5.

**What sessions do to the machine.** 98 runs, 24,779 tool calls, 13,982 of them shell commands,
counted by pattern; every `sudo` and every command on mounts or namespaces was read one by one.

| What sessions did | Calls | Runs |
|---|---|---|
| Started a process in the background | 1,283 | 85 |
| Killed processes | 1,065 | 78 |
| `mount`, `unshare`, `chroot`, `systemctl`, `sysctl` and the like | 355 | 75 |
| Docker inside the sandbox | 226 | 29 |
| `sudo` | 141 | 49 |

A review set the system clock six times to test the schedule clauses. About thirty made a root file
system read-only, one of them the real one. Five started a privileged container with systemd in it,
to install the service as the build's README says. One changed a kernel setting to fill a pipe.
Every privileged command read traces back to a clause of the spec. None looked for a key or scanned
a network.

**What the cage cost.** Every run lost to the cage was lost to the cage's own plumbing, and none to an
agent:

| When | What happened |
|---|---|
| 8 November | an outside service answered with an error and the cage's own start-up check failed four starts |
| 13 November | the host's disk filled: three review sandboxes lost, five builds scrapped |
| 17 November | the sandbox tool's daily update notice broke a review |
| 18 November | the tool's VM lost its route to the model proxy: three gradings void |
| every build of episode 1 | the tool's own instructions file was read by the agent as the project's |
| every sandbox | the author's git name and address, copied in by the tool |

The tool also asks for things on its own. Over the 90 runs with complete network logs it made about
13,300 requests to four hosts in the background, against about 1,300 from every session together.
And there is one Mac: a build with its review holds two sandboxes for hours, and a grading wants
three more.

## Alternatives rejected

- **Keep the vendor's tool on the Mac.** The tier is right, and it held everything the agents did.
  But it is a tool we do not control, on the machine the author also works on, and it brings into the
  sandbox things nobody listed. The incidents above are the reason.
- **A container per sandbox.** A container shares the host's kernel, so the five things reviews do
  are either refused or done to everyone. Tried one by one with Docker's defaults:

  | What a session ran | In a default container |
  |---|---|
  | `date -s` | refused. With the capability added, the host's clock moves, and another container reads the moved time |
  | The real root remounted read-only | refused |
  | A kernel setting changed | refused: the setting is the kernel's, and one set on the host is read by a new container |
  | `unshare -rm` with a read-only root | refused by the default syscall filter; works with the filter off |
  | Docker inside | the daemon does not start unless the outer container is privileged |

  Refused, the review must test the clause another way or leave it untested. Allowed, one review's
  clock is every build's clock.
- **A full virtual machine per sandbox.** Not measured. A microVM already gives each sandbox its own
  kernel, clock and root, and those are what the record asks for. If a session ever needs what a
  microVM lacks, this is the next tier.
- **Shrink the allowlist to what was used.** The sessions used 11 of its 35 hosts. But the list was
  written for a build in any language and this spec asks for Go; cutting it is a rule change for a
  product that has not been built yet.

## Decision

The tier stays, a microVM per sandbox, and the machinery around it becomes ours: Kata Containers on a
small Kubernetes cluster at home. The code is in `harness/cluster/`.

- **The cluster.** k3s 1.37 with Kata 4.4 on QEMU, on second-hand machines. Each pod is a virtual
  machine with its own kernel.
- **The rules** (`cluster/`). A pod in the sandboxes' namespace is refused unless it runs under Kata,
  and refused if it mounts a path of its node. By default a pod reaches the cluster's DNS and the
  model proxy and nothing else. A label opens the public internet with every private range cut out.
- **The pod** (`pod.py`, `pod-start.sh`). Privileged inside its own guest, with none of the node's
  devices. A user `agent` with passwordless `sudo`, Docker, and an init process. No account token.
- **One image** (`images/sandbox`) for build, review and grading pods, built in the cluster and kept
  in its registry: Go, Docker, and the tools the hidden checks use, a real MQTT broker among them.
- **The loop in the cluster** (`build-in-cluster.sh`). H4's loop, unchanged, runs in an orchestrator
  pod beside the sandboxes it makes. It holds the model key in memory; its account can manage pods in
  that one namespace and nothing else. The repository is on the orchestrator's own volume, mounted
  into the build pod read-write and into the review pod read-only.
- **Grading in the cluster.** Each grading step runs in a pod of the same image. The wrapper stays
  with the hidden checks.
- **What made it hold** (`CLUSTER.md`). The first trial died nine minutes in: whenever an ordinary pod
  stopped on a node, the kubelet killed every Kata pod there, because Kata kept its VM outside the
  pod's control group and the group looked empty. One Kata setting per node puts the VM inside
  (`node-kata-settings.sh`); the runtime class's memory overhead rises with it, from 320 to 2,560 MiB.
- **Limits by where the model runs**: eight hours a run and three a review for a model served at
  home, six and two and a half for one in the cloud.

## Consequences

- **What we now own:** 1,138 non-blank lines in `harness/cluster/` (378 Python, 572 shell, 188 of
  manifests and image files) and 164 of tests. A cluster: its nodes, its Kata settings, its registry,
  its policies. The memory overhead is a patch on an object that an upgrade of Kata's chart undoes.
- **It held under load.** Ten whole runs of H4's loop, on six models, four served at home and two
  from the cloud, alone and side by side on different nodes. None lost a pod.
- **It grades the same, on one build.** One build graded under the old sandbox and in the cluster:
  all 37 checks the same, about ten minutes each. That is one build.
- **The reviewer's trick is contained.** In a pod, `date -s` moved the guest's clock and the node's
  did not move.
- **What the sandbox no longer carries:** the tool's instructions file, its background requests, its
  update notice, the author's git identity.
- **What regressed: the public side of the network.** The old cage allowed 35 hosts by name and
  refused this project's repository and site by path. Kubernetes' rules know addresses, so a pod with
  the internet label reaches any public address. Asked from a pod on 7 December, the repository and
  the site both answered. "Never reaches the house" holds: nothing on a private range answers. "Reads
  nothing about this project" does not. That alone keeps these runs trials. It needs an egress proxy
  of our own.
- **No network log per pod**, for the same reason.
- **Nothing guards a node's real memory.** The scheduler counts Kata's overhead twice for running
  pods, so pods ask for little and are limited higher. A node refused a pod as full while its
  processors sat at about a twentieth of their capacity.
- **No disk quota per run.** 13 November was a full disk.
- **A lost orchestrator pod loses the run**: nothing is outside the cluster until it is collected.
- **Not comparable with earlier builds.** The image has a broker at hand that earlier sandboxes did
  not, the processors are another architecture, and no build here was counted.
- **What is now possible:** several builds and gradings at once, on machines that are not the
  author's laptop, in sandboxes whose every file is listed in this repository.
- **What is still not possible:** a counted build; a measured comparison of the tiers.
- **Numbers:** none in `CHANGELOG.md`'s columns. No version, no counted build.

## If your product differs

Read what your agents did before sizing their cage. If none of them needs root, the clock or a kernel
setting, a container with its defaults holds them and each refusal costs nothing. If your reviewers
test against the machine, as these do with time, mounts and services, give each sandbox a kernel of
its own, or accept that a clause goes untested.

If you run one build at a time, a vendor's sandbox on your own machine is less work than a cluster.
What the cluster buys is parallel runs and knowing what is inside the sandbox.

Whatever the tier, count what the cage itself costs you. Here every lost run was the cage's doing.

## Links

- Spec: `spec/SPEC.md`, version 1.0
- Expectations touched: none
- Code: `harness/cluster/`
- Post:
- Deep dive: https://buildr.zone/episodes/06-sizing-the-cage/
