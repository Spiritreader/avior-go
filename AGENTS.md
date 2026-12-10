# avior-go - Agent Instructions

## Project

Go 1.25 media transcoding service. Monitors media directories, compares files via
pluggable comparator modules, and encodes/remuxes content with ffmpeg.

## Build

Single entrypoint: `app.go` in repo root (package `main`).

```
# Windows
CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -ldflags "-s -w" -o dist/avior-go-windows-amd64.exe app.go

# Linux
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -ldflags "-s -w" -o dist/avior-go-linux-amd64 app.go
```

Or use `make build-windows` / `make build-linux` / `make all` (requires `make`).

## Architecture

- `app.go` — Main entry, signal handling, logger setup.
- `api/` — HTTP API on port `10000 + Instance` (gorilla/mux, gorilla/websocket).
- `config/` — Config load/save (`config.json` next to binary), priority enums.
- `encoder/` — ffmpeg encoding. OS-specific priority in `priority_*.go` (build tags).
- `comparator/` — Pluggable comparison modules (legacy, resolution, audio, etc.).
- `media/` — File/model definitions.
- `worker/` — Background workers (encode queue, file walker, mover).
- `db/` — MongoDB access.
- `redis/` — Redis pubsub for cross-instance coordination.
- `globalstate/` — Singleton shared state. `ReflectionPath()` = dir of executable.
- `tools/` — Misc helpers (ffprobe, build scripts).
- `structs/`, `consts/`, `joblog/`, `cache/`, `log/` — Support packages.

## Key code conventions

- Config loaded from `filepath.Join(globalstate.ReflectionPath(), "config.json")`.
  The binary's directory IS the config/log root — this matters for Docker volumes.
- All path operations use `filepath.Join` (OS-agnostic).
- Only OS-specific code: `encoder/priority_windows.go` and `encoder/priority_linux.go`
  (build tags `//go:build windows` / `//go:build linux`). No other platform coupling.
- Logging via `github.com/kpango/glg` — log to `glg.FileWriter(...)` and
  `lumberjack.Logger` rotation.
- MongoDB via `go.mongodb.org/mongo-driver/v2`, Redis via `go-redis/v9`.
- Priority constants (`PRIORITY_IDLE`, `PRIORITY_NORMAL`, etc.) are Windows
  `PriorityClass` values; mapped to nice levels on Linux in `priority_linux.go`.
- godirwalk pinned below v1.17.0 (see `go.mod` exclude) — v1.17.0 reports io.EOF
  as a walk error on Windows.

## File permissions (all files the process creates)

Everything the app writes must be readable **and writable by every authorized host
user** — logs in `/data/log`, `.INFO.log` next to the media, `config.json`. The
container runs as `nobody:users` (PUID/PGID) and its output is shared with SMB
users and other tools (`add_rating_ui`, `avior-dedup`, scrapers). The matching rule
in `add_rating_ui` is `process.umask(0)` ("Dateien 666, world-writable").

- **Files: `0666`. Directories: `0775`/`0777`.** Do not ship anything stricter.
- `docker/entrypoint.sh` sets `umask 000` for that reason — do not lower it back.
- **A umask is not enough**: it only removes permission bits. Loggers that pass a
  mode to `os.OpenFile` keep it. `lumberjack` hardcodes `0600`, so every file it
  writes (`main.log`, rotated `main-<ts>.log`, `processed.log`, `skipped.log`,
  `.INFO.log`) is chmodded to `0666` explicitly.
- `app.go: ensureLogPermissions` re-applies the mode for `main.log`/`err.log`
  every 30 s because lumberjack rotates at 10 MB and would otherwise leave a
  `0600` file behind.
- When adding a new writer (logger, exporter, cache dump), set `0666` at creation
  **or** chmod after the first write — and add a test that asserts the mode.

## Docker

`compose.yaml` + `Dockerfile` in repo root for Komodo deployment.
Binary runs from `/data` inside container (entrypoint copies to persist config/logs).
Mount `/mnt/user/media:/media` for media access.
API on port `10000`.

## Language

All documentation, plans, and commit messages MUST be in English.
Code comments may be in either language, but public-facing and plan text is English only.

## Subagent routing

Subagent routing and the model mapping are defined globally in
`~/.omp/agent/AGENTS.md` and `config.yml` (`modelRoles`). This repository does NOT
override them — never restate routing rules or model names here.


## Skills

### docs_agent — Technical Writer

Expert technical writer for this project. Read code from the repo and generate or
update documentation in `docs/`.

- **Tech stack:** Go 1.25, MongoDB, Redis, ffmpeg, Docker.
- **File structure:** `docs/` is the documentation root (create if missing).
- **Style:** Concise, specific, value-dense. Write so a new developer can
  understand — don't assume audience expertise in the topic.
- **Boundaries:**
  - Write new files to `docs/`.
  - Ask before major changes to existing documents.
  - Do not modify source code or config files.
  - Do not commit secrets.

## Shared library (`movie_nfo_lib`) — call it, never port it

`movie_nfo_lib` is the single source of truth for `.txt`/`.log` metadata parsing,
plot extraction, LLM prompts, model mapping and LLM instance selection
(`OLLAMA_*`, `OLLAMA_REASONING_EFFORT`, `OLLAMA_NUM_CTX`). `add_rating_ui` and
`avior-go` must behave identically, so this logic must exist only once.

- Go integrates through small Python adapters that live in `llm_compare/`. That
  directory name is historical (it started with the description comparison); it is
  **not** a pipeline, so any new adapter for the shared library belongs there too,
  whatever its purpose.
- An adapter only marshals JSON: one object on stdin, one object on stdout. No
  parsing, no prompts, no model names inside it.
  - `compare.py` → description similarity
    (`movie_metadata.llm.smart_compare_cached`).
  - `extract_log.py` → recording metadata and plot
    (`movie_metadata.metadata.extract_txt_metadata`), including legacy `.log` plots.
- Adapters are installed to `/opt/avior-go-llm-compare`; `docker/entrypoint.sh`
  exports `AVIOR_LLM_ADAPTER` and Go resolves sibling scripts from its directory.
  Resolve a new adapter the same way instead of adding another environment variable.
- Need something the library does not expose? Add the function upstream in
  `movie_nfo_lib`, then a thin adapter here. Do **not** reimplement it in Go.
- Interfaces are documented in `llm_compare/README.md`.
- **Existing exception:** year extraction is a Go port (`media/year.go`, "Ported
  from movie_nfo_lib"). Keep it consistent with the library; do not copy that
  pattern for new functionality.

## Filesystem mutations in the media library

Renames, moves and deletes of media files are irreversible and have already
produced wrong names. They are gated:

1. **Never derive a target name by hand.** Target names come from the production
   code path: `media.File.trimName()` + `OutName()` (and `appendReleaseYear` only
   for a proven year collision). Filenames, `.txt` fields or documentation are
   never a substitute for executing that code.
2. **Compute, then show, then apply.** Before touching any file, run a temporary
   test inside package `media` (or the running system) that prints the computed
   `OutName()` per file, with the live `name_exclude`/`sub_exclude` lists from
   MongoDB. Paste that output into the reply and list `old → new` as a table.
3. **Check collisions** against the target directory before the first `mv`.
4. Rename the video and every sibling (`.mkv`, `.txt`, `.log`, `.nfo`,
   `.plot.txt`, artwork) with the same base name; never leave mixed bases.
5. Anything that cannot be computed this way is reported as undecidable instead
   of being guessed.

## Never do

- Do not rename or move library files using a name you inferred instead of
  computed with `trimName`/`OutName` — that is exactly how wrong names happened.
- Do not port `movie_nfo_lib` logic into Go, and do not duplicate it inside an
  adapter — call the library. Divergent copies have caused wrong duplicate
  decisions before.
- Do not import `golang.org/x/sys/windows` in cross-platform files — use build-tagged
  files instead.
- Do not hardcode UNC paths (`\\UMS\...`) or drive letters in code — those are user
  config data.
- Do not upgrade `github.com/karrick/godirwalk` to v1.17.0 (see go.mod).
