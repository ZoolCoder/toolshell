# Changelog

All notable changes to toolshell. The format follows
[Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and versions follow
[Semantic Versioning](https://semver.org/).

## v0.5.0 — 2026-12-08

### Added

- `plan`: the change list a reconcile tool prints and applies, the saved
  plan an apply must match (with content digests, written atomically and
  0600), `RunPlan` and `RunApply`, the exit codes (`ExitCode`, with `-h` as
  0), `Confirm`, `Interruptible` for Ctrl-C, and `Clean`, `Line`,
  `WriteIndented` and `CleanOutput`, which remove the characters that steer a
  terminal.
- `mcp`: positional inputs (`Prop.Positional`, `Arg`), a per-tool command
  line builder (`Tool.Build`), tools backed by a Go function (`Tool.Func`),
  plans taken from the plan command's stdout (`Server.PlanFromStdout`) and
  applied with a flag (`Server.ApplyFlag`), `Server.Refused`, inputs kept out
  of the audit log (`Prop.Secret`) and `ShellJoin` for the terminal command a
  `Cancelled` message names.
- `xdg`: `ConfigDir`, `DataDir`, `StateDir` and `FindConfig`.
- `fsutil`: `WriteFile`, an atomic replace that keeps a symlink.
- `keychain`: `Get`, a Keychain lookup with a timeout that trims only the
  newline `security` adds.

### Changed

- `mcp`: a `plan_id` is random, works once and expires after 10 minutes
  (`Server.PlanTTL`). An apply refused before it changed anything, such as
  one that needs a person's confirmation, keeps the plan. Plan files older
  than a day are removed, and a plans directory others can open is refused.
- `mcp`: every call is logged, its input but never its output, to
  `mcp-calls.jsonl` in `StateDir` (`Server.Audit`). A refused call is logged
  too.
- `mcp`: replies, resources and errors have terminal and bidi control
  characters removed. `Call` wraps its error to do so: compare it with
  `errors.Is`, not `==`.
- `mcp`: a required array input needs at least one value, and no input may
  hold a line break or control character.
- `mcp`: a `Plan` tool takes flags only, and apply repeats the flags after
  the whole `Cmd`, not after its first word.
- `mcp.StateDir` and `activity.DataDir` ignore a relative `XDG_*` value, as
  the spec asks.

## v0.4.0 — 2026-10-16

### Added

- `mcp`: resources (`resources/list` and `resources/read`), and the `Edits`
  and `Local` tool flags, which set the destructive, idempotent and open-world
  annotations.

### Fixed

- A page change no longer logs "Uncaught (in promise)" when the browser skips
  its view transition, as after a slow form post.

## v0.3.0 — 2026-10-13

### Added

- `guard`: a loopback-only listen check, a handler that refuses a foreign
  `Host` and cross-site writes, sets the headers and caps the body, and an
  `http.Server` with timeouts and graceful shutdown.
- `mcp`: a stdio MCP server that maps tools to the CLI's own commands, serves
  skills as prompts, and applies only plans it saved itself, by id.
- `doctor`: the ok, warn and fail check report, as text or JSON.
- `activity`: the JSONL log of what a tool did, read newest first.
- `Back`: answers a form post with a redirect that carries the flash.

## v0.2.0 — 2026-10-12

### Added

- Translations. Pages call `{{.T "text"}}`, or `{{.TH ...}}` for a sentence
  that carries markup. Apps supply `Config.Messages`, and the shell ships
  Arabic for its own text.
- Right-to-left layout for any `Lang` with `Dir: "rtl"`. Icons wrapped in
  `.flip` or `.back` mirror only where they need to.
- A language menu and `GET /lang`. The choice is kept in the
  `<cookie>-lang` cookie.
- A profile menu that shows `Config.User`, the app's `Config.Menu` links,
  the theme switch and the keyboard shortcuts.
- Styled error pages: `ErrorPage`, and `Render`, which turns a template
  error into the 500 page instead of half a page.
- Free text such as provider errors keeps its own direction inside a
  right-to-left page.

### Fixed

- The skip link no longer causes a horizontal scroll in right-to-left pages.

## v0.1.0 — 2026-10-12

First release.

### Added

- The shell: a sidebar that folds to icons and slides in on phones, a
  header, a Ctrl/Cmd-K command palette and `g` then key jumps.
- Light, dark and auto themes, kept in a cookie the server reads.
- Toasts, tooltips, confirm dialogs, and a blocking veil while a long form
  runs.
- Sortable, searchable and paged tables, with CSV export guarded against
  spreadsheet formulas.
- SVG chart template functions: `spark`, `donut`, `cols`, `ring`, `meter`,
  `bars` and `ints`.
- A strict Content-Security-Policy through `SetHeaders`, with every asset
  served from `/_ts/`.
