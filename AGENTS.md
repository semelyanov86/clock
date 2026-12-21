# Project instructions

## Shared memory project identity

Project ID: `clock`

Use the current Git repository name, `clock`, as the namespace in the shared-memory
MCP knowledge graph used by Claude Code, Codex, and Google Antigravity.

Entity names follow `<Type>:clock:<name>`, for example:

- `Project:clock`
- `Service:clock:clock`
- `Module:clock:render`
- `Integration:clock:Divoom`
- `Decision:clock:push-rendering`
- `Bug:clock:stale-display`

Before non-trivial work, search shared-memory for this project and verify relevant
stored facts against the source code. After completing work, save useful persistent
knowledge, updating existing entities and avoiding duplicate observations.

Keep verified facts separate from assumptions and mark historical information that
may be outdated. Include source file references when useful. Never store secrets,
credentials, tokens, personal data, patient data, or production customer data.
Do not delete unrelated project knowledge or store temporary debugging information.

If shared-memory is unavailable, continue the task and report that synchronization
could not be completed.
