# Shared agent instructions

Start with [`AGENTS.md`](../AGENTS.md). The supervisor/doer roles, task briefs, git hooks and
`workflow/rules/` apply equally to Codex and Claude. Do not duplicate those rules here.

The doer entry point is [`../.claude/agents/doer.md`](../.claude/agents/doer.md); a Codex doer
follows its task workflow and hard rules without assuming Claude-specific tool names or models.

Deployment tasks cover install, upgrade, rollback, reference configs and uninstall. Use isolated
staging fixtures for development tests and never production data.
