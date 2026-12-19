# go-redis

Shared Go Redis client library (prefixed client, Sentinel/TLS setup, health monitoring) used by the get-native services.

<!-- dh:begin -->
## Delivery workflow (dh kit)

This repo uses the **dh kit** for tickets (Jira → branch → tests → PR). The skills and rules come from the `dh` plugin (`dh@native-claude-marketplace`); project settings are in `.claude/dh/profile.yaml`.

If the `dh-*` skills are missing, install the plugin (agents: ask the user first; this needs network):
- **Claude Code:** `/plugin marketplace add git@bitbucket.org:get-native/native-claude-marketplace.git`, then `/plugin install dh@native-claude-marketplace`, then restart.
- **Codex:** `codex plugin marketplace add git@bitbucket.org:get-native/native-claude-marketplace.git`, then `codex plugin add dh@native-claude-marketplace`, then trust `dh-git-guardrails` and `dh-skill-signals` in `/hooks`.
- **Copilot and other tools:** clone the marketplace repo, copy `plugins/dh/skills/dh-*` to `~/.agents/skills/` and `plugins/dh/dh` to `~/.agents/dh`. These tools get no git guardrail.

Then run `dh-kit-setup` ("set up dh for me") for the rest (Bitbucket tools, guardrail check).

<!-- dh:signals:begin -->
## dh skill suggestions (D-124)

This repo uses the dh kit. While no dh skill is running, when a sign below occurs, end your answer with one line: `dh: <skill> fits: <reason>. Say "<words>".` Then go on with what the user asked; never wait for a reply to it.

| Sign | Skill | Say |
|---|---|---|
| The same test or command failed twice with the same error | dh-diagnose | "diagnose this" |
| The user corrected your direction (approach, scope or design) for the second time | dh-grill-me | "grill me on the plan" |
| You edited or created files in the repo (not git-ignored) on no ticket branch (the base branch, or a branch outside the profile's `scm.branch_patterns`) | dh-task-create; dh-task-start if a ticket exists | "create a ticket for this" / "start <KEY>" |
| You read 10 or more files in a row without changing any (an unfamiliar area), and the user's question is still open | dh-zoom-out (runs only by name) | "/dh:dh-zoom-out" (another tool: run dh-zoom-out by name) |
| The work is called done (by you or the user) with nothing run since the last change | dh-task-verify | "verify" |
| A push or PR was asked for with commits newer than the last verify run | dh-task-verify | "verify" |
| The work is called done (by you or the user) with only some of the checks dh-task-verify would run for this change (the profile's `commands`: backend keys unless verify's `layout.frontend` skip applies; frontend keys only when the frontend changed) run since the last change: name the keys not run | dh-task-verify | "verify" |
| A non-technical question (what something is or does, a ticket's state in plain words) | dh-explain | "explain <it> simply" |
| You or the user just chose between alternatives, defined a domain term, or found a behaviour the code or docs don't state, and it isn't recorded yet | dh-capture | "capture this" |

- At most one suggestion per sign per session: when the sign occurs again, say nothing.
- dh-capture counts per item, not per sign: each new decision, term or behaviour gets one line, once, and a "no" declines that item only. An item not offered in its own answer (the line went to another sign or item) waits, and a later answer offers it after the table's other signs, one per answer.
- At most one line per answer; with two signs at once, the first in the table not suggested yet.
- After the user says "stop suggesting", no suggestion for the rest of the session.
- When the session is compacted or summarized, keep in the summary which signs were suggested, the items dh-capture offered, declined and still owes, and whether suggestions are off.
- Never suggest a skill that is running, or one the user declined for the same sign (dh-capture: the same item); no suggestions in a subagent or a read-only review.
- A suggestion is a hint: it is never a question, an approval or a reason to stop.
- "what can dh do here?" or "dh help": run dh-help.
<!-- dh:signals:end -->
<!-- dh:end -->
