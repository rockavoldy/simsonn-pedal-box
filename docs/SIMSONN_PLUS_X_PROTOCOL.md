# SIMSONN Plus X — USB HID protocol & control-panel recreation notes

**Purpose:** document how the stock `SIMSONN Manager 2.2.0` configures the **SIMSONN Plus X**
pedal (calibration, response curve, persistent config), so the same behaviour can be
re-implemented in a different application.

**Status:** derived by **static reverse engineering** of the shipped binaries. No USB capture
against real hardware was possible in this environment. Statements are labelled:

- **[V]** verified in the binary (instruction-level / exact data layout)
- **[I]** inferred from surrounding code + config templates (very likely, but worth a capture)
- **[?]** unknown / needs a hardware USB capture

The single most useful next step is a USBPcap/Wireshark capture of the stock app doing:
connect → calibration → curve edit → save → power-cycle. Section 13 lists exactly what to capture.

---

## 0. TL;DR

- The Plus X is a **vendor-defined USB HID device**: `VID 0xddfd`, `PID 0x6011`, 64-byte reports.
- Reports are identified by the **first byte**, which is a HID **report ID**:
  - `2` – device state / snapshot
  - `3` – legacy config read (62-byte chunks)
  - `4` – legacy config write (62-byte chunks)
  - `6` – command / telemetry channel (ASCII command name + binary payload)
- After enumeration the app talks to the pedal using the **pedal-class ID `0x5008`**
  (not the USB PID) for all pedal operations: live values, calibration frames, config save.
- Live pedal values are obtained by polling the command **`read_output`**; the reply is a
  `0x06 'O' 'U' 'T'` report containing **3 records** of `int16 value, uint8 flag, int16 value`.
- Per-pedal calibration + curve is written with the short commands **`t_pf` / `b_pf` / `c_pf`**
  (throttle / brake / clutch). The payload is a **23-byte structure**:
  `curve[11] + old_min + old_max + calib_min + center + calib_max + left_deadband + right_deadband`.
- The persistent configuration is a **1084-byte binary blob** (`0x43C`), stored in the device
  flash. The stock app can read it (report ID 3) and write/save it using the **CFG1**
  command set (report ID 6, ASCII `CFG1`, opcodes 1–4, CRC32).
- The stock panel is effectively:
  **main pedal page → Calibrate dialog → Curve dialog → Advanced (DAC output) dialog**,
  with a shared `Save` path that writes the 1084-byte config.

---

## 1. Artifacts analysed

Installer:

| file | size | SHA-256 |
|---|---|---|
| `SIMSONNManager-2.2.0.exe` | 67,345,592 B | `fddb554b4cedd80b80b5d6875990506252b23e83ca8b8315fe1493d8a256959f` |

Installer is **Inno Setup 6.1.0**. Extracted application (`innoextract`):

| file | size | SHA-256 |
|---|---|---|
| `app/bin/SIMSONN Manager.exe` | 13,827,072 B | `8093095ad86b4e48f1ef69a67eeb61be5e6f9bfce0e91a4ee839ea1f03c12eba` |
| `app/bin/SSCore.dll` | 291,840 B | `1128974f5d9becd1cd1a75bddac639846d22fe254f7b17d2c41c9fbedb3431fa` |

- `SIMSONN Manager.exe` — Qt 5 / C++ UI and presenters.
- `SSCore.dll` — all HID/serial device I/O, config marshalling, firmware flashing.
- `app/env/Default_*` — human-readable device preset files (INI-like).
- `app/env/firmware/pedal/*.sfu` — firmware images (encrypted, not needed here).

The app is clearly FreeJoy-derived (config section names, axis records, 62-byte config chunks),
with SIMSONN-specific additions (`CFG1`, `t_pf`, `read_output`, DAC, telemetry).

---

## 2. Device identity

All SIMSONN devices use vendor ID **`0xddfd`**.

| Product | USB PID | Device/class ID used by SSCore | Preset file | `USBExchange` |
|---|---:|---:|---|---:|
| SIMSONN Plus / Pro X (old) | `0x5008` | `0x5008` | `Default_Plus`, `Default_ProX` | 5 |
| **SIMSONN Plus X** | **`0x6011`** | **`0x5008`** | `Default_PlusX` | **2** |
| Pro X Ultra | `0x6012` | `0x5008` | `Default_ProXUltra` | 2 |
| HS Pro | `0x6013` | `0x6013` / `0x6009`-family | `Default_HSPro` | 5 |
| HB Pro V2 | `0x6015` | `0x6009`-family | `Default_HBPro` | 5 |
| SQ Pro V2 | `0x6016` | `0x6008`-family | `Default_SQProV2` | 5 |
| Plus X V2 | `0x6017` | `0x5008` | `Default_PlusXV2` | 2 |
| Pro X Ultra V2 | `0x6018` | `0x5008` | `Default_ProXUltraV2` | 2 |
| Pro X Ultra V1.5 / Plus X V1.5 | `0x6020` | `0x5008` | `Default_*V1.5` | 2 |

`USBExchange` is most likely the device's requested **exchange/poll interval in ms**
(2 ms for Plus X, 5 ms for older devices). **[I]**

> Important: although the USB PID of the Plus X is `0x6011`, the app sends all pedal
> commands with the **pedal class ID `0x5008`**. SSCore maps `0x5008` and `0x6010..0x6019`
> to the same per-device state/config slot. This is why you will see `0x5008` in command
> dumps even on a Plus X.

---

## 3. USB HID transport

### 3.1 Reports

- The app opens the HID device with `hidapi` and uses:
  - `hid_write(handle, buf, 64)`
  - `hid_read_timeout(handle, buf, 64, timeout_ms)`
- Reports are **64 bytes total**, first byte = **report ID**.
- The descriptor therefore uses report IDs; do **not** prepend a zero report ID.
- Observed report IDs: `2`, `3`, `4`, `6` (see below). `hid_read` always returns 64 bytes.

### 3.2 Enumeration / open **[I]**

1. Enumerate HID devices with `VID = 0xddfd`.
2. Match the expected PID (Plus X `0x6011`). Multiple interfaces may be exposed; the vendor
   collection is the one that answers the command protocol. Probe candidates with `read_sig`
   or `read_output` and keep the first that responds with report ID 6.
3. Open by path (the app logs "Open HID device … VID …, PID …, Serial number …").
4. Use a single writer; the protocol uses a sequence counter and expects serialized access.

### 3.3 Report IDs

| Report ID | Direction | Purpose | Size |
|---|---|---|---|
| `0x02` | device → host | Device state snapshot (62-byte state blob) | 64 |
| `0x03` | host → device | Legacy config read request / chunk ACK | 2 |
| `0x03` | device → host | Config chunk (2-byte header + 62 data) | 64 |
| `0x04` | host → device | Legacy config write chunk (2-byte header + 62 data) | 64 |
| `0x04` | device → host | Write chunk ACK | 2..64 |
| `0x06` | both | Command / telemetry channel | 2..64 |

---

## 4. Command channel — report ID 6

### 4.1 Framing **[V]**

A command report is:

```
byte 0        : 0x06                       (report ID)
byte 1..N     : ASCII command name          (no NUL terminator required)
byte 1+N..63  : command-specific payload    (binary, little-endian)
```

The command name is **not a fixed-width field**. The firmware matches the known command
string, then reads parameters immediately after it. Examples:

```
read_raw        -> 06 72 65 61 64 5F 72 61 77 [payload...]
read_output     -> 06 72 65 61 64 5F 6F 75 74 70 75 74 [ver] [seq]
t_pf            -> 06 74 5F 70 66 [23-byte payload]
```

The app's internal builder (`SSCore!fcn.62ed6850`) does:

```
memset(packet, 0, 64);
packet[0] = 0x06;
memcpy(packet + 1, command_utf8, len(command));
memcpy(packet + 1 + len(command), data, data_len);
hid_write(handle, packet, 64);
```

For commands that carry a sequence (`read_output` / `set_outputs`) it uses a different builder:

```
packet[0]    = 0x06
packet[1..]  = command name (e.g. "read_output", 11 bytes)
packet[12]   = protocol/version byte   (the app uses 3 for DAC/OUT v3)
packet[13]   = sequence counter        (incremented per command)
packet[14..] = payload (e.g. 16 bytes for set_outputs)
```

### 4.2 Command list

Names below are exact strings found in `SSCore.dll` / `SIMSONN Manager.exe`.

| Command | Direction | Device ID | Payload | Meaning |
|---|---|---|---|---|
| `read_sig` | → device | per device | none | Read signature/version. Reply begins `06 'S' 'G' '1' …` |
| `version_sub` | → device | per device | none | Read sub-version |
| `read_raw` | → device | per device | none | Read raw axis/ADC values |
| `read_output` | → device | `0x5008` | `ver, seq` | Read live pedal output records |
| `set_outputs` | → device | `0x5008` | `ver, seq, 16 bytes` | Set DAC/analog output range or test values |
| `t_pf` | → device | `0x5008` | 23-byte pedal struct | Apply throttle curve/calibration |
| `b_pf` | → device | `0x5008` | 23-byte pedal struct | Apply brake curve/calibration |
| `c_pf` | → device | `0x5008` | 23-byte pedal struct | Apply clutch curve/calibration |
| `read_offset` | → device | `0x5008` / `0x6009` | none | Read calibration offset |
| `write_offset` | → device | `0x5008` / `0x6009` | value | Write calibration offset |
| `read_blend` / `set_blend` | → device | `0x5008` | none / value | Read/set brake blend (load cell + angle) |
| `brakeCutoff` / `readBrakeCutoff` | → device | `0x5008` | value / none | Brake cutoff point |
| `read_damping_type` / `damping_type` | → device | `0x5008` | none / value | Damping type |
| `read_motortype` / `write_motortype` | → device | `0x5008` | none / value | Motor type |
| `setThrottle` | → device | `0x5008` | value | Throttle test/output value |
| `handbrake_point` | → device | `0x6009` | value | Handbrake calibration point |
| `hshifter_point`, `write_hs_mode` | → device | gear device | value | Shifter calibration/mode |
| `telemtry` / `telemtry_light` | → device | `0x5008`/`0x6008`/`0x6009` | 8/14 bytes | Telemetry/LED data |
| `CFG1` + op | → device | per device | see §9 | Modern config transfer/save |

(The firmware typo `telemtry` is the real command string.)

### 4.3 Version / sequence **[V]**

- `read_output` and `set_outputs` carry a **version byte** at `packet[12]` and a **sequence**
  at `packet[13]`.
- The version byte comes from `HidDevice+0x85`. The DAC/advanced path explicitly sets it to
  `3`; the calibration path may use the current value (0/1/2/3). Use `3` in a new app.
- The reply echoes the sequence at `report[5]`. If it does not match, the reply is ignored.
- Sequence counter lives at `HidDevice+0x81`; it increments for every command.

### 4.4 Example frames **[V]**

```
read_output (v3, seq=0x07):
  06 72 65 61 64 5F 6F 75 74 70 75 74 03 07 00 ... 00

t_pf (payload = 11 curve bytes + 6 int16 + 2 bytes):
  06 74 5F 70 66 <23 bytes> 00 ... 00

set_outputs (v3, seq=0x08, 16-byte payload):
  06 73 65 74 5F 6F 75 74 70 75 74 73 03 08 <16 bytes> 00 ... 00
```

---

## 5. Live pedal values — `read_output`

This is the command used by the calibration dialog to display throttle/brake/clutch live.

### 5.1 Request **[V]**

```
offset  value
0       0x06
1..11   "read_output"        (11 ASCII bytes)
12      version              (stock app: 3 for extended/DAC v3)
13      sequence             (0..255, wraps)
14..63  0
```

The app sends this once when the calibration dialog opens, then the SSCore reader thread
keeps polling/refreshing it (see §5.4).

### 5.2 Reply **[V]**

The reply is a report ID 6 whose bytes 1..3 are ASCII **`OUT`**:

```
offset  value
0       0x06
1       'O' (0x4F)
2       'U' (0x55)
3       'T' (0x54)
4       version / flags       (echo of request version, or device capability flags)
5       sequence              (must match request sequence)
6       status                0 = OK, non-zero = error/invalid
7..21   3 pedal records, 5 bytes each
22..27  reserved
28       extended flags        (only when version > 2)
29..30   extended word         (only when version > 2; value & 0x0707 is used)
31..63  reserved / zero
```

### 5.3 Record layout **[V]**

Each 5-byte record is:

```
+0  int16  value_a   (little-endian)
+2  uint8  flag
+3  int16  value_b   (little-endian)
```

3 records start at offsets `7`, `12`, `17` (i.e. `7 + 5*i`).

Mapping of the three records to pedals **[I]**:
- record 0 = throttle
- record 1 = brake
- record 2 = clutch

The stock app copies the fields into its runtime state:

| Reply field | Stored at (pedal config runtime area, outside the flash blob) |
|---|---|
| `value_b` | `+0x4B8 + 2*i` |
| `value_a` | `+0x4BE + 2*i` |
| `flag` | `+0x4C4 + i` |
| extended `[28] & 7` | `+0x4C7` |
| extended `[29..30] & 0x0707` | `+0x4C8` (uint16) |

The two 16-bit values are used by the UI as the two live quantities shown in the calibration
dialog (the stock UI labels them **angle** and **pressure**; some pedal models have a hall
angle sensor and a load-cell pressure sensor). Which value is which is model-dependent **[?]**.
For a Plus X, capture both while pressing slowly; the one that spans the full range is the
one you should calibrate.

> The MI_00 joystick interface (§5.5) reports the **final** axis output, already scaled by
> the axis calibration, response window and curve. Its values are normalized to
> `-32767..32767`; do not map them through the stored raw calibration again. Only
> `read_output` / `read_raw` values are pre-calibration sensor counts.

### 5.4 Polling **[I]**

The calibration dialog needs a stream of samples. The stock code:
- sends `read_output` on dialog open,
- then asks SSCore's device thread to keep reading; replies arrive continuously,
- updates the bars and tracks min/max.

A practical reimplementation: poll at **50–100 Hz** while the calibration dialog is open,
and at 10–20 Hz for the idle main page. `USBExchange=2` suggests the device can sustain 2 ms
updates, but 10 ms is plenty for a UI.

### 5.5 `read_raw` — raw pedal values **[V]**

On the Plus X, `read_output` replies only `06 'O' 'K'` with no `OUT` frame for every
version (3/2/1/0). The live raw values come from `read_raw` instead:

```text
06 'r' 'e' 'a' 'd' '_' 'r' 'a' 'w' 00 ...
```

Reply (stock `ReportConverter` parser):

```text
offset 0      0x06
offset 1..2   "OK"
offset 3..4   int16 throttle  (little-endian)
offset 5..6   int16 brake
offset 7..8   int16 clutch
```

`SIMSONN Manager.exe` reads these three int16 values in its calibration
`VoutData` path. If the reply has no data (all zeros), treat `read_raw` as
unsupported and fall back to the MI_00 joystick, which reports normalized
`-32767..32767` values.

### 5.6 Other live values

- `read_sig` returns a signature/version string. The app checks for `SG10`/`SG11` and
  `pedalGenuine`/`pedalPirate`; this is an anti-clone check, not needed for control.

---

## 6. Per-pedal curve/calibration frames — `t_pf`, `b_pf`, `c_pf`

These are the commands the stock app sends when a curve point moves and when calibration is
applied. They carry the complete 23-byte per-pedal parameter block.

### 6.1 23-byte payload **[V]**

| Offset | Type | Field | Source in 1084-byte config |
|---:|---|---|---|
| 0..10 | `int8[11]` | Response curve, 11 points | axis `+0x0B..0x15` |
| 11..12 | `int16` | `old_calib_min` | axis `+0x06` |
| 13..14 | `int16` | `old_calib_max` | axis `+0x08` |
| 15..16 | `int16` | `calib_min` (new) | axis `+0x00` |
| 17..18 | `int16` | `calib_center` | axis `+0x02` |
| 19..20 | `int16` | `calib_max` (new) | axis `+0x04` |
| 21 | `uint8` | left deadband | axis `+0x22` |
| 22 | `uint8` | right deadband | axis `+0x23` |

All multi-byte values are **little-endian**. The struct is exactly 23 bytes, no padding.

Curve values are signed: `-100..+100`. The stock preset is a straight line
`-100, -80, -60, -40, -20, 0, 20, 40, 60, 80, 100` (see §8).

### 6.2 Request **[V]**

```
offset  value
0       0x06
1..4    "t_pf" / "b_pf" / "c_pf"
5..27   23-byte payload
28..63  0
```

Example for throttle:

```
06 74 5F 70 66  <11 curve bytes> <old_min LE16> <old_max LE16>
<min LE16> <center LE16> <max LE16> <left_db> <right_db>  00 ... 00
```

### 6.3 Semantics **[I]**

- `t_pf` applies to the throttle channel, `b_pf` to brake, `c_pf` to clutch.
- The command updates the device's live per-pedal parameters (curve, calibration,
  deadbands). The stock app sends it on **every curve slider move** and after calibration,
  so it is the "apply now" path.
- The stock app also maintains the same values inside the 1084-byte config blob and uses
  the CFG1 save path for persistence. Whether `*_pf` alone survives a power cycle is **[?]**.
  Test it; until then, always follow `*_pf` with a config save (or confirm persistence).

> Note on axis slots: the stock code maps the axis index to a command with a bit test:
> `t_pf` for index `0` or `3`, `b_pf` for `1` or `4`, `c_pf` for `2` or `5`.
> The Plus X preset uses slots `0/1/2` as the ADC inputs and `3/4/5` as the output axes
> (`OutEnabled=1`, `SourceMain=0/1/2`). The stock curve editor updates the selected slot and
> sends the matching command. For a new app, the safest approach is to write the **same
> curve and calibration into both paired slots** (`0` and `3`, `1` and `4`, `2` and `5`).

### 6.4 Reply **[?]**

SSCore exposes the result as `sigCellData(QList<uint8_t>)`, i.e. the firmware returns the
23-byte block (or a subset) as "cell data". The exact header bytes were not fully decoded.
For control purposes:
- treat a report-ID 6 reply within ~50 ms as an ACK;
- verify by reading the config back (report ID 3) after saving;
- if no reply, retry once then surface "device not responding".

---

## 7. Calibration

### 7.1 Stock UI flow

From `PedalCalibrationDialog` (translation strings and code):

1. Dialog opens with:
   - "Please confirm that no pedal is pressed, and then click the **Start Calibration** button."
   - live bars for **throttle/brake/clutch angle** and **pressure**.
   - note: "Yellow areas indicate dead zones".
2. User clicks **Start Calibration**. The app starts recording live values for each pedal.
3. User presses all pedals with a comfortable maximum force.
4. User clicks **Finish**.
5. App computes per-pedal min/center/max, writes them into the config, sends `*_pf`,
   then calls `sendConfigToDevice(0x5008)`. UI shows "Writing the configuration, please wait".
6. On success: "Save successfully, please disconnect and reconnect the device!"
   (the stock app asks for a reconnect after a flash save).
7. If the config write times out: "Writing the configuration timed out, please exit and retry!"
   If it fails: "Save failed".

### 7.2 Axis record (inside the 1084-byte config)

Axes start at **config offset `0x40`**, each record is **52 bytes (`0x34`)**.
There are 8 slots; Plus X uses slots `0..5`.

| Offset | Type | Field |
|---:|---|---|
| `+0x00` | `int16` | CalibMin |
| `+0x02` | `int16` | CalibCenter |
| `+0x04` | `int16` | CalibMax |
| `+0x06` | `int16` | old_calib_min |
| `+0x08` | `int16` | old_calib_max |
| `+0x0A` | `uint8` | bit0 OutEnabled, bit1 Inverted, bit2 IsCentered, bits3-4 Function, bits5-7 Filter |
| `+0x0B..0x15` | `int8[11]` | Response curve |
| `+0x16` | `uint8` | low nibble Resolution, high nibble Channel |
| `+0x17` | `uint8` | bits0-6 DeadbandSize, bit7 DynDeadbandEnabled |
| `+0x18` | `int8` | SourceMain |
| `+0x19` | `uint8` | bits0-2 SourceSecond, bits3-7 OffsetAngle |
| `+0x1A` | `int8` | Button1 |
| `+0x1B` | `int8` | Button2 |
| `+0x1C` | `int8` | Button3 |
| `+0x1D` | `uint8` | Divider |
| `+0x1E` | `uint8` | I2cAddress |
| `+0x1F` | `uint8` | Button1Type bits0-2, Button2Type bits3-4, Button3Type bits5-7 |
| `+0x20` | `uint8` | Prescaler |
| `+0x21` | — | padding/unused |
| `+0x22` | `uint8` | left_deadband_size |
| `+0x23` | `uint8` | right_deadband_size |
| `+0x24` | `uint32` | color_1 |
| `+0x28` | `uint32` | color_2 |
| `+0x2C` | `uint8` | light_model |
| `+0x2D` | `uint8` | color_brightness |
| `+0x2E` | `uint8` | color_speed |
| `+0x2F` | `uint8` | light_control |
| `+0x30` | `uint8` | light_abs |
| `+0x31` | `uint8` | light_tc |
| `+0x32` | `uint8` | light_sync |
| `+0x33` | — | padding |

Record address: `config + 0x40 + axis_index * 0x34`.

### 7.3 Calibration algorithm (stock) **[V]**

For each pedal, after the user releases the pedal:

```
min    = recorded_min
max    = recorded_max
center = (min + max) / 2        // signed integer, rounded toward zero

axis.calib_min      = min
axis.calib_center   = center
axis.calib_max      = max
axis.old_calib_min  = min        // stock writes both old and new
axis.old_calib_max  = max
```

The stock dialog also writes the same values into the paired output axis
(`0↔3`, `1↔4`, `2↔5`) and initializes the unused **axis 7** slot:

```
axis7 base = 0x1AC
config+0x1AC (axis7.calib_min)    = 0x7FFF
config+0x1AE (axis7.calib_center) = 0x7FFF
config+0x1B0 (axis7.calib_max)    = 0x7FFF
config+0x1C4 (axis7.source_main)  = 0xFF (-1)
```

then sends the three `*_pf` frames and the full config save.

Practical filtering:
- ignore samples for the first ~100 ms after Start;
- use a small median/average window (3–5 samples) to reject spikes;
- require `max - min` to exceed a sanity threshold (the stock code uses ~200 counts);
- clamp center to `[min, max]`.

> The captured min/max are **raw sensor counts**, not the normalized joystick
> output. On the Plus X firmware used for the 2026-11-15 trace, a correct
> calibration was ~28,000 counts on throttle and ~9,500 on brake, and the
> device mapped each range to the full `-32767..32767` output afterwards.
> Do not treat a small span as a broken calibration. Conversely, a capture that
> spans almost the full int16 range is usually the result of sampling a value
> that was still clipped by the previous calibration; reset the axis to full
> range before sampling and re-run if that happens.

### 7.4 Deadband

The per-axis deadbands live at `+0x22` (left) and `+0x23` (right), and are copied into the
`*_pf` payload at offsets 21/22. They are **percentages of the un-deadbanded calibration
range**, not the field the firmware uses to scale the response directly.

Static analysis of `SIMSONN Manager.exe` (`0x465300` and the stock curve/deadband apply
path) shows that changing either slider rewrites the live axis calibration:

```text
span      = old_calib_max - old_calib_min          # +0x08 - +0x06
calib_min = old_calib_min + span * left  / 100     # +0x00
calib_max = old_calib_max - span * right / 100     # +0x04
calib_center = floor((calib_min + calib_max)/2)    # +0x02
```

where `left = +0x22` and `right = +0x23`. The 23-byte `*_pf` payload then carries the new
`calib_min/center/max` and the deadband bytes, which is why the window takes effect
immediately, exactly like a curve edit. Writing only the two bytes is not enough.

Calibration must refresh `old_calib_min/max` with the captured full range, then re-apply
the window to `calib_min/max`; otherwise repeated calibrations compound and the response
range drifts.

---

## 8. Response curve

### 8.1 Storage **[V]**

- 11 signed bytes per axis at **axis `+0x0B..0x15`**.
- X positions are implicit: `0, 10, 20, …, 100 %`.
- The stock preset is a straight line:

```
index :  0   1   2   3   4   5   6   7   8   9  10
value : -100 -80 -60 -40 -20  0  20  40  60  80 100
```

### 8.2 Encoding **[I]**

The values are signed `-100..+100`. The most consistent interpretation with the preset and
the UI is:

```
stored = round(2 * output_percent - 100)      // 0% -> -100, 50% -> 0, 100% -> +100
output_percent = (stored + 100) / 2
```

So the stock "identity" table is exactly `0%..100%` in 10% steps.
If your UI works directly in `0..100`, convert both ways with the formula above and clamp
to `[-100, +100]`.

> Verify with hardware: move one point to +100 / -100 and observe the USB axis.

### 8.3 UI semantics

The stock `PedalCurveDialog` has:
- tabs/buttons **Throttle / Brake / Clutch**;
- an 11-point draggable curve;
- visual-only controls: **Opacity**, **Curve Diameter**;
- points are sent immediately when moved (the code writes the chart points into the config
  axis table and sends `t_pf/b_pf/c_pf`).

"**spline**" is used by the stock chart code for the visual preview. The firmware most likely
interpolates the 11 points **linearly**; use linear interpolation on the device side unless
a capture proves otherwise. **[I]**

### 8.4 Write sequence

For a curve edit on throttle:

1. Read current config (or keep it cached).
2. For axis `i` (and its pair `i+3`):
   - write the 11 bytes at `axis + 0x0B`;
   - leave min/center/max/deadbands unchanged unless also editing them.
3. Build the 23-byte payload from the updated axis record.
4. Send `t_pf` (throttle), `b_pf` (brake) or `c_pf` (clutch).
5. Persist:
   - write the 1084-byte config with CFG1 (§9), or
   - if hardware testing proves `*_pf` is non-volatile, just send `*_pf`.
6. Read the config back and compare the 11 bytes; optionally ask the user to power-cycle.

---

## 9. Persistent configuration (1084-byte blob)

### 9.1 Size and read **[V]**

- Valid config length: **`0x43C` = 1084 bytes**.
- Read it with **report ID 3**, 18 chunks of 62 bytes:

```
host: 03 01
dev : 03 01 <62 bytes>       // chunk 1
host: 03 02
dev : 03 02 <62 bytes>       // chunk 2
...
host: 03 12
dev : 03 12 <62 bytes>       // chunk 18
```

The app stores 18×62 = 1116 bytes, but only the first 1084 are meaningful
(the last chunk is partially padding). Allocate 0x45C bytes if you mimic the stock
buffer exactly.

### 9.2 Layout (important fields)

| Config offset | Field |
|---:|---|
| `0x00` | FirmwareVersion `uint16` |
| `0x02` | FirmwareVersionSub `uint16` |
| `0x04` | DeviceName `char[29]` (NUL-terminated) |
| `0x21` | USBExchange `uint8` |
| `0x40 + i*0x34` | Axis record `i` (see §7.2), `i = 0..7` |
| `0x3EE` | Vid `uint16` (0xDDFD) |
| `0x3F0` | Pid `uint16` (e.g. 0x6011) |

The rest contains button/encoder/LED/shift-register sections. **Do not synthesize it from
scratch**; read the device's current blob, modify only the axis bytes you need, write it back.

### 9.3 Legacy write (report ID 4) **[V]**

```
report 04 <seq> <62 bytes>      seq = 1..18
```

- Byte 0 = 4, byte 1 = chunk number, bytes 2..63 = 62 config bytes.
- Device ACKs with report `04 <seq>`.
- On ACK mismatch the app resends the same chunk.
- Whether the last chunk alone triggers a flash commit is **[?]**. Prefer CFG1 below.

### 9.4 CFG1 write/save (modern path) **[V]**

CFG1 is a report-ID 6 command:

```
byte 0    : 0x06
byte 1..4 : "CFG1"
byte 5    : opcode 1..4
byte 6..7 : 0
byte 8..11: CRC32 (little-endian) — see §9.5
byte 12..13: length or end-offset (little-endian)
byte 14.. : payload
```

Sequence used by `SSCore` when saving:

| Step | Opcode | Fields | Purpose |
|---|---:|---|---|
| 1 | `1` | `[8..11]=CRC32`, `[12..13]=0x043C` | begin transaction |
| 2 | `2` | `[8..11]=CRC32`, `[12..13]=end_offset`, `[14..63]=50 data bytes` | send data, repeat |
| 3 | `3` | `[8..11]=CRC32`, `[12..13]=0` | finalize / verify |
| 4 | `4` | `[8..11]=CRC32`, rest 0 | commit to flash |

Data chunks are **50 bytes**, not 62:
offsets `0, 50, 100, …, 1100` (the stock loop steps until `0x44C`; the last chunk is
partially padding because the valid length is 1084).

Each step waits for a report-ID 6 `"CFG1"` response with the same opcode. The response
carries status/transaction/CRC/length fields; the stock code retries on timeout/mismatch
and treats a CRC/length mismatch as a failed save. If no response, surface "save failed"
and do **not** retry blindly (the stock code warns that an uncertain save may already have
been written).

Before the real save the stock code also sends **op4 with CRC=0** as a capability probe;
if the device rejects it, the app falls back to the legacy path and reports that the
firmware cannot verify saves.

### 9.5 CRC32

The app computes a standard **reflected CRC32** over the 1084-byte config:

- polynomial `0xEDB88320`
- init `0xFFFFFFFF`
- final XOR `0xFFFFFFFF`
- same result as Python `zlib.crc32(config) & 0xFFFFFFFF`

### 9.6 Read-back verification

The stock save path:

1. reads the current raw config (report 3) into a shadow buffer,
2. sends the new config via CFG1,
3. reads it back,
4. compares CRC/length and reports "save verified" / "save failed" / "save uncertain".

Implement the same read-back; it is the only reliable way to know the flash write succeeded.

### 9.7 Human-readable preset (`Default_PlusX`)

`app/env/Default_PlusX` is an INI file that mirrors the binary config:

```ini
[DeviceUsbConfig]
FirmwareVersion=2000
FirmwareVersionSub=2000
DeviceName=SIMSONN Plus X
Vid=ddfd
Pid=6011
USBExchange=2

[AxesConfig_0]
CalibMin=-32767
CalibCenter=0
CalibMax=32767
...
left_deadband_size=5
right_deadband_size=5
...
[AxesCurvesConfig_0]
Point_0=-100
Point_1=-80
...
Point_10=100
```

- Axis sections `0..7` map 1:1 to the 52-byte records at `0x40 + i*0x34`.
- `AxesCurvesConfig_i.Point_j` maps to `axis + 0x0B + j`.
- The file is a **preset**, not the flash image; the app parses it into the 1084-byte blob.
- Plus X preset highlights:
  - axes `0/1/2`: `OutEnabled=0`, internal ADC inputs;
  - axes `3/4/5`: `OutEnabled=1`, `SourceMain=0/1/2`, lights green/red/blue;
  - all axes: identity curve `-100..100`.
- Use this file as the reference for field meaning, but read the real device config before
  writing (it contains per-unit calibration).

---

## 10. DAC / analog output (Advanced dialog)

The Plus X also exposes an analog **0–5 V output** path (for wheelbases that read pedals
analog). The stock `PedalAdvancedDialog` controls it:

- per-pedal output voltage range `0.0 V .. 5.0 V`;
- per-pedal invert;
- per-pedal enable/disable (requires **DAC protocol V3**);
- error text: "Firmware returned error code %1, this setting did not take effect" and
  "Current firmware does not support independent switching (DAC protocol V3 required)".

Protocol commands:

- `read_output` (see §5) — live records used to display the current value.
- `set_outputs` — `ver, seq` + **16-byte payload**:

```
byte 0    flag0 (pedal 0 valid/enabled)
byte 1..2 int16 value_a0
byte 3..4 int16 value_b0
byte 5    flag1
byte 6..7 int16 value_a1
byte 8..9 int16 value_b1
byte 10   flag2
byte 11..12 int16 value_a2
byte 13..14 int16 value_b2
byte 15   global flags (bit0 global, bit1 invert0, bit2 invert1, ...)
```

The stock advanced dialog reads its UI fields into a struct at `dialog+0x98..0xA9` and sends
it. The exact voltage ↔ value scaling is **[?]**; capture the dialog at 0 V, 2.5 V and 5 V
to derive it. `read_offset` / `write_offset` may be used for the zero/span trim.

This is out of scope for calibration/curve, but a complete control panel should expose it.

---

## 11. Firmware update (brief)

`.sfu` files are **not** raw STM32 DFU. Header (0x80 bytes):

```
0x00  "SIMSONN\0..."
0x10  board/product name, e.g. "plusx"
0x20  version, e.g. "2.1.1"
0x30  build id, e.g. "31C7"
0x40  size, e.g. "00009A20"
0x50  sub-version / bootloader version, e.g. "2.0.6"
0x60  build id, e.g. "2BA5"
0x70  size, e.g. "000085C0"
0x80  encrypted/compressed firmware payload
```

Flashing uses a separate HID bootloader path and packet protocol (`Enter to flash mode`,
`Start flash`, CRC16, flasher reports). **Do not implement firmware flashing until the
config/curve protocol is stable and tested.** It is not needed for calibration or curves.

---

## 12. Recreating the control panel

### 12.1 Screen map (matching the stock app)

**Main pedal page** (`PedalSetForm`)

- device name / connection state / firmware version;
- three live bars: throttle, brake, clutch (percent + optional raw);
- status text: `Connected (USB)`, `Disconnected`, `Old version`, anti-piracy warning;
- actions:
  - **Calibrate** → calibration dialog
  - **Curve** → curve dialog
  - **Advanced** → DAC/output dialog
  - **Save** / **Save As** / **Import preset** / **Revert**
  - **Lights** (separate form; out of scope)
- save flow: update config → write CFG1 → show "Saving, please wait" →
  "Save successfully, disconnect and reconnect the device!" or an error.

**Calibration dialog**

- warning: "Make sure all pedals are properly connected, and do not press any pedal
  during this process."
- **Start Calibration**
- live bars for throttle/brake/clutch angle & pressure
- **Finish**, **Close**
- deadzone note (yellow)
- on finish: "Writing the configuration, please wait"
- errors: write timeout / save failed

**Curve dialog**

- **Throttle / Brake / Clutch** tabs
- 11-point editable curve (x = 0..100%)
- **Opacity**, **Curve Diameter** (visual only)
- apply live on drag, persist on close/save

**Advanced dialog**

- per-pedal **Output Voltage Range** 0.0–5.0 V
- **Current Value**
- **Invert**, **Switch** (enable)
- **Save**
- firmware error-code message; DAC V3 requirement message.

### 12.2 State machine

```
DISCONNECTED
  └─ open HID (VID 0xddfd, PID 0x6011) ──► OPEN
OPEN
  ├─ read_sig / version  ──► check compatibility
  ├─ read_config (report 3) ──► CONFIG_LOADED
  └─ start live poll (read_output) ──► READY
READY
  ├─ Calibrate ──► CALIBRATING (record min/max)
  ├─ Curve ──► CURVE_EDIT (update axis table + *_pf)
  └─ Save ──► SAVING (CFG1 op1..4) ──► VERIFY (read back + CRC)
CALIBRATING
  └─ Finish ──► apply axis records ──► *_pf ──► SAVING
SAVING
  ├─ success ──► prompt reconnect ──► READY (after re-enumeration)
  └─ timeout/fail ──► show error, keep old config, do not loop-retry
```

### 12.3 Data model

```c
struct axis {
    int16_t calib_min;
    int16_t calib_center;
    int16_t calib_max;
    int16_t old_calib_min;
    int16_t old_calib_max;
    uint8_t flags;          // bit0 out, bit1 invert, bit2 centered, ...
    int8_t  curve[11];
    uint8_t resolution_channel;
    uint8_t deadband_dyn;
    int8_t  source_main;
    uint8_t source_second_offset;
    int8_t  button1, button2, button3;
    uint8_t divider, i2c;
    uint8_t button_types;
    uint8_t prescaler;
    uint8_t pad;
    uint8_t left_deadband;
    uint8_t right_deadband;
    uint32_t color1, color2;
    uint8_t light_model, brightness, speed, control, abs, tc, sync;
    uint8_t pad2;
}; // 52 bytes
```

Config blob:

```c
struct pedal_config {
    uint8_t header[0x40];
    struct axis axes[8];
    uint8_t rest[0x43C - 0x40 - 8*0x34];
};
```

### 12.4 Calibration pseudo-code

```python
def finish_calibration(dev, samples):
    cfg = read_config(dev)                 # report 3, 1084 bytes

    for pedal in (0, 1, 2):
        lo = robust_min(samples[pedal])
        hi = robust_max(samples[pedal])
        if hi - lo < 200:                  # sanity
            raise CalibrationError("pedal %d did not move" % pedal)
        center = (lo + hi) // 2

        for axis in (pedal, pedal + 3):    # raw + output pair
            a = 0x40 + axis * 0x34
            put_i16(cfg, a + 0x00, lo)
            put_i16(cfg, a + 0x02, center)
            put_i16(cfg, a + 0x04, hi)
            put_i16(cfg, a + 0x06, lo)
            put_i16(cfg, a + 0x08, hi)

        send_pf(dev, pedal, cfg)           # t_pf / b_pf / c_pf
    save_config_cfg1(dev, cfg)             # op1..4
    verify_by_readback(dev, cfg)
```

### 12.5 Curve pseudo-code

```python
def apply_curve(dev, cfg, pedal, points_0_100):
    # points_0_100: 11 floats 0..100
    raw = [clamp(round(2*p - 100), -100, 100) for p in points_0_100]

    for axis in (pedal, pedal + 3):
        a = 0x40 + axis * 0x34
        cfg[a + 0x0B : a + 0x16] = bytes(x & 0xFF for x in raw)

    send_pf(dev, pedal, cfg)               # t_pf / b_pf / c_pf
    # persist on Save/close:
    save_config_cfg1(dev, cfg)
```

### 12.6 `send_pf`

```python
def send_pf(dev, pedal, cfg, seq):
    axis = pedal                          # or pedal+3 if your UI edits outputs
    a = 0x40 + axis * 0x34
    payload = (
        bytes((x & 0xFF) for x in cfg[a+0x0B:a+0x16]) +   # 11 curve bytes
        cfg[a+0x06:a+0x08] +                              # old min
        cfg[a+0x08:a+0x0A] +                              # old max
        cfg[a+0x00:a+0x02] +                              # new min
        cfg[a+0x02:a+0x04] +                              # center
        cfg[a+0x04:a+0x06] +                              # new max
        cfg[a+0x22:a+0x24]                                # left/right deadband
    )
    assert len(payload) == 23
    name = (b"t_pf", b"b_pf", b"c_pf")[pedal]
    pkt = bytearray(64)
    pkt[0] = 0x06
    pkt[1:1+len(name)] = name
    pkt[1+len(name):1+len(name)+23] = payload
    dev.write(pkt)
```

### 12.7 Reference Python skeleton (hidapi)

```python
import hid, struct, time, zlib

VID = 0xDDFD
PID_PLUS_X = 0x6011
PEDAL_ID = 0x5008
CFG_LEN = 0x43C

def open_pedal():
    for d in hid.enumerate(VID, 0):
        if d["product_id"] != PID_PLUS_X:
            continue
        dev = hid.device()
        dev.open_path(d["path"])
        dev.set_nonblocking(1)
        return dev
    raise RuntimeError("Plus X not found")

def read_report(dev, timeout_ms=1000):
    end = time.time() + timeout_ms / 1000
    while time.time() < end:
        r = dev.read(64, timeout_ms)
        if r:
            return bytes(r)
    return None

def cmd(dev, name: bytes, payload: bytes = b""):
    pkt = bytearray(64)
    pkt[0] = 0x06
    pkt[1:1+len(name)] = name
    pkt[1+len(name):1+len(name)+len(payload)] = payload
    dev.write(pkt)

def read_output(dev, seq):
    pkt = bytearray(64)
    pkt[0] = 0x06
    pkt[1:12] = b"read_output"
    pkt[12] = 3          # version
    pkt[13] = seq & 0xFF
    dev.write(pkt)
    r = read_report(dev)
    if not r or r[0] != 0x06 or r[1:4] != b"OUT":
        raise RuntimeError("bad OUT reply")
    if r[5] != (seq & 0xFF):
        raise RuntimeError("sequence mismatch")
    if r[6] != 0:
        raise RuntimeError("device status %d" % r[6])
    out = []
    for i in range(3):
        o = 7 + 5*i
        a, = struct.unpack_from("<h", r, o)
        flag = r[o+2]
        b, = struct.unpack_from("<h", r, o+3)
        out.append((a, flag, b))
    return out

def read_config(dev):
    buf = bytearray()
    seq = 1
    dev.write(bytes([0x03, seq]))
    while seq <= 18:
        r = read_report(dev)
        if not r or r[0] != 0x03:
            continue
        if r[1] != seq:
            continue
        buf += r[2:64]
        seq += 1
        if seq <= 18:
            dev.write(bytes([0x03, seq]))
    return bytes(buf[:CFG_LEN])

def cfg1_frame(op, crc=0, end=0, payload=b""):
    p = bytearray(64)
    p[0] = 0x06
    p[1:5] = b"CFG1"
    p[5] = op
    struct.pack_into("<I", p, 8, crc)
    struct.pack_into("<H", p, 12, end)
    p[14:14+len(payload)] = payload
    return bytes(p)

def cfg1_xfer(dev, op, crc, end=0, payload=b""):
    dev.write(cfg1_frame(op, crc, end, payload))
    r = read_report(dev)
    if not r or r[0] != 0x06 or r[1:5] != b"CFG1" or r[5] != op:
        raise RuntimeError("CFG1 op %d failed" % op)
    return r

def save_config_cfg1(dev, cfg):
    assert len(cfg) == CFG_LEN
    crc = zlib.crc32(cfg) & 0xFFFFFFFF
    cfg1_xfer(dev, 1, crc, CFG_LEN)
    for off in range(0, CFG_LEN, 50):
        chunk = cfg[off:off+50]
        cfg1_xfer(dev, 2, crc, min(off + 50, CFG_LEN), chunk)
    cfg1_xfer(dev, 3, crc, 0)
    cfg1_xfer(dev, 4, crc, 0)
```

> The skeleton is intentionally minimal. Add serialization, timeouts, retries, and the
> read-back verification described above. `hidapi` on Windows wants the report ID as the
> first byte; on macOS/Linux the same convention applies for numbered reports.

### 12.8 Safety rules for a new app

1. **Read before write.** Never construct the 1084-byte config from the preset alone.
2. Back up the full config to a file on first connect.
3. Modify only the axis bytes you understand; preserve all other bytes.
4. After a save, read back and compare; if the CRC/length differs, tell the user not to
   power-cycle until they confirm.
5. Do not auto-retry a save that timed out — the stock app warns that it may already have
   been written.
6. Keep one HID writer; sequence numbers must not interleave.
7. Test on a bench pedal, not a race rig.

---

## 13. Hardware verification checklist (do this next)

Capture with **USBPcap + Wireshark** on Windows (or `hidraw`/`usbmon` on Linux) while using
the stock app. Record:

1. **Enumeration/open** — which HID interface/path is opened; report descriptor; report IDs.
2. **Connect** — exact `read_sig` / version exchange and reply bytes.
3. **Idle live poll** — `read_output` cadence, version byte, sequence numbers, OUT records.
4. **Calibration start** — what changes in polling; which values are displayed.
5. **Calibration finish** — axis offsets written, `*_pf` frames, full CFG1 sequence
   (op1/op2/op3/op4), status replies.
6. **Curve move** — capture `t_pf` for a known 11-point curve. Confirm the 23-byte payload
   offsets and whether the device replies.
7. **Curve save** — capture CFG1 and confirm the curve bytes at axis+0x0B in the 1084-byte blob.
8. **Power cycle** — does the curve/calibration persist after `*_pf` alone?
   If not, CFG1 save is mandatory.
9. **Axis pair** — change only axis 0 curve vs only axis 3 curve; observe the USB output to
   learn which slot the firmware uses for throttle.
10. **Value semantics** — with a slow press, log both 16-bit fields per record and map them
    to angle/pressure and raw/calibrated.
11. **Encoding** — set one curve point to +100 and -100, observe the output percentage to
    confirm `stored = 2*pct - 100`.
12. **CFG1 status** — note the success/error codes in the op4 reply so your app can report
    them accurately.

### Known unknowns

- Exact `*_pf` reply header and whether it is an ACK or a 23-byte echo.
- Whether `*_pf` alone commits to flash.
- Exact meaning of OUT `value_a` vs `value_b` on Plus X.
- Whether the curve is applied on the raw axis (`0/1/2`) or output axis (`3/4/5`).
- CFG1 op4 response status/error code mapping.
- DAC voltage ↔ `set_outputs` value scaling.
- Whether report ID 5 is used for anything (no use seen in SSCore).

---

## Appendix A — quick offset reference

```
1084-byte config (0x43C)
  0x000  FirmwareVersion u16
  0x002  FirmwareVersionSub u16
  0x004  DeviceName char[29]
  0x021  USBExchange u8
  0x040  axis[0]  (52 bytes)
  0x074  axis[1]
  0x0A8  axis[2]
  0x0DC  axis[3]
  0x110  axis[4]
  0x144  axis[5]
  0x178  axis[6]
  0x1AC  axis[7] (unused/default slot)
  0x1E0  buttons/encoders/...
  0x3EE  Vid u16
  0x3F0  Pid u16
  0x43C  end

Axis (52 bytes)
  +0x00 calib_min i16
  +0x02 calib_center i16
  +0x04 calib_max i16
  +0x06 old_calib_min i16
  +0x08 old_calib_max i16
  +0x0A flags u8
  +0x0B curve[11] i8
  +0x16 resolution/channel u8
  +0x17 deadband/dyn u8
  +0x18 source_main i8
  +0x19 source_second/offset u8
  +0x1A button1 i8
  +0x1B button2 i8
  +0x1C button3 i8
  +0x1D divider u8
  +0x1E i2c_address u8
  +0x1F button_types u8
  +0x20 prescaler u8
  +0x21 pad
  +0x22 left_deadband u8
  +0x23 right_deadband u8
  +0x24 color1 u32
  +0x28 color2 u32
  +0x2C light_model u8
  +0x2D brightness u8
  +0x2E speed u8
  +0x2F light_control u8
  +0x30 light_abs u8
  +0x31 light_tc u8
  +0x32 light_sync u8
  +0x33 pad
```

## Appendix B — Plus X preset excerpt (`Default_PlusX`)

```ini
[DeviceUsbConfig]
FirmwareVersion=2000
FirmwareVersionSub=2000
DeviceName=SIMSONN Plus X
Vid=ddfd
Pid=6011
USBExchange=2

[AxesConfig_0]
CalibMin=-32767
CalibCenter=0
CalibMax=32767
IsCentered=0
OutEnabled=0
Inverted=0
Function=0
Filter=2
Resolution=15
Channel=0
DeadbandSize=0
DynDeadbandEnabled=0
SourceMain=-1
SourceSecond=0
OffsetAngle=0
Divider=50
I2cAddress=72
Prescaler=100
left_deadband_size=5
right_deadband_size=5
old_calib_min=-32767
old_calib_max=32767
color_1=65280
color_2=16711680
light_model=3
color_brightness=50
color_speed=10
light_control=1

[AxesCurvesConfig_0]
Point_0=-100
Point_1=-80
Point_2=-60
Point_3=-40
Point_4=-20
Point_5=0
Point_6=20
Point_7=40
Point_8=60
Point_9=80
Point_10=100

[AxesConfig_3]     ; throttle output
OutEnabled=1
SourceMain=0
...
[AxesConfig_4]     ; brake output
OutEnabled=1
SourceMain=1
...
[AxesConfig_5]     ; clutch output
OutEnabled=1
SourceMain=2
...
```

## Appendix C — constants

```
VID               0xDDFD
Plus X PID        0x6011
Pedal class ID    0x5008
Report size       64
Config length     0x43C (1084)
Config chunks     18 × 62 (report 3/4)
CFG1 data chunk   50 bytes
CRC32 poly        0xEDB88320 (reflected, zlib)
Curve points      11, int8, -100..+100
Curve storage     axis + 0x0B
Axis stride       0x34 (52)
Axis base         0x40
```

## Appendix D — how this was derived (reproducible)

```bash
# 1. unpack the Inno Setup installer
brew install innoextract
innoextract SIMSONNManager-2.2.0.exe -d extracted

# 2. inspect the Qt/MinGW binaries
file "extracted/app/bin/SIMSONN Manager.exe" extracted/app/bin/SSCore.dll
strings -n 5 extracted/app/bin/SSCore.dll | less

# 3. disassemble / decompile
brew install radare2
r2 -e bin.relocs.apply=true -A extracted/app/bin/SSCore.dll

# 4. function boundaries on x64 are in .pdata
#    (RUNTIME_FUNCTION: begin/end/unwind RVAs, 12 bytes each)
```

Key cross-checks used:

- `SSCore::handBrakeConfig()/pedalConfig()/gearConfig()/hGearConfig()` return fixed
  global addresses; the per-PID dispatch in `HidDevice` maps `0x5008` and `0x6010..0x6019`
  to the pedal config.
- `SSCore::saveDeviceConfigToFile` reads the axis fields at `+0x40 + i*0x34`; the key
  strings (`CalibMin`, `Point_`, `left_deadband_size`, …) identify each field.
- `SIMSONN Manager.exe` contains `t_pf` / `b_pf` / `c_pf` and the 23-byte packing code
  around `0x465300`.
- `SSCore.dll` contains the HID builders (`fcn.62ed6850`, `fcn.62ed69c0`), the OUT parser
  (`fcn.62edf850`), the legacy config transfer (`fcn.62ed70f0`, `fcn.62eda5d0`), and the
  CFG1 transfer (`fcn.62ecb640`, `fcn.62ecaf10`).
- `app/env/Default_PlusX` is the authoritative field-name/order reference for the preset.

No code from the stock application is redistributed here; the document only describes
the wire format and data layout for interoperability.
