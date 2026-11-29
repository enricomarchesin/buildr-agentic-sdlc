# Changelog

One row per harness version. Unit of record: what changed, what forced it, numbers before
and after, LOC owned, the ADR, the episode that published it.

Version = row. Episode = what gets published. One episode may publish several versions.

## One axis per version

- `control` — who owns the loop, and which gates sit in it.
- `substrate` — where inference runs: which model, served from where.
- `baseline` — H0 only. The starting point: there is nothing before it to attribute against.
- `compound` — both changed. Allowed, but the row and the ADR must state what cannot be
  attributed.

## Columns

- **Forcing constraint** — the failure or limit that made this version necessary. Not a
  preference.
- **Before -> after** — one line, measurable.
- **Numbers** — the five core numbers on the verification set, k builds each: pass count
  out of k per expectation, cost per accepted change, retries, manual interventions, tests
  written unprompted. Add a
  situational number only when the row's claim needs it.
- **LOC owned** — harness code we maintain, excluding fixture and evals.
- **Status** — in progress, published.

## The baseline

H0 is the starting point. Nothing comes before it, so its row has no change to record. What
it is:

- A thin wrapper around a standard coding harness, Claude Code, with Sonnet.
- The whole spec and an empty repo go in. Claude Code builds the app, writing whatever tests
  it decides to, unprompted, until it declares done.
- A fresh Claude Code session, same model, reviews the build against the spec and lists the
  issues by severity. While any is high, another session fixes the high ones and the review
  runs again: at most 5 fix rounds. Medium and low issues are recorded, never fixed.
- Our held-out checks grade the build. Their results are never fed back.
- The best-graded build is deployed in the house and, once it has heated as specified for
  two to three days, is accepted.
- It runs in a Docker Sandbox, one microVM per build: repo mounted read-write, network to
  what it installs from and the model proxy but never to this repository, the project's site
  or the house, no web search, no credentials except a budgeted build key for the model
  proxy, which stays outside the sandbox, no route to the sandbox daemon. The sandbox is
  adopted, not derived.
- Claude Code reaches the model through a LiteLLM proxy on the operator's network, which
  logs every call and its cost.
- No agent of our own. The vendor's stream of each session is archived; nothing else is
  kept as a record.

## Changes

| Version | Axis | What changed | Forcing constraint | Before -> after | Numbers | LOC owned | ADR | Episode | Status |
|---|---|---|---|---|---|---|---|---|---|
| H0 | baseline | nothing: see The baseline | the loop runs unattended from minute one; we want a working agentic SDLC before optimizing any part of it | nothing -> the whole spec reaches green from an empty repo, inside a cage; we own only what surrounds the vendor loop | verification set, 3 builds: F1.AC2 1/3; F3.AC4, F4.AC2, F4.AC4, F5.AC1, F5.AC3, F6.AC1, F6.AC6, F6.AC7, C5 3/3. Cost per accepted change: $4.12, one of 3 builds accepted after its soak. Retries: 0, every build stopped after its first review. Manual interventions: 0. Tests written unprompted: 3, 6 and 10 test functions. Cost per build $1.21 to $1.65; sandbox overhead per run 33 to 35 s | 410 | 001 | 1 | published |
| H1 | control | an agent loop of our own, on a Python agent framework (Pydantic AI) with its coding tools and every session's messages kept, in place of the wrapper and the vendor harness. Its quality against H0 at the same model, Sonnet, is reported as a finding, regressions included | the vendor harness carries a lot before it starts: its system prompt, tool definitions and instructions go into every request, and the loop is not ours to change. "Say hi." costs 23,478 tokens of prompt on H0, 9.4% of a 250k window and 15.7% of a 150k one | the vendor loop in the sandbox -> our loop on the host, the same cage, model, prompts and checks; first request 23,478 -> 3,529 tokens; builds that pass every machine expectation 1 of 3 -> 0 of 3 | verification set, 3 builds: F3.AC4, F4.AC2, F4.AC4, F5.AC1, F5.AC3, F6.AC1, F6.AC6, F6.AC7, C5 3/3; F1.AC2 0/3 (the same cases two of H0's three builds failed). Cost per accepted change: none, 0 of 3 accepted. Cost per build $1.54, $4.32 and $1.66; time 24, 83 and 36 minutes. Retries: no model error retried; fix rounds 0, 3 and 0. Manual interventions: 0. Tests written unprompted: 0, 0 and 0 test functions. Sandbox overhead per run 30 to 34 s. Peak context 59k to 67k in builds, up to 119k in reviews | 1,086 (758 Python, 227 shell, 14 config, 87 of prompts and lists copied from H0); 354 lines of tests | 002 | 2 | published |
| H2 | substrate | the model, and only the model: H1's loop with six builders, one full model per family (Sonnet 5.5, Gemini 4 Carbon, GLM 5.3, MiMo V2.6 Pro, Luna 6, DeepSeek V4.1 Flash), then GLM 5.3 Flash and MiMo V2.6 Flash; reasoning on at each maker's medium effort, the same output limit, priced at each maker's list price; two builds per model with a one-line system prompt and two with Claude Code's; the build for the house chosen by a comparison of the code across every eligible build, of any model | every one of H1's builds read F1.AC2 the same way, and reviewers of the same model reported the fault and labelled it below high; with one model there is no telling whether that is the model's or the spec's | one builder -> eight, the same loop, cage, prompts and checks; builds that pass every machine expectation 0 of 3 -> 10 of 32 | verification set, 32 builds: F1.AC2 16/32 (failing in every family's builds but Gemini's); F5.AC1 27/32; F6.AC1, C5 29/32; F3.AC4, F4.AC2, F4.AC4, F5.AC3, F6.AC6, F6.AC7 30/32. Cost per accepted change: $131.69, one build accepted after its soak (`0559`, Gemini 4 Carbon), the cost of all 32 builds at list price. Cost per build $0.30 to $19.14; eligible builds $0.72 to $14.36. Time 18 to 240 minutes of sessions, the 4-hour limit reached by the slow models. Retries: 2 model errors retried; fix rounds 0 to 5. Manual interventions: 0 in counted builds; 13 builds scrapped and rebuilt for faults of a provider's route or the machine. Tests written unprompted: 3 to 77 test functions, in every build. Sandbox overhead per run 32 to 99 s. Sonnet's two one-line builds are H1's, reused: for Claude, H2 sends what H1 sent | 1,131 (802 Python, 227 shell, 15 config, 87 of prompts and lists copied from H0); 383 lines of tests | 003 | 3 | published |
| H3 | substrate | where the model runs: H2's loop with local models in place of the cloud, reached through the same proxy: Qwen 3.8 27B on one RTX 3090, Qwen 3.8 Flash Next on an AMD Strix Halo, and DeepSeek V4 Flash, quantised, on the same Strix Halo, let in as an exception to the rule that builders exclude the grader's family; the loop's two leading system messages sent as one, a 32,768-token output limit, no reasoning effort, a local model's history summarised at 90% of its window; six hours a build, eight for the DeepSeek; H2's two sets of instructions | every build so far ran on a paid cloud model, and H2 left the model question open: whether the series needs one at all | cloud -> local, the same loop, cage, prompts and checks; builds that pass every machine expectation 10 of 32 -> 0 of 12 | verification set, 12 builds: F1.AC2 4/12; C5 8/12; F5.AC1 9/12; F6.AC1 10/12; F3.AC4, F4.AC2, F4.AC4, F5.AC3, F6.AC6, F6.AC7 11/12 (the one failure in each is a build that never connects to the broker, from one wrong bit). Cost per accepted change: none, 0 of 12 eligible. Electricity €3.93 for the 12 builds, €0.07 to €0.78 a build, from rough power figures at €0.26 a kWh; the machines' price not counted. Time 152 to 480 minutes of sessions; 6 of 12 builds stopped by the limit. Retries: no model error retried; fix rounds 0 to 2. Manual interventions: 1, a build's reviews rerun after the sandbox tool's update notice broke a review's output; five builds of the one-line arm that ran on the framework's default instructions by mistake were set aside and the arm rebuilt. Tests written unprompted: 8 to 87 test functions, in every build. Sandbox overhead per run 35 to 70 s | 1,315 (958 Python, 229 shell, 18 config, 87 of prompts and lists copied from H0, 23 of the summary prompt); 577 lines of tests | 004 | 4 | published |
| H4 | control | the review and fix rounds, in one version; the build session, the cage and the models are as before. Triage by status: a fix session deals with every issue the review marks broken or not tested, whatever severity it was given. The review ledger: the review works in a directory the harness keeps and records, for every clause and criterion of the spec, its status, how it was shown, what was seen, and one command that runs its test again; the harness runs those commands with no model after every review, sends what does not reproduce to a short session, three times at most, and every later round starts from the ledger, with the tests re-run on the fixed code and the clauses the fix touched listed. The challenge: in every round after the first, five confirmed clauses picked at random, for which the review must say whether its evidence could have shown a failure. Six hours a run | reviews confirmed clauses with tests that could not fail: of nine builds of H2 and H3 that die when the reader of their standard output goes away (F8.AC2), no review whose method is on record closed the reader; requirements reported broken shipped, labelled medium or low, since only high issues were fixed; and every review round started from nothing, up to 43 million input tokens across one build's four reviews | each review from scratch, high issues fixed -> a ledger kept and re-run, every broken or untested clause fixed; of four failing builds of H2 and H3 continued from their graded code, each reviewed and fixed by the model that built it, 0 -> 2 pass every machine expectation | four builds, one run each, graded with the same hidden checks. `cd01` (GLM 5.3), failing F8.AC2, three cases of F1.AC2 and B7: every check passes, after 3 reviews and 2 fixes, the loop ending by itself. `f3b9` (Qwen 3.8 Flash Next, local, 8 hours; one of the five builds H3 set aside for running on the framework's default instructions, not among its 12), failing F8.AC2 and one case of F1.AC2: every check passes, after 4 reviews and 3 fixes, the loop ending by itself. `ab52` (Luna 6), failing F8.AC2 and two cases of F1.AC2: unchanged, and I1 now fails, from a fix; the run stopped when its third review's tests did not reproduce after three checks. `6b36` (DeepSeek V4.1 Flash), which cannot hold a connection to a real broker: unchanged, the six hours spent inside the first review, with no result. Confirmed clauses challenged: 45 across every H4 run, 2 found broken, both failures the hidden checks know. Of the failures fixed, 2 came labelled below high. Review rounds: `cd01` 99, 91 and 33 minutes, 23.1M, 15.8M and 4.3M input tokens; `f3b9` 143, 58, 57 and 87 minutes, 17.1M, 2.0M, 13.0M and 8.7M. Cost per accepted change: none; neither passing build was preferred to the build in the house when their code was compared, which stays. `cd01`'s run cost $32.42 at list price, `ab52`'s $0.18. Retries: 1 run void and started again, a model's parallel tool calls arriving with empty arguments through the proxy; H4 now asks that model for one call at a time. Manual interventions: 0 in counted runs. Tests written unprompted: not counted, the builds are earlier versions'; a review's ledger holds 63 commands. Two trial runs on a fifth build came first and shaped the version; and four changes made after these runs have not been through one: a review's own limit of 150 minutes, the ledger written as the review goes, the build's own tests refused as evidence, and a check session shown every clause that shares a failing command | 1,660 (1,238 Python, 256 shell, 18 config, 47 of the build prompt and the lists copied from H0, 23 of the summary prompt, 78 of H4's review and fix prompts); 828 lines of tests | 005 | 5 | published |

A row is added when its version starts. Episode 0 adds no version: it derives the spec.

## Notes

- LOC owned is counted by one rule from H1 on: the non-blank lines of the version's own files, tests, the
  README and the lockfile left out. By that rule `run-h0/` is 485 lines today (288 shell, 110 Python, 87 of
  prompts and lists), and H1 is 1,086 (758 Python, 227 shell, 14 config, the same 87). The 410 in H0's row is
  its count at commit `e31eb62`, before the script was split into four files, and is left as it was.
- Corrected 7 November 2026: H1's forcing constraint first read "a black box, stdout only", and
  H0 "no history store". Both overstated: H0 archives the full stream of every session. The
  constraint is now the weight the vendor harness carries before it starts, measured on H0.
- Rows stay `in progress` until the numbers are filled in. A version with an empty numbers column
  is not published.
- If a delta is contaminated by feature difficulty, write that in the row rather than
  smoothing it.
- An ADR may cover more than one version only when the versions are on the same axis and
  sequential; this is noted in the ADR.
