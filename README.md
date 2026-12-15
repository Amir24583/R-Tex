# artex-claude-plan

Runs ARTEX's planner and worker agents as `claude -p` jobs on your own Claude
plan, through the real Claude Code CLI (no API key, no token extraction).

- `Run` starts one `claude -p` job (stream-json), at most `ARTEX_CLAUDE_MAX_JOBS`
  (default 2) at a time, with `ANTHROPIC_API_KEY` stripped so the plan is billed.
- `Serve` gives the job ARTEX's own tools over a localhost MCP endpoint with a
  per-job bearer token. Every call goes through the same steps as ARTEX's own
  loop: schema check, permission rules, PreToolUse hook (scope and approval
  gates), output cap, untrusted-output framing, PostToolUse hook. Claude Code's
  built-in tools are all disabled.
- `Provider` is an `llm.Provider` for ARTEX's tool-less one-shot calls
  (compaction, side questions, the profile Test button).
- A plan usage limit returns `ErrUsageLimit` (with the reset time when known);
  ARTEX pauses the run until then instead of failing it.

## Use with ARTEX

Check this repo out next to ARTEX (`../artex-claude-plan`). In ARTEX, add an LLM
profile with format **Claude plan** and model `sonnet` (or `opus`, `haiku`, or a
full model id), and set `CLAUDE_CODE_OAUTH_TOKEN` in ARTEX's `.env` (from
`claude setup-token`).

Env: `ARTEX_CLAUDE_MAX_JOBS` (2), `ARTEX_CLAUDE_TIMEOUT` (30m), `ARTEX_CLAUDE_BIN` (claude).

## Tests

    go test ./...                       # offline
    CLAUDEPLAN_LIVE=1 go test -run Live # one real job on your plan
