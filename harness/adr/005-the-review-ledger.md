# 005 The review ledger: evidence the harness can run again, and doubt

Version: H4
Axis: control
Date: 2026-11-18
Status: accepted

## Context

`process-fit.md` is unchanged: a machine can check 33 of the 35 acceptance criteria by playing the
devices on a broker, and the worst case is physical, so the cage, the relays' hard limits and the
soak stay as ADR 001 left them. ADRs 003 and 004 held the loop still and changed the model. This
version holds the models still and changes the loop, at the review.

## Symptom

The reviews lose failures in two places, and pay for every round in full.

- **A test that cannot fail.** Nine builds of H2 and H3 die when the reader of their standard
  output goes away (F8.AC2). Their reviews tested the clause: of the five whose method is on record,
  four pointed the output at `/dev/full` and one closed the file descriptor. Both make a write fail
  in a way the program survives, and each review confirmed the clause. None closed the reader of a
  pipe. Other clauses went the same way: configuration rules tried with values out of range and
  never of the wrong type; a broker written by the reviewer that accepts a connection request a
  real broker drops.
- **A label.** Requirements reported broken shipped, labelled medium or low: the loop fixed only
  what was high, and the review prompt's own definitions of high and medium overlap.
- **Every round from nothing.** A review saw no earlier review. Each rebuilt its simulators and
  scripts, up to 43 million input tokens across one build's four reviews, and forgot what the last
  had learned: one build's first two reviews reported F8.AC2 as not tested, and the next three
  confirmed it without a step that touched it.

## Alternatives rejected

- **Keep the loop and ask the reviewer to be more careful.** The reviews were careful: none skipped
  a clause, and none judged one by reading alone. They ran tests. A prompt cannot tell a review that
  its test could not fail when the review believes it could.
- **Two versions, the labels first and detection after.** Fixing what is reported without finding
  more, or finding more and leaving it, is half a review either way, and the two were never going
  to be measured apart on the same builds.
- **Rewrite the severity definitions.** They overlap, and that is a fault of the prompt. But a rule
  that acts on a clause's status holds whatever label it gets, and a change to the definitions would
  be a third change in one version.
- **A plan as its own gate, before the first edit.** No failure of H2 or H3 sat before the first
  edit: every one is code that addressed a clause and got it wrong, which a plan does not catch.
- **Let the model choose which confirmed clauses to doubt.** It would doubt what it already doubts.
  The harness picks, at random, so the choice is steered neither by the reviewer nor by what the
  hidden checks are known to find.

## Decision

H2's loop with H3's local models (`harness/run-h4/`), and the review and fix rounds changed in three
ways.

- **Triage by status.** A fix session deals with every issue the review marks `broken` or
  `not tested`, whatever its severity. Severities are still recorded.
- **The review ledger.** The review works in a directory the harness keeps with the run. For every
  clause and criterion of the spec it records the status, how it was shown, what was seen, the files
  the evidence rests on, and one command that runs its test again: one clause a command, run exactly
  as written.
- **Checks.** After every review the harness runs the commands that review added or changed, on the
  code it reviewed, with no model. What does not give the recorded result goes to a short session,
  three times at most, and then the run stops.
- **Later rounds start from the ledger.** The harness runs every test on the fixed code first and
  lists the clauses whose files the fix changed.
- **The challenge.** In every round after the first the harness picks five confirmed clauses at
  random, never the same one twice, and the review answers one question about each: could this
  evidence have shown a failure? If not, it tests the clause again in a way that could.
- **The stop.** The loop ends after the first review that leaves nothing broken or not tested, after
  five fix rounds, or at the run's limit: six hours, eight for the local model.
- **The counted runs**: four builds of H2 and H3, each continued from a copy of its graded code and
  reviewed and fixed by the model that built it, one run each, on commit `427231b`. One, `f3b9`, is
  one of the five builds ADR 004 set aside for running on the framework's default instructions; it
  is not among H3's 12. Four of the nine builds in the Symptom are from that set too: a review is
  read the same whatever instructions the builder had. Two trial runs
  on a fifth build came first and shaped the version: a ledger command is now said to run as
  written, by `sh`, from any directory, after 53 of one review's 63 were paths to scripts that
  were not executable.
- **Changed after the counted runs, and not yet through a run** (`eb4b27a`): the ledger's commands
  must be the reviewer's own tests, never the build's; a check session is shown every clause that
  shares a failing command; a review session has 150 minutes of its own and writes its ledger as it
  goes; a clause with no ledger entry goes to another review.

## Consequences

- **What we now own:** 1,660 non-blank lines in `harness/run-h4/` (1,238 Python, 256 shell, 18
  config, 148 of prompts and lists, 78 of them H4's review and fix prompts), and 828 lines of tests.
  The difference from H3 is the ledger, its checks and the review prompts.
- **Two of four builds went from failing to passing every machine expectation**, with the loop
  ending by itself: `cd01` (GLM 5.3) after three reviews and two fixes, `f3b9` (Qwen 3.8 Flash
  Next) after four and three.
- **The challenge found what nothing else would have.** `f3b9`'s first review confirmed F8.AC2 with
  the output closed. The clause was picked in round two; the review judged that its test could not
  have failed, sent the output to a pipe nobody reads, and the controller froze. The fix had not
  touched that clause. Across every H4 run 45 confirmed clauses were challenged and 2 came back
  broken, both failures the hidden checks know. That is two cases, not a rate.
- **Labels stopped mattering.** Two of the failures fixed came in labelled low and medium, and
  would have shipped under the old rule.
- **Later rounds got cheaper where the tests could simply run again**: `cd01`'s third review read
  4.3 million input tokens against the first's 23.1.
- **What regressed: fixing everything includes fixing what is not broken.** In `ab52` (Luna 6) an
  issue that I1 was "not tested" was answered by adding a last will on a topic of the controller's
  own, which the device interface does not allow: a failure the build did not have before. In a
  trial run a fix for a likely false positive made the controller subscribe to every topic; the
  re-run of the ledger caught that one before the next review.
- **It depends on who reviews.** `ab52`'s reviews never reported a failure, only clauses not tested,
  and its third review gave the build's own test suite as the evidence for 26 clauses; one test in
  it fails some of the time, the checks could not converge, and the run stopped as built. `6b36`
  (DeepSeek V4.1 Flash) spent its six hours and 126 million input tokens inside one review, and
  wrote no result.
- **Correct is not well made.** Neither passing build was preferred to the build in the house when
  their code was compared, so the house keeps it. H4 changes whether a build meets the spec, not how
  it is laid out.
- **What is still not possible:** a rate for the challenge; a claim about which model reviews
  better; a review that reports what its own reading of a clause gets wrong.
- **Numbers**, from `CHANGELOG.md`: builds that pass every machine expectation, 0 of 4 before, 2 of
  4 after; 1 new failure, in a build that did not pass; none accepted.

## If your product differs

If an agent reviews your agent's work, ask what its evidence would have looked like had the code
been wrong. Keep the evidence as something you can run without a model, run it again after every
change, and have a few passing results picked at random and doubted. A review that reads well and a
review whose test could have failed are different things, and only the second can be checked.

If your loop fixes only what the reviewer calls serious, count what it reported and left. Here
that was most of what it reported.

If a review costs you little or the worst case is small, the ledger alone, with no challenge, already
stops a later round from forgetting what an earlier one knew.

## Links

- Spec: `spec/SPEC.md`, version 1.0
- Expectations touched: none changed for this version
- Post:
- Deep dive: https://buildr.zone/episodes/05-what-the-review-misses/
