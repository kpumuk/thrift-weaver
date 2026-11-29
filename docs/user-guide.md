# User Guide

**Weaver for Apache Thrift** is an independent project for Apache Thrift tooling. Apache Thrift is a trademark of The Apache Software Foundation.

Repository, module, and extension package identifiers currently use `thrift-weaver` / `thrift-weaver-vscode`.

This document covers how to use:

- `thriftfmt` (formatter CLI)
- `thriftlint` (linter CLI)
- `thriftls` (LSP server)
- the VS Code extension (current package ID `thrift-weaver-vscode`)

Current status:
- `thriftfmt`, `thriftlint`, and `thriftls` are usable now
- VS Code extension supports both managed `thriftls` install and a user-provided `thriftls` path that overrides it

## Install / Build

### Option 1: Install with `go install` (quick path)

```bash
go install github.com/kpumuk/thrift-weaver/cmd/thriftfmt@latest
go install github.com/kpumuk/thrift-weaver/cmd/thriftlint@latest
go install github.com/kpumuk/thrift-weaver/cmd/thriftls@latest
```

Notes:
- use a pinned version (`@vX.Y.Z`) instead of `@latest` for reproducible installs
- binaries are pure Go (`CGO_ENABLED=0`) and do not require a local C toolchain

### Option 2: Build from source (recommended for contributors)

```bash
git clone https://github.com/kpumuk/thrift-weaver.git
cd thrift-weaver
mise install
mise run grammars

go build -o thriftfmt ./cmd/thriftfmt
go build -o thriftlint ./cmd/thriftlint
go build -o thriftls ./cmd/thriftls
```

### Option 3: Download release artifacts

From GitHub Releases, download:

- `thriftfmt_<version>_<os>_<arch>.tar.gz|zip`
- `thriftlint_<version>_<os>_<arch>.tar.gz|zip`
- `thriftls_<version>_<os>_<arch>.tar.gz|zip`

Verify integrity:

```bash
sha256sum -c checksums.txt
```

For provenance verification, see `docs/release.md` (artifact attestations).

Runtime packaging notes:

- release binaries are pure Go (`CGO_ENABLED=0`)
- the parser wasm artifact is embedded into the binaries; no external grammar file is needed at runtime
- there is no supported parser backend toggle

## `thriftfmt` (CLI Formatter)

### Basic usage

```bash
thriftfmt path/to/file.thrift
thriftfmt --write path/to/file.thrift
thriftfmt --check path/to/file.thrift
thriftfmt --stdin --assume-filename foo.thrift < input.thrift
```

### Important flags

- `--write` / `-w`: write formatted output in-place
- `--check`: exit non-zero if the file would change
- `--stdin`: read input from stdin
- `--stdout`: force writing formatted output to stdout
- `--assume-filename`: parser context/diagnostic filename when using stdin
- `--line-width`: maximum line width (formatter target width)
- `--range start:end`: format a byte range (`start:end`, half-open)
- `--debug-tokens`: dump lexer tokens
- `--debug-cst`: dump CST nodes

### Exit codes

- `0`: success (including no-op formatting)
- `1`: `--check` found formatting changes
- `2`: unsafe to format (fail-closed; diagnostics printed)
- `3`: internal/usage error (invalid flags, read/write failure, etc.)

### Fail-closed behavior (important)

`thriftfmt` refuses to format any file that has a syntax error, such as a missing `}`, a stray token, or an unterminated string or comment. It also refuses invalid UTF-8 and parser/lexer alignment problems. Fix the reported errors and format again; `--range` refuses too, even when the selected range itself is valid. With `--write` the file is left untouched, and `--check` exits `2` instead of `0` or `1`.

When that happens it prints:

- human-readable diagnostics with file/line/column
- source snippet + caret underline
- an `unsafe to format` error summary

## `thriftlint` (CLI Linter)

### Basic usage

```bash
thriftlint path/to/file.thrift
thriftlint --stdin --assume-filename foo.thrift < input.thrift
thriftlint --format json path/to/file.thrift
thriftlint --cross-file workspace --workspace-root . --include-dir idl path/to/file.thrift
```

### Important flags

- `--stdin`: read input from stdin
- `--assume-filename`: parser context/diagnostic filename when using stdin
- `--format`: output format, `text` or `json`
- `--cross-file`: cross-file analysis mode, `off`, `transitive`, or `workspace`
- `--workspace-root`: workspace root for cross-file analysis, repeatable
- `--include-dir`: include directory for cross-file analysis, repeatable
- `--workspace-max-files`, `--workspace-max-file-bytes`: raise or lower the `--cross-file workspace` discovery limits (default 10,000 files and 2 MiB per file; `0` keeps the default)

### Cross-file analysis modes

- path input defaults to `--cross-file transitive`, which treats the input file's directory as the implicit workspace root when `--workspace-root` is omitted
- `--stdin` defaults to `--cross-file off`
- `--cross-file workspace` keeps workspace analysis explicit for stdin and requires both `--assume-filename` and at least one `--workspace-root`
- `--include-dir` adds extra include search roots on top of the workspace roots
- `--cross-file off` preserves the original single-document behavior when you want a fast local-only run

### Exit codes

- `0`: no parser or lint diagnostics
- `1`: diagnostics were found
- `3`: internal/usage error

### Current default lint rules

- explicit field IDs are required
- explicit field IDs must be unique within the same containing field list
- field names must be unique within the same containing field list
- unqualified local type references must resolve, including typedef base types and container inner types
- `oneway` functions must return `void` and must not declare `throws`
- unqualified local `throws` types must resolve to exceptions
- unqualified local `service extends` targets must resolve to services
- deprecated field modifiers: `xsd_optional`, `xsd_nillable`, `xsd_attrs`
- deprecated struct/exception `xsd_all`
- `required` fields are rejected inside `union`
- negative explicit enum values are rejected

When cross-file analysis is enabled, `thriftlint` also checks:

- include targets resolve within the configured workspace/include search paths
- qualified references such as `shared.User` resolve in the workspace
- cross-file `service extends` targets resolve to services
- cross-file `throws` targets resolve to exceptions

## `thriftls` (LSP Server)

`thriftls` is a stdio LSP server intended to be launched by editors/clients.

- transport: stdio (JSON-RPC / LSP)
- primary use: VS Code extension (and other LSP-capable editors)

### Features currently implemented

- diagnostics (`didOpen` / `didChange` / `didSave` / `didClose`)
- cross-file workspace diagnostics over workspace folders and open-document shadows
- go to definition (`textDocument/definition`)
- find references (`textDocument/references`)
- rename for indexed top-level declarations (`textDocument/prepareRename`, `textDocument/rename`)
- workspace symbol search (`workspace/symbol`)
- document formatting
- range formatting
- document symbols
- folding ranges
- selection ranges
- semantic tokens (`textDocument/semanticTokens/full`)
- cancellation handling (`$/cancelRequest`, best-effort in current sequential server loop)

### Diagnostics and lint lifecycle

- `didOpen`: full parse + full-file lint
- `didChange`: syntax diagnostics are published immediately; lint is debounced and runs on the full file
- `didSave`: full-file lint runs immediately
- `didClose`: diagnostics are cleared
- workspace folders bound a shared lazy workspace index for cross-file diagnostics and navigation; `initialize` and the first `didOpen` do not wait for a whole-root crawl
- if the client provides no workspace folders, `thriftls` uses the directory of the first opened document as an implicit workspace root
- `didOpen`, `didChange`, `didSave`, and `didClose` refresh the active document plus its transitive include closure first, then schedule background workspace discovery
- open unsaved documents shadow on-disk files for diagnostics, definition, references, and rename
- opportunistic background discovery respects recursive `.gitignore` files and still hard-skips `.git`, `.hg`, `.svn`, `.idea`, and `.vscode`
- `.gitignore` never hides an open document or an explicitly resolved include target
- `workspace/didChangeWatchedFiles` and `workspace/didChangeWorkspaceFolders` refresh loaded documents immediately, schedule further background discovery, and republish affected workspace diagnostics

Navigation and refactor behavior under lazy discovery:

- go to definition works as soon as the queried binding is exact inside the currently loaded graph
- find references fails closed with `workspace discovery incomplete` until background discovery finishes; after that it answers over every indexed file
- rename is also fail-closed on incomplete coverage; `prepareRename` may succeed before rename is allowed
- discovery skips entries it cannot index (a file over 2 MiB, an unreadable file or directory, files past the 10,000-file cap, dangling or escaping symlinks, unreadable or invalid `.gitignore` rules) and logs each one; while a skipped file could hold references, find references may miss uses in it, and rename stays fail-closed with an error that names it
- if the skipped file is one you need, raise the limits with `thrift.workspace.maxFiles` and `thrift.workspace.maxFileSizeMiB` (or `--workspace-max-files` and `--workspace-max-file-bytes`)
- workspace symbol search is best-effort over the currently loaded graph and widens as background discovery progresses

Current debounce:

- lint-on-change debounce is `150ms`

Current incremental parse eligibility:

- at most `1024` ranged edits in one `didChange`
- at most `256 KiB` of combined replaced/inserted bytes across that change batch
- otherwise `thriftls` falls back to a full reparse for that version

Correctness guardrails:

- incremental reparses periodically verify against a full parse
- if incremental verification fails, `thriftls` falls back to a full parse and keeps diagnostics correct
- stale async lint output is suppressed by `(uri, version, generation)` gating

Current fail behavior:

- editor lifecycle is fail-open: if the parser backend is unavailable for the current version, `thriftls` still advances the document snapshot and publishes parser/internal diagnostics for that version
- formatting is fail-closed: document and range formatting return `RequestFailed` with no edits while the file has any syntax error, instead of guessed edits

Changed-range lint:

- changed-range lint is experimental only and is not enabled in the shipped/full-file diagnostic path

### Still not implemented yet (examples)

- code actions
- member-level rename for fields, methods, enum members, or annotations

### Current runtime/configuration notes

- `thriftls` uses a single embedded wasm parser backend
- there is no supported backend toggle
- no user-configurable lint rule toggles or parser timeout knobs are exposed yet
- workspace indexing uses a bounded parse-worker pool; `--workspace-index-workers` or `thrift.workspace.indexWorkers` controls it, and `0` uses the server default
- `thriftls` does not perform periodic whole-workspace rescans by default; watched-file updates refresh loaded documents only
- rename is intentionally fail-closed, currently targets top-level declarations only, and refuses to run until workspace discovery is complete enough to be exact
- parser cancellation/time limits currently follow the request context; there is no separate configurable hard timeout inside the server

For backend troubleshooting and breaker behavior, see [WASM Runtime and Troubleshooting](/Users/dmytro/work/github/thrift-weaver/docs/wasm-runtime.md).

## VS Code Extension

### Install the extension

Marketplace installs:

- Visual Studio Marketplace: https://marketplace.visualstudio.com/items?itemName=kpumuk.thrift-weaver-vscode
- Open VSX Registry: https://open-vsx.org/extension/kpumuk/thrift-weaver-vscode

Prepare the extension build:

```bash
cd editors/vscode
npm install --no-package-lock
npm run compile
```

Development host:

```bash
# Press F5 in VS Code to launch Extension Development Host
```

Package a `.vsix` manually (for regular VS Code):

```bash
cd editors/vscode
npm run package -- --no-yarn --allow-missing-repository
code --install-extension thrift-weaver-vscode-<version>.vsix --force
```

### Configure `thriftls`

Current behavior:
- when `thrift.server.path` points to an existing file, the extension runs that binary and makes no managed-install requests (no manifest check, no download)
- when `thrift.server.path` is empty, managed install (enabled by default) downloads/installs `thriftls` using the configured manifest; once installed, it checks the manifest for a new `thriftls` at most once a day (all VS Code windows share the check), or at once after `thrift.managedInstall.manifestUrl` changes
- when `thrift.server.path` is set but no file exists there, the extension shows a warning naming the path and uses managed install if it is enabled
- if neither an existing `thrift.server.path` nor managed install yields a server, the extension shows an actionable warning/error
- the `Weaver for Apache Thrift` output channel logs which binary started and why (`source=external` or `source=managed`)

Useful settings:

- `thrift.server.path`: path to `thriftls`; when set to an existing file it overrides managed install
- `thrift.server.args`: extra args for `thriftls`
- `thrift.workspace.indexWorkers`: maximum parallel workers used for workspace indexing (`0` = server default)
- `thrift.workspace.maxFiles`: maximum number of `.thrift` files indexed in the workspace (`0` = server default of 10,000)
- `thrift.workspace.maxFileSizeMiB`: maximum size of a `.thrift` file indexed during workspace discovery, in MiB (`0` = server default of 2 MiB)
- `thrift.format.lineWidth`: preferred formatter width (forwarded by extension; server support may evolve)
- `thrift.trace.server`: LSP trace (`off`, `messages`, `verbose`)
- `thrift.managedInstall.enabled`: enable/disable managed `thriftls` install
- `thrift.managedInstall.manifestUrl`: manifest URL used by managed install
- `thrift.managedInstall.allowInsecureHttp`: allow non-HTTPS URLs for local/testing use only

Extension defaults for Apache Thrift files:

- `editor.tabSize = 2`
- `editor.insertSpaces = true`
- `editor.detectIndentation = false`

### VS Code features currently expected to work

- syntax highlighting (TextMate)
- diagnostics
- go to definition
- find references
- rename symbol for indexed top-level declarations
- workspace symbol search
- format document / format selection
- document symbols (Outline)
- folding ranges
- selection ranges
- semantic tokens
- `Weaver for Apache Thrift: Restart Language Server` command

### Troubleshooting

If the extension command is missing or features are not working:

1. Check the current extension output channels:
   - `Weaver for Apache Thrift`
   - `Weaver for Apache Thrift LSP Trace`
2. Confirm `thrift.server.path` points to an existing `thriftls` binary
3. Run `Developer: Reload Window`
4. Ensure the file language mode is `Thrift`

## Managed Install vs External Path

### External path

Set `thrift.server.path` and manage the binary yourself. An existing path overrides managed install, so the extension never downloads or updates `thriftls` while it is set.

Best for:

- immediate use today
- offline environments
- enterprise/internal mirrors
- controlled rollout/pinning outside the extension

### Managed install

Managed behavior:

- extension downloads a matching `thriftls` binary on demand
- selects artifact via `thriftls-manifest.json`
- verifies SHA-256 checksum before install
- checks for a new release at most once every 24 hours while a binary is installed
- preserves last-known-good binary on failed update; a download that fails its checksum shows a notification, and other failed updates are logged in the output channel
- runs only when `thrift.server.path` is empty or names a file that does not exist

Release pipeline support already exists:

- per-platform `thriftfmt`, `thriftlint`, and `thriftls` artifacts
- `checksums.txt`
- `thriftls-manifest.json`
- artifact attestations (GitHub)

Implementation status in extension:

- shipped in the current build
- external path remains fully supported for pinned/offline/internal workflows

## Linux Compatibility (Managed Binary Policy)

See `docs/linux-managed-binary-compatibility.md` for the explicit compatibility policy (glibc baseline, fallback guidance, and release-note requirements).
