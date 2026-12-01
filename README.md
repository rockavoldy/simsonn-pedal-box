# SIMSONN Pedal Box

An unofficial Go + Wails desktop tool for the **SIMSONN Plus X** pedal (VID `0xddfd`, PID `0x6011`). It covers the three things you actually need day to day:

- **Calibration** — capture real pedal travel and write min/centre/max.
- **Response window (deadzone)** — a dual-handle start/end slider inside the curve editor; the active raw range is mapped to 0–100% response.
- **Response curve** — drag an 11-point curve per pedal.

It also has a debugging path that matters more than the UI: full config backups, a per-report USB trace, a raw command console, a simulator with fault injection, and a one-click diagnostic ZIP.

> This is an unofficial community tool. Use it on a bench pedal first. The protocol notes mark several fields as inferred (`[I]`) or unknown (`[?]`); the app surfaces those instead of guessing.

![Dashboard](docs/screenshot-dashboard.png)

*Screenshot from a development build. Release builds hide the simulator controls.*

## Features

- Three live pedal cards: raw angle (A), pressure (B), mapped output %, deadzone overlay.
- Calibration capture runs at 100 Hz **in Go**, independent of the UI rate.
- Captured min/centre/max are **raw sensor counts**; the device maps that span to the full output range, so spans well below 32k are normal. Captures that look clipped (near the full int16 span) are flagged and not applied.
- Travel direction is captured too: a pedal whose count **decreases** as it is pressed (an inverted load cell) is detected and its axis `Inverted` flag is set, so the live readout and the device both map the lower count to "pressed".
- Live percentages are source-aware: `raw`/`vendor` samples use the stored calibration, while the MI_00 joystick output is already normalized by the device and is displayed directly.
- `read_output` protocol negotiation: v3 → v2 → v1 → v0, with the working version cached. This is required by Plus X firmware 2.1.10 (`SG1010`), which ignores v3.
- Automatic live-source fallback: when vendor `read_output` is silent or static, the app reads the standard MI_00 joystick interface (`report ID 1`, 3 × int16 axes).
- Live percentages, curve and deadzone edit the **output axes 3/4/5**, matching the stock app's calibration on real hardware. **Calibration always writes both paired slots (0↔3, 1↔4, 2↔5)** because the live joystick can follow either slot depending on firmware; curve/window writes remain optional.
- Per-pedal source selection: angle, pressure, or auto-detect by observed span. Defaults to pressure for load-cell rigs.
- Pedals that did not move are not overwritten.
- 11-point SVG curve editor with linear reset, invert, copy-as-JSON.
- Response window/deadzone inside the curve editor: one dual-handle slider (start/end raw %). It is applied live by rewriting the axis calibration from the un-deadbanded base (`calibMin = oldMin + span*start/100`, `calibMax = oldMax − span*(100−end)/100`), exactly like the stock app, not by the deadband bytes alone.
- Safe write path: read → backup → validate allowlisted bytes → `*_pf` → CFG1 op1–4 → read-back CRC check.
- Firmware without CFG1 (Plus X 2.1.10) automatically falls back to the legacy report-4 writer, then verifies by read-back. A manual **Legacy save** button is in Debug.
- “Uncertain” saves are surfaced and never retried blindly.
- Config before/after, USB trace, device identity and report descriptor in one ZIP.
- Simulator with manual sliders, auto sweep and fault injection — **development builds only**; release builds hide it.
- Opt-in debug logging (`--debug`) writes an app log and USB trace; normal launches write no debug files.
- CLI (`pedalctl`) for headless diagnostics and capture.

## Requirements

- Go **1.26+**
- Node **20+** (Wails frontend build)
- Wails v3 CLI:
  ```sh
  # CGO off: the CLI's Linux cgo path needs GTK4/WebKit dev headers, which the
  # Windows cross-build does not use.
  CGO_ENABLED=0 go install github.com/wailsapp/wails/v3/cmd/wails3@v3.1.0
  ```
- CGO toolchain because `go-hid` builds hidapi:
  - **macOS:** Xcode Command Line Tools (`xcode-select --install`)
  - **Windows:** mingw-w64 / MSYS2; WebView2 runtime
  - **Linux:** gcc, `libudev-dev`, GTK4, WebKitGTK 6.0

The HID library bundles hidapi’s C sources; a separate hidapi install is not required.

## Quick start

```sh
# desktop app, simulator first (no hardware attached)
wails3 build
./bin/pedalbox --sim

# normal launch: click Connect, or select the simulator switch
./bin/pedalbox

# opt-in diagnostic log + USB trace (no debug files are written by default)
./bin/pedalbox --debug

# CLI diagnostics
wails3 task cli
./bin/pedalctl info --sim
./bin/pedalctl monitor --sim --seconds 3
./bin/pedalctl dump --sim --out ./diag
```

For development with hot reload:

```sh
wails3 task dev
```

The simulator is **development-only**. `wails3 build` compiles with the
`production` tag, which hides the simulator switch and rejects simulator
connections. It remains available in development builds.

Release builds (the `production` tag, including the GitHub release installer)
also ship **without debug tools**: no Debug panel, raw command console, USB
trace viewer, diagnostic ZIP export or `--debug` flag. For a troubleshooting
build, add the `debug` tag (`-tags production,debug`), or use
`DEBUG_BUILD=1 ./scripts/build-windows-installer.sh` /
`wails3 task package:windows:cross:debug`.

## Debug logging

`--debug` exists only in development builds and `debug`-tagged builds; release
installers do not accept it. The GUI is quiet by default: it does not create a log file. Pass `--debug` to
write a per-run folder with:

- `debug.log` — app lifecycle, connection details, calibration/save results and errors.
- `trace.jsonl` — every USB report sent and received while connected.

| OS | Folder |
|---|---|
| Windows | `%LocalAppData%\PedalBox\logs\session-YYYYMMDD-HHMMSS` |
| macOS | `~/Library/Caches/PedalBox/logs/session-YYYYMMDD-HHMMSS` |
| Linux | `~/.cache/PedalBox/logs/session-YYYYMMDD-HHMMSS` |

```sh
./bin/pedalbox --debug
# Windows (from the install folder or a shortcut with the same argument):
pedalbox.exe --debug
```

Start the app with the flag before reproducing the problem, then attach the
folder to a bug report. On Windows the installer creates a normal shortcut
without the flag, so debug files are never produced implicitly. Normal config
backups under `%AppData%\PedalBox\backups` are part of the safety model and are
unaffected by this flag.

## Safety model

1. Never synthesizes a real config from a preset. The device is always read first.
2. Writes an initial backup, plus a pre-save backup, under:
   - macOS: `~/Library/Application Support/PedalBox/backups`
   - Linux: `~/.config/PedalBox/backups`
   - Windows: `%AppData%\PedalBox\backups`
3. Only these config bytes may change:
   - `axis + 0x00..0x09` (calibration min/centre/max, old min/max)
   - `axis + 0x0A` (flags — the Inverted bit only; all other flag bits are preserved)
   - `axis + 0x0B..0x15` (11 curve points)
   - `axis + 0x22..0x23` (left/right deadband)
4. Every other byte is preserved exactly.
5. A save is only reported successful after reading the config back and comparing the full 1084-byte blob.
6. A CFG1 **start** timeout (op1, firmware without CFG1) falls back to the legacy writer. A CFG1 **commit** timeout (op4) is reported as **uncertain** and is never auto-retried.

## CLI

```text
pedalctl info        list interfaces and try to read state
pedalctl interfaces  list candidate HID interfaces
pedalctl dump        write a diagnostic ZIP
pedalctl monitor     live CSV or JSONL samples
pedalctl config      decode a saved config.bin offline
pedalctl calibrate   capture min/max, optionally apply/save
pedalctl curve       set an 11-point curve, optionally apply/save
pedalctl deadband    set response window (--start/--end) or raw deadband bytes
pedalctl save        apply a config.bin (allowlisted fields only)
pedalctl raw         raw report + reply hex
pedalctl sniff       read unsolicited HID input reports (no writes)
pedalctl replay      summarize a trace.jsonl
```

Common flags: `--sim`, `--path`, `--serial`, `--pid`, `--timeout`, `--trace FILE`, `--backup DIR`, `--poll HZ`.

Examples:

```sh
# capture 5 seconds of simulated movement and save it
pedalctl calibrate --sim --sim-auto --seconds 5 --apply

# monitor a real pedal at 100 Hz, writing a trace
pedalctl monitor --trace ./trace.jsonl --seconds 10

# export everything for support
pedalctl dump --out ./diag
```

## Build per OS

### Windows x86-64 (Intel/AMD), cross-compiled from macOS or Linux

The app needs CGO (hidapi) and the Wails Windows backend, so a plain `GOOS=windows go build` is not enough. This repository includes a tested cross-build script using mingw-w64:

```sh
# macOS
brew install mingw-w64 makensis
wails3 task package:windows:cross
# or directly:
./scripts/build-windows-installer.sh
```

Outputs:

- `bin/pedalbox.exe` (GUI) and `bin/pedalctl.exe` (console) — PE32+ x86-64, `GOAMD64=v1` for broad Intel/AMD compatibility.
- `bin/pedalbox-amd64-installer.exe` — NSIS setup wizard, per-machine by default, with the WebView2 bootstrapper included. Use `INSTALL_SCOPE=user ./scripts/build-windows-installer.sh` for a per-user install without UAC.

The script builds the frontend, generates the Windows icon/manifest resource, cross-compiles with `CGO_ENABLED=1`, and runs NSIS. It was verified from macOS arm64 with mingw-w64 14. The target machine needs Windows 10/11 with the WebView2 runtime (normally present; the installer bootstraps it if missing). The binary and installer are unsigned, so SmartScreen may warn.

On Windows itself, `wails3 build` works natively and produces `bin/pedalbox.exe` too; run `wails3 task windows:package` there to create the installer.

### Automated GitHub releases

Pushing a tag that starts with `v`, or publishing a GitHub release for such a tag, runs [`.github/workflows/release-windows.yml`](.github/workflows/release-windows.yml). The workflow cross-builds the installer on Ubuntu and attaches it to the GitHub release:

```text
SIMSONN-Pedal-Box-<version>-windows-amd64-setup.exe
SIMSONN-Pedal-Box-<version>-windows-amd64-setup.exe.sha256
```

Tags must look like `v1.2.3` (optionally `v1.2.3-beta.1`; prerelease suffixes are marked as GitHub prereleases). The workflow passes the tag version into the build, so `AppVersion()`, the Windows file metadata and the installer's Add/Remove Programs entry match the release. Local builds keep the source version from `main.go` / `build/windows/info.json`.

The same override is available manually:

```sh
APP_VERSION=1.2.3 FILE_VERSION=1.2.3 ./scripts/build-windows-installer.sh
```

### Other platforms

CGO means native builds are the practical route.

| OS | Command | Notes |
|---|---|---|
| macOS | `wails3 build` (or `wails3 package`) | binary in `bin/`; package for a `.app`; macOS 12+ |
| Windows | `wails3 build` in a mingw-w64 shell | WebView2 normally present |
| Linux | `wails3 build` | GTK4 + WebKitGTK 6.0; install udev rule |

Linux udev rule:

```sh
sudo cp scripts/udev/99-simsonn.rules /etc/udev/rules.d/
sudo udevadm control --reload-rules
sudo udevadm trigger
```

If macOS can enumerate the device but cannot open it, grant **Input Monitoring** to the app in System Settings → Privacy & Security.

## Tests

```sh
go test ./...
cd frontend && npm run build
```

The protocol tests cover config offsets, curve encoding, `*_pf` packing, OUT parsing, CRC32, patch validation, simulator calibration/save, uncertain-save handling and diagnostic ZIP creation.

## Project layout

```text
main.go                  Wails entry point
service.go               Wails service + live stream
cmd/pedalctl/            headless diagnostic CLI
internal/pedal/          protocol, HID, simulator, config, calibration, dump
frontend/                vanilla TypeScript + SVG UI
docs/                    protocol notes, debugging guide, hardware notes
scripts/udev/            Linux permission rule
scripts/build-windows-amd64.sh  Windows cross-build from macOS/Linux
scripts/build-windows-installer.sh  Windows NSIS installer from macOS/Linux
.github/workflows/       tag-triggered Windows release workflow
```

The protocol document is in [`docs/SIMSONN_PLUS_X_PROTOCOL.md`](docs/SIMSONN_PLUS_X_PROTOCOL.md). Debugging steps are in [`docs/DEBUGGING.md`](docs/DEBUGGING.md). Unverified protocol details are tracked in [`docs/HARDWARE-NOTES.md`](docs/HARDWARE-NOTES.md).

## Known unknowns

These are deliberately visible in the Debug screen and in the hardware notes:

- Which live record field is angle vs pressure on the Plus X.
- Whether `*_pf` alone persists across a power cycle.
- Whether the curve applies to axis `i`, `i+3`, or both.
- The exact `*_pf` reply and CFG1 op4 status codes.
- Whether `*_pf` alone persists across a power cycle.
