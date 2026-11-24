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
    dashboard: ["Dashboard", "Live pedal values, connection state and pending writes."],
    calibrate: ["Calibrate", "Capture the real travel of each pedal and apply it to the device."],
    curve: ["Response curve", "Shape the 11-point response curve for each pedal."],
    debug: ["Debug", "USB trace, raw commands, config bytes and diagnostic export."],
} as const;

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
    renderConnection();
    renderPending();
    renderCalibration();
    renderWindow();
    renderCurve();
    if (activeTab === "debug") renderDebug();
    updateLive();
}

function renderShell(): void {
    const connected = isConnected();
    const sim = !!state?.simulator;
    const dot = byId("conn-dot");
    dot.className = "status-dot" + (connected ? (sim ? " sim" : " online") : "");
    byId("conn-label").textContent = connected
        ? (sim ? "Simulator connected" : "Connected (USB)")
        : "Not connected";

    const info = state?.info;
    byId("device-mini").textContent = connected
        ? `${info?.product || "SIMSONN Plus X"} · PID ${fmtHex(info?.pid)} · ${info?.path || ""}`
        : "Connect the pedal to begin.";

    byId("sim-badge").className = "sim-badge" + (sim ? "" : " hidden");
    const simToggle = byId<HTMLInputElement>("sim-toggle");
    simToggle.closest(".switch")?.classList.toggle("hidden", !simulatorEnabled);
    if (connected) simToggle.checked = sim;

    byId("connect-btn").classList.toggle("hidden", connected);
    byId("disconnect-btn").classList.toggle("hidden", !connected);
    byId<HTMLButtonElement>("disconnect-btn").disabled = !!state?.busy;
    byId<HTMLButtonElement>("save-btn").disabled = !connected || !state?.dirty || !!state?.busy;
    byId<HTMLButtonElement>("revert-btn").disabled = !connected || !state?.dirty || !!state?.busy;

    const [title, subtitle] = PAGE[activeTab];
    byId("page-title").textContent = title;
    byId("page-subtitle").textContent = subtitle;
}

function renderPedalCards(): void {
    const wrap = byId("pedal-cards");
    wrap.innerHTML = PEDALS.map((pedal, i) => {
        const a = axisFor(i);
        const left = clamp(a.leftDeadband, 0, 100);
        const right = clamp(a.rightDeadband, 0, 100);
        return `
        <article class="pedal-card ${pedal.key}">
            <div class="pedal-head">
                <div class="pedal-name"><span class="pedal-dot"></span>${pedal.name}</div>
                <span class="pedal-axis">axis ${pedal.axis}</span>
            </div>
            <div class="pedal-value"><strong id="pct-${i}">0</strong><span>% travel</span></div>
            <div class="bar" title="Yellow = deadzone preview">
                <div class="bar-dead left" id="dead-left-${i}" style="width:${left}%"></div>
                <div class="bar-dead right" id="dead-right-${i}" style="width:${right}%"></div>
                <div class="bar-fill" id="bar-${i}" style="width:0%"></div>
                <div class="bar-out" id="outmark-${i}" style="left:0%"></div>
            </div>
            <dl class="pedal-stats">
                <div class="stat"><dt>angle (A)</dt><dd id="raw-a-${i}">0</dd></div>
                <div class="stat"><dt>pressure (B)</dt><dd id="raw-b-${i}">0</dd></div>
                <div class="stat"><dt>curve out</dt><dd id="raw-out-${i}">0%</dd></div>
                <div class="stat"><dt>source · flag</dt><dd id="raw-src-${i}">angle · 0</dd></div>
            </dl>
        </article>`;
    }).join("");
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
        byId(`raw-a-${i}`).textContent = String(l.a ?? 0);
        byId(`raw-b-${i}`).textContent = String(l.b ?? 0);
        byId(`raw-out-${i}`).textContent = `${out.toFixed(1)}%`;
        byId(`raw-src-${i}`).textContent = `${l.source ?? "angle"} · ${l.flag ?? 0}`;
        const srcA = document.getElementById(`src-a-${i}`);
        const srcB = document.getElementById(`src-b-${i}`);
        if (srcA) srcA.textContent = String(l.a ?? 0);
        if (srcB) srcB.textContent = String(l.b ?? 0);
    }
}

function renderConnection(): void {
    const info = state?.info;
    const cfg = state?.config;
    byId("dash-fw").textContent = info
        ? `fw ${cfg?.firmwareVersion ?? "—"} / ${cfg?.firmwareSub ?? "—"}`
        : "—";
    const rows: Array<[string, string]> = [
        ["Device", info?.deviceName || info?.product || "—"],
        ["Interface", info?.path || "—"],
        ["VID / PID", `${fmtHex(info?.vid)} / ${fmtHex(info?.pid)}`],
        ["Serial", info?.serial || "—"],
        ["Signature", info?.signature || "—"],
        ["Live source", info?.liveSource || "—"],
        ["Config CRC", fmtCrc(cfg?.crc32)],
        ["Backup", state?.backupPath || "—"],
    ];
    byId("connection-details").innerHTML = rows.map(([k, v]) =>
        `<div><dt>${k}</dt><dd>${esc(v)}</dd></div>`).join("");
}

function renderPending(): void {
    const diff = state?.diff ?? [];
    const summary = byId("pending-summary");
    if (!diff.length) {
        summary.textContent = "No pending changes.";
        return;
    }
    const groups = new Map<string, number>();
    for (const d of diff) {
        const key = d.field.replace(/\[\d+\]$/, "");
        groups.set(key, (groups.get(key) ?? 0) + 1);
    }
    const list = [...groups.entries()].slice(0, 10)
        .map(([field, count]) => `<li><span>${esc(field)}</span><b>${count} B</b></li>`).join("");
    summary.innerHTML = `<strong>${diff.length} bytes</strong> changed in ${groups.size} field${groups.size === 1 ? "" : "s"}.
        <ul class="diff-list">${list}</ul>`;
}

function renderCalibration(): void {
    const running = !!state?.calibrating;
    byId("cal-state-pill").textContent = running ? "Recording" : (calibResults ? "Captured" : "Idle");
    byId<HTMLButtonElement>("cal-start-btn").disabled = !isConnected() || running || !!state?.busy;
    byId<HTMLButtonElement>("cal-finish-btn").disabled = !running;
    byId<HTMLButtonElement>("cal-cancel-btn").disabled = !running;
    byId<HTMLButtonElement>("cal-apply-btn").disabled = !calibResults || !!state?.busy;

    const steps = document.querySelectorAll<HTMLElement>(".step");
    steps.forEach((step, idx) => {
        step.classList.toggle("is-active", running && idx === 1);
        step.classList.toggle("is-done", !running && !!calibResults);
    });

    if (running) {
        const elapsed = calibStartedAt ? (Date.now() - calibStartedAt) / 1000 : 0;
        const samples = state?.calibrationSamples ?? [0, 0, 0];
        const source = state?.info?.liveSource || "—";
        byId("cal-status").textContent =
            `Recording ${elapsed.toFixed(1)}s · samples ${samples.join(" / ")} · source ${source}. ` +
            "Axis is at full range. Press every pedal to a comfortable maximum, then Finish.";
    } else if (calibResults) {
        byId("cal-status").textContent = "Capture complete. Review the values, then apply and save.";
    } else {
        byId("cal-status").textContent =
            "The sampled axis is temporarily set to full range (-32767..32767), with the curve and window bypassed. The first 100 ms are ignored; press every pedal smoothly to a comfortable maximum, then click Finish. Captured min/max are raw sensor counts, so a span smaller than 32767 is normal.";
    }

    const sources = byId("cal-sources");
    const nextSourcesKey = (state?.sources ?? [0, 1, 0]).join(",");
    if (nextSourcesKey !== sourcesKey && !document.activeElement?.closest("#cal-sources")) {
        sourcesKey = nextSourcesKey;
        sources.innerHTML = PEDALS.map((pedal, i) => {
            const src = state?.sources?.[i] ?? 0;
            const selected = src === 1 ? "pressure" : src === 2 ? "auto" : "angle";
            return `<div class="source-row">
                <div class="name"><span class="pedal-dot" style="background:var(--${pedal.key})"></span>${pedal.name}</div>
                <div class="muted" style="font-family:var(--mono);font-size:10.5px">
                    A <span id="src-a-${i}">0</span> · B <span id="src-b-${i}">0</span>
                </div>
                <select class="input" data-source="${i}" style="width:120px">
                    <option value="angle" ${selected === "angle" ? "selected" : ""}>Angle (A)</option>
                    <option value="pressure" ${selected === "pressure" ? "selected" : ""}>Pressure (B)</option>
                    <option value="auto" ${selected === "auto" ? "selected" : ""}>Auto-detect</option>
                </select>
            </div>`;
        }).join("");
        sources.querySelectorAll<HTMLSelectElement>("select[data-source]").forEach((sel) => {
            sel.addEventListener("change", async () => {
                const idx = Number(sel.dataset.source);
                await guard(() => Service.SetSource(idx, sel.value), `${PEDALS[idx].name} source: ${sel.value}`);
                sourcesKey = "";
                await refreshState();
            });
        });
    }

    const results = byId("cal-results");
    if (!calibResults) {
        results.textContent = "Start a capture to see results.";
        return;
    }
    const head = `<div class="result-row header">
        <span>Pedal</span><span>min</span><span>centre</span><span>max</span>
        <span>span</span><span>A / B span</span><span>status</span></div>`;
    const body = calibResults.map((r) => {
        const idx = Number(r.pedal);
        const pedal = PEDALS[idx] ?? PEDALS[0];
        const src = Number(r.source) === 1 ? "pressure" : "angle";
        const statusText = r.suspect ? "suspect" : r.moved ? (r.inverted ? "inverted" : "moved") : "not moved";
        const statusClass = r.suspect ? "bad" : r.moved ? "ok" : "bad";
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
    const warning = calibResults.find((r) => r.suspect)?.warning;
    results.innerHTML = head + body + (warning
        ? `<p class="muted" style="grid-column:1/-1;margin-top:10px">${esc(warning)}</p>`
        : "");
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
    const range = byId("dual-range");
    const left = byId("dual-left");
    const right = byId("dual-right");
    const fill = byId("dual-fill");
    const start = clamp(windowStart, 0, 100);
    const end = clamp(windowEnd, 0, 100);
    left.style.left = `${start}%`;
    right.style.left = `${end}%`;
    const leftVal = byId("dual-left-val");
    const rightVal = byId("dual-right-val");
    leftVal.style.left = `${start}%`;
    rightVal.style.left = `${end}%`;
    leftVal.textContent = String(start);
    rightVal.textContent = String(end);
    fill.style.left = `${start}%`;
    fill.style.width = `${Math.max(0, end - start)}%`;
    byId("window-readout").textContent = `${start}% → ${end}%`;
    byId("window-start").textContent = String(start);
    byId("window-end").textContent = String(end);
    const startInput = byId<HTMLInputElement>("window-start-input");
    const endInput = byId<HTMLInputElement>("window-end-input");
    if (document.activeElement !== startInput) startInput.value = String(start);
    if (document.activeElement !== endInput) endInput.value = String(end);
    byId("window-stored").textContent = `device: left ${start} · right ${100 - end}`;
    left.setAttribute("aria-valuenow", String(start));
    right.setAttribute("aria-valuenow", String(end));
    if (range) {
        range.dataset.start = String(start);
        range.dataset.end = String(end);
    }
    // Keep the dashboard yellow zones in sync for the selected pedal.
    const dl = document.getElementById(`dead-left-${curvePedal}`);
    const dr = document.getElementById(`dead-right-${curvePedal}`);
    if (dl) dl.style.width = `${start}%`;
    if (dr) dr.style.width = `${100 - end}%`;
    updateCurveResponse();
}

function beginWindowDrag(side: "left" | "right", ev: PointerEvent): void {
    ev.preventDefault();
    windowDragging = true;
    const range = byId("dual-range");
    const move = (e: PointerEvent) => {
        const rect = range.getBoundingClientRect();
        let pct = clamp(Math.round(((e.clientX - rect.left) / rect.width) * 100), 0, 100);
        if (side === "left") {
            windowStart = Math.min(pct, windowEnd - 1);
        } else {
            windowEnd = Math.max(pct, windowStart + 1);
        }
        updateWindowUI();
    };
    const up = async () => {
        window.removeEventListener("pointermove", move);
        window.removeEventListener("pointerup", up);
        windowDragging = false;
        windowHoldUntil = Date.now() + 1200;
        await commitWindow();
    };
    window.addEventListener("pointermove", move);
    window.addEventListener("pointerup", up, { once: true });
}

async function commitWindow(): Promise<void> {
    const both = byId<HTMLInputElement>("curve-both").checked;
    await guard(async () => {
        await Service.SetDeadbandWindow(curvePedal, windowStart, windowEnd, both);
        await Service.ApplyLive(curvePedal);
    });
    await refreshState();
}

function curveAtPoints(points: number[], x: number): number {
    const clamped = clamp(x, 0, 100);
    const pos = clamped / 10;
    const i = Math.floor(pos);
    if (i >= points.length - 1) return points[points.length - 1];
    const frac = pos - i;
    return points[i] + (points[i + 1] - points[i]) * frac;
}

function windowedRaw(raw: number, start: number, end: number): number {
    if (end <= start) return 0;
    return clamp(((raw - start) / (end - start)) * 100, 0, 100);
}

function updateCurveResponse(): void {
    const el = document.getElementById("curve-response") as unknown as SVGPolylineElement | null;
    if (!el) return;
    const PAD = 40, PW = 440, PH = 340;
    const x = (pct: number) => PAD + (pct / 100) * PW;
    const y = (pct: number) => PAD + (1 - pct / 100) * PH;
    const start = clamp(windowStart, 0, 100);
    const end = clamp(windowEnd, 0, 100);
    const pts: string[] = [];
    for (let raw = 0; raw <= 100; raw++) {
        const effective = windowedRaw(raw, start, end);
        pts.push(`${x(raw)},${y(curveAtPoints(curvePoints, effective))}`);
    }
    el.setAttribute("points", pts.join(" "));
}

function renderCurve(): void {
    if (curveDragging) return;
    if (!curveDragging && Date.now() > curveHoldUntil) {
        const stored = axisFor(curvePedal).curvePercent;
        if (stored && stored.length === 11) {
            curvePoints = stored.map((v) => Math.round(v * 10) / 10);
        }
    }
    document.querySelectorAll<HTMLButtonElement>("#curve-tabs button").forEach((btn) => {
        btn.classList.toggle("is-active", Number(btn.dataset.pedal) === curvePedal);
    });

    const axisInvert = byId<HTMLInputElement>("axis-invert");
    if (document.activeElement !== axisInvert) {
        axisInvert.checked = !!axisFor(curvePedal).inverted;
    }

    const svg = document.querySelector<SVGSVGElement>("#curve-svg")!;
    const W = 520, H = 420, PAD = 40, PW = 440, PH = 340;
    const x = (pct: number) => PAD + (pct / 100) * PW;
    const y = (pct: number) => PAD + (1 - pct / 100) * PH;

    if (!svg.querySelector("defs")) {
        const defs = document.createElementNS("http://www.w3.org/2000/svg", "defs");
        defs.innerHTML = `<linearGradient id="curveGradient" x1="0" y1="0" x2="0" y2="1">
            <stop offset="0%" stop-color="#6ee7b7"/><stop offset="100%" stop-color="#6ee7b7" stop-opacity="0"/>
        </linearGradient>`;
        svg.insertBefore(defs, svg.firstChild);
    }

    const startPct = clamp(windowStart, 0, 100);
    const endPct = clamp(windowEnd, 0, 100);
    const deadLeft = byId("curve-dead-left") as unknown as SVGRectElement;
    const deadRight = byId("curve-dead-right") as unknown as SVGRectElement;
    deadLeft.setAttribute("x", String(PAD));
    deadLeft.setAttribute("y", String(PAD));
    deadLeft.setAttribute("height", String(PH));
    deadLeft.setAttribute("width", String((startPct / 100) * PW));
    deadRight.setAttribute("x", String(x(endPct)));
    deadRight.setAttribute("y", String(PAD));
    deadRight.setAttribute("height", String(PH));
    deadRight.setAttribute("width", String(((100 - endPct) / 100) * PW));

    const grid = byId("curve-grid");
    let gridHTML = "";
    for (let i = 0; i <= 10; i++) {
        const gx = x(i * 10), gy = y(i * 10);
        gridHTML += `<line class="curve-grid-line" x1="${gx}" y1="${PAD}" x2="${gx}" y2="${PAD + PH}"/>`;
        gridHTML += `<line class="curve-grid-line" x1="${PAD}" y1="${gy}" x2="${PAD + PW}" y2="${gy}"/>`;
        gridHTML += `<text class="curve-grid-label" x="${gx}" y="${H - 14}" text-anchor="middle">${i * 10}</text>`;
        gridHTML += `<text class="curve-grid-label" x="${PAD - 10}" y="${gy + 4}" text-anchor="end">${i * 10}</text>`;
    }
    grid.innerHTML = gridHTML;

    const identity = byId("curve-identity") as unknown as SVGLineElement;
    identity.setAttribute("x1", String(PAD));
    identity.setAttribute("y1", String(PAD + PH));
    identity.setAttribute("x2", String(PAD + PW));
    identity.setAttribute("y2", String(PAD));

    const pts = curvePoints.map((v, i) => `${x(i * 10)},${y(v)}`).join(" ");
    const line = byId("curve-line") as unknown as SVGPolylineElement;
    line.setAttribute("points", pts);
    const area = byId("curve-area") as unknown as SVGPathElement;
    const areaPoints = curvePoints.map((v, i) => `${x(i * 10)} ${y(v)}`).join(" L ");
    area.setAttribute("d", `M ${x(0)} ${PAD + PH} L ${areaPoints} L ${x(100)} ${PAD + PH} Z`);
    updateCurveResponse();

    const pointGroup = byId("curve-points");
    pointGroup.innerHTML = curvePoints.map((v, i) =>
        `<circle class="curve-point" data-index="${i}" cx="${x(i * 10)}" cy="${y(v)}" r="6"/>`).join("");
    pointGroup.querySelectorAll<SVGCircleElement>(".curve-point").forEach((circle) => {
        circle.addEventListener("pointerdown", (ev) => {
            ev.preventDefault();
            const index = Number((ev.target as SVGCircleElement).dataset.index);
            startCurveDrag(svg, index, x, y, PW, PH, PAD);
        });
    });

    byId("curve-values").innerHTML = curvePoints.map((v, i) =>
        `<div class="curve-value"><span>${i * 10}%</span><b>${v.toFixed(1)}%</b></div>`).join("");
    byId("curve-raw").textContent = `stored ${curvePoints.map((v) => Math.round(v * 2 - 100)).join(",")}`;
}

let curveDragCleanup: (() => void) | null = null;
function startCurveDrag(
    svg: SVGSVGElement,
    index: number,
    x: (n: number) => number,
    y: (n: number) => number,
    PW: number,
    PH: number,
    PAD: number,
): void {
    curveDragging = true;
    curveDragCleanup?.();
    const circle = svg.querySelector<SVGCircleElement>(`circle[data-index="${index}"]`);
    circle?.classList.add("is-dragging");

    const move = (ev: PointerEvent) => {
        const rect = svg.getBoundingClientRect();
        const svgY = ((ev.clientY - rect.top) / rect.height) * 420;
        const value = Math.round(clamp((1 - (svgY - PAD) / PH) * 100, 0, 100));
        curvePoints[index] = value;
        circle?.setAttribute("cy", String(y(value)));
        const pts = curvePoints.map((v, i) => `${x(i * 10)},${y(v)}`).join(" ");
        (byId("curve-line") as unknown as SVGPolylineElement).setAttribute("points", pts);
        const areaPoints = curvePoints.map((v, i) => `${x(i * 10)} ${y(v)}`).join(" L ");
        (byId("curve-area") as unknown as SVGPathElement)
            .setAttribute("d", `M ${x(0)} ${PAD + PH} L ${areaPoints} L ${x(100)} ${PAD + PH} Z`);
        updateCurveResponse();
        byId("curve-values").innerHTML = curvePoints.map((v, i) =>
            `<div class="curve-value"><span>${i * 10}%</span><b>${v.toFixed(1)}%</b></div>`).join("");
        byId("curve-raw").textContent = `stored ${curvePoints.map((v) => Math.round(v * 2 - 100)).join(",")}`;
    };
    const up = async () => {
        curveDragging = false;
        curveDragCleanup?.();
        curveDragCleanup = null;
        curveHoldUntil = Date.now() + 1200;
        circle?.classList.remove("is-dragging");
        await applyCurve();
    };
    const cleanup = () => {
        window.removeEventListener("pointermove", move);
        window.removeEventListener("pointerup", up);
    };
    curveDragCleanup = cleanup;
    window.addEventListener("pointermove", move);
    window.addEventListener("pointerup", up, { once: true });
}

async function applyCurve(): Promise<void> {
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
        toast("Calibration started. Axis reset to full range. Release all pedals, then press each one smoothly.");
        await refreshState();
    }
}

async function finishCalibration(): Promise<void> {
    const res = await guard(() => Service.FinishCalibration());
    if (Array.isArray(res)) {
        calibResults = res;
        toast("Capture complete. Review the min/centre/max values.");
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
    if (tab === "curve") render();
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
byId("backup-btn").addEventListener("click", async () => {
    const path = await guard(() => Service.BackupNow(), "Backup written");
    if (path) toast(`Backup: ${path}`, "ok");
});
byId("dump-btn").addEventListener("click", async () => {
    const path = await guard(() => Service.ExportDiagnostics(), "Diagnostic ZIP written");
    if (path) toast(`Diagnostics: ${path}`, "ok");
});

byId("cal-start-btn").addEventListener("click", () => void startCalibration());
byId("cal-finish-btn").addEventListener("click", () => void finishCalibration());
byId("cal-apply-btn").addEventListener("click", () => void applyCalibration());
byId("cal-cancel-btn").addEventListener("click", () => void cancelCalibration());

document.querySelectorAll<HTMLButtonElement>("#curve-tabs button").forEach((btn) => {
    btn.addEventListener("click", () => {
        curvePedal = Number(btn.dataset.pedal);
        curveHoldUntil = 0;
        renderWindow();
        renderCurve();
    });
});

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
        toast("Response window needs start < end", "warn");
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
byId("curve-reset").addEventListener("click", async () => {
    curvePoints = [...IDENTITY];
    curveHoldUntil = Date.now() + 1200;
    renderCurve();
    await applyCurve();
});
byId("curve-invert").addEventListener("click", async () => {
    curvePoints = curvePoints.map((v) => Math.round((100 - v) * 10) / 10);
    curveHoldUntil = Date.now() + 1200;
    renderCurve();
    await applyCurve();
});
byId<HTMLInputElement>("axis-invert").addEventListener("change", async (ev) => {
    const inverted = (ev.target as HTMLInputElement).checked;
    const both = byId<HTMLInputElement>("curve-both").checked;
    await guard(
        () => Service.SetInverted(curvePedal, inverted, both),
        `${PEDALS[curvePedal].name} axis ${inverted ? "inverted" : "normal"}`,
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
        byId("sim-toggle").closest(".switch")?.classList.add("hidden");
        byId("sim-panel").classList.add("hidden");
    }
}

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
