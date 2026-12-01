# Debugging

This tool is built to make a failed operation explainable without guessing.

## First steps

```sh
# 1. Does the OS see the vendor interface?
pedalctl interfaces

# 2. Can we open it, read the signature and the 1084-byte config?
pedalctl info

# 3. Is live data moving?
pedalctl monitor --seconds 5

# 4. Capture everything for support
pedalctl dump --out ./diag
```

The GUI equivalent is **Debug → Export diagnostic ZIP**. It writes to `~/Downloads/PedalBox` (or `~/PedalBox` if Downloads does not exist).

## Opt-in debug log files

> Release builds (`-tags production`, which is what the GitHub release
> installer ships) contain none of the GUI debug tools: no Debug panel, raw
> command console, USB trace viewer, diagnostic ZIP export or `--debug` flag.
> Use a development build, or build with `-tags production,debug`
> (`DEBUG_BUILD=1 ./scripts/build-windows-installer.sh`). `pedalctl` is unaffected.

Normal launches create no log files. Start the GUI with `--debug` to write one
timestamped folder per run:

```sh
./bin/pedalbox --debug
# Windows:
pedalbox.exe --debug
```

| OS | Folder |
|---|---|
| Windows | `%LocalAppData%\PedalBox\logs\session-YYYYMMDD-HHMMSS` |
| macOS | `~/Library/Caches/PedalBox/logs/session-YYYYMMDD-HHMMSS` |
| Linux | `~/.cache/PedalBox/logs/session-YYYYMMDD-HHMMSS` |

The folder contains:

| File | Purpose |
|---|---|
| `debug.log` | app lifecycle, connect details, calibration/save results, errors |
| `trace.jsonl` | raw USB report trace while a device or the simulator is connected |

The trace is high-frequency: expect a few MB per minute while connected. Stop
the app before copying the folder so the files are complete. Config backups under
`%AppData%\PedalBox\backups` (or the platform equivalent) are part of the safety
model and are written regardless of `--debug`.

## Diagnostic ZIP contents

| File | Purpose |
|---|---|
| `info.json` | app/Go/OS versions, device identity, all HID interfaces, usage pages, firmware, signature, report descriptor, session state |
| `config.bin` | exact 1084-byte working config |
| `config.base.bin` | last verified on-device config (only when unsaved edits exist) |
| `config.json` | decoded header + 8 axis records |
| `config.hex` | annotated hex dump |
| `trace.jsonl` | every USB report with timestamp, direction, command, sequence, 64-byte hex |
| `report-descriptor.bin/.hex` | HID report descriptor when the backend exposes it |
| `README.txt` | short explanation of the bundle |

The trace is the first thing to inspect for protocol problems: it shows the exact request, the exact reply, sequence numbers and timeouts.

## Permissions

### macOS

- Enumerate works but open/read fails: grant the app **Input Monitoring** in System Settings → Privacy & Security.
- Use the app bundle (or the binary) consistently; TCC permissions are per executable.
- If the app is launched from a terminal, the terminal may own the permission.

### Linux

```sh
sudo cp scripts/udev/99-simsonn.rules /etc/udev/rules.d/
sudo udevadm control --reload-rules
sudo udevadm trigger
```

The rule grants access to `hidraw` nodes for vendor `0xddfd` via `uaccess`. Log out/in if your session does not pick up the new group/tag.

### Windows

No driver installation is required; it is a standard HID device. WebView2 must be present for the UI.

## Common errors

### `no SIMSONN Plus X HID interface found`

- Pedal not plugged in, or it enumerated as another PID. Try `pedalctl interfaces` and `--pid 0x6017` / `0x6020` / `--path`.
- On macOS, check Input Monitoring permission.

### Live bars stay at zero / `device did not reply in time`

The diagnostic ZIP from a real Plus X (firmware 2.1.10, signature `SG1010`) showed:

- `read_sig` and all 18 config chunks succeeded on `MI_01`.
- Every `read_output` request used protocol version **3** and got **no reply**.
- The stock `SSCore.dll` contains the log message
  `vout protocol downgrade to V2, retry read_output`.

The app now negotiates `read_output` versions **3 → 2 → 1 → 0** and caches the
version that works. The Debug screen shows `Live protocol vN`.

If the values are nonzero but **never change**, the firmware is on MI_00's
standard joystick interface:

```text
report ID 01, 7 bytes
[1:3] int16 X (throttle)
[3:5] int16 Y (brake)
[5:7] int16 Z (clutch/unused)
```

The app opens MI_00 automatically. It starts on the vendor `read_output` path,
then switches to the joystick axes after three static vendor samples or a
vendor timeout. **Debug → Live source** shows `vendor` or `joystick`.

To verify independently:

```sh
# Close the GUI first: it keeps the vendor interface open.
pedalctl sniff --seconds 10
```

Press the pedals while it runs. MI_00 should emit changing `01 ...` reports.

### `read config: timeout`

- The interface opened but did not answer report ID 3. The stock app may be holding the device open; close it.
- Some USB hubs/extension cables cause enumeration but not reliable reports. Try a direct port.
- Run with `--trace ./trace.jsonl` and inspect whether chunk 1 was answered.

### `CFG1 op1: timeout`

Firmware 2.1.10 (`SG1010`) rejects CFG1 at op1. The app now detects this and
automatically retries with the **legacy report-4 writer**, then reads the
configuration back. The result toast says `Saved via legacy writer` and includes
`CFG1 not supported` in its note.

A manual **Debug → Legacy save** button is also available. The CLI equivalent:

```sh
pedalctl save --file config.bin --legacy --yes
```

After a legacy save, disconnect/reconnect **and power-cycle** to confirm it
persisted. If the read-back differs, treat it as uncertain and restore the
backup.

### `save result is uncertain`

A commit (op4) timed out after the data transfer. The stock app warns that the flash may already have been written. This tool:

- keeps the pending config;
- marks the result `uncertain`;
- never auto-retries.

Check the read-back by clicking **Reload from device** (or `pedalctl info`), then export a diagnostic ZIP before deciding what to do.

### `not enough movement captured`

Calibration requires a span of at least 200 counts on the selected field.

- Confirm the pedal moves in **live** view.
- Switch the source between Angle (A) and Pressure (B).
- If neither moves, use `pedalctl monitor --jsonl` and inspect both fields.

### Captured min/max look small

The captured `min` / `centre` / `max` values are **raw sensor counts**, not the
normalized output. The device maps the captured span to the full output range
after you apply it, so a span of, for example, 5,000–10,000 counts is normal for
a load cell. A capture whose span approaches the full int16 range (about 58,000
counts) is rejected as `suspect`: that almost always means the live source was
still clipped by the previous (too narrow) calibration instead of following the
pedal. Re-run the capture after the full-range reset has taken effect.

The live view is also source-aware:

- `raw` / `vendor` values are pre-calibration sensor counts and are mapped
  through the axis calibration, response window and curve by the app.
- `joystick` values are the device's final output, already normalized to
  `-32767..32767` with the window and curve applied. The app displays them
  directly instead of mapping them through the raw calibration a second time.

Calibration always writes the paired raw **and** output slot (`0↔3`, `1↔4`,
`2↔5`). The live joystick path can follow either slot depending on firmware, so
writing only output axes can leave the pedal unchanged or resting away from 0%.

### Response window / deadzone

**Curve → Response window** is a single dual-handle slider:

- left handle = raw start % (response starts here)
- right handle = raw end % (response reaches 100% here)

Device mapping:

```text
leftDeadband  = start
rightDeadband = 100 - end
```

Example: start `10`, end `90` → device `10/10`; raw 0–10 is dead, raw 10 maps to
0%, raw 90 maps to 100%, and raw 90–100 is clamped at 100%.

The dashed amber line on the curve chart is the response after this window.
The window is not just two bytes: the app rewrites the axis calibration
from the un-deadbanded `old_calib_min/max` base:

```text
calibMin = oldMin + (oldMax-oldMin) * start/100
calibMax = oldMax - (oldMax-oldMin) * (100-end)/100
calibCenter = floor((calibMin+calibMax)/2)
```

This is the same math the stock app uses, and it is sent in the live `*_pf`
payload, so the window takes effect immediately like the curve. Save persists
it to flash. `start 0, end 100` means “no deadzone”.

Calibration temporarily sends an identity curve, zero deadband and the full
`-32767..32767` axis range for **both** the raw (`0/1/2`) and output (`3/4/5`)
slots before sampling, so every capture starts from the same reference, a shrunk
range cannot compound, and a previous calibration cannot clamp the pedal to its
already-saved min/max. The user curve/window are restored after Finish/Cancel.

While capturing, the app pins the live source selected at Start. On this unit
vendor `read_output` only returns `OK` and never `OUT`. The app probes
`read_raw` next; its reply is `06 'O' 'K'` plus three int16 raw values at
offsets 3/5/7. If that also fails, the normalized MI_00 joystick is used.
Pinning prevents a capture from mixing raw and normalized samples.

### `sequence mismatch` / repeated timeouts

- Ensure only one process is talking to the pedal. Close the stock SIMSONN Manager.
- Keep one writer. The app serializes all HID transactions through a single mutex.
- Export a trace and look for replies with a different sequence byte.

## Raw command console

**Debug → Raw command** sends report ID 6 (default) with a hex payload and prints the reply hex. It is useful for protocol discovery:

```text
Report ID: 6
Payload:   72 65 61 64 5F 73 69 67      # "read_sig"
```

Read-only commands are safe. Writing arbitrary reports is an expert action; take a backup first.

## Trace replay

```sh
pedalctl replay --file trace.jsonl
```

This prints a command histogram and the number of `OUT` frames. The same parser is used by the app, so a capture can be replayed offline while iterating on the protocol code.

## Simulator

The simulator is not a mock in the UI; it implements the same `Device` interface:

```sh
./bin/pedalbox --sim
pedalctl info --sim
```

Faults available in **Debug → Simulator**:

| Fault | What it exercises |
|---|---|
| `save_timeout` | uncertain-save path, no blind retry |
| `save_crc` | read-back verification mismatch |
| `read_timeout` | live polling error + reconnect UX |
| `pf_no_reply` | optional `*_pf` ACK handling |
| `seq_mismatch` | reply filtering |

## What to send with a bug report

1. The diagnostic ZIP.
2. What you clicked, in order.
3. Whether the pedal is a Plus X / Plus X V2 / V1.5 and the PID shown in the app.
4. Whether the stock SIMSONN Manager was open.
5. The firmware version shown in the header.

Do not include the ZIP publicly if you consider the serial number sensitive; it is included in `info.json`.
