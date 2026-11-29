# LightsOn CLI

[简体中文](README.zh-CN.md)

Watch selected folders on your Mac, see what changed, and inspect saved text differences alongside system performance. A real shell stays inside the same terminal interface, so you can find a project with `ls` and `cd`, then add it to monitoring.

Initial public version: **0.1.0**. Requires **macOS 15 or later**. Builds for Apple silicon and Intel; cross-building an Intel binary is not a substitute for testing it on Intel hardware. The current interface and messages are primarily in Chinese.

## What it does

- Monitor multiple folders and their subfolders, with saved selections and independent indexes.
- Follow additions, modifications, and removals. Long paths wrap instead of disappearing off the list.
- Compare supported UTF-8 text side by side or as a unified diff. Color marks changed words and numbers, while unchanged text keeps its normal appearance.
- Display CPU, memory, disk and network rates, supported GPU and device readings, and a sortable process list. Unavailable readings display `—`.
- Run your interactive shell in an embedded PTY, including its completion, history, aliases, pipes, and scripts.
- Hide uninteresting paths from the interactive list while monitoring continues, or stream changes as plain text or newline-delimited JSON.

## Build and start

You need Go **1.27.4 or later** and Xcode Command Line Tools or Xcode. Go is only needed to build; it is not required to run the compiled binary.

```sh
git clone https://github.com/dev-zy23/LightsOn.git
cd LightsOn
./scripts/build-cli.sh
export PATH="$PWD/bin:$PATH"
lightson
```

The `export` makes this checkout's executable available to commands in the embedded shell for the current terminal session. LightsOn itself does not edit your PATH or shell startup files.

LightsOn opens directly. On first use, press **`r`** to add folders, or **`:`** to open the embedded terminal. Later launches restore saved monitoring selections.

To build a universal Apple silicon + Intel executable:

```sh
./scripts/build-cli.sh --universal
```

The output is `bin/lightson`. The build script applies a local ad-hoc signature; this does not constitute Developer ID signing or notarization.

## Find and monitor folders

Press `:` and use your own shell:

```sh
pwd
ls -la
cd "$HOME/Documents"
lightson add . "$HOME/Downloads"
lightson roots
lightson remove "$HOME/Downloads"
```

`cd` changes the shell's location. `lightson add` adds one or more folders to the running LightsOn instance. `lightson remove` stops monitoring those folders without deleting their files or change history. Non-repository folders work too.

Click **返回开灯** (Return to LightsOn) to hide the terminal. Press `:` to return to the same shell session and working directory. `exit`, or your shell's EOF key (usually Ctrl+D), ends that shell session. Monitoring continues while the terminal is open or hidden.

While the embedded terminal has focus, Esc, Tab, arrow keys, `q`, and Ctrl+C go to the shell instead of LightsOn's application shortcuts. Pasted CR, LF, and CRLF line endings are normalized to a single LF; ordinary Ctrl+J keypresses are unchanged. Main-screen scrollback uses the mouse wheel or Shift+PgUp/PgDn. Full-screen programs receive their own paging keys. Application mouse reporting and some advanced terminal protocols are not implemented.

The shell receives `LIGHTSON_CONTROL_SOCKET` to address this instance. Folder-control commands use a user-private local Unix socket, not a network port. A running instance is required; `--data-dir` can select another instance's data location.

## Main interface keys

| Key | Action |
|---|---|
| `1` / `2` / `3`, Tab | Changes / comparison / performance |
| Arrow keys | Select a change or scroll content |
| PgUp / PgDn | Scroll the change list by screen rows |
| Enter | Open the selected content comparison |
| `d` | Switch side-by-side / unified diff |
| `r` | Manage monitored folders |
| `:` | Open or resume the embedded shell |
| `h` / `H` / `v` | Hide a path / manage rules / show hidden records |
| `p` | Hold the reading position; monitoring continues |
| End | Follow the latest change |
| `s` / `?` | Status details / keyboard help |
| `c` / `m` / `n` / `i` | Sort processes by CPU / memory / name / PID |
| `q` / Ctrl+C | Quit from the main interface |

Hiding is a display filter. It does not make files hidden in Finder or stop background monitoring.

## Command-line use

Use actual folder paths in place of these examples:

```sh
lightson watch "$HOME/Documents" "$HOME/Downloads"
lightson monitor
lightson watch "$HOME/Documents" --plain
lightson watch "$HOME/Documents" --json --duration 10s
lightson watch "$HOME/Documents" --once
lightson --help
```

`--plain` produces rolling text. `--json` produces one JSON object per line. `monitor` starts performance monitoring without restoring folders. `--once` exits after baseline work and initial performance sampling. Other options include `--data-dir`, `--config`, `--interval`, `--process-limit`, `--no-color`, and `--ascii`; `NO_COLOR` is supported.

## Storage and resource limits

Settings live in [config/settings.json](config/settings.json). You can provide a JSON override with `--config`; values belong under its `cli` object.

Default local state is under `~/Library/Application Support/LightsOn/CLI/`. Each interactive monitoring root has its own SQLite index. `Workspace.json` stores selected folders, and `Preferences.json` stores display-hiding rules. File content copies and history can contain private text: protect this directory like the files being monitored. `--data-dir` changes the state location. LightsOn excludes its own state and control files from monitoring.

| Default | Limit or interval |
|---|---|
| Monitored roots / shared scan workers | 32 / 2 |
| Retained events per root | Up to 2,000 and 32 MiB |
| Saved text copies per root | Up to 512 and 32 MiB total |
| Individual text / line-diff input | 4 MiB / 20,000 lines |
| Line-matching work estimate / diff output | 8,000,000 / 1,000 logical output lines |
| System / processes / capacity sampling | 1 s / 3 s / 5 s |
| Temperature and battery sampling | 20 s |
| Embedded terminal main scrollback / single input or paste | 1,000 lines / 64 KiB |

The interactive history and in-memory update buffers are also bounded. Diff and word-matching budgets are estimates, not wall-clock or total-RAM guarantees. When exact comparison exceeds a budget, LightsOn says so and does not guess changed lines or colors. The upstream terminal emulator separately caps alternate-screen history at 10,000 lines; that cap is not currently configurable here.

FSEvents starts before the initial scan. Directory metadata is read with `getattrlistbulk` where supported, with ordinary reads as a fallback. SQLite holds the index and scan queue. Actual changes get priority while the initial baseline continues; eligible unstable text reads retry up to three times at one-second intervals. Diff computation runs outside the rendering loop.

## What the records can tell you

- **FSEvents supplies change hints, not file contents.** Fast saves can be combined, and a briefly created-and-removed file may not appear. LightsOn cannot promise one record per save or retain every intermediate version.
- **Text comparison requires previously saved content.** Copies are limited by supported types, UTF-8 validation, permissions, and budgets. Startup and ordinary scans can fill eligible missing copies within attempt limits; this captures current content for later comparisons, not previously missing historical text.
- **Restart checks current state.** This version does not persist an FSEvents replay cursor, so it cannot reconstruct every operation performed while LightsOn was closed.
- **A zero size delta does not mean identical content.** Images, videos, binary files, and unsupported text show file-information changes rather than invented content diffs. Directory-entry bytes are not treated as the recursive size of a folder.
- **Removal can mean moving out of the watched location or moving to Trash.** Renames currently appear as removal plus addition. Symbolic links are not followed; another mounted filesystem must be explicitly selected.
- **Unavailable hardware readings are not zero.** GPU, battery, and temperature availability depends on the Mac and accessible system interfaces. Network rates include LAN traffic and VPN traffic on the physical link, without adding tunnel counts again.

Protected folders may require permission for the terminal app that launched LightsOn. Check **System Settings → Privacy & Security → Full Disk Access** when access is denied, then restart that terminal app. File permissions and other macOS restrictions can still apply. LightsOn does not grant permissions automatically.

The file monitor reads user files. Commands you choose to run in the embedded shell retain their normal effects, including writing files or accessing the network.

## Development

Run checks locally on macOS:

```sh
go test ./...
go test -race ./...
go vet ./...
```

Tests use temporary data and simulated or isolated terminals. Build both architectures when changing native interfaces, and verify Intel behavior on Intel hardware when available.

```text
cmd/lightson/             Entry point and command dispatch
cli/                      Monitoring, SQLite, text diffs, terminal UI and metrics
config/settings.json      CLI defaults
config/build.env          Minimum macOS deployment target
scripts/build-cli.sh      Native and universal builds
licenses/                 Third-party notices
```

Issues and pull requests are welcome. For a bug report, include the LightsOn version, macOS version, chip architecture, and steps to reproduce; remove private paths and file contents before attaching logs or state.

## License

LightsOn code is licensed under **GPL-3.0-only**. See [LICENSE](LICENSE). Dependencies retain their own licenses; see [THIRD-PARTY-LICENSES](THIRD-PARTY-LICENSES) and [Go dependency notices](licenses/Go-Dependencies.txt).
