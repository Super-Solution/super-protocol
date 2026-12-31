# Agent guide: super-protocol

| Path | What |
|---|---|
| `implementations/typescript` | the reference: types, validators, SSE parser |
| `implementations/go`, `implementations/python` | ports, standard library only |
| `implementations/go-agent-loop`, `implementations/rust-agent-loop` | the agent loop (draft, not published) |
| `conformance/`, `schemas/` | generated from the reference; every implementation must match |

## Rules

- A change of behaviour starts in the TypeScript reference, then `pnpm conformance:export` (and
  `schemas:export`, `agent-loop:export`), then every port, error messages included.
- This repository never imports a GPL or AGPL package (`src/boundary.test.ts`).
- Versioning: `docs/VERSIONING.md`. Publishing is the owner's: `docs/NPM-PUBLISHING.md`.

## Checks

```bash
bash scripts/check-all.sh              # TypeScript, conformance, Go, Python, Rust
SKIP_RUST=1 bash scripts/check-all.sh
```
