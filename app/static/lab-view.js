let nodeAbortController;
"use strict";

let nodeRequest = 0;
let nodesPending = false;
let nodeUpdated = 0;
let nodeRetryAt = 0;
let nodeRefreshGeneration = 0;
let nodeAppliedGeneration = 0;

function refreshVisibleNodes(wasChecking) {
    if (wasChecking && !stats.checking) nodeRefreshGeneration++;
    if (tab !== "nodes" || document.hidden || nodesPending || Date.now() < nodeRetryAt) return;
    if (nodeRefreshGeneration !== nodeAppliedGeneration || Date.now() - nodeUpdated >= (stats.checking ? 10000 : 60000)) {
        loadNodes();
    }
}

function renderDuration(snapshot) {
    const live = snapshot.live || {};
    const ru = document.documentElement.lang === "ru";
    const label = snapshot.checking ? (ru ? "Выполняется" : "Running") :
        (ru ? "Нет активной проверки" : "No active run");
    const previous = snapshot.runs?.[0]?.status;
    // Never pair a timestamp from the current run with an older report.
    const completedLive = live.started > 0 && live.finished >= live.started;
    const start = snapshot.checking || completedLive ? live.started :
        Date.parse(previous?.started) / 1000;
    const end = snapshot.checking ? Date.now() / 1000 :
        completedLive ? live.finished : Date.parse(previous?.finished) / 1000;
    let text = label;
    if (start && end >= start) {
        const seconds = Math.floor(end - start);
        const two = value => String(value).padStart(2, "0");
        const duration = [Math.floor(seconds / 3600), Math.floor(seconds / 60) % 60, seconds % 60];
        text += (ru ? " · Длительность " : " · Duration ") + duration.map(two).join(":");
    }
    $("rate").textContent = text;
    $("catalogTime").textContent = text;
}

let downloadingReport = false;
async function downloadReport() {
    const id = $("chartRun").value;
    if (!id || downloadingReport) return;
    downloadingReport = true;
    try {
        const file = window.showSaveFilePicker
            ? await window.showSaveFilePicker({ suggestedName: id + ".zip" }) : null;
        const response = await fetch("/api/lab/report?run=" + encodeURIComponent(id), {
            headers: { "X-API-Key": key, "X-Proxy-Lab-Local": "1", "X-UI-Language": document.documentElement.lang },
            cache: "no-store"
        });
        if (!response.ok) {
            const detail = await response.json().catch(() => null);
            throw Error(detail?.error || "HTTP " + response.status);
        }
        if (file) {
            await response.body.pipeTo(await file.createWritable());
        } else {
            const link = document.createElement("a");
            link.href = URL.createObjectURL(await response.blob());
            link.download = id + ".zip";
            link.click();
            setTimeout(() => URL.revokeObjectURL(link.href), 30000);
        }
    } catch (error) {
        if (error.name !== "AbortError") say(error.message, true);
    } finally {
        downloadingReport = false;
    }
}

function renderLocalSharing(info) {
    const ru = document.documentElement.lang === "ru";
    const status = $("localSharingStatus"), links = $("localSharingLinks");
    links.replaceChildren();
    status.textContent = info?.error || (info?.active ? (ru ? "Сетевая выдача включена" : "Network sharing is active") : (ru ? "Сетевая выдача отключена" : "Network sharing is disabled"));
    if (!info?.active) return;
    for (const item of info.links || []) {
        const line = node("label", undefined, "field");
        line.append(node("span", item.profile));
        const input = node("input"); input.readOnly = true; input.value = item.url;
        input.onclick = () => input.select();
        line.append(input); links.append(line);
    }
    if (!info.links?.length) status.textContent += ru ? " · нет подходящих сетевых адресов" : " · no eligible network addresses";
}
