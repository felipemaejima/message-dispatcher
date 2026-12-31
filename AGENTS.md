## Implementation

Standing rules for every code change:

- **Ponytail** mode is always on (`ponytail` skill).
- **Hexagonal**: `internal/domain` and `internal/application` never import `internal/providers`. A new broker or notifier is a new folder under `internal/providers/brokers/` or `internal/providers/notifiers/`, implementing its port in `internal/ports/`, plus its wiring in `cmd/main.go`; the core does not change. The `Consumer`, `Publisher` and `Notifier` ports are the deliberate seams of the project (the `Publisher`'s second implementation is the `portstest` fake, later Redis Streams), and so are the persistence ports through which the core reaches Postgres: the core cannot import `internal/providers`, and the unit tests' in-memory fakes stand in for their second implementation. Any other interface arrives with its second implementation, which keeps this in line with Ponytail.
- **Self-sufficient**: infrastructure configuration (database, broker) comes from environment variables (`.env.example` lists them), and no provider SDK leaks past its own folder.
- **UI-ready**: a future UI will manage everything a Project configures, Provider credentials included, as one more API client. So that configuration lives in the database behind the API, never in env vars alone (`docs/adr/0002-api-managed-configuration.md`).
- **Naming**: domain terms (`GLOSSARY.md`) and every identifier (code, tables, columns, routes, payload JSON, env vars) are English; prose (specs, issues, commits, and every reply to the user) is Portuguese.
- **Toolchain**: Go runs in a container, so the host may have no `go`. Use the `Makefile`: `make ci` (the CI `check` job: gofmt, tidy, sqlc, vet, test, govulncheck), and `make test` (unit, no network), `make vet`, `make tidy`, `make build` while iterating. `make test-integration` needs `make up`; its Resend test sends a real email whenever `.env` sets `RESEND_API_KEY`: run it with that key only when the user asks. `make bench` takes tens of minutes and occupies the machine: never run it unless the user asks.
- **Scope**: build exactly what the ticket or spec asks. Report anything extra you spot to the user as a suggestion. A defect in code your change writes is part of the change: fix it.
- **Docs current**: behaviour is answerable from the docs alone. An agent or operator learns what the application does (subcommands, config, routes, errors, queue payload, Compose, CI) without reading code. The change that alters behaviour updates, in the same change, every doc it affects, each owning its part:
  - `README.md`: running and operating;
  - `docs/specs/`: what each feature does. A spec's `Status:` line says whether that is today's behaviour (`implementada`) or the target (`planejada`), and the change that implements it flips the line. Older specs count too;
  - `docs/api/`: the HTTP contract;
  - `GLOSSARY.md`: terms;
  - `docs/adr/`: decisions and their reasons;
  - `.env.example`: variables;
  - `payload.json`: the queue example.

  A decision taken mid-work (a premise, a contract rule) lands in its spec or an ADR before the change is done.

Steps, in order:

1. **Spec**: write or update the change's spec in `docs/specs/` before any code.
2. **TDD**: run the `tdd` skill; the implementation is written inside its red-green slices. Each test is a caller's intent: it names who acts (the system publishing to the queue, the recipient of a notification, using `GLOSSARY.md`'s terms once it exists), what they are trying to do, and asserts what they would observe.
3. **Tests**: run `make ci` on the whole module; green. It is what CI's `check` job runs: `gofmt`, `go mod tidy -diff`, `sqlc diff`, `make vet`, `make test` and `govulncheck`. Editing a Go file through a shell heredoc leaves it unformatted, and only `make ci` catches that.
4. **Code review**: run the `code-review` skill and Open Code Review's delegated review (`/open-code-review:delegate-review`, with `--from <base>` for a branch) on the change, fix every finding of both, and rerun step 3. The `ocr` CLI it calls lives on the host: `npm i -g @alibaba-group/open-code-review`.
5. **Security review**: run the `security-review` skill on the change, fix every finding, and rerun step 3.

A spec built as several tickets runs steps 4 and 5 once, on the integration branch, after the last ticket merges: each ticket stops at step 3.

Done when the code matches its spec, `make ci` is green, no code review or security finding is open, and every affected doc is updated.

## Agent skills

### Issue tracker

GitHub Issues and pull requests on `felipemaejima/message-dispatcher`, via the `gh` CLI. See `docs/agents/issue-tracker.md` before writing one.

### Triage labels

The five canonical roles, default label names. See `docs/agents/triage-labels.md`.

### Domain docs

Single-context: `GLOSSARY.md` + `docs/adr/` at the repo root. See `docs/agents/domain.md`.
