import "./style.css";
import { JSONStream } from "@wailsio/runtime";
import * as Service from "../bindings/simsonn-pedal-box/pedalservice";
import type {
    AxisInfo,
    CalibrationResult,
    LiveFrame,
    LivePedal,
    SessionState,
    SaveResult,
    TraceRecord,
} from "../bindings/simsonn-pedal-box/internal/pedal/models";

const PEDALS = [
    { name: "Throttle", key: "throttle", axis: "3 · source 0" },
    { name: "Brake", key: "brake", axis: "4 · source 1" },
    { name: "Clutch", key: "clutch", axis: "5 · source 2" },
] as const;

const IDENTITY = [0, 10, 20, 30, 40, 50, 60, 70, 80, 90, 100];

const PAGE = {
    dashboard: ["Pedals", "Live input, response curve and deadzone."],
    calibrate: ["Calibrate", "Capture the real travel of each pedal."],
    debug: ["Debug", "Device details, USB trace, raw commands and config bytes."],
} as const;

// SVG plot geometry (viewBox 0 0 520 420).
const PAD = 40, PW = 440, PH = 340;
const sx = (pct: number) => PAD + (pct / 100) * PW;
const sy = (pct: number) => PAD + (1 - pct / 100) * PH;

const half = (v: number) => Math.round(v * 2) / 2;
const PRESETS: Record<string, number[]> = {
    linear: IDENTITY,
    progressive: IDENTITY.map((x) => half(100 * (x / 100) ** 2)),
    aggressive: IDENTITY.map((x) => half(100 * (1 - (1 - x / 100) ** 2))),
    "s-curve": IDENTITY.map((x) => { const t = x / 100; return half(100 * (3 * t * t - 2 * t * t * t)); }),
};

function byId<T extends HTMLElement = HTMLElement>(id: string): T {
    return document.getElementById(id) as T;
}

function esc(value: unknown): string {
    return String(value ?? "").replace(/[&<>"']/g, (c) => ({
        "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;",
    }[c] as string));
}

function clamp(v: number, lo: number, hi: number): number {
    return Math.max(lo, Math.min(hi, v));
}

function fmtHex(v: number | undefined): string {
    if (v === undefined || v === null || Number.isNaN(v)) return "—";
    return "0x" + v.toString(16).toUpperCase().padStart(4, "0");
}

function fmtCrc(v: number | undefined): string {
    if (v === undefined || v === null || Number.isNaN(v)) return "—";
    return "0x" + (v >>> 0).toString(16).toUpperCase().padStart(8, "0");
}

let state: SessionState | null = null;
let live: LiveFrame | null = null;
let activeTab: keyof typeof PAGE = "dashboard";
let curvePedal = 0;
let curvePoints = [...IDENTITY];
let curveDragging = false;
let curveHoldUntil = 0;
let windowStart = 0;
let windowEnd = 100;
let windowDragging = false;
let windowHoldUntil = 0;
let sourcesKey = "";
let calibResults: CalibrationResult[] | null = null;
let calibStartedAt = 0;
let stateInFlight = false;
let traceRows: TraceRecord[] = [];
let lastDebugRefresh = 0;
let toastTimer: number | undefined;
let liveStream: any = null;
let simulatorEnabled = false;
let debugEnabled = false;

function axisFor(p: number): AxisInfo {
    // The stock app calibrates the output axes (3/4/5); raw axes 0/1/2 often
    // keep the 0x7FFF "unused" sentinel on the Plus X.
    const a = state?.config?.axes?.[p + 3] ?? state?.config?.axes?.[p];
    if (a) return a;
    return {
        index: p, role: "", calibMin: -32767, calibCenter: 0, calibMax: 32767,
        oldCalibMin: -32767, oldCalibMax: 32767, flags: 0, outEnabled: false,
        inverted: false, centered: false, function: 0, filter: 0,
        curve: [...IDENTITY], curvePercent: [...IDENTITY], resolution: 0, channel: 0,
        deadbandSize: 0, dynDeadband: false, sourceMain: -1, sourceSecond: 0,
        offsetAngle: 0, leftDeadband: 0, rightDeadband: 0, lightModel: 0,
        brightness: 0, lightSpeed: 0, lightControl: 0, rawHex: "",
    } as AxisInfo;
}

function liveFor(p: number): LivePedal {
    return live?.pedals?.[p] ?? {
        a: 0, b: 0, flag: 0, source: "angle", rawPercent: 0, outPercent: 0,
    };
}

function isConnected(): boolean {
    return !!state?.connected;
}

function toast(message: string, kind: "ok" | "error" | "warn" = "ok"): void {
    const el = byId("toast");
    el.textContent = message;
    el.className = `toast is-visible ${kind}`;
    window.clearTimeout(toastTimer);
    toastTimer = window.setTimeout(() => {
        el.className = "toast";
    }, kind === "error" ? 7000 : 4200);
}

function errorText(err: unknown): string {
    if (typeof err === "string") return err;
    if (err instanceof Error) return err.message;
    try {
        return JSON.stringify(err);
    } catch {
        return String(err);
    }
}

async function guard<T>(fn: () => Promise<T>, success?: string): Promise<T | undefined> {
    try {
        const result = await fn();
        if (success) toast(success);
        return result;
    } catch (err) {
        toast(errorText(err), "error");
        return undefined;
    }
}

/* ------------------------------------------------------------------ */
/* Rendering                                                           */
/* ------------------------------------------------------------------ */

function render(): void {
    renderShell();
    renderPedalCards();
    renderCalibration();
    renderWindow();
    renderCurve();
    if (activeTab === "debug") renderDebug();
    updateLive();
}

function renderShell(): void {
    const connected = isConnected();
    const sim = !!state?.simulator;
    const busy = !!state?.busy;
    const dot = byId("conn-dot");
    dot.className = "status-dot" + (connected ? (sim ? " sim" : " online") : "");
    byId("conn-label").textContent = connected
        ? (sim ? "Simulator connected" : "Connected (USB)")
        : "Not connected";

    const info = state?.info;
    byId("device-mini").textContent = connected
        ? `${info?.product || "SIMSONN Plus X"} · fw ${state?.config?.firmwareVersion ?? "—"}`
        : "Connect the pedal to begin.";

    byId("sim-badge").classList.toggle("hidden", !sim);
    const simToggle = byId<HTMLInputElement>("sim-toggle");
    simToggle.closest(".switch")?.classList.toggle("hidden", !simulatorEnabled || connected);
    if (connected) simToggle.checked = sim;

    byId("connect-btn").classList.toggle("hidden", connected);
    byId("disconnect-btn").classList.toggle("hidden", !connected);
    byId<HTMLButtonElement>("disconnect-btn").disabled = busy;

    const dirty = connected && !!state?.dirty;
    byId("pending").classList.toggle("hidden", !dirty);
    byId("save-btn").classList.toggle("hidden", !connected);
    byId<HTMLButtonElement>("save-btn").disabled = !dirty || busy;
    byId<HTMLButtonElement>("revert-btn").disabled = busy;
    renderPending();

    const [title, subtitle] = PAGE[activeTab];
    byId("page-title").textContent = title;
    byId("page-subtitle").textContent = subtitle;
}

function renderPending(): void {
    const diff = state?.diff ?? [];
    const fields = new Set(diff.map((d) => d.field.replace(/\[\d+\]$/, "")));
    const label = byId("pending-label");
    label.textContent = fields.size
        ? `${fields.size} unsaved change${fields.size === 1 ? "" : "s"}`
        : "Unsaved changes";
    label.title = fields.size
        ? `${diff.length} bytes changed:\n${[...fields].join("\n")}`
        : "";
}

function buildPedalCards(): void {
    const wrap = byId("pedal-cards");
    wrap.innerHTML = PEDALS.map((pedal, i) => `
        <button class="pedal-card ${pedal.key}" data-pedal="${i}" role="tab" title="Edit ${pedal.name} · axis ${pedal.axis}">
            <div class="pedal-head">
                <div class="pedal-name"><span class="pedal-dot"></span>${pedal.name}</div>
                <span class="pedal-edit">Editing</span>
            </div>
            <div class="pedal-value"><strong id="pct-${i}">0</strong><span>%</span></div>
            <div class="bar">
                <div class="bar-dead left" id="dead-left-${i}"></div>
                <div class="bar-dead right" id="dead-right-${i}"></div>
                <div class="bar-fill" id="bar-${i}"></div>
                <div class="bar-out" id="outmark-${i}"></div>
            </div>
            <div class="pedal-raw">
                <span>travel <b id="raw-travel-${i}">0%</b></span>
                <span>A <b id="raw-a-${i}">0</b></span>
                <span>B <b id="raw-b-${i}">0</b></span>
            </div>
        </button>`).join("");
    wrap.querySelectorAll<HTMLButtonElement>(".pedal-card").forEach((card) => {
        card.addEventListener("click", () => selectPedal(Number(card.dataset.pedal)));
    });
}

function renderPedalCards(): void {
    for (let i = 0; i < PEDALS.length; i++) {
        const card = document.querySelector<HTMLElement>(`.pedal-card[data-pedal="${i}"]`);
        card?.classList.toggle("is-selected", i === curvePedal);
        card?.setAttribute("aria-selected", String(i === curvePedal));
        if (i === curvePedal) continue; // the editor keeps the selected pedal in sync
        const a = axisFor(i);
        byId(`dead-left-${i}`).style.width = `${clamp(a.leftDeadband, 0, 100)}%`;
        byId(`dead-right-${i}`).style.width = `${clamp(a.rightDeadband, 0, 100)}%`;
    }
}

function selectPedal(p: number): void {
    if (p === curvePedal) return;
    curvePedal = p;
    curveHoldUntil = 0;
    windowHoldUntil = 0;
    renderPedalCards();
    renderWindow();
    renderCurve();
    updateLive();
}

function updateLive(): void {
    for (let i = 0; i < PEDALS.length; i++) {
        const pct = document.getElementById(`pct-${i}`);
        if (!pct) continue;
        const l = liveFor(i);
        const raw = clamp(l.rawPercent ?? 0, 0, 100);
        const out = clamp(l.outPercent ?? 0, 0, 100);
        pct.textContent = String(Math.round(out));
        byId(`bar-${i}`).style.width = `${raw}%`;
        byId(`outmark-${i}`).style.left = `${out}%`;
        byId(`raw-travel-${i}`).textContent = `${Math.round(raw)}%`;
        byId(`raw-a-${i}`).textContent = String(l.a ?? 0);
        byId(`raw-b-${i}`).textContent = String(l.b ?? 0);
        const srcA = document.getElementById(`src-a-${i}`);
        const srcB = document.getElementById(`src-b-${i}`);
        if (srcA) srcA.textContent = String(l.a ?? 0);
        if (srcB) srcB.textContent = String(l.b ?? 0);
    }
    updateLiveMarker();
}

// The joystick source reports the device's own output, so pedal travel is
// unknown; only the output level can be drawn. Otherwise the marker sits on
// the locally computed response, so it follows edits before they reach the
// device.
function updateLiveMarker(): void {
    const dot = document.getElementById("live-dot");
    if (!dot) return;
    const gx = byId("live-x");
    const gy = byId("live-y");
    const connected = isConnected();
    const l = liveFor(curvePedal);
    const joystick = state?.info?.liveSource === "joystick";
    const raw = clamp(l.rawPercent ?? 0, 0, 100);
    const out = joystick
        ? clamp(l.outPercent ?? 0, 0, 100)
        : curveAtPoints(curvePoints, windowedRaw(raw, windowStart, windowEnd));
    dot.classList.toggle("hidden", !connected || joystick);
    gx.classList.toggle("hidden", !connected || joystick);
    gy.classList.toggle("hidden", !connected);
    dot.setAttribute("cx", String(sx(raw)));
    dot.setAttribute("cy", String(sy(out)));
    gx.setAttribute("x1", String(sx(raw)));
    gx.setAttribute("x2", String(sx(raw)));
    gy.setAttribute("y1", String(sy(out)));
    gy.setAttribute("y2", String(sy(out)));
}

function renderCalibration(): void {
    const running = !!state?.calibrating;
    const captured = !running && !!calibResults;
    const busy = !!state?.busy;
    const step = running ? 1 : captured ? 2 : 0;

    byId("cal-state-pill").textContent = running ? "Recording" : captured ? "Captured" : "Idle";
    byId("cal-state-pill").classList.toggle("live", running);
    document.querySelectorAll<HTMLElement>("#cal-steps li").forEach((li) => {
        const n = Number(li.dataset.step);
        li.classList.toggle("is-active", n === step);
        li.classList.toggle("is-done", n < step);
    });

    const start = byId<HTMLButtonElement>("cal-start-btn");
    start.classList.toggle("hidden", running);
    start.textContent = captured ? "Start over" : "Start";
    start.className = `btn ${captured ? "ghost" : "primary"}${running ? " hidden" : ""}`;
    start.disabled = !isConnected() || busy;
    byId("cal-finish-btn").classList.toggle("hidden", !running);
    byId("cal-apply-btn").classList.toggle("hidden", !captured);
    byId<HTMLButtonElement>("cal-apply-btn").disabled = busy;
    byId("cal-cancel-btn").classList.toggle("hidden", !running && !captured);
    byId("cal-cancel-btn").textContent = captured ? "Discard" : "Cancel";

    const status = byId("cal-status");
    if (running) {
        const elapsed = calibStartedAt ? (Date.now() - calibStartedAt) / 1000 : 0;
        const samples = state?.calibrationSamples ?? [0, 0, 0];
        status.textContent = `Recording ${elapsed.toFixed(1)} s · ${samples.join(" / ")} samples`;
    } else if (!captured) {
        status.textContent = isConnected()
            ? "Keep every pedal released for the first 0.3 s after Start; that is used as the resting position."
            : "Connect the pedal to calibrate.";
    } else {
        status.textContent = "";
    }

    renderSources();

    const results = byId("cal-results");
    results.classList.toggle("hidden", !captured);
    if (!captured || !calibResults) return;
    const head = `<div class="result-row header">
        <span>Pedal</span><span>min</span><span>centre</span><span>max</span>
        <span>span</span><span>A / B span</span><span>status</span></div>`;
    const body = calibResults.map((r) => {
        const idx = Number(r.pedal);
        const pedal = PEDALS[idx] ?? PEDALS[0];
        const src = Number(r.source) === 1 ? "pressure" : "angle";
        const statusText = r.suspect ? "suspect" : !r.moved ? "not moved"
            : r.directionUnknown ? "moved · direction?" : r.inverted ? "inverted" : "moved";
        const statusClass = r.suspect || !r.moved ? "bad" : r.directionUnknown ? "warn" : "ok";
        const title = [r.warning, r.inverted ? "inverted sensor (count decreases when pressed)" : "", "source: " + src]
            .filter(Boolean).join(" · ");
        return `<div class="result-row">
            <span class="name"><span class="pedal-dot" style="background:var(--${pedal.key})"></span>${pedal.name}</span>
            <span class="num">${r.min}</span>
            <span class="num">${r.center}</span>
            <span class="num">${r.max}</span>
            <span class="num">${r.span}</span>
            <span class="num">${r.angleSpan} / ${r.pressureSpan}</span>
            <span class="${statusClass}" title="${esc(title)}">${statusText}</span>
        </div>`;
    }).join("");
    const warning = (calibResults.find((r) => r.suspect) ?? calibResults.find((r) => r.moved && r.warning))?.warning;
    results.innerHTML = head + body
        + (warning ? `<p class="hint warn-text">${esc(warning)}</p>` : "")
        + `<p class="hint">Values are raw sensor counts; a span well below 32767 is normal. Pedals that did not move are left unchanged.</p>`;
}

function renderSources(): void {
    const sources = byId("cal-sources");
    const nextSourcesKey = (state?.sources ?? [0, 1, 0]).join(",");
    if (nextSourcesKey === sourcesKey || document.activeElement?.closest("#cal-sources")) return;
    sourcesKey = nextSourcesKey;
    sources.innerHTML = PEDALS.map((pedal, i) => {
        const src = state?.sources?.[i] ?? 0;
        const selected = src === 1 ? "pressure" : src === 2 ? "auto" : "angle";
        const opt = (v: string, label: string) =>
            `<option value="${v}" ${selected === v ? "selected" : ""}>${label}</option>`;
        return `<div class="source-row">
            <div class="name"><span class="pedal-dot" style="background:var(--${pedal.key})"></span>${pedal.name}</div>
            <div class="source-live">A <span id="src-a-${i}">0</span> · B <span id="src-b-${i}">0</span></div>
            <select class="input" data-source="${i}">
                ${opt("angle", "Angle (A)")}${opt("pressure", "Pressure (B)")}${opt("auto", "Auto-detect")}
            </select>
        </div>`;
    }).join("");
    sources.querySelectorAll<HTMLSelectElement>("select[data-source]").forEach((sel) => {
        sel.addEventListener("change", async () => {
            const idx = Number(sel.dataset.source);
            await guard(() => Service.SetSource(idx, sel.value), `${PEDALS[idx].name} source: ${sel.value}`);
            sourcesKey = "";
            sel.blur();
            await refreshState();
        });
    });
}

function renderWindow(): void {
    const a = axisFor(curvePedal);
    let start = clamp(a.leftDeadband, 0, 100);
    let end = 100 - clamp(a.rightDeadband, 0, 100);
    if (end <= start) {
        start = 0;
        end = 100;
    }
    if (!windowDragging && Date.now() >= windowHoldUntil) {
        windowStart = start;
        windowEnd = end;
    }
    updateWindowUI();
}

function updateWindowUI(): void {
    const start = clamp(windowStart, 0, 100);
    const end = clamp(windowEnd, 0, 100);
    const left = byId("dual-left");
    const right = byId("dual-right");
    left.style.left = `${start}%`;
    right.style.left = `${end}%`;
    left.setAttribute("aria-valuenow", String(start));
    right.setAttribute("aria-valuenow", String(end));
    const leftVal = byId("dual-left-val");
    const rightVal = byId("dual-right-val");
    leftVal.style.left = `${start}%`;
    rightVal.style.left = `${end}%`;
    leftVal.textContent = `${start}%`;
    rightVal.textContent = `${end}%`;
    const fill = byId("dual-fill");
    fill.style.left = `${start}%`;
    fill.style.width = `${Math.max(0, end - start)}%`;

    const startInput = byId<HTMLInputElement>("window-start-input");
    const endInput = byId<HTMLInputElement>("window-end-input");
    if (document.activeElement !== startInput) startInput.value = String(start);
    if (document.activeElement !== endInput) endInput.value = String(end);

    // Deadzone shading on the chart and on the selected pedal's card.
    const deadLeft = byId("curve-dead-left");
    const deadRight = byId("curve-dead-right");
    deadLeft.setAttribute("x", String(PAD));
    deadLeft.setAttribute("y", String(PAD));
    deadLeft.setAttribute("height", String(PH));
    deadLeft.setAttribute("width", String((start / 100) * PW));
    deadRight.setAttribute("x", String(sx(end)));
    deadRight.setAttribute("y", String(PAD));
    deadRight.setAttribute("height", String(PH));
    deadRight.setAttribute("width", String(((100 - end) / 100) * PW));
    const dl = document.getElementById(`dead-left-${curvePedal}`);
    const dr = document.getElementById(`dead-right-${curvePedal}`);
    if (dl) dl.style.width = `${start}%`;
    if (dr) dr.style.width = `${100 - end}%`;

    updateCurveResponse();
    updateLiveMarker();
}

function beginWindowDrag(side: "left" | "right", ev: PointerEvent): void {
    ev.preventDefault();
    windowDragging = true;
    const range = byId("dual-range");
    const move = (e: PointerEvent) => {
        const rect = range.getBoundingClientRect();
        const pct = clamp(Math.round(((e.clientX - rect.left) / rect.width) * 100), 0, 100);
        if (side === "left") {
            windowStart = Math.min(pct, windowEnd - 1);
        } else {
            windowEnd = Math.max(pct, windowStart + 1);
        }
        updateWindowUI();
    };
    const up = async () => {
        window.removeEventListener("pointermove", move);
        windowDragging = false;
        windowHoldUntil = Date.now() + 1200;
        await commitWindow();
    };
    window.addEventListener("pointermove", move);
    window.addEventListener("pointerup", up, { once: true });
}

async function commitWindow(): Promise<void> {
    if (!isConnected()) return;
    const both = byId<HTMLInputElement>("curve-both").checked;
    const liveApply = byId<HTMLInputElement>("curve-live").checked;
    await guard(async () => {
        await Service.SetDeadbandWindow(curvePedal, windowStart, windowEnd, both);
        if (liveApply) await Service.ApplyLive(curvePedal);
    });
    await refreshState();
}

function curveAtPoints(points: number[], x: number): number {
    const pos = clamp(x, 0, 100) / 10;
    const i = Math.floor(pos);
    if (i >= points.length - 1) return points[points.length - 1];
    return points[i] + (points[i + 1] - points[i]) * (pos - i);
}

function windowedRaw(raw: number, start: number, end: number): number {
    if (end <= start) return 0;
    return clamp(((raw - start) / (end - start)) * 100, 0, 100);
}

function updateCurveResponse(): void {
    const el = document.getElementById("curve-response");
    if (!el) return;
    const start = clamp(windowStart, 0, 100);
    const end = clamp(windowEnd, 0, 100);
    const flat = start === 0 && end === 100;
    el.classList.toggle("hidden", flat);
    if (flat) return;
    const pts: string[] = [];
    for (let raw = 0; raw <= 100; raw++) {
        pts.push(`${sx(raw)},${sy(curveAtPoints(curvePoints, windowedRaw(raw, start, end)))}`);
    }
    el.setAttribute("points", pts.join(" "));
}

function buildCurveChart(): void {
    let grid = "";
    for (let i = 0; i <= 10; i++) {
        const gx = sx(i * 10), gy = sy(i * 10);
        grid += `<line class="curve-grid-line" x1="${gx}" y1="${PAD}" x2="${gx}" y2="${PAD + PH}"/>`;
        grid += `<line class="curve-grid-line" x1="${PAD}" y1="${gy}" x2="${PAD + PW}" y2="${gy}"/>`;
        grid += `<text class="curve-grid-label" x="${gx}" y="${PAD + PH + 18}" text-anchor="middle">${i * 10}</text>`;
        grid += `<text class="curve-grid-label" x="${PAD - 10}" y="${gy + 4}" text-anchor="end">${i * 10}</text>`;
    }
    byId("curve-grid").innerHTML = grid;
    byId("curve-points").innerHTML = IDENTITY.map((x, i) =>
        `<circle class="curve-point" data-index="${i}" cx="${sx(x)}" cy="${sy(x)}" r="6"/>`).join("");

    // Grab the nearest point anywhere in its column, not only on the 6 px dot.
    const svg = byId("curve-svg") as unknown as SVGSVGElement;
    svg.addEventListener("pointerdown", (ev) => {
        const rect = svg.getBoundingClientRect();
        const vx = ((ev.clientX - rect.left) / rect.width) * 520;
        const vy = ((ev.clientY - rect.top) / rect.height) * 420;
        if (vx < PAD - 16 || vx > PAD + PW + 16 || vy < PAD - 16 || vy > PAD + PH + 16) return;
        ev.preventDefault();
        const index = clamp(Math.round(((vx - PAD) / PW) * 10), 0, 10);
        startCurveDrag(svg, index, ev);
    });
}

function drawCurve(): void {
    const line = curvePoints.map((v, i) => `${sx(i * 10)},${sy(v)}`).join(" ");
    byId("curve-line").setAttribute("points", line);
    const area = curvePoints.map((v, i) => `${sx(i * 10)} ${sy(v)}`).join(" L ");
    byId("curve-area").setAttribute("d", `M ${sx(0)} ${PAD + PH} L ${area} L ${sx(100)} ${PAD + PH} Z`);
    document.querySelectorAll<SVGCircleElement>("#curve-points .curve-point").forEach((c, i) => {
        c.setAttribute("cy", String(sy(curvePoints[i])));
    });
    updateCurveResponse();
    updateLiveMarker();
    byId("curve-raw").textContent = `stored ${curvePoints.map((v) => Math.round(v * 2 - 100)).join(",")}`;
    document.querySelectorAll<HTMLButtonElement>("#curve-presets .preset").forEach((btn) => {
        const preset = PRESETS[btn.dataset.preset ?? ""];
        btn.classList.toggle("is-active", !!preset && preset.every((v, i) => Math.abs(v - curvePoints[i]) < 0.6));
    });
}

function renderCurve(): void {
    const pedal = PEDALS[curvePedal];
    const card = byId("curve-card");
    card.className = `card curve-card ${pedal.key}`;
    byId("curve-title").textContent = pedal.name;

    const axisInvert = byId<HTMLInputElement>("axis-invert");
    if (document.activeElement !== axisInvert) axisInvert.checked = !!axisFor(curvePedal).inverted;
    const disabled = !isConnected();
    card.closest(".editor")?.classList.toggle("is-disabled", disabled);

    if (curveDragging) return;
    if (Date.now() > curveHoldUntil) {
        const stored = axisFor(curvePedal).curvePercent;
        if (stored && stored.length === 11) {
            curvePoints = stored.map((v) => Math.round(v * 10) / 10);
        }
    }
    drawCurve();
}

function startCurveDrag(svg: SVGSVGElement, index: number, ev: PointerEvent): void {
    curveDragging = true;
    const circle = svg.querySelector<SVGCircleElement>(`circle[data-index="${index}"]`);
    circle?.classList.add("is-dragging");
    const tip = byId("curve-tip");
    const tipText = tip.querySelector("text")!;
    tip.classList.remove("hidden");

    const move = (e: PointerEvent) => {
        const rect = svg.getBoundingClientRect();
        const vy = ((e.clientY - rect.top) / rect.height) * 420;
        const value = Math.round(clamp((1 - (vy - PAD) / PH) * 100, 0, 100));
        curvePoints[index] = value;
        drawCurve();
        const tx = clamp(sx(index * 10) - 32, PAD, PAD + PW - 64);
        const ty = sy(value) - 34 < 2 ? sy(value) + 12 : sy(value) - 34;
        tip.setAttribute("transform", `translate(${tx} ${ty})`);
        tipText.textContent = `${index * 10}% → ${value}%`;
    };
    const up = async () => {
        window.removeEventListener("pointermove", move);
        curveDragging = false;
        curveHoldUntil = Date.now() + 1200;
        circle?.classList.remove("is-dragging");
        tip.classList.add("hidden");
        await applyCurve();
    };
    window.addEventListener("pointermove", move);
    window.addEventListener("pointerup", up, { once: true });
    move(ev);
}

async function setCurve(points: number[]): Promise<void> {
    curvePoints = [...points];
    curveHoldUntil = Date.now() + 1200;
    drawCurve();
    await applyCurve();
}

async function applyCurve(): Promise<void> {
    if (!isConnected()) return;
    const both = byId<HTMLInputElement>("curve-both").checked;
    const liveApply = byId<HTMLInputElement>("curve-live").checked;
    await guard(async () => {
        await Service.SetCurve(curvePedal, curvePoints, both);
        if (liveApply) await Service.ApplyLive(curvePedal);
    });
    await refreshState();
}

/* ------------------------------------------------------------------ */
/* Debug                                                               */
/* ------------------------------------------------------------------ */

function renderDebug(): void {
    const info = state?.info;
    byId("debug-crc").textContent = fmtCrc(state?.config?.crc32);
    const rows: Array<[string, string]> = [
        ["App", "Pedal Box"],
        ["Device", info?.deviceName || "—"],
        ["PID / VID", `${fmtHex(info?.pid)} / ${fmtHex(info?.vid)}`],
        ["Firmware", `${state?.config?.firmwareVersion ?? "—"} / ${state?.config?.firmwareSub ?? "—"}`],
        ["Signature", info?.signature || "—"],
        ["Live source", info?.liveSource || "—"],
        ["Path", info?.path || "—"],
        ["Usage page", fmtHex(info?.usagePage)],
        ["Serial", info?.serial || "—"],
        ["Config CRC", fmtCrc(state?.config?.crc32)],
        ["Backup", state?.backupPath || "—"],
        ["Live protocol", state?.last?.version ? `v${state.last.version}` : "—"],
        ["Trace frames", String(state?.traceCount ?? 0)],
        ["Last error", state?.lastError || "—"],
    ];
    byId("debug-info").innerHTML = rows.map(([k, v]) =>
        `<div><dt>${k}</dt><dd>${esc(v)}</dd></div>`).join("");

    const simPanel = byId("sim-panel");
    simPanel.classList.toggle("hidden", !simulatorEnabled || !state?.simulator);
    if (state?.simulator) renderSimPanel();
    renderSimFault();
    renderTrace();
    void refreshConfigHex();
}

function renderSimPanel(): void {
    const wrap = byId("sim-sliders");
    if (wrap.querySelector(".sim-slider")) return;
    wrap.innerHTML = PEDALS.map((pedal, i) => `
        <div class="slider-group sim-slider" style="margin-bottom:10px">
            <label style="width:70px;color:var(--muted);font-size:11px">${pedal.name}</label>
            <input id="sim-pedal-${i}" type="range" min="0" max="100" value="0"/>
            <output id="sim-pedal-out-${i}">0%</output>
        </div>`).join("");
    for (let i = 0; i < PEDALS.length; i++) {
        const input = byId<HTMLInputElement>(`sim-pedal-${i}`);
        input.addEventListener("input", async () => {
            byId(`sim-pedal-out-${i}`).textContent = `${input.value}%`;
            await guard(() => Service.SimSetPedal(i, Number(input.value) / 100));
        });
    }
}

async function renderSimFault(): Promise<void> {
    if (!state?.simulator) return;
    const sel = byId<HTMLSelectElement>("sim-fault");
    if (!sel.options.length) return;
    const fault = await guard(() => Service.SimFault());
    if (typeof fault === "string") sel.value = fault;
}

async function refreshTrace(): Promise<void> {
    const rows = await guard(() => Service.Trace(250));
    if (Array.isArray(rows)) {
        traceRows = rows;
        renderTrace();
    }
}

function renderTrace(): void {
    const filter = (byId<HTMLInputElement>("trace-filter").value || "").toLowerCase();
    const body = document.querySelector("#trace-table tbody")!;
    const rows = traceRows.filter((r) => {
        if (!filter) return true;
        return `${r.cmd ?? ""} ${r.hex} ${r.dir}`.toLowerCase().includes(filter);
    }).slice(-160).reverse();
    if (!rows.length) {
        body.innerHTML = `<tr><td colspan="6" class="muted">No matching frames.</td></tr>`;
        return;
    }
    body.innerHTML = rows.map((r) => `<tr>
        <td class="muted">${esc((r.time || "").split("T")[1]?.replace("Z", "").slice(0, 12) || "")}</td>
        <td class="dir-${esc(r.dir)}">${esc(r.dir)}</td>
        <td>${esc(r.cmd || "—")}</td>
        <td class="num">${r.seq ?? "—"}</td>
        <td class="num">${r.len}</td>
        <td class="hex" title="${esc(r.hex)}">${esc(r.hex)}</td>
    </tr>`).join("");
}

async function refreshConfigHex(): Promise<void> {
    if (Date.now() - lastDebugRefresh < 1200) return;
    lastDebugRefresh = Date.now();
    const hex = await guard(() => Service.ConfigHex());
    if (typeof hex === "string") byId("config-hex").textContent = hex || "—";
}

/* ------------------------------------------------------------------ */
/* Actions                                                             */
/* ------------------------------------------------------------------ */

async function refreshState(): Promise<void> {
    if (stateInFlight) return;
    stateInFlight = true;
    try {
        const next = await Service.State();
        if (next) {
            state = next;
            render();
        }
    } catch {
        // The app may still be starting; the next poll will retry.
    } finally {
        stateInFlight = false;
    }
}

async function connect(): Promise<void> {
    const sim = byId<HTMLInputElement>("sim-toggle").checked;
    const btn = byId<HTMLButtonElement>("connect-btn");
    btn.disabled = true;
    btn.textContent = "Connecting…";
    try {
        const next = await Service.Connect(sim, "", "");
        state = next;
        toast(sim ? "Simulator connected" : "Pedal connected");
        await refreshState();
    } catch (err) {
        toast(errorText(err), "error");
    } finally {
        btn.disabled = false;
        btn.textContent = "Connect";
    }
}

async function disconnect(): Promise<void> {
    await guard(() => Service.Disconnect(), "Disconnected");
    state = null;
    live = null;
    calibResults = null;
    render();
}

async function save(): Promise<void> {
    const btn = byId<HTMLButtonElement>("save-btn");
    btn.disabled = true;
    btn.textContent = "Saving…";
    try {
        const res = await Service.Save();
        showSaveResult(res);
        await refreshState();
    } catch (err) {
        toast(errorText(err), "error");
        await refreshState();
    } finally {
        btn.textContent = "Save to pedal";
        renderShell();
    }
}

function showSaveResult(res: SaveResult): void {
    const warn = res.warnings?.length ? ` Note: ${res.warnings.join(" · ")}` : "";
    if (res.verified && !res.uncertain) {
        const via = res.legacy ? "legacy writer" : "CFG1";
        toast(`Saved via ${via} and verified (CRC ${fmtCrc(res.crc)}). Disconnect and reconnect the pedal.${warn}`, "ok");
    } else if (res.uncertain) {
        toast(`Save is uncertain. Do not retry blindly. Reload from the device and check the config.${warn}`, "warn");
    } else {
        toast(`Save failed: ${res.error || "verification mismatch"}${warn}`, "error");
    }
}

async function startCalibration(): Promise<void> {
    calibResults = null;
    calibStartedAt = Date.now();
    const ok = await guard(() => Service.StartCalibration());
    if (ok !== undefined) {
        await refreshState();
    }
}

async function finishCalibration(): Promise<void> {
    const res = await guard(() => Service.FinishCalibration());
    if (Array.isArray(res)) {
        calibResults = res;
                await refreshState();
    }
}

async function applyCalibration(): Promise<void> {
    if (!calibResults) return;
    // Calibration always writes both paired slots (raw 0/1/2 + output 3/4/5),
    // like the stock app. The live joystick path may follow either slot
    // depending on firmware, so writing only the output slot is not reliable.
    const both = true;
    const suspect = calibResults.filter((r) => r.suspect).length;
    const applied = await guard(() => Service.ApplyCalibration(calibResults!, both));
    if (applied === undefined) return;
    if (!applied) {
        toast("No pedal moved enough to calibrate.", "warn");
        return;
    }
    if (suspect > 0) {
        toast(`${suspect} pedal(s) had a clipped capture and were not applied. Re-run calibration for them.`, "warn");
    }
    const res = await guard(() => Service.Save());
    if (res) showSaveResult(res);
    calibResults = null;
    await refreshState();
}

async function cancelCalibration(): Promise<void> {
    await guard(() => Service.CancelCalibration(), "Calibration cancelled");
    calibResults = null;
    await refreshState();
}

function switchTab(tab: keyof typeof PAGE): void {
    if (tab === "debug" && !debugEnabled) tab = "dashboard";
    activeTab = tab;
    document.querySelectorAll(".nav-item").forEach((btn) => {
        btn.classList.toggle("is-active", (btn as HTMLElement).dataset.tab === tab);
    });
    document.querySelectorAll(".view").forEach((view) => {
        view.classList.toggle("is-active", view.id === `view-${tab}`);
    });
    renderShell();
    if (tab === "debug") {
        renderDebug();
        void refreshTrace();
    }
    if (tab === "dashboard") render();
}

/* ------------------------------------------------------------------ */
/* Wiring                                                              */
/* ------------------------------------------------------------------ */

document.querySelectorAll<HTMLElement>(".nav-item").forEach((btn) => {
    btn.addEventListener("click", () => switchTab((btn.dataset.tab as keyof typeof PAGE) || "dashboard"));
});

byId("connect-btn").addEventListener("click", () => void connect());
byId("disconnect-btn").addEventListener("click", () => void disconnect());
byId("save-btn").addEventListener("click", () => void save());
byId("revert-btn").addEventListener("click", async () => {
    await guard(async () => Service.Revert(), "Pending changes reverted");
    await refreshState();
});
byId("cal-start-btn").addEventListener("click", () => void startCalibration());
byId("cal-finish-btn").addEventListener("click", () => void finishCalibration());
byId("cal-apply-btn").addEventListener("click", () => void applyCalibration());
byId("cal-cancel-btn").addEventListener("click", () => void cancelCalibration());

byId("dual-left").addEventListener("pointerdown", (ev) => beginWindowDrag("left", ev as PointerEvent));
byId("dual-right").addEventListener("pointerdown", (ev) => beginWindowDrag("right", ev as PointerEvent));

async function readWindowInputs(): Promise<void> {
    let start = Number(byId<HTMLInputElement>("window-start-input").value);
    let end = Number(byId<HTMLInputElement>("window-end-input").value);
    if (!Number.isFinite(start)) start = windowStart;
    if (!Number.isFinite(end)) end = windowEnd;
    start = clamp(Math.round(start), 0, 99);
    end = clamp(Math.round(end), 1, 100);
    if (start >= end) {
        toast("The deadzone start must be below the end.", "warn");
        updateWindowUI();
        return;
    }
    windowStart = start;
    windowEnd = end;
    windowHoldUntil = Date.now() + 1200;
    updateWindowUI();
    await commitWindow();
}
byId("window-start-input").addEventListener("change", () => void readWindowInputs());
byId("window-end-input").addEventListener("change", () => void readWindowInputs());

function adjustWindow(side: "left" | "right", delta: number): void {
    if (side === "left") {
        windowStart = clamp(windowStart + delta, 0, windowEnd - 1);
    } else {
        windowEnd = clamp(windowEnd + delta, windowStart + 1, 100);
    }
    windowHoldUntil = Date.now() + 1200;
    updateWindowUI();
    void commitWindow();
}
for (const [id, side] of [["dual-left", "left"], ["dual-right", "right"]] as const) {
    byId(id).addEventListener("keydown", (ev) => {
        const e = ev as KeyboardEvent;
        if (e.key === "ArrowLeft" || e.key === "ArrowDown") {
            e.preventDefault();
            adjustWindow(side === "left" ? "left" : "right", -1);
        } else if (e.key === "ArrowRight" || e.key === "ArrowUp") {
            e.preventDefault();
            adjustWindow(side === "left" ? "left" : "right", 1);
        }
    });
}
document.querySelectorAll<HTMLButtonElement>("#curve-presets .preset").forEach((btn) => {
    btn.addEventListener("click", () => void setCurve(PRESETS[btn.dataset.preset ?? "linear"] ?? IDENTITY));
});
byId("curve-invert").addEventListener("click", () =>
    void setCurve(curvePoints.map((v) => Math.round((100 - v) * 10) / 10)));
byId<HTMLInputElement>("axis-invert").addEventListener("change", async (ev) => {
    const inverted = (ev.target as HTMLInputElement).checked;
    const both = byId<HTMLInputElement>("curve-both").checked;
    await guard(
        () => Service.SetInverted(curvePedal, inverted, both),
        `${PEDALS[curvePedal].name} direction ${inverted ? "reversed" : "normal"}. Save and reconnect to apply on the device.`,
    );
    await refreshState();
});
byId("curve-export").addEventListener("click", async () => {
    try {
        await navigator.clipboard.writeText(JSON.stringify({ pedal: curvePedal, points: curvePoints }, null, 2));
        toast("Curve points copied as JSON");
    } catch {
        toast("Clipboard is not available", "error");
    }
});

byId("debug-dump").addEventListener("click", async () => {
    const path = await guard(() => Service.ExportDiagnostics(), "Diagnostic ZIP written");
    if (path) toast(`Diagnostics: ${path}`, "ok");
});
byId("debug-backup").addEventListener("click", async () => {
    const path = await guard(() => Service.BackupNow(), "Backup written");
    if (path) toast(`Backup: ${path}`, "ok");
});
byId("debug-legacy").addEventListener("click", async () => {
    if (!window.confirm("Write the pending config with the legacy report-4 writer? A backup is taken first.")) return;
    const res = await guard(() => Service.SaveLegacy());
    if (res) showSaveResult(res);
    await refreshState();
});
byId("debug-reload").addEventListener("click", async () => {
    await guard(() => Service.Reload(), "Configuration reloaded from the device");
    calibResults = null;
    await refreshState();
});
byId("trace-refresh").addEventListener("click", () => void refreshTrace());
byId("trace-filter").addEventListener("input", () => renderTrace());

byId("raw-send").addEventListener("click", async () => {
    const report = Number(byId<HTMLInputElement>("raw-report").value);
    const timeout = Number(byId<HTMLInputElement>("raw-timeout").value);
    const payload = byId<HTMLInputElement>("raw-payload").value.trim();
    const out = byId("raw-output");
    out.textContent = "Sending…";
    try {
        const reply = await Service.RawCommand(report, payload, timeout);
        out.textContent = reply || "(empty reply)";
    } catch (err) {
        out.textContent = errorText(err);
        toast(errorText(err), "error");
    }
});

byId<HTMLInputElement>("sim-auto").addEventListener("change", async (ev) => {
    const on = (ev.target as HTMLInputElement).checked;
    await guard(() => Service.SimSetAuto(on), on ? "Simulator auto sweep on" : "Simulator auto sweep off");
});
byId<HTMLSelectElement>("sim-fault").addEventListener("change", async (ev) => {
    const fault = (ev.target as HTMLSelectElement).value;
    await guard(() => Service.SimSetFault(fault), fault ? `Simulator fault: ${fault}` : "Simulator fault cleared");
});

function startLiveStream(): void {
    try {
        liveStream?.close?.();
    } catch {
        // ignore
    }
    liveStream = JSONStream("live");
    liveStream.onmessage = (ev: MessageEvent) => {
        if (ev.data && typeof ev.data === "object") {
            live = ev.data as LiveFrame;
            updateLive();
        }
    };
    liveStream.onclose = () => {
        liveStream = null;
        window.setTimeout(startLiveStream, 1500);
    };
    liveStream.onerror = () => {
        // onclose will handle the retry.
    };
}

async function initFeatures(): Promise<void> {
    try {
        simulatorEnabled = await Service.SimulatorEnabled();
    } catch {
        simulatorEnabled = false;
    }
    if (!simulatorEnabled) {
        byId("sim-panel").classList.add("hidden");
    }
    try {
        debugEnabled = await Service.DebugEnabled();
    } catch {
        debugEnabled = false;
    }
    // The Debug tab starts hidden in the markup so release builds never flash it.
    byId("nav-debug").classList.toggle("hidden", !debugEnabled);
    if (!debugEnabled && activeTab === "debug") switchTab("dashboard");
    renderShell();
}

buildPedalCards();
buildCurveChart();
render();
void initFeatures();
startLiveStream();
void refreshState();
window.setInterval(() => void refreshState(), 600);
window.setInterval(() => {
    if (activeTab === "debug") {
        void refreshTrace();
        void refreshConfigHex();
    }
    if (state?.calibrating) renderCalibration();
}, 1200);
