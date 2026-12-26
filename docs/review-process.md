# Review and merge process

Bearing PRs are reviewed with the `pr-review` plugin: `/review-rounds` runs
the rounds and the `review-card` skill keeps each round's PR comment
current. The plugin's skills hold the procedure: how the panel is chosen and
sized, the reviewer rules, the finding format, end-of-round verification,
test-first fixes and the card. This page holds only what is particular to
Bearing.

## Configuration

[`.github/reviewers.yml`](../.github/reviewers.yml) maps paths to the
reviewers in [`.claude/agents/`](../.claude/agents/) and sets the round
settings:

- Up to three expert reviewers, plus the ponytail referee, which verifies
  every round's findings at the end of the round.
- Up to five pushes answering findings, so the last review is Round 6.
  When it ends with blockers open, the lead stops and mentions @dhm116
  (Doug, the maintainer) in a new comment.
- The lead fixes blocking findings and runs the next round without
  waiting. Reviews happen on the pushed PR, so the findings and their fixes
  are visible there.
- Once CI is green, every reviewer approves and every finding is settled,
  the lead marks the PR ready. Merging is a separate step.

Rare edge cases that cost more to handle than they risk go to
[`edge-cases.md`](edge-cases.md) with an example and a proposed fix.

## Milestones

Milestones close only with Doug's review and approval.

## Shared files

Shared files are owned by the lead: `proto/`, `gen/go`, `go.mod`/`go.sum`,
`Makefile`, `AGENTS.md`, `ROADMAP.md`, `docs/adr/`,
`docs/review-process.md`, `docs/telemetry.md`, `pkg/store` and `pkg/graph`.
Other contributors propose changes to them through the lead. Changes to
`proto/` and the store interface land first, in their own PR, before code
that depends on them.
