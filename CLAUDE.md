# Working on Aurilis

Read `PRINCIPLES.md` and `rfcs/0001-architecture.md` first.

- `make check` (gofmt, vet, race tests) must pass. For the Mac app: `make dash`.
- Code and RFCs must agree. If a change breaks a MUST, change the RFC in the same commit.
- Only `internal/llm/anthropic` imports the provider SDK. Only `internal/daemon` imports
  modules by name. Tests use `internal/llm/llmtest`, never the network.
- Aurilis is the engine; features and surfaces are built on it (RFC 0001). Prefer an
  extension (RFC 0011, `examples/extension/`) for a new capability. A module under
  `internal/module/` (RFC 0005) is for what the engine itself needs: its own migrations,
  tools and jobs, wired in `internal/daemon/daemon.go`.
- An extension is never trusted to describe itself. Trust comes from the owner's config.
- A tool that reaches the outside world sets `Acts` and an `Approval` rule.
- Stored history is append-only. Migrations are append-only.
- The control protocol is the one API every surface is built on (RFC 0007). It has two
  implementations, `internal/control` and `apps/dash/Sources/AurilisKit`. Change both, and
  `kitcheck`. A surface never reaches past it: `internal/web` may import only `control`,
  `store` and `peercred`.
- No host names, people or credentials in the repository.
- `make dev` runs a throwaway daemon in `.dev/` on a stand-in model (`docs/development.md`).
- A credential's value never goes in the database, a log line, an error, or a reply on the
  control socket (RFC 0012).
- The Mac app builds with Command Line Tools only: no `@State`, no Swift Testing.
