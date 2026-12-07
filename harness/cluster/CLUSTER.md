# The cluster the Kata trials run on: what was wrong, what was changed

The homelab's Kubernetes cluster as the Kata pods need it, written on 1 December 2026 after a day in
which every Kata pod that lived past a quarter hour was killed. It records the cause as far as it was found, the
three settings changed, how to check and undo each, and what a new node needs.

The cluster: k3s v1.37.2, containerd 2.3.7, Kata 4.4.0 by its Helm chart (`kata-deploy`, in `kube-system`), cgroup v2
with the systemd driver, Debian 13. Kata runs on `k3s-pve` and, since the evening of 1 December, on `k3s-agents-0`
and `k3s-agents-1`, which were switched off until then.

## What happened

Every Kata pod on `k3s-pve` was killed 8 to 95 seconds after the chart's `kata-deploy-reconcile` job ran, every
15 minutes: exit 137, the pod `Failed`, nothing in the guest's log. The first trial run lost its build pod nine
minutes into a build session that way.

The job was not the cause. It logs "nothing to do" and does not touch the node. Its pod was: it is an ordinary
(runc) pod, the only one that ever ran on that node, and it runs for four seconds and exits.

## The trigger, tested

`kill-step-test.sh`: two idle Kata pods watched for 150 seconds through each step. Logs in `records/`.

| Step | Before the change | After it |
|---|---|---|
| Nothing else happening, 100 s | both lived | both lived |
| An ordinary pod is created and exits by itself | both killed (62 s, 81 s) | both lived |
| That finished pod is deleted | both lived | both lived |
| An ordinary pod is created and keeps running | both lived | both lived |
| That running pod is deleted | both killed (19 s, 34 s) | both lived |
| One Kata pod is deleted, the other watched | lived | lived |

So: an ordinary pod's sandbox stopping on the node, by its own exit or by deletion, killed every Kata pod there.

## The cause, as far as it was found

- **The kubelet does the killing.** containerd's log shows `StopContainer` with the pod's own grace period, then
  `StopPodSandbox`, and nothing about the Kata sandbox between the ordinary pod's teardown and that.
- **It happens at the pod's next routine sync**, which the kubelet runs every 60 to 90 seconds: hence the spread
  of delays, and the deaths landing on the kubelet's one-second tick.
- **With the kubelet's verbosity at 4** the kill is issued inside its own pod sync, straight after "Generating pod
  status" and before the runtime is consulted; "No ready sandbox" comes two seconds later, as a result. The one
  kill at that point in the kubelet is its check that the pod's control group still exists. It does not log that
  check, so this is read from where the kill sits, not from a line naming it.
- **Kata kept its VM outside the pod's control group.** With `sandbox_cgroup_only = false`, the chart's default
  here, QEMU and its helpers go in `/kata_overhead/<sandbox id>` and the group the kubelet made for the pod holds
  no process. The reading: that empty group does not survive the teardown of an ordinary pod's units. The removal
  itself was not seen; the view of the node's control groups from inside a Kata pod was cached or partial.
- **Putting the VM in the pod's group stops the kills.** That is the test's second column.

Ruled out on the way: the job's own actions, preemption, eviction, orphan cleanup and pod resize (the kubelet's
counters for all four are zero), the pod's network namespace going away, memory or node pressure, the control
group's controllers being switched off (they stayed complete), and this directory's own rearrangement of control groups
inside the guest, which was suspected first.

Read without a login on the node: the node's journal through the kubelet (`/api/v1/nodes/<node>/proxy/logs/journal/`),
the kubelet's counters and configuration (`.../proxy/metrics`, `.../proxy/configz`), containerd's log and Kata's
configuration through a Kata pod with the host's path mounted.

## What was changed

| # | Setting | Where | Was | Is | Undo |
|---|---|---|---|---|---|
| 1 | `sandbox_cgroup_only` | on each Kata node, a drop-in: `/opt/kata/share/defaults/kata-containers/runtimes/qemu/config.d/10-sandbox-cgroup-only.toml` | `false` (the main file, line 671, unchanged) | `true` | delete the file |
| 2 | memory overhead of the runtime class `kata-qemu` | the cluster, one object | `320Mi` | `2560Mi` | `kubectl patch runtimeclass kata-qemu --type merge -p '{"overhead":{"podFixed":{"memory":"320Mi"}}}'` |
| 3 | the CronJob `kata-deploy-reconcile` | `kube-system` | suspended by hand on 1 December, 07:13 UTC | running again, 17:54 UTC | - |

Each takes effect for pods created afterwards; a running sandbox keeps what it started with.

**1 is the fix.** `node-kata-settings.sh NODE` writes it and shows it; `--check` only shows it. Compared across
the three nodes on 1 December: the drop-in is the only file in `config.d/` on each, the main configuration file
is byte for byte the same on all three, and the drop-ins differ only in their comment (the one on `k3s-pve` was
written by hand before the script existed: 217 bytes against 332).

**2 follows from 1.** With the VM in the pod's group, the VM's memory counts against the pod's limit. Kata gives
the guest the pod's limit plus its base of 2,048 MiB; the group allowed the limit plus 320 MiB. Read off the node
for a pod of 1 GiB: the group capped at 1,344 MiB, an idle VM already using 293. A build that filled its memory or
its file cache would have had its VM killed by the node. 2,560 MiB is the base plus 512 MiB for QEMU and its
helpers; the same pod's group is now capped at 3,584 MiB. Cost: the scheduler reserves about 2.2 GiB more for
every Kata pod. The chart hard-codes 320 MiB for its built-in `qemu` runtime and has no value for it, so this is
a patch on the object, and an upgrade of the chart puts 320 back.

**3** was the workaround while the cause was unknown. With 1 in place an idle Kata pod lived through the job's
18:00 UTC run and was still running 150 seconds after it.

## Left as it is

- **CPU has a gap of the same shape.** A pod's group allows its limit plus a quarter of a CPU; the guest has one
  more virtual CPU than the limit. Under full load that slows a pod; it cannot kill it.
- **The 98 empty control groups** left on `k3s-pve` by the 49 sandboxes made before the change (49 under
  `/kata_overhead/`, 49 at the root named `<pod slice>:cri-containerd:<id>`) are gone: the author rebooted the node
  on 1 December at about 20:55 UTC, and the kubelet then reported neither kind. The drop-in file was still in
  place after the reboot. The two agent nodes never had any.
- **The agent nodes were rebooted too**, at about 21:00 UTC the same evening. Both came back Ready with the
  drop-in in place and no leftover groups, and a Kata pod started on each. For the first minutes after a reboot
  a node still carries a taint and no pod is scheduled on it: a check made too early fails with "the pod did not
  start", as the first one on `k3s-agents-0` did.
- **The kubelet's verbosity** was raised to 4 for one test, through its debug endpoint and with no restart, and
  put back to 0.

## The evidence kept, and what was not

In `records/`:

| File | What it is |
|---|---|
| `kill-step-test-before.log`, `-after.log` | the step test on `k3s-pve`, before and after setting 1 |
| `kill-step-test-k3s-agents-0.log`, `-1.log` | the same test on each agent node, after |
| `job-runs-and-deaths.txt` | every job run in the node's journal at which a Kata sandbox was alive, and when it was killed. The kills that followed a job land at .374 to .378 of a second, the kubelet's tick; the ones caused by deleting a pod by hand do not |
| `kubelet-v4-one-kill.txt` | the kubelet's lines for one kill at verbosity 4: the kill straight after "Generating pod status" |
| `containerd-one-kill.txt` | containerd's log from an ordinary pod's exit to the kill: silence, then `StopContainer` |
| `kubelet-counters.txt` | the kubelet's counters read that day: no orphan, resize or restart; preemption and eviction counters absent, which is how the kubelet shows zero |

Not kept: the three copies of the node's journal (33 to 50 MB each), containerd's whole log (4.8 MB) and the
kubelet's full metrics. The node still has its
own journal and `/var/lib/rancher/k3s/agent/containerd/containerd.log`.

To raise the kubelet's verbosity for a test, with no restart (the body is the bare number, no newline):

    printf 4 > v; kubectl --kubeconfig ~/.kube/homelab.yaml --context homelab replace --raw /api/v1/nodes/NODE/proxy/debug/flags/v -f v

and the same with `0` afterwards. At 4 the journal grows by about a thousand lines a minute.

## Open

- **The removal of the pod's empty control group was never seen**, only inferred. The mount of the node's
  `/sys/fs/cgroup` into a Kata pod showed that pod its own group and not the others', and its files did not
  change between reads. A login on the node, watching `kubepods.slice` while an ordinary pod stops, would show it.
- **One run before the fix did not kill.** When new Kata pods were created 6 and 16 seconds after an ordinary pod
  exited, the watched Kata pod was still running 131 seconds later. One observation, not explained; it may mean
  that creating a pod puts the missing group back before the kubelet's next sync.
- **The chart seems to expect setting 1 already.** Its note on the 320 MiB overhead says "with sandbox_cgroup_only
  the VMM runs inside the pod cgroup", yet the configuration it installed here has the setting off. Whether that
  is this chart version's default, or something in how it was installed on k3s, was not looked into.
- **An outside report of the same shape:** Kata pods on k3s replaced after one to two minutes, a sandbox-changed
  event, clean kernel logs, fixed there by moving the node to cgroup v1
  (https://mizuame-web-2nd.pages.dev/blog/en/2025-10-12). It does not mention another pod stopping. A lead only.
- **A pod whose requests are smaller than its limits was killed in the second it started** (30 November, noted in
  `pod.py`). That was before the fix and has not been tried since; it may be the same thing or not.
- **The pod that wrote the setting on each agent node left no `/kata_overhead` group behind**, though it started
  before the setting was there and should have had one. The kubelet reported none an hour later. Not explained.
- **No trial run has been made with the new settings.** The second trial, `7d3a`, ran before both changes, with
  its VMs in a group with no limit. The first run after them is the first to meet the memory limit of setting 2:
  watch `container_memory_usage_bytes` against `container_spec_memory_limit_bytes` for the pod's slice in the
  kubelet's `/metrics/cadvisor`.
- **The 2,560 MiB is reasoned, not measured.** It is Kata's base plus a margin; an idle VM used 264 to 293 MiB of it.

## A new Kata node

Settings 2 and 3 are the cluster's and already apply. A node needs setting 1, once Kata is installed on it:

1. The node is Ready and labelled `kata-containers=enabled`; the reconcile job installs Kata there within 15 minutes
   and labels it `katacontainers.io/kata-runtime=true`.
2. `sh harness/cluster/node-kata-settings.sh NODE`
3. `sh harness/cluster/kill-step-test.sh`, with the pods pinned to that node, if in doubt.

Until step 2 is done on a node, an ordinary pod stopping there kills its Kata pods.

Done for the two agent nodes on 1 December: they came up at about 18:15 UTC, the reconcile job installed Kata on
both within minutes (and labelled `k3s-agents-1`, which had no Kata label before), the setting was written on each
at 18:22, and the step test passed on each in turn: every Kata pod alive in all six rows
(`records/kill-step-test-k3s-agents-0.log`, `-1.log`). A first run of the test on both nodes at once is not kept:
its two copies shared pod names and watched the same pods.
