# run-h4

H4: H2's run (`../run-h2/`, itself H1's loop with the models compared) with the review made better,
and H3's local models (`../run-h3/`). What H4 changes is the review and fix rounds; the build session,
the sandboxes and their rules, and the models are as before.

- **Triage by status.** A fix session deals with every issue the review marks `broken` or `not tested`,
  whatever its severity. Severities are still recorded.
- **The review ledger** (`ledger.py`). The review works in a directory of its own, kept with the run, and
  writes a ledger: for every clause and criterion of the spec, its status, how it was shown (a test or
  reading the code), what was seen, the files the evidence rests on, and the command that runs its test
  again. Each command is the reviewer's own test, for one clause, run as written; the repository's own
  tests are not evidence. The review writes as it goes.
- **Checks.** After every review the harness runs the tests that review added or changed, on the code it
  reviewed; what does not give the result the ledger records goes back to a short session (with every
  clause on the same command), at most three times, and then the run stops.
- **Later rounds start from the ledger.** The harness runs every test on the fixed code first, lists the
  clauses whose files the fix changed, and picks five confirmed clauses at random for the review to
  challenge. A clause with no ledger entry is not reviewed yet and goes to the next review.
- **Limits.** A review session has 150 minutes of its own; a run has six hours by default.
- **The loop stops** after the first review that leaves nothing broken, not tested or unreviewed, or after
  five fix rounds, or at the run's limit.

`start.sh` starts a run detached, so that it outlives the shell or tool that started it.

```
build.sh        the run, top to bottom; the same steps as H0's
start.sh        build.sh, detached, its output in a log
cage.sh         the sandboxes and their network rules: H0's, but see below
loop.py         the build session, then review and fix rounds until nothing is broken, not tested or unreviewed
ledger.py       the review ledger: reading it, running its tests, the checks, the challenges
session.py      one session: a prompt, an agent, a sandbox, and what is kept of it (its step log is the framework's)
agent.py        the agent: the framework's coder, our model, the limits
models.py       the model, through the operator's proxy, tagged for its spend log
reviews.py      reading a review's JSON
meta.py         the record of the run, `meta.json`
cli_backend.py  a workspace for the framework that runs each command through a sandbox's tool
sbx_backend.py  that, for Docker Sandboxes
say_hi.py       what the loop carries before it does any work, in tokens
prompt.txt, allowlist.txt, denylist.txt   H0's, byte for byte
review-prompt.txt, review-again-prompt.txt, ledger-check-prompt.txt, fix-prompt.txt   H4's review and fix
summary-prompt.txt   the summary a local model's history is compacted with: H3's until 21 December 2026, since then with each decision's
                reason, and the thinking given to the summary model too (`SummarizingWithThinking` in agent.py)
tests/          the harness's own tests
```

## What differs from H0

| | H0 | H1 |
|---|---|---|
| The agent | Claude Code, in the sandbox | the framework's coder, on the host |
| The model key | a placeholder in the sandbox, swapped on the way out | on the host; no sandbox has it |
| The sandbox's route to the model proxy | allowed, one host and port | refused, and checked |
| A transient error of the model service | retried by the vendor harness: 21 times in H0's archives | retried up to three times, from the last point the step log saved; each retry is in the session's record |
| What the model is asked | Claude Code's: adaptive thinking, text left out, effort medium, 128,000 output tokens | the same (`agent.py`), read off a request of Claude Code |
| Delegates | the vendor's `Task` tool | none |
| Request limit | the vendor's | none: the run's time is the only limit, as in H0 |
| What a session leaves | the vendor's output stream | every message, a step log written as the session goes (`steps.db`, SQLite: every event, and the history at every round, each message stored once, so nothing a summary or a cleared tool result rewrote is lost), and a record; after a build or fix session, what it left uncommitted is committed by the harness |

Shared with H0 and tested to stay so: the build prompt and the two network lists are the same bytes
(`tests/test_prompts.py`), and a prompt is built the way H0's shell built it. The review and fix prompts
are H4's own; their tests are in `tests/test_prompts.py` and `tests/test_loop.py`.

## Asking what the instructions do

The coder's instructions are the framework's own, and they are part of the loop: they tell the model
to check its work with inline scripts, add no tests where the project has none, and delete scratch
files. `HEATCTL_INSTRUCTIONS_FILE` replaces them with the text of a file, so that a run can hold the
loop, the tools and the model still and change the words. Unset, nothing changes. The file's name and
hash go in `meta.json`, under `instructions`.

## Running

```
HEATCTL_MODEL_URL=http://host:port harness/run-h4/start.sh [SPEC]
```

The settings are in `build.sh`'s header; `HEATCTL_FROM_REPO` continues an earlier run's code with the
review and fix rounds only. `HEATCTL_CHECK_ONLY=1` prepares both sandboxes and
checks their network rules without a session or any model spend. Python runs from `uv.lock`.

## Tests

```
uv run pytest --ignore=tests/test_sbx_backend.py    # seconds, no sandbox, no model
uv run pytest                                       # also the sandbox backend, against real sandboxes
```

The backend tests run the framework's own conformance suite and take a few minutes.
