# harness/run-h5/

H5: the build is a team's. One model, the lead, plans; one agent builds each area of the plan in a sandbox and a
clone of its own; the lead gets the whole back and puts it together. `adr/007-a-team.md` says why, what was
rejected and what the counted builds showed.

    sh harness/run-h5/build.sh [SPEC]                                        on this machine's sandboxes
    HEATCTL_CAGE=kube HEATCTL_POD_ARCH=arm64 sh harness/run-h5/build.sh      as the counted builds ran: Kata pods
                                                                             on the cluster's Raspberry Pi nodes

It runs in H4's Python environment (`../run-h4`) and builds on H4's agent, models and sessions, and on
`../cluster` for the pods. Start it detached: a run outlives what started it only in a session of its own.

| File | What it is |
|---|---|
| `team.py` | the run: the plan, the areas in their order, a change asked of the lead, the merges with git, the checks on the whole, the lead's last step; its settings are at its top |
| `turn.py` | one turn of a conversation with a model, ended by a typed result that a function of ours accepts or answers |
| `base.py` | the settings, git, what the proxy charged, and the sandboxes of a run |
| `team_kube.py` | the same run with its sandboxes as Kata pods: a working copy is mirrored into its pod and back |
| `sandbox.sh`, `kube-sandbox.sh` | one sandbox made, checked and removed: H4's cage on this machine, or `../cluster`'s pod |
| `plan-prompt.txt`, `worker-prompt.txt`, `change-prompt.txt`, `stitch-prompt.txt` | what the lead is told when it plans, what an agent is told, what the lead is told when an agent asks for a change, and when the whole comes back |
| `tests/` | the run with scripted models and real git: the order of the areas, a change asked and approved, a conflict, an area that never passes, a run taken over from its areas |

    cd harness/run-h5 && uv run --frozen --project ../run-h4 pytest -q tests

## A run

1. **The plan.** The lead reads `SPEC.md` and answers once, with no tools: `PLAN.md`, the areas with what each
   needs first, and the commands every hand-in must pass. Nothing is run.
2. **The areas.** An area starts when the areas it needs are merged. Its agent builds and tests it. When it says it
   is done, its work is committed, merged with what the others handed in, and the plan's commands are run on the
   whole, in a sandbox kept for that. If they pass, the merge is the repository. If not, the agent gets the output
   and goes on, twice at most; after that its work is kept beside the repository for the lead.
3. **A change.** An agent that finds an interface of the plan cannot hold asks the lead, who approves or refuses.
   What is approved is added to `PLAN.md`, and the other agents are told at their next hand-in.
4. **The whole.** The lead gets the merged repository and a sandbox, wires the parts, writes the tests of the whole
   and mends what they show. Its hand-in passes the same commands.

The archive, under `~/heatctl-teams/<run>/`: `team.json` (the record: times, every session's usage, the changes
asked), `areas.json`, `checks/` (every hand-in with its commands and their output), `lead/` and `areas/<id>/`
(every conversation in full, and its step log), `repo/` (the build), and each sandbox's own record.

A run whose last step is lost to a fault outside it is taken over from its merged areas with
`HEATCTL_STITCH_FROM=<archive>`; a plan is built again by other agents with `HEATCTL_PLAN_FROM=<archive>`.

## What it does not do

- No review loop after the lead's last step.
- On the cluster, no allowlist and no network log: a pod reaches any public address (`../cluster/README.md`).
- The counted builds ran before this directory existed, from the same program in the place it was written. It was
  moved here with its logic unchanged, its defaults set to the counted builds' values.
