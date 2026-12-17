# 008 The lead goes over its own plan three times, one topic a turn

Version: H6
Axis: control
Date: 2026-12-17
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
- **The programs as a whole are not shown to be better.** 3, 1 and 2 checks failed are the same numbers as the rejected paragraph's, and H5's prompt gave 0, 1, 2, 2 and 20 with the same two models.
- **What regressed:**
  - **Time.** 10 to 13 minutes more before any agent starts. No model is paid for.
  - **Length.** The plans end at about 3,400 words, close to twice what was first handed in.
  - **A turn can undo another.** In all three plans a relay already offline at the start was dealt with in some version, and lost in a later one.
  - **A long plan contradicts itself more easily.** `d299` accepts an empty list of days because a comment in its plan says one thing and the rule another.
- **`f1df` does not turn the relays off when it is stopped:** it closes the connection at the same moment. The plan has the fault, the eighteen questions had passed it, and the lead's own test looked at the exit and not at the relays.
- **How these builds were made.** The turns were first taken by a script, outside the harness, and each plan was then built with H5 (`HEATCTL_PLAN_FROM`). This directory was written afterwards, with the same words in the same
  order. One thing differs: the thinking behind the first plan is no longer in the conversation the lead goes on with at the end.
  One plan has been made with it since, in 19 minutes with its turns, and not built: it did not name the trap as first handed in, and does after the first turn.
- **The topics were written knowing some of the faults,** the closed output among them. They name places to look, and no fault, clause or remedy. The eighteen questions are grouped by the same topics, which favours these plans.
- **What is still not possible:** a local plan to rely on, a program better as a whole, and to say what the turns do for the strongest model.

## If your product differs

If your strongest model plans, you may not need this: ours dealt with the boundary unasked. If a smaller one does, do not ask it to check its plan. Ask it to check the plan for one thing, then for
the next, and choose the things from what your product touches and does not control. And try it three times before you believe it.

## Links

- Spec: `spec/SPEC.md`, version 1.1
- ADRs: 007 for the team
- Post:
- Deep dive:
