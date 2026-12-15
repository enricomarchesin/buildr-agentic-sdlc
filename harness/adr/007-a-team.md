# 007 A team: one model plans and puts the whole together, cheaper ones build an area each

Version: H5
Axis: compound
Date: 2026-12-07, accepted 2026-12-14
Status: accepted

## Context

`process-fit.md` is unchanged: a machine can check 33 of the 35 acceptance criteria by playing the
devices on a broker, and the worst case is physical, so the relays' hard limits and the soak stay as
ADR 001 left them. Every version so far gave the whole build to one model in one session. This one
asks who should do which part of the work.

## Symptom

The build in the house is the best model working alone, and nothing cheaper has matched it.

- **It costs $7.10 and 34 minutes**, build and review, for one model to write the whole program. The
  review took 14 of those minutes and $3.36. Its result was lost to a full disk; run again, for another
  $4.02 that is not counted here, it asked for no change.
- **Cheaper builders did not get there alone.** H3's twelve counted builds on local models: none
  eligible. H4 repaired two failing builds until every machine check passed, and neither was
  preferred to the build in the house when their code was compared.
- So the price of a build that ships was the price of the strongest model writing every line of it.

## Alternatives rejected

- **Keep the best model alone.** It works, and it is the bar. It leaves the question unanswered:
  whether a harness can get the same build with a cheaper model doing part of the work.
- **A planner that writes the tests its workers must pass, and stays as their manager.** Tried first,
  for three days. Each step mended something real: a test rig, the tests tried before the build, the
  planner testing its own tests. Plans took 11 to 15 minutes and builds passed 31 to 34 of the 35
  machine checks in 37 to 44 minutes, and which checks failed followed which tests the planner had
  happened to write. With the strongest model as planner it wrote the whole program to prove its
  tests, spent $6.49 and 40 minutes, and handed over no plan. The workers were building to the
  manager's tests and not to the spec.
- **A cheaper model as lead.** One trial with Gemini 4 Hydrogen leading: 32 of 35 machine checks.
  The failures were about the program as a whole, which is the lead's part.
- **A model on the operator's own machine as lead.** Nine trials with no cloud model in the build:
  DeepSeek V4.1 Flash or Hunyuan 4 Flash planning and leading, Qwen 4 or Hunyuan building. One passed
  every machine check, seven failed one to three, and the last failed 19 of 37, nearly all on one fault
  in how the program starts. Every plan Opus wrote
  for a team warns that a program dies when its output's reader goes away (F8.AC2), and no build from
  one did; none of the local plans warns of it, and four of these nine builds died of it. One plan put a
  fault in by a sentence of its own.
- **Telling the builders how to avoid a fault the checks found.** One fault comes back (F1.AC2,
  below), and its cause is known. A prompt that names the cure would be written from the results of
  the held-out checks, and from then on those checks would measure nothing. The prompts say what a
  team does and nothing about this program.
- **The review loop of H4 after the team's work.** Not tried. It is another change, and it is named
  below as what comes next.

## Decision

The work is a team's. One model, the lead, writes a plan that is a document: the areas of the program
and the interfaces between them. One agent builds each area, in its own sandbox and its own clone of
the repository, and tests it. The lead then gets the whole back, wires the parts together, writes the
tests of the whole and mends what they show. A program with no model runs it: it starts the agents as
the plan allows, merges each hand-in with git, and runs the plan's check commands on the whole.

- **The plan** is one reply with no tools: `PLAN.md`, the areas with what each needs first, and the
  commands that check the whole repository. Nothing in it is run before the build.
- **An area** is its agent's to design. A hand-in is committed, merged, and taken if the check
  commands pass on the whole; otherwise it goes back with the output, twice at most, and after that
  it is kept beside the repository for the lead.
- **A change to an interface** is asked of the lead, who answers yes or no. A yes is added to the
  plan, and the other agents are told at their next hand-in.
- **The whole** is the lead's: a sandbox with the merged repository, and the same check at the end.
- **A run whose last step is lost** to a fault outside it can be taken over from its merged areas.
- **Limits:** 30 minutes for the plan, 60 for the areas, 40 for the whole; 10 minutes a command;
  four agents' requests at once.
- **The models of the counted builds:** Opus 5.5 leads; Qwen 4 35B-A3B, in 8 bits on the operator's
  own machine, builds every area.
- **The cage** is ADR 006's: Kata pods, here on four Raspberry Pi 5 nodes, one for each area, one for
  the checks, one for the lead.
- **The prompts ask for tests**, which no prompt did before. An agent is asked to test its area and
  the lead to write the tests of the whole, because a hand-in is merged when every test passes. The
  spec still asks for none.
- **There is no review loop.** The lead's last step takes its place.

Code: `harness/run-h5/`.

## Consequences

- **What we now own:** the team's program, about 830 lines of Python in four files, four prompts of 76 lines, and
  a test of every path with scripted models and real git, on top of H4's agent and ADR 006's pods. The first
  four builds below ran before the program had a directory of its own; it was moved to `harness/run-h5/` on 14 December 2026
  with its logic unchanged. The last build below, `f9cc`, was run from there.
- **Numbers, three builds from spec 1.0 and two from spec 1.1, each graded with three repeats.** The
  build in the house, graded again on the day of the first three and on the same checks, passes
  every machine check of spec 1.0. Spec 1.1 adds two criteria, F5.AC7 and F5.AC8, and so two checks.

  | Build | Machine checks passed | Time | Cost | Its code against the house's |
  |---|---|---|---|---|
  | `7d99`, in the house | 35 of 35 | 34.0 min | $7.10 | |
  | `3b64` | 34 of 35: three cases of F1.AC2 fail | 44.1 min | $3.02 | not eligible |
  | `2f39` | 35 of 35 | 51.5 min | $2.84 | preferred, 6 verdicts to 0 |
  | `6722` | 35 of 35 | 34.6 min | $1.89 | preferred, 5 verdicts to 1 |
  | `45e8`, spec 1.1 | 37 of 37 | 35.0 min | $3.82 | preferred, 4 verdicts to 2 |
  | `f9cc`, spec 1.1, from `harness/run-h5/` | 36 of 37: two cases of F1.AC2 fail | 45.2 min | $2.76 | not eligible |

- **What is now possible:** a build that costs 27% to 54% of the house's and is preferred to it on
  code, with the strongest model only planning and putting together. The judge's reason, in nearly
  every verdict: MQTT's parsing kept apart from the control, and tests for every package.
- **What the lead's last step is worth.** In each build its own end-to-end tests found faults and it
  mended them: cycles that stopped for good after a stale reading (B6), relays not turned off at
  stop (R5), a relay that never turned on and was never reported (B8).
- **What regressed, or did not improve:**
  - **Time.** No build is faster than the house's. The areas wait for each other as the plan chains
    them: 20 to 34 minutes. And these builds compile and test on Raspberry Pis, the house's on a
    desktop machine.
  - **Two builds of five fail a check**, the same one, F1.AC2: configuration errors that do not name their key
    and a value of the wrong type accepted. It is the agent's work, and the lead's tests do not look
    there. The cause is the YAML library filling typed fields: it turns `1.5` into the integer 1
    without a word, and its own errors give a line and no key. The builds that pass read the file
    key by key. A review that tests every clause might find it.
  - **The build for the house does not meet the newer spec.** `2f39` was built from spec 1.0 and
    fails both criteria spec 1.1 added, as the build in the house fails one. `45e8` meets them, and
    its code is not preferred to `2f39`'s: 0 verdicts to 6.
  - **The network.** ADR 006 says a pod reaches any public address, this project's repository
    among them, and that this alone keeps runs on the cluster trials. These three are counted all the
    same, by the author's decision. What stands in place of a network log is every conversation in
    full, read for what it reached: Go modules, one request to the Go proxy, and this project's
    repository and site named nowhere.
  - **Two builds are two runs each.** In `3b64` and `2f39` the lead's last step stopped when the
    model service refused for want of balance. Every area was merged, so only that step was done
    again. Their time is a sum of the two runs and their cost includes the lost attempt.
- **What cannot be attributed.** The version changes who plans, who builds, how the work is divided
  and where it runs, at once. Trials with one run each point at the lead for what is about the whole
  program and at the builders for what is inside an area, and one plan built by three different
  models passed every machine check each time. They are trials. Part of the preference on tests comes
  from asking for tests.
- **What is still not possible:** a build as good as the house's without the strongest model in it,
  except once in nine trials, and that one's code was not preferred to the house's (3 verdicts
  each); one faster than the house's.
- **Rarely or never taken by a real model.** A change asked of the lead: never in the counted
  builds, five times in the nine trials with a local lead, each a real fault of the plan and each
  answered in under 90 seconds. A conflict between two areas and an area that never passes: never.
  All three are in the test.
- **Retries:** 2, the two last steps done again. **Manual interventions:** none inside a build; each
  takeover was started by hand. **Tests:** 78, 86 and 82 test functions, asked for. **Cost per
  accepted change:** $2.84: `2f39`, preferred to `6722` 4 verdicts to 2 and to `45e8` 6 to 0, went
  into the house on 14 December and was accepted the next day.

## If your product differs

If a machine can check less of your product, the lead's last step carries more, and an independent
review after it is worth its time. If your parts cannot be tested apart, a plan of areas buys little:
the gain here came from interfaces narrow enough for an agent to honour alone. And if the strongest
model is cheap for you, give it the whole build and keep one session.

## Links

- Spec: `spec/SPEC.md`, version 1.0 for the first three builds, 1.1 for the last two
- ADRs: 001 for the baseline and its review, 005 for the agent, 006 for the cage
- Post:
- Deep dive: https://buildr.zone/episodes/07-herding-agents/
