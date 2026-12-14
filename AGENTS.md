# Architecture

- Put each executable entry point in `cmd/<command>`.
- `scripts/spectre` is the launcher. For each other binary, add a symlink named after the binary in `./scripts` pointing to `spectre`.
- Keep all initialisation and bootstrap code in the main entry point. For
  `spectre`, that is `Main` in the root package, which `cmd/spectre` only calls.
- Do not put application logic in main entry points. The `architecture` linter
  allows only `main` and `Run` methods there. Keep a bootstrap helper with
  `//nolint:architecture // <reason>`.
- Do not use global state outside main entry points.
- Read environment variables only through Kong flags, then pass configuration
  explicitly. `kong.DefaultEnvars` gives every flag a `SPECTRE_` variable, so do
  not add `env:` tags, except `env:"-"` to keep a flag out of the environment. `forbidigo` rejects the `os` and `syscall` environment functions.
- Each package that exposes command-line options owns its Kong-tagged `Config` type.
- Give every Kong flag, argument, and command a `help:"..."` tag. The `konghelp`
  linter enforces this.
- Embed package configs in CLI commands with `embed:""`; do not pre-initialise CLI defaults because Kong resets them.
  The `kongembed` linter enforces the tag.
- Pass the complete parsed config to the package constructor instead of unpacking individual fields.
- Use `kong.ApplyDefaults()` in config constructors so Kong tags remain the single source of default values.
  The `configdefaults` linter enforces this.
- Define config validation as a `Validate()` method on the package-owned `Config` type.
- Keep the built-in commands and all terminal output in `internal/cli`, with
  each command's behaviour in its `Run` method. Domain packages return data and
  never write to the terminal. The `architecture` linter allows only
  `internal/cli` and its sub-packages to import `internal/cli/terminal`.
- Put all other code in the top-level `internal` directory unless it is explicitly part of a public API.
- Storage adapters persist whole service-environment aggregates. Apply domain
  transitions in `internal/server/storage/repository.go`; the `architecture`
  linter rejects domain method calls from backend files.
- Define each type in the lowest package that owns its concept, not where it is
  first needed. Before adding a named type, check lower packages for the same
  concept held as a plain value, and give them the type too.
- Treat an import cycle as a sign that a type or function is in the wrong
  package. Move it to the package both sides can import. Do not work around the
  cycle by passing plain values, duplicating the type, or converting at call sites.
  The `typeboundary` linter reports a named type converted to or from its
  underlying type to call a function in another package.
- The `layout` linter enforces where packages live and the `./scripts`
  symlinks. List public API packages in its `allow` option in `.tsk.toml`.

# Public API

- The root package, `github.com/block/spectre`, is the only public Go API. Custom
  binaries call its `Main` with options that add extensions to the built-in
  command line. See `docs/004-compile-time-extensions.md`.
- The SPECTRE service protocol in `proto/spectre/v1` and its generated
  `spectrepb` packages are also public. Keep its definitions independent of
  internal types.
- Use protocol messages only at the SPECTRE server's API boundary: its handler
  in `internal/server`, the conversions in `internal/server/wire`, and
  `internal/server/client`. Everything else uses `internal/model` types. The
  `architecture` linter enforces this.
- Expose only extension points that have been explicitly agreed. Add each as one
  public contract and one `With...` option.
- Never expose an internal type in the public API, even through an alias. Mirror
  it in the root package instead. The `publicapi` linter enforces this.
- A public mirror of an internal type is the one exception to the rule against
  duplicating types.

# Compatibility

- While the version is 0.x.y, make breaking changes freely. Do not add backwards-compatibility shims, deprecation paths, or migration code.
- Bump the Redis namespace version in `internal/server/storage/redis.go` whenever
  a change breaks compatibility with the persisted Redis format. Use that version
  for both storage keys and change notifications so the server starts with fresh state.

# Automation

- Use `bit` and define tasks in `BUILD.bit` for all automation that would normally go in a Makefile, Justfile, or other build file.
- Run `bit -s <provider>` before adding build configuration so the most specific provider and correct fields are used.
- Run tests, linting, and formatting through `bit` targets instead of invoking the underlying commands manually.
  Run the `tsk` linters with `bit lint-tsk` and their tests with `bit test-tsk`.
- All tools used in build files or documentation must be installed in the repository's Hermit environment.
- Invoke commands from `scripts` and `bin` by name. Never prefix them with a repository-relative path because Hermit adds both directories to `PATH`.

# Documentation

- Do not modify `README.md` unless the user explicitly requests it.
- Put user documentation in `USAGE.md`: how to run, configure, deploy, and
  operate SPECTRE, including its commands, flags, scripts, schemas, and
  behaviour. Document user-visible changes there.
- Put only documentation for people changing SPECTRE itself in
  `CONTRIBUTING.md`: building, testing, linting, the sample services, and
  repository tooling. Never document SPECTRE's commands, flags, or behaviour
  there.
- Put design documents, implementation plans, and other documents that fit
  none of `README.md`, `USAGE.md`, or `CONTRIBUTING.md` in `docs/`.
- Open a new ADR only when the user explicitly asks for one. Write ADRs to follow `docs/adr-template.md`:
  - Name it `docs/NNN-<slug>.md`, using the next unused three-digit number.
  - Never change or reuse a number, even when an ADR is renamed or superseded.
  - Update its status as the decision moves from proposed to implemented.
  - To replace an ADR, write a new one and mark the old one superseded with a link to it.
  - Record decisions and their consequences, not implementation details. Do not
    name types, functions, fields, or files; describe behaviour instead.

# Commits and pull requests

- Always use Conventional Commits for commit messages and pull request titles.
- Keep commit messages and pull request titles and descriptions succinct and in plain English. Avoid jargon.
- In commit messages, explain why the change is needed, not what changed.
- In pull request descriptions, explain why the change is needed and the high-level approach taken.
- Write pull request descriptions as plain paragraphs when the explanation is straightforward. Use bullet lists for more complex explanations.
- Add Mermaid diagrams to pull request descriptions for very complex changes.
- Do not use Markdown headers in pull request descriptions. Other Markdown, such as code blocks, is fine.
- When a pull request changes a UI, attach screenshots of it with
  `gh pr create --attach <image>` or `gh pr edit <number> --attach <image>`.
  Repeat `--attach` for each image, and add alt text as `'<image>#<alt text>'`.
- To auto-merge a pull request, create it first, then run `gh pr merge <number> --auto --squash`.

# Go conventions

- Use `log/slog` for logging.
- Construct loggers only in main entry points and tests, and attach them with
  `logger.WithLogger`. Elsewhere, read the logger with `logger.FromContext` and
  derive tagged loggers with `With`. `forbidigo` enforces this.
- Keep a type and all of its methods in the same file. Do not split a type's
  methods across multiple files. The `methodfile` linter enforces this.
- Wrap errors with `github.com/alecthomas/errors`.
- Name every input parameter in function, method, and interface signatures.
- Name result parameters when intrinsic types such as `bool`, `int`, or `string`
  do not convey their meaning. Do not use naked returns.
- Keep every comment to at most two lines. A package doc comment may have up to
  ten lines, not counting blank `//` lines. The `commentlength` linter enforces
  this.
- Document every public symbol.
- Mark each sum type's interface with a `//sumtype:decl` comment so the
  `sumtype` linter checks that type switches over it are exhaustive.
- Use concrete types, type parameters, or sum types instead of `any`,
  `interface{}`, or `json.RawMessage`. Hold a value typed only at runtime, such
  as a decoded payload, in a `schema.Value`, which carries its declared
  `schema.Type`. The `noany` linter enforces this.

# Optional values

- Use `github.com/alecthomas/types/optional.Option[T]` for any value that may be
  semantically absent, instead of a nil pointer, interface, func, channel,
  slice, or map, or a separate `present` flag.
- Use a plain slice or map when absent and empty mean the same thing.
- Dot-import it as `. "github.com/alecthomas/types/optional"` and write
  `Option[T]`, `Some(value)`, and `None[T]()`. It is the only allowed dot import.
  The `optionalstyle` linter enforces the dot import.
- Keep Go's `(value, ok)` return idiom for lookups instead of returning `Option`.
- Keep nil checks on required arguments; those values are not optional.
- Read values with `Get()` or `Default()` and handle the absent case. Never call
  `MustGet()` outside tests; the linter rejects it.
- Tag optional JSON fields with `omitzero`, not `omitempty`. The
  `optionalstyle` linter enforces this.
- `Option` decodes JSON with `json.Unmarshal`, ignoring decoder settings such as
  `DisallowUnknownFields`. A type held in an `Option` must enforce strict
  decoding in its own `UnmarshalJSON`.

# Go testing

- Use `github.com/alecthomas/assert/v2` for assertions. Remember that
  `assert.Equal()` performs a deep comparison.
- Compare whole objects rather than individual fields. Exclude dynamic values
  with `assert.Equal(t, expected, actual, assert.Exclude[T]())`.
- Use table-driven tests when cases can be parameterized on data. Otherwise,
  create distinct test functions.
- Name Go test functions and subtests in UpperCamelCase. Never use underscores
  in test function names.
- Update an existing Go test when appropriate instead of creating a new one.
- Run necessary Go tests with `bit test-go run=<regexp>`, which selects tests by
  name across every Go module.

# Linter offers

These rules make the correction rule in the Linters section below concrete.

- Treat any review comment or question that leads you to change code as a
  correction. "Why is this a separate type?" counts as much as "don't do this".
- Treat each user message as its own task. Make the offer in the response that
  applies the correction, not later.
- If the three conditions plausibly hold, offer. The user decides whether the
  linter is worth it.
- End that response with one sentence that names the rule and says how a linter
  would detect it.

<!-- BEGIN tsk -->
# Linters

This repository enforces its conventions with `tsk` linters, configured in
`.tsk/config.toml`. Use the `tsk` skill for how to enable, configure, and write
them.

- Run `tsk` to lint, and fix its findings before finishing a change. Keep an
  intentional finding with a `//nolint:<linter> // <reason>` comment.
- When the user asks you to fix a kind of issue across the codebase, check
  `tsk list` for a linter that reports it. If one exists and is not enabled,
  suggest enabling it so the issue stays fixed.
- When the user asks you to apply an architectural constraint or convention,
  enforce it with a linter: enable or configure an existing one, or write one
  in `.tsk/`. Write a configurable linter for the kind of rule, and set the
  specific rule in its config.
- When the user corrects you, check whether the correction is a lasting rule a
  linter could enforce. Any review comment or question that leads you to
  change code is a correction. "Why is this a separate type?" counts as much
  as "don't do this".
- Offer a linter if these plausibly hold. They are a quick filter, not a gate,
  and the user decides whether the linter is worth it:
  - The rule applies across the codebase, not only to the current change.
  - A linter can detect violations from Go syntax and types with few false
    positives.
  - No linter in `tsk list` already enforces it.
- Make the offer in the response that applies the correction, not later in the
  session. End that response with one sentence that names the rule and says
  how a linter would detect it.
- Offer once per rule, and do not repeat it if the user declines.
<!-- END tsk -->
