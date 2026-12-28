# Changelog

All notable changes to the VS Code extension are documented in this file.

The changelog covers:

- extension client changes
- managed-install behavior changes
- user-visible `thriftls` changes that ship through the extension
- marketplace and distribution changes relevant to extension users

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/).

## [Unreleased]


## [v1.0.1] - 2026-12-28

- No extension-specific user-visible changes in this release.


## [v1.0.0] - 2026-12-21

### Changed

- The extension now requires VS Code 1.101 or later, the first release that runs extensions on Node.js 22, which tar 8 needs. VS Code 1.91 to 1.100 keeps the last extension release that supports it, and that release still installs and updates `thriftls`.

### Fixed

- Workspace symbol search no longer slows down quadratically with the number of symbols in a file (4,000 structs took about 1.5 s, now about 0.02 s), and a `.thrift` file deleted outside the editor no longer makes workspace symbols, go to definition, and find references fail with "no such file or directory"; results in that file are left out instead.
- Rename no longer reports success while leaving the workspace broken: it is refused, with the reason and location, when the new name is already declared in the file or when a use of the old name sits in code with syntax errors or behind an include alias shared by two files; and renaming a const or enum now also updates its uses in constant values and field defaults such as `shared.Color.RED`, which find references now lists too.

### Security

- Managed install now extracts `thriftls` `.tar.gz` archives with tar 8, which refuses symbolic links in an archive that resolve outside the install directory; tar 7 let several such links through (for example GHSA-3wwj-8j6r-q339 and GHSA-hqgx-p3r3-2cfg).
- `thriftls` is now built with Go 1.27.5 instead of Go 1.27.4, which has GO-2026-7049, GO-2026-7051 and GO-2026-7052 in `net/http` and GO-2026-7038 in `encoding/json`.
- Updated the bundled `semver` and `minimatch` dependencies to address GHSA-rfgr-cjwv-66j6 and GHSA-3924-r96c-gp9w.


## [v0.4.0] - 2026-11-29

### Added

- `thrift.workspace.maxFiles` and `thrift.workspace.maxFileSizeMiB` raise or lower the workspace indexing limits (10,000 files and 2 MiB per file by default) for workspaces that need more.

### Fixed

- Managed install now checks for a new `thriftls` at most once a day instead of on every start, and shows a notification when a downloaded `thriftls` archive fails its checksum and the installed version is kept; other failed updates are still only logged.
- `thrift.server.path` now overrides managed install: when it points to an existing file, the extension runs that binary and no longer checks for or downloads a managed `thriftls`. If you have this setting filled in and have been running the managed binary, the extension now starts the binary at your path instead; clear the setting to keep using managed install. A path with no file behind it shows a warning naming the path and uses managed install.
- Managed install no longer downloads `thriftls` again on every start, restart, or `thrift.*` setting change when the manifest still points at the installed version; it only checks the manifest.
- When the manifest or a new `thriftls` archive cannot be downloaded or verified, the extension now starts the previously installed managed `thriftls` and logs a warning, instead of starting no language server.
- Two VS Code windows that update the managed `thriftls` at the same moment no longer break each other's install, which could leave one window on the old version, delete the binary the other had just installed, or leave `staging-*` directories behind; the windows now take turns replacing it, and a window that closes in the middle of an update no longer leaves the next start without a binary.
- Managed install no longer keeps an unused copy of every installed version under `managed-thriftls/versions/`, and removes that directory after the next update.
- Dotted annotation names such as `cpp.type`, annotations on base and container types such as `typedef string (unicode.encoding = "UTF-16") s`, and `&` field references no longer report syntax errors; the non-Apache `reference` keyword is no longer accepted.
- Renaming a symbol that is used in files that are not open no longer fails with "Unknown workspace edit change received".
- Files that start with a UTF-8 byte order mark no longer report an unsupported character at 1:1, and formatting keeps the single BOM instead of adding another BOM and a space each time.
- `thriftls` now indexes each workspace folder itself instead of its parent directory, so workspace symbols and rename edits no longer reach sibling projects, and removing one of two sibling folders no longer closes the workspace.
- Formatting (including format on save and Format Selection) no longer rewrites a file that has syntax errors, which could insert commas, join separate tokens, or turn code into a comment; it now leaves the file unchanged until the syntax errors are fixed, and logs that formatting was skipped to the "Weaver for Apache Thrift" output channel without showing an error notification.
- One bad entry in the workspace, such as a `.thrift` file over 2 MiB or a dangling symlink, no longer stops workspace discovery and leaves find references and rename failing with "workspace discovery incomplete"; `thriftls` skips the entry and logs why, find references answers over the indexed files, and rename is refused with an error naming the entry when a skipped file could hold references.
- Formatting keeps a comment at the end of an `include`, `const`, `typedef` or other top-level declaration on that line, instead of moving it above the next declaration, where it read as that declaration's documentation.
- Duplicate field ID diagnostics now read a field ID with a leading zero as decimal, as the Apache Thrift compiler does, so `8` and `010` are no longer reported as duplicates and `10` and `010` are.
- Deeply nested constant values, such as a list nested 200 or more levels deep, no longer break parsing with an "out of bounds memory access" error, and five such files no longer make parsing unavailable for every open document; files with thousands of comment lines open without a multi-second delay (20,000 lines took about 15 seconds).

### Security

- Updated the VS Code packaging and publishing toolchain to address CVE-2026-109461 in MSAL Node.
- `thriftls` is now built with Go 1.27.4 instead of Go 1.26.10, which has GO-2026-6859 in `net/http`.


## [v0.3.5] - 2026-10-05

- No extension-specific user-visible changes in this release.


## [v0.3.4] - 2026-08-25

- No extension-specific user-visible changes in this release.


## [v0.3.3] - 2026-07-05

### Fixed

- Updated language-client wiring for `vscode-languageclient` 10 compatibility.


## [v0.3.2] - 2026-05-10

- No extension-specific user-visible changes in this release.


## [v0.3.1] - 2026-05-10

### Fixed

- Updated the extension TypeScript build configuration for TypeScript 6 compatibility.


## [v0.3.0] - 2026-03-14

### Fixed

- Avoided a `thriftls` shutdown race that could interrupt workspace diagnostics during extension use.


## [v0.2.1] - 2026-03-14

- No extension-specific user-visible changes in this release.


## [v0.2.0] - 2026-03-13

- No extension-specific user-visible changes in this release.


## [v0.1.1] - 2026-03-12

### Fixed

- Corrected `Thift` to `Thrift` in extension-facing branding and copy.


## [v0.1.0] - 2026-03-11

### Added

- Shipped workspace-index-backed language-server improvements through the extension, including cross-file workspace behavior in `thriftls`.
- Added the `thrift.workspace.indexWorkers` setting for tuning workspace indexing parallelism.

### Changed

- Rebranded the extension to **Weaver for Apache Thrift**, including updated command text and extension copy.
- Refreshed the extension icon and branding assets.

### Fixed

- Surfaced duplicate field ID diagnostics through the shipped language server.


## [v0.0.5] - 2026-02-28

### Changed

- Managed-install downloads now use pure-Go `thriftls` release artifacts, simplifying runtime portability.
- No extension-specific user-visible changes in this release.


## [v0.0.4] - 2026-02-27

### Changed

- Published the extension to Open VSX in addition to the existing distribution channels.


## [v0.0.3] - 2026-02-27

### Changed

- Published the extension to the Visual Studio Marketplace.
- Updated installation and documentation for marketplace-based installs.


## [v0.0.2] - 2026-02-27

### Added

- Added managed `thriftls` install with automatic download and checksum verification.
- Added fallback to `thrift.server.path` when managed install is unavailable.
- Added managed-install settings for enable/disable, manifest URL, and local insecure-HTTP testing.


## [v0.0.1] - 2026-02-25

### Added

- Initial VS Code extension release for Thrift.
- Added syntax highlighting, language configuration, the restart command, and `thriftls` client wiring.
- Set two-space editor defaults for `.thrift` files.

### Changed

- Shipped extension packages as `.vsix` assets on GitHub releases.

[Unreleased]: https://github.com/kpumuk/thrift-weaver/compare/v1.0.1...HEAD
[v1.0.1]: https://github.com/kpumuk/thrift-weaver/compare/v1.0.0...v1.0.1
[v1.0.0]: https://github.com/kpumuk/thrift-weaver/compare/v0.4.0...v1.0.0
[v0.4.0]: https://github.com/kpumuk/thrift-weaver/compare/v0.3.5...v0.4.0
[v0.3.5]: https://github.com/kpumuk/thrift-weaver/compare/v0.3.4...v0.3.5
[v0.3.4]: https://github.com/kpumuk/thrift-weaver/compare/v0.3.3...v0.3.4
[v0.3.3]: https://github.com/kpumuk/thrift-weaver/compare/v0.3.2...v0.3.3
[v0.3.2]: https://github.com/kpumuk/thrift-weaver/compare/v0.3.1...v0.3.2
[v0.3.1]: https://github.com/kpumuk/thrift-weaver/compare/v0.3.0...v0.3.1
[v0.3.0]: https://github.com/kpumuk/thrift-weaver/compare/v0.2.1...v0.3.0
[v0.2.1]: https://github.com/kpumuk/thrift-weaver/compare/v0.2.0...v0.2.1
[v0.2.0]: https://github.com/kpumuk/thrift-weaver/compare/v0.1.1...v0.2.0
[v0.1.1]: https://github.com/kpumuk/thrift-weaver/compare/v0.1.0...v0.1.1
[v0.1.0]: https://github.com/kpumuk/thrift-weaver/compare/v0.0.5...v0.1.0
[v0.0.5]: https://github.com/kpumuk/thrift-weaver/compare/v0.0.4...v0.0.5
[v0.0.4]: https://github.com/kpumuk/thrift-weaver/compare/v0.0.3...v0.0.4
[v0.0.3]: https://github.com/kpumuk/thrift-weaver/compare/v0.0.2...v0.0.3
[v0.0.2]: https://github.com/kpumuk/thrift-weaver/compare/v0.0.1...v0.0.2
[v0.0.1]: https://github.com/kpumuk/thrift-weaver/releases/tag/v0.0.1