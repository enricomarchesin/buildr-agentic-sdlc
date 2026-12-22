# 008 The lead goes over its own plan three times, one topic a turn

Version: H6
Axis: control
Date: 2026-12-17, with the builds of 18 and 19 December added, and the last parts and builds of 20 to 22 December
Status: accepted

## Context

`process-fit.md` is unchanged, and so is what a machine can check. H5 made the plan the place where a fault is avoided or built in: what a plan
says is built as written. With the strongest model as lead the plans are good. This version is about a lead on the operator's own
machine, Hunyuan 4 Flash, with Qwen 4 35B-A3B building.

## Symptom

A program that writes to a pipe nobody reads any more is killed by the operating system, and F8.AC2 asks that it live on. Every plan Opus wrote
for a team says so. None of the first seven plans by local models did, and four of nine builds led by those models died of it (ADR 007).
The knowledge was there some of the time: asked to go over four of those plans, the same models worked the trap out in three reads of sixteen, and left
it out of their reports each time.

## Alternatives rejected

- **Keep H5's prompt.** It leaves a local lead silent where the program meets what it does not control.
- **One paragraph more in the planning prompt: take care at the program's boundary.** It worked in its first trial. Then three builds were made, with what a good
  answer would be written down first: none of their plans names the trap, and **all three programs die of it**. They failed 3, 1 and 2 checks. The first trial had been built from a lucky plan.
- **All three topics in one prompt,** before the specification or after it. A plan gains on one topic and loses on another.
- **Three turns with no topic, only "go over your plan again".** One try: 7 of the 18 points below, from 5. The lead goes down the specification and ticks it off.
- **A second session that reviews the plan.** It finds where two sentences disagree, and seldom what the plan does not say. A lead given its report takes the wrong findings with the right ones.
- **Name the trap in the prompt.** It would cure this one and hide the next, and the check for it would measure nothing.

## Decision

After the lead has handed in its plan, and before any agent starts, the program asks it three more times, in the same conversation, to go over the plan "for one thing only"
and to hand in the whole of it again. The three are, in this order:

1. **The program's boundary:** wherever it meets something it does not control, how the other side can fail, stall or go away, and what the language and its libraries do by default when that happens.
2. **Rules that meet over time:** for each thing that waits, repeats, expires or starts again, what happens when another rule, a restart or a lost connection arrives meanwhile.
3. **What the operator reads:** for each failure the specification says they must be told about, what exactly they would read, and who tests that it is right.

The last plan is built. Earlier thinking is not sent back, so each turn thinks afresh. Nothing is run and nobody else reads the plan. All the rest is H5's.

One lead is treated differently after the plan too. Mistral 5 Nemochonk Flash, in the lead's last part, is not sent its own earlier thinking, only what it said and did
(`HEATCTL_LEAD_THINKING_BACK`, by the model unless set). Every other lead is sent it, as before. Since 21 December 2026 this holds for that model on Sushi alone (below).

Code: `harness/run-h6/`, which runs `harness/run-h5/` with the turns after its plan.

## Consequences

- **What we now own:** about 50 lines of Python, one prompt and three topics of a paragraph each.
- **The plans get better.** Eighteen questions, written from faults of earlier local plans, put to each plan by reading:

  | Plan | As first handed in | After the three turns | Names the trap |
  |---|---|---|---|
  | `7f0b` | 5 | 16 | yes |
  | `980b` | 7 | 13; 12 on rereading after its build | no |
  | `1ce6` | 10 | 15 | yes |

  Nine plans by the same model written in one go, with one prompt or another, settle 5 to 12. The bar set before the last two was 14 for both, and one missed it: it helps, and it is not steady.
- **All three programs live on with their output closed,** where the rejected paragraph gave none of three. Each is graded with three repeats:

  | Build, from | Machine checks failed, of 37 | Time, without the plan and its turns |
  |---|---|---|
  | `8393`, from `7f0b` | 3: F1.AC2, B8, R2 | 63 min; its lead fell into a loop and never handed in |
  | `f1df`, from `980b` | 1: R5 | 54 min |
  | `d299`, from `1ce6` | 2: F1.AC2, B8 | 53 min |

  In two of them an agent wrote it from the plan. In `f1df` the plan does not name the trap; its lead ran the real program with an output that fails, a test the first turn had put in the plan, and watched it die.
- **With another local lead, DeepSeek V4.1 Flash of 14 December,** three plans and three builds, Qwen 4 building, each graded with three repeats. Two of its plans name the trap before any turn, and the turns add 2 and 3 of the 18 points; one plan
  was never written, its thinking cut at the 65,536 tokens of a reply, so the lead's replies may now have 131,072 (`HEATCTL_LEAD_OUTPUT`). The builds fail 1, 2 and 1 checks (F3.AC4; F1.AC2 and B8; B8), and all three live on with their output closed.
  The version of the same model two months older, from one plan without the turns, gave builds failing 1, 3 and 2, two of them dead of it. Two things changed there at once.
- **With a bigger local lead, Mistral 5 Nemochonk Flash (422 billion parameters, 24 billion active),** Qwen 4 building, each build graded with three repeats.
  Its plans settle 7 to 12 of the 18 points as first handed in and 15 to 18 after the turns, ten plans of ten; one settles all 18. None names the trap before the boundary turn, and nine of the ten do after it.

  | Build | Served by | Its plan, of 18 | Earlier thinking sent back | Machine checks failed, of 37 |
  |---|---|---|---|---|
  | `06a2` | Sushi | 16 | yes | none; its lead never handed in |
  | `7a69` | Sushi | 17 | yes | all: no README was written. With the program's own help, 33 pass |
  | `b597` | Sushi | 17 | yes | 1: F1.AC2 |
  | `6c71` | oMLX | 17 | yes | none |
  | `71ff` | oMLX | 17 | yes | none |
  | `e039` | oMLX | 16 | no | none |
  | `20f0` | oMLX | 17 | no | none |
  | `301c` | oMLX | 15 | no | none; its lead was still working when its time ran out |

  A sixth build on oMLX was lost twice to the server's memory. After `7a69`, whose agent for one area used its 120 requests and whose lead used its 200 going round in a loop, the builds on oMLX
  were given 200 and 300 (`HEATCTL_WORKER_REQUESTS`, `HEATCTL_LEAD_REQUESTS`); H5's defaults are unchanged. Five builds in a row fail no check, where H5 with the strongest model leading gave three in five.
  **How much of that is the turns is not known:** none of this model's plans was built without them, and the limits, the server and the quantization changed between the first three builds and the rest.
- **That lead copies its own earlier thinking.** In `06a2` the lead's last part wrote out, step after step, the thinking of the step before, at times word for word, until its 90 minutes were gone. Its last part
  done again without its earlier thinking in the conversation (`154e`) thought in short steps, handed in after 41 minutes and failed no check; its code was preferred to `06a2`'s, six verdicts to none. Over seven runs,
  29 copied replies, all where the thinking was sent back, and none in the four where it was not. On two servers and in two quantizations, so it is the model's, or its quantizations'. Two runs that sent it back never copied:
  their history was being cut short by H4's compaction. So this lead is not sent its earlier thinking, and the others are.
  **Changed on 21 December 2026, after more last parts:** sent all its thinking, it copied it in four of six on Sushi and in one of seven on oMLX, and a history cut short does not keep the copying away: the one on
  oMLX began minutes after a summary. On oMLX it handed in six times of eight sent its thinking and two of six not, over different plans and builders. So on oMLX it is sent its thinking, and on Sushi still not.
  **To 22 December 2026:** since 21 December every request to this model on a local server carries `min_p` 0.005, as its model card asks (`harness/run-h4/models.py`). Sent all its thinking with it, the lead copied in
  none of ten last parts on oMLX, where one of four had without it; on Sushi it copied with it as without. The cause of the copying is not found, and each server runs its own quantization. On oMLX it has handed in
  13 times of 15 sent its thinking. The same days a summary of a long history kept a fix and lost its reason, and the lead undid the fix; H4's summaries now keep each decision's reason and are written with the
  thinking in view (`harness/run-h4/summary-prompt.txt`). Six builds on oMLX with all of this, each from a new plan, three with the lead at high effort and three at low:

  | Build | Lead's effort | The whole, minutes | Lead handed in | Copied its thinking | Machine checks failed, of 37 |
  |---|---|---|---|---|---|
  | `27b0` | high | 147 | yes | no | 1: F1.AC2 |
  | `b7b7` | high | 123 | yes | no | 1: F1.AC2 |
  | `71de` | high | 141 | yes | no | none |
  | `a83e` | low | 117 | yes | no | none |
  | `da28` | low | 95 | yes | no | none |
  | `d251` | low | 76 | yes | no | none |

  F1.AC2 is the same case both times, and `b597`'s: a relay channel of `1.5` is accepted, the YAML library turning it into 1.
- **`301c` is in the house** since 19 December 2026, the first build there with no cloud model in it (`fixture/DEPLOYED.md`, `builds/`). Of the five builds compared on code it won its four pairs. Against the builds that
  have run the house: preferred to `2f39`, four verdicts to two and six to none in a round of three; level with `7d99`, three to three twice. In that round `2f39` and `7d99` were level too, where H5's ADR has six to none:
  six verdicts are a noisy measure.
- **With the smaller leads the programs as a whole are not shown to be better.** 3, 1 and 2 checks failed are the same numbers as the rejected paragraph's, and H5's prompt gave 0, 1, 2, 2 and 20 with the same two models.
- **What regressed:**
  - **Time.** 10 to 13 minutes more before any agent starts, about a quarter of an hour with Nemochonk. No model is paid for. A whole build with Nemochonk leading takes its plan and turns 20 to 33 minutes, its areas 21 to 66
    and its last part 48 to 90, where the strongest model alone took 34 for everything.
  - **Length.** The plans end at about 3,400 words, close to twice what was first handed in.
  - **A turn can undo another.** In all three plans a relay already offline at the start was dealt with in some version, and lost in a later one.
  - **A long plan contradicts itself more easily.** `d299` accepts an empty list of days because a comment in its plan says one thing and the rule another.
- **`f1df` does not turn the relays off when it is stopped:** it closes the connection at the same moment. The plan has the fault, the eighteen questions had passed it, and the lead's own test looked at the exit and not at the relays.
- **How these builds were made.** The turns were first taken by a script, outside the harness, and each plan was then built with H5 (`HEATCTL_PLAN_FROM`). This directory was written afterwards, with the same words in the same
  order. One thing differs: the thinking behind the first plan is no longer in the conversation the lead goes on with at the end.
  One plan has been made with it since, in 19 minutes with its turns, and not built: it did not name the trap as first handed in, and does after the first turn.
- **The topics were written knowing some of the faults,** the closed output among them. They name places to look, and no fault, clause or remedy. The eighteen questions are grouped by the same topics, which favours these plans.
- **What is still not possible:** a small local lead to rely on; to say how much the turns do for the bigger one, or for the strongest model; and a measure of a plan that the builds bear out for every model.

## If your product differs

If your strongest model plans, you may not need this: ours dealt with the boundary unasked. If a smaller one does, do not ask it to check its plan. Ask it to check the plan for one thing, then for
the next, and choose the things from what your product touches and does not control. And try it three times before you believe it.

## Links

- Spec: `spec/SPEC.md`, version 1.1
- ADRs: 007 for the team
- Post:
- Deep dive: https://buildr.zone/episodes/08-plan-smarter/
- Deep dive, the follow-up: https://buildr.zone/episodes/08plus-the-previous-assistant/
