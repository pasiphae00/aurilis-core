# Principles

In order. When two conflict, the earlier one wins.

1. **Security.** The assistant reads strangers' text and can act for its owner. Rules that
   keep that safe are enforced in code, never by asking the model nicely. When unsure, the
   daemon does less and says so.
2. **Correctness.** It works, and a test shows it. A failure is visible to the owner, not
   swallowed.
3. **Maintainability.** One package per responsibility, dependencies pointing one way,
   small files a person can read in a sitting. Decisions that outlive a commit are RFCs.
4. **Performance.** Last, and only where measured.

## Conventions

- **Few dependencies, chosen with care.** The standard library first. A new dependency
  needs a reason in the commit that adds it. Today: SQLite (pure Go), TOML, JSON Schema
  reflection, `x/sys`, and the model provider's SDK behind one package.
- **Go for the engine and every CLI. Swift for native apps.**
- **CLIs** are `Run(args, env, stdin, stdout, stderr) int`, parse their own arguments, offer
  `--json`, and say what to do when something fails.
- **Comments say why**, in short plain sentences. Every package has a package comment.
- **Nothing about a deployment in the repository:** no host names, no people, no keys.
- **Text shown to the owner is plain words.** Status is said, not only coloured.
- **No secrets in the database or the logs.**
- `make check` passes before a commit.
