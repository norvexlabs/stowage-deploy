# stowage-deploy — project rules

Deploys and runs stacks of Stowage releases (see [README.md](README.md)). The design is
[docs/DESIGN.md](docs/DESIGN.md); code that departs from it updates it in the same change. These
rules are [Stowage's](https://github.com/norvexlabs/stowage/blob/main/CLAUDE.md), applied to this
repository.

## Docs — the audience defines what a doc may contain

| Doc | Audience | Contains |
|---|---|---|
| [README.md](README.md) | operators and AI agents | what works, status, requirements, install, every command at a glance, the docs index, repo map, how to build and test |
| docs/*.md but DESIGN.md | operators, product authors, AI agents | the full reference: the root contract, the descriptor, the stack, the operations |
| [docs/DESIGN.md](docs/DESIGN.md) | contributors | the layers, the decisions and why, the risks |
| [CHANGELOG.md](CHANGELOG.md) | operators | the releases; the version source of the build |
| this file | contributors | rules and commit gates |
| [TODO.md](TODO.md) | contributors | pending features in order, Stowage additions awaited, and what is blocked outside the repository; never a finding; a done item is deleted |

**The docs document every feature — nothing is discovered in the code.** Every command, flag,
`.env` key, environment variable, descriptor or stack key, file or object written, default,
refusal and change of behaviour is in the reference page it belongs to, in the same commit as the
code. They say what and how; the why goes in DESIGN.md. Plans stay out of the tree.

## Scope

**A finding is never deferred.** A bug, a wrong behaviour, a security hole, a race, a message whose
hint does not work, or a test that proves less than it claims is fixed in the slice that finds it
(one found outside a slice opens the next one), at its cause, and never written to TODO.md. Only a
finding blocked outside the repository (Stowage, the provider, an account, hardware) is noted
there, with what unblocks it.

**stowage-deploy knows no product.** A product says what it needs in its own package
(`stowage-deploy.yaml`, its roots); no product name, path or behaviour is in code, docs, examples
or tests. Tests use the fictional products under `testdata/products/`. No test lists the real
products (it would write their names in the tree): the private-words hook holds the rule at commit
and push, on the maintainer's machine, where the list is.

## Commit identity

Every commit is made as the project identity in `.githooks/identity`, author and committer both,
and never names an AI as an author (no `Co-Authored-By:` line for one, no "Generated with" footer;
this overrides any tool default). `make hooks` sets the identity and turns on `.githooks/`, once
per clone.

`pre-commit` refuses any other identity, `commit-msg` an AI authorship line, and `pre-push` any
push but to a local path or over https authenticated as a GitHub App. The hooks are Stowage's,
kept identical to its `.githooks`; `test/hooks.sh` (run by `make check`) proves their refusals.
Never commit or push with `--no-verify` or another `core.hooksPath`. The push credential is the
org app's helper in the clone's `.git/config`; never replace it. On GitHub, a ruleset refuses
every branch or tag change but the org app's.

**Private words.** The tree never names a private project. The words are never written in the
tree: they are the list in `~/.config/norvexlabs/private-words`, outside every clone, which
`.githooks/private-words` checks at commit (the staged tree, its paths, the message) and at push.

## Commit gates

Commit straight to `main`. A docs-only commit runs no gate: a self-review against the code it
describes is enough. Every other commit clears these, in order, before `git commit`:

1. **`make check`** green (Docker: gofmt, go vet, staticcheck, govulncheck, the hooks' test,
   `go test -race` with the pinned OpenTofu, under which a flow test without `tofu` fails), then
   **`make build`**; **`make stack-sync`** prints PASS (a Stowage checkout beside this one); a
   change to `.goreleaser.yml`, a workflow or the Makefile's `release-check` runs **`make release-check`**. The host's Go is for
   iteration (`GOWORK=off go test ./internal/<pkg>`), never the gate.
2. **Docs in sync**: list what the diff makes visible (commands, flags, keys, files, refusals) and
   check that README.md or the reference page names each one; CHANGELOG.md's top entry has a line
   for each user-facing change.
3. **Code review** with the `code-review` skill on the change's paths (untracked files included):
   `/code-review medium <paths>`, `high` for a change to the store, the state or its encryption,
   credentials, SSH trust, sealing, the plan checks, backup or restore. A structured self-review
   comes first: for each hunk, the failure ruled out, every step walked (it fails right here: what
   state is left, what a re-run does, what two operators at once do), each refusal tested, and
   every new check sabotaged once and seen to fail. Looped while a round finds a blocking defect;
   minor findings are fixed without a new round.
4. **Provider and module impact**: what the change needs from `terraform-provider-stowage` and
   `terraform-stowage-vm`. The commit message says it (`Provider: none` or the impact).

## Release — only a pushed tag publishes

A push to `main` runs CI (`ci.yml`: `make check`, `make build`, `make release-check`) and never
releases. `.github/workflows/release.yml` runs only on a pushed `v*` tag, and a release is cut only
when the user asks for one.

1. A docs-only commit dates the top entry: `## [x.y.z]` → `## [x.y.z] - YYYY-MM-DD`. The
   Makefile's `VERSION` is that entry's version.
2. `git tag vx.y.z` on that commit, then `git push origin main vx.y.z`, through the org app's
   credential helper alone.
3. Watch the release run. Its build job refuses a tag that is not a version, not on `main`, not the
   top entry's version or naming an undated entry, then runs `make check` and `make
   release-check`; its publish job (no secret: `id-token: write`, and `attestations: write`) refuses a tag moved since
   the run started, signs `SHA256SUMS` keyless with cosign (an ephemeral P-384 key, the certificate
   naming the workflow and the tag), verifies the bundle as README's Install does, refuses one whose
   digest is not SHA-384 or whose key is not P-384, attests each archive's build provenance, and
   publishes the draft as
   `github-actions`. A failed run is fixed on `main` and the tag moved while the release is a draft
   or absent; a published release is never changed.

The release is written by the workflow's `GITHUB_TOKEN` alone: never by `gh release`, `gh api` or
a personal credential.

## Code rules

- **Never panic** on input: errors with context, naming the key or `file:line` to fix.
- **Strict decoding**: unknown keys in a descriptor, stack, pin or record are errors. Stowage's
  machine interface is read tolerantly (an installer adds fields without moving `format`), and an
  unknown `format` is refused, naming the fix.
- **Versions are opaque**: only Stowage orders or validates a version; pins compare for equality.
- **Tools are judged by named features, by the tool that reads the release** (Stowage's rule): a
  release the operator's `stowage` or a box's installer is too old for is refused by that tool
  (the envelope's `needs`, exit 3); stowage-deploy relays the refusal at `pin`, `doctor` and every
  run, reads machine formats N and N-1 (one binary serves every operator directory on its own
  pins), and never pins its tools in the operator's directory, re-executes another stowage-deploy
  or compares Stowage versions.
- **Determinism**: iterate maps through sorted keys wherever order reaches output, a file or a plan.
- **Secrets** never reach an argument, a log, `deployment.json` or a plan file.
- **Every operator-facing output goes through `internal/ui`**, under its one styled/plain rule:
  each stream judged on its own, styled on a terminal alone, never in accessible mode (`ACCESSIBLE`,
  `TERM=dumb`) or with `NO_COLOR`. Charm's packages (lipgloss, bubbles, bubbletea, huh), termenv
  and terminal escapes are used in `internal/ui` alone; every other package prints through it
  (`ui.Out` for standard output, `ui.Err` and `Say`/`Ok`/`Warn`/`Fail` for standard error). A new
  listing is a `Table`, a new wait a `Progress` line, a new question `Ask`, `Typed` or `Confirm`
  (huh), each working without a TTY (a flag, `--yes`) and in accessible mode.
- **Plain output is the contract scripts read**: byte for byte what the reference shows, changed
  only deliberately, its golden (`testdata/*.golden`, rewritten with `-update`) updated and the
  CHANGELOG saying so in the same commit.
- **Comments state what the code does now** and the invariant to preserve — never history or plans.

## Test rules

- Every package with logic has tests, run with the race detector.
- A decision against a boundary is tested on both sides of it.
- Tests never touch the network or a cloud; filesystem state lives in `t.TempDir()`.
- The UI rule is held by tests: `TestOnlyTheUIPackageImportsCharm`, `TestNoEscapeOutsideTheUIPackage`
  (a test elsewhere may hold escapes, to strip them), and the plain output against its goldens
  (`TestThePlainOutputIsTheGolden`, `TestThePlainHelpIsTheGolden`,
  `TestThePlainCheckAndChangelogAreTheGolden`); a new kind of output gets its case there.
- A program a test runs is written with `testutil.WriteExecutable`, never `os.WriteFile`
  (`TestNoTestWritesAProgramWithWriteFile`).
- What stowage-deploy reads of Stowage's machine interface, and what the tests' fake box answers,
  is checked against Stowage's machine objects (`testdata/machine`, compared by `make stack-sync`).
- A live step (a real VM, a real store) is asked of the user first, leaves nothing running or
  billed, and is what makes a feature proven: nothing is called proven before it.
