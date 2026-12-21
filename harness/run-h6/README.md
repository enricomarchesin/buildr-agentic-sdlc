# harness/run-h6/

H6: H5's team, whose lead goes over its own plan three times before any agent starts, one topic a turn.
`adr/008-one-topic-a-turn.md` says why, what was rejected and what the builds showed.

    sh harness/run-h6/build.sh [SPEC]

With a local lead on the cluster's Raspberry Pis, as its builds were made:

    HEATCTL_CAGE=kube HEATCTL_POD_ARCH=arm64 HEATCTL_PLANNER=s256/sushi/hy4-flash HEATCTL_LEAD_EFFORT=high \
    HEATCTL_BUILD_TIMEOUT=5400 HEATCTL_STITCH_TIMEOUT=3600 sh harness/run-h6/build.sh

With Mistral 5 Nemochonk Flash in its place, it depends on the server. On Sushi (`s256/sushi/nemochonk-flash`) the lead is not sent its own earlier thinking,
which it copies out again step after step there: `HEATCTL_LEAD_THINKING_BACK` is 0 for it unless set. On oMLX (`s256/omlx/nemochonk-flash`) it is sent all of
it, as every other lead is, since 21 December 2026; its builds before that date had none unless they say so. Its builds on oMLX had `HEATCTL_WORKER_REQUESTS=200`
and `HEATCTL_LEAD_REQUESTS=300`.

Every request to a local Nemochonk, its summaries too, carries `min_p` 0.005 and a `reasoning_effort`, as its model card asks (`NEMOCHONK_BODY` in
H4's `models.py`). Its builds before 21 December 2026 were sent no `min_p`.

With DeepSeek V4.1 Flash in its place, add `HEATCTL_LEAD_OUTPUT=131072`: one of its first three plans was thought about up to the 65,536 tokens
of a reply and never written.

The program, the other prompts, the settings and the sandboxes are H5's, from `../run-h5`, and its README holds here too.

| File | What it is |
|---|---|
| `run.py` | puts the three turns after H5's plan and starts H5's run |
| `turn-prompt.txt` | what the lead is told at each turn, around the topic |
| `stitch-fresh-prompt.txt` | the last part done again from a fresh start (`HEATCTL_STITCH_FRESH`) |
| `topics/` | one file a turn, in their order: the program's boundary, rules that meet over time, what the operator reads |
| `build.sh` | `run.py` in H4's Python environment |
| `tests/` | one topic a turn, the last plan counts, a turn that fails leaves the plan as it was |

    cd harness/run-h6 && uv run --frozen --project ../run-h4 pytest -q tests

## The turns

They go on in the lead's own conversation. A turn gets the specification, every version of the plan so far and one topic, and hands in the
whole plan again. It is not sent the thinking of the turns before it. The last plan handed in is the one that is built. A turn that fails leaves the plan
as it was. In the archive, `lead/plan-as-led.messages.json` is the first plan, `lead/plan-<topic>.messages.json` each turn with its thinking, and
`lead/plan.messages.json` the conversation as the build goes on from it. `HEATCTL_PLAN_FROM` and `HEATCTL_STITCH_FROM` work as in H5.

To add a topic, add a file to `topics/`. Name a place to look, not what will be found there.

## The last part again, in two passes

A trial, not a version. With `HEATCTL_STITCH_FROM=<run>`, two settings change how the last part is done again:

- `HEATCTL_STITCH_FRESH=1`: it starts a conversation of its own, not the lead's. It is told what a team built and where SPEC.md and
  PLAN.md are (`stitch-fresh-prompt.txt`), then H5's task. `HEATCTL_PLANNER` is the model that does it, which may be another than the lead's.
- `HEATCTL_STITCH_KEEP=1` as well, with `HEATCTL_STITCH_FROM` naming such a pass: what that pass left is kept, and a second pass goes on
  from it, told what the first said when it handed in, or that it ran out of time. The plan and the areas are still the first run's
  (`stitching_again_for` in `team.json`; the pass it went on from is `stitching_after`).

`HEATCTL_LEAD_THINKING_BACK=N`, for any lead: it is sent the thinking of its N latest replies alone; 0 is none. Unset, it is sent
all of it, or none for the models that copy it out again. The conversation as saved keeps all of it.
