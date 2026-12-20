# Implementation handoff

Implement [analysis coordination and optional GPU previews](analysis-coordination.md) in Sweeparr. Read AGENTS.md first. Inspect the active 0.9.5 worktree and preserve its unpublished FLIX fixes. A clean main checkout alone may lack these changes. Follow repository worktree and release rules. Do not reset the user's tree, publish, deploy, alter FLIX mounts or change live Plex settings.

Deliver phase 1 first as an independently testable change. Then implement phase 4 against a fake HTTP provider and the documented Media Preview Generator API. Keep the provider optional and off by default. Phase 2 belongs to the homelab agent. Phase 3 container deployment and phase 5 marker evaluation are outside this assignment.

Start with internal/engine/capability_progress.go, worker.go, managed_versions.go, capability_evidence.go, internal/media/plex/client.go and parser.go. Trace all trigger paths, including manual operations, before editing. Check the four-second activity poll and discarded errors, two-operation gate, in-memory season cooldown, disabled capability filtering and item-wide preview flag. Reuse SQLite checkpoints and existing config, auth and UI patterns where appropriate.

Write failing regression tests for the acceptance cases, implement, run targeted race tests, frontend tests and build, full Go suite and Docker distribution build per AGENTS.md. Report changed files, migration and rollback implications, tests and remaining integration checks. Keep deployment and live verification separate. Never relax strict scan-before-upload to clear the queue.
