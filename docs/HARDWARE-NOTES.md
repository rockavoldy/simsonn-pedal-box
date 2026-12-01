# Hardware notes / open questions

This file tracks the items the protocol document marks as inferred (`[I]`) or unknown (`[?]`). The app deliberately does not hide them.

Update this file with the date, firmware, PID and the observed result when you test on real hardware. Attach the matching `trace.jsonl` / diagnostic ZIP to the issue.

## Status table

| # | Question | Status | How to test | Result |
|---:|---|---|---|---|
| 1 | Which `read_output` field is angle vs pressure on the Plus X? | **Open** | Slow press, log both A and B, compare spans and which one continues at the mechanical stop | — |
| 2 | Does `*_pf` alone survive a power cycle? | **Open** | Apply curve with `*_pf`, do not save, power-cycle, re-read config and observe output | — |
| 3 | Does the curve apply to axis `i`, `i+3`, or both? | **Open** | Set a distinctive curve on axis 0 only, then axis 3 only; observe HID output | — |
| 4 | What is the exact `*_pf` reply? | **Open** | Enable `--trace`, move a curve point, inspect the first report-6 frame after `t_pf` | — |
| 5 | What do CFG1 op4 status bytes mean? | **Open** | Trace a successful save and a deliberately failed save | — |
| 6 | What unit is the left/right deadband byte? | **Resolved** | Static analysis of `SIMSONN Manager.exe` | Percent. The byte is stored, but the response comes from rewriting `calib_min/max` from `old_calib_min/max`. |
| 7 | Is `center = (min+max)/2` correct for the load cell? | **Open** | Calibrate, then compare rest output before/after | — |
| 8 | Does the Plus X need axis 7 initialised to `0x7FFF/0xFF`? | **Open** | Compare stock app save vs this app save in the config diff | — |
| 9 | Is report ID 5 used? | **Open** | Full trace of stock app connect/calibrate/save | — |

## Observed on a real Plus X (2026-11-15)

Device: `SIMSONN Plus X`, VID `0xddfd`, PID `0x6011`, serial `56744C9C3300`,
firmware `8464` (`0x2110`), sub `518` (`0x0206`), signature `SG1010`.

- Two vendor HID interfaces were present:
  - `MI_01` usage page `0xFF00`, usage 1 — control/config channel.
  - `MI_00` generic desktop usage page 1, usage 4 (Joystick).
- `read_sig` and all 18 config chunks succeeded on `MI_01`.
- `read_output` with protocol version **3** was sent repeatedly and received
  **zero replies**. The stock `SSCore.dll` contains
  `vout protocol downgrade to V2, retry read_output`.
- Config: raw axes `0/1/2` had the unused sentinel calibration
  (`32767/32767/32767`, `SourceMain=-1`, `OutEnabled=0`). Output axes `3/4/5`
  were enabled with real calibration:
  - axis 3: `-3973..19712`, deadbands `6/8`
  - axis 4: `-19837..-12590`, deadbands `8/15`
  - axis 5: default range (appears unused, likely a 2-pedal set)
- This is why the app now uses the **output axes** for live percentages,
  calibration, curve and deadband edits, and why it writes those slots first.
- The output axes' `old_calib_min/max` differ from the current min/max, so they
  are the **previous** calibration, not a copy of the new one. The app leaves
  old min/max untouched.
- Negative load-cell centers are floored (e.g. `(-19837 + -12590) / 2 = -16214`),
  so calibration uses floor division, not truncation toward zero.
- Both pedals on this rig are load-cell (pressure) sensors, so all three sources
  default to `Pressure (B)`.

### MI_00 live joystick interface (confirmed by sniff)

A 10-second `pedalctl sniff` capture showed MI_00 streaming report ID `01`
every ~2 ms with 7 bytes:

```
01  XX XX  YY YY  ZZ ZZ
    X=int16   Y=int16   Z=int16
```

- X and Y moved with the two pedals; Z stayed constant (unused clutch).
- At rest X/Y were around `-32767`; pressing moved an axis to `+32767`.
- Sample axes:

```
X=-32767  Y=32491  Z=-20973   # one pedal pressed
X=-32767  Y=-32767 Z=-20973   # released
X=+32767  Y=-32767 Z=-20973   # other pedal pressed
```

The app now opens MI_00 in addition to MI_01. It prefers vendor
`read_output` when the values are changing, but after three static vendor
samples (or a vendor timeout) it switches to the joystick axes. **Debug →
Live source** shows `vendor` or `joystick`.

The `read_output` version fallback and joystick fallback were added from this
data. Hardware confirmation of V2 vendor replies is still pending; MI_00 is
the usable live path on this unit.

## Notes from this implementation

- The app writes calibration to **both** paired slots (`0` and `3`, `1` and `4`, `2` and `5`), matching the stock calibration pseudo-code and the `read_raw` trace. Curve/deadband edits go to the output slot (`3/4/5`) first, with the raw slot as an optional write. The observed stock config had raw axes at a sentinel on an earlier unit, but the 2026-11-15 trace shows a calibration on only one slot can leave the live joystick unchanged or resting away from 0%.
- Axis 7 is **not** touched by default. The stock app’s `0x7FFF/0xFF` initialisation is documented but its necessity is unconfirmed.
- `*_pf` is sent before CFG1 on save. A missing `*_pf` reply is not treated as a failure because the reply format is unknown.
- Firmware `SG1010` (Plus X 2.1.10) ignores CFG1 op1. The app recognizes the signature at connect and goes straight to the legacy report-4 writer, so the first save no longer spends 1.5 s timing out. The legacy read-back is byte-identical (verified against the 19:17 diagnostic export).
- The response-window UI treats the deadband bytes as percent: `leftDeadband = start`, `rightDeadband = 100 − end`. Static analysis of `SIMSONN Manager.exe` shows the stock writer also rewrites the axis calibration from `old_calib_min/max`: `calibMin = oldMin + span*start/100`, `calibMax = oldMax - span*(100-end)/100`. The deadband bytes alone do not change the response; the calibration rewrite is what the controller applies through `*_pf`.
- The MI_00 Generic Desktop joystick is a normalized fallback. On this unit vendor `read_output` (MI_01) only returns `OK`, never `OUT`, for every version 3/2/1/0. The app now probes `read_raw` next: its reply is `06 'O' 'K'` followed by three little-endian int16 values at offsets 3/5/7, which are the raw pedal values. If `read_raw` also fails, the joystick is used.
- Calibration pins whichever source is live at Start (raw when available, otherwise joystick), so a capture never mixes raw and normalized samples. A failed read during a capture is reported and retried on the same source; it never falls back to another one.
- MI_00 streams a report every ~2 ms, and the OS queues them (hidapi asks Windows for 64 input buffers; macOS keeps 30). Reading one report per poll therefore returned data ~130 ms old on Windows, longer than the old 100 ms calibration settle window, so the first "rest" samples still carried the pre-reset calibration (typically `-32767`) and poisoned the captured minimum. The joystick reader now drains the queue and returns the newest report, the settle window is 300 ms, and min/max/rest come only from 3-sample medians.
- The `*_pf` reply is `06 'O' 'K' 00…` (seen in the 2026-11-15 trace), the same prefix as a `read_raw` reply. `read_raw` now discards any queued input before sending.
- The MI_00 joystick is the device's **final** output: the 2026-11-15 trace shows it already normalized to `-32767..32767` after a correct axis calibration. It must not be mapped through the stored raw calibration again. `Live()` now shows joystick values directly and only applies the raw calibration/window/curve to `raw`/`vendor` samples. Mapping the joystick twice made a real 5k–10k sensor range look like it covered the full travel.
- The same trace shows the failure mode the full-range reset is meant to prevent: when the old calibration is narrower than the sensor, the device clamps the joystick at `±32767`, the app records that clipped range, and writes a too-wide calibration. Captures with a span near the full int16 range are now flagged `suspect` and are not applied.
- Calibration now refreshes `old_calib_min/max`, briefly resets both the raw
  (`0/1/2`) and output (`3/4/5`) slots to the full `-32767..32767` range, and
  bypasses the curve/window before sampling. Every capture starts from the same
  reference, repeated calibrations do not compound, and sampled travel is not
  warped by the current curve or window.
- Calibration also captures travel **direction**. The first sample after the
  settle window is treated as the resting position; if it sits in the upper half
  of the captured range the pedal is flagged `inverted` and the axis `Inverted`
  flag (`flags & 0x02`) is set so the lower count maps to "pressed". Whether the
  firmware honours this flag on the main joystick output (or only on the DAC
  path) is **[?]** — confirm with a slow press on an inverted load cell, before
  and after a save + reconnect. The flag is carried in the config blob, not the
  `*_pf` payload, so it only takes effect after a flash save and reconnect.
- The app never writes a config synthesized from `Default_PlusX`; the simulator uses a synthetic blob only.

## Capture checklist (stock app)

Use USBPcap + Wireshark (Windows) or `usbmon` (Linux) while doing:

1. Connect.
2. Idle live poll.
3. Calibration start → press → finish.
4. Curve move.
5. Save.
6. Power-cycle and reconnect.
7. Repeat a save with the pedal unplugged mid-write (if safe) to capture the error path.

Keep captures short and label them with firmware/PID.

## Useful observations to record in the ZIP

- `read_sig` reply string.
- Firmware version at config `0x000` / `0x002`.
- PID at config `0x3F0`.
- `read_output` cadence and sequence wrap.
- The full 1084-byte config before/after save.
- Report descriptor.
