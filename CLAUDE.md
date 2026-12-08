# Working on Aurilis

Read `PRINCIPLES.md` and `rfcs/0001-architecture.md` first.

- `make check` (gofmt, vet, race tests) must pass. For the Mac app: `make dash`.
- Code and RFCs must agree. If a change breaks a MUST, change the RFC in the same commit.
- Only `internal/llm/anthropic` imports the provider SDK. Only `internal/daemon` imports
  modules by name. Tests use `internal/llm/llmtest`, never the network.
- A new feature is a module under `internal/module/` (RFC 0005): its own migrations, tools
  and jobs. Wire it in `internal/daemon/daemon.go`.
- A tool that reaches the outside world sets `Acts` and an `Approval` rule.
- Stored history is append-only. Migrations are append-only.
- The control protocol has two implementations, `internal/control` and
  `apps/dash/Sources/AurilisKit`. Change both, and `kitcheck`.
- No host names, people or credentials in the repository.
- The Mac app builds with Command Line Tools only: no `@State`, no Swift Testing.
