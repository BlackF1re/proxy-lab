(() => {
    "use strict";
    const root = document.getElementById("nodeRows");
    if (!root) return;
    const ru = document.documentElement.lang === "ru";
    const local = (en, russian) => ru ? russian : en;
    const $ = id => document.getElementById(id);
    const bar = $("nodeSelectionBar");
    const countLabel = $("nodeSelectionCount");
    const saveButton = $("addSelectedNodes");
    const clearButton = $("clearNodeSelection");
    const dialog = $("nodeShareDialog");
    const qr = $("nodeShareQR");
    const uri = $("nodeShareURI");
    const shareMeta = $("nodeShareMeta");
    let saved = new Set();
    let additions = new Set();
    let removals = new Set();
    let busy = false;
    let featureEnabled = false;
    let selectionLoading = false;
    let selectionLoaded = false;

    function effectiveSelection() {
        const out = new Set(saved);
        for (const id of removals) out.delete(id);
        for (const id of additions) out.add(id);
        return out;
    }
    function hasChanges() {
        return additions.size > 0 || removals.size > 0;
    }
    function renderBar() {
        const selected = effectiveSelection();
        bar.classList.toggle("hidden", !hasChanges());
        countLabel.textContent = local("Selected for subscription: ", "В подписке будет узлов: ") + selected.size;
        saveButton.textContent = additions.size
            ? local("Add to subscription", "Добавить в подписку")
            : local("Save subscription changes", "Сохранить изменения подписки");
        saveButton.disabled = busy || !hasChanges();
        clearButton.disabled = busy;
    }
    function renderCheckboxes() {
        const selected = effectiveSelection();
        for (const row of root.querySelectorAll("tr[data-node-id]")) {
            const checkbox = row.querySelector("input[data-node-select]");
            if (checkbox) checkbox.checked = selected.has(row.dataset.nodeId);
        }
        renderBar();
    }
    function changeSelection(id, checked) {
        if (checked) {
            removals.delete(id);
            if (!saved.has(id)) additions.add(id);
        } else {
            additions.delete(id);
            if (saved.has(id)) removals.add(id);
        }
        renderBar();
    }
    function decorateRows() {
        if (!featureEnabled) return;
        const header = root.querySelector("tr");
        if (header && header.querySelector("th") && !header.querySelector("th[data-node-select-heading]")) {
            const th = document.createElement("th");
            th.dataset.nodeSelectHeading = "1";
            th.textContent = local("Subscription", "Подписка");
            header.insertBefore(th, header.firstElementChild);
        }
        for (const row of root.querySelectorAll("tr[data-node-id]")) {
            const id = row.dataset.nodeId;
            if (!/^[a-f0-9]{64}$/i.test(id)) continue;
            if (!row.querySelector("input[data-node-select]")) {
                const cell = document.createElement("td");
                cell.className = "node-selection-cell";
                const checkbox = document.createElement("input");
                checkbox.type = "checkbox";
                checkbox.dataset.nodeSelect = "1";
                const eligible = row.dataset.nodeEligible === "true";
                const selected = effectiveSelection().has(id);
                checkbox.checked = selected;
                checkbox.disabled = !eligible && !selected;
                checkbox.title = eligible
                    ? local("Add this node to the subscription", "Добавить узел в подписку")
                    : local("Only fresh quality-approved nodes can be added", "Добавлять можно только свежие узлы, прошедшие проверку качества");
                checkbox.setAttribute("aria-label", local("Select node for subscription", "Выбрать узел для подписки"));
                checkbox.addEventListener("change", () => changeSelection(id, checkbox.checked));
                cell.append(checkbox);
                row.insertBefore(cell, row.firstElementChild);
            }
            const actionCell = row.lastElementChild;
            if (actionCell && !actionCell.querySelector("[data-happ-share]")) {
                const button = document.createElement("button");
                button.type = "button";
                button.dataset.happShare = "1";
                button.className = "node-share-button";
                button.textContent = "Happ / QR";
                button.addEventListener("click", () => showShare(id, row));
                actionCell.append(button);
            }
        }
        renderCheckboxes();
    }
    async function loadSavedSelection() {
        if (selectionLoaded || selectionLoading) return;
        selectionLoading = true;
        try {
            const result = await api("lab/selection");
            saved = new Set((result.ids || []).map(x => String(x).toLowerCase()));
            additions.clear();
            removals.clear();
            featureEnabled = true;
            selectionLoaded = true;
            decorateRows();
            renderCheckboxes();
        } catch (error) {
            if (error.status === 409) {
                featureEnabled = false;
                selectionLoaded = true;
                bar.classList.add("hidden");
                dialog.classList.add("hidden");
            } else if (typeof say === "function") {
                say(error.message, true);
            }
        } finally {
            selectionLoading = false;
        }
    }
    async function saveSelection() {
        if (busy || !hasChanges()) return;
        busy = true;
        renderBar();
        try {
            const result = await api("lab/selection", "POST", {
                add: [...additions],
                remove: [...removals]
            });
            saved = new Set((result.ids || []).map(x => String(x).toLowerCase()));
            additions.clear();
            removals.clear();
            renderCheckboxes();
            if (typeof say === "function") {
                say(local(
                    "Subscription selection saved: " + saved.size + " nodes.",
                    "Состав подписки сохранён: " + saved.size + " узлов."
                ));
            }
        } catch (error) {
            if (typeof say === "function") say(error.message, true);
            else console.error(error);
        } finally {
            busy = false;
            renderCheckboxes();
        }
    }
    async function showShare(id, row) {
        const button = row?.querySelector("[data-happ-share]");
        if (button) {
            button.disabled = true;
            button.textContent = local("Preparing…", "Готовим…");
        }
        try {
            const data = await api("lab/node-share?id=" + encodeURIComponent(id));
            $("nodeShareTitle").textContent = local("Import into Happ", "Импорт в Happ");
            shareMeta.textContent = [data.name || id.slice(0, 12), data.protocol || ""].filter(Boolean).join(" · ");
            uri.value = data.uri;
            qr.parentElement.classList.toggle("hidden", !data.qr_data_url);
            if (data.qr_data_url) qr.src = data.qr_data_url;
            else qr.removeAttribute("src");
            qr.alt = local("QR code for " + (data.name || "proxy"), "QR-код узла " + (data.name || ""));
            if (data.qr_error) shareMeta.textContent += " · " + data.qr_error;
            dialog.classList.remove("hidden");
            $("copyNodeShare").focus();
        } catch (error) {
            if (typeof say === "function") say(error.message, true);
            else console.error(error);
        } finally {
            if (button) {
                button.disabled = false;
                button.textContent = "Happ / QR";
            }
        }
    }
    async function copyShare() {
        try {
            await navigator.clipboard.writeText(uri.value);
            if (typeof say === "function") say(local("Share URI copied.", "Share URI скопирован."));
        } catch {
            uri.focus();
            uri.select();
            if (typeof say === "function") say(local("Clipboard access failed; select and copy the URI.", "Нет доступа к буферу; выделите и скопируйте URI."), true);
        }
    }
    function closeShare() {
        dialog.classList.add("hidden");
        qr.removeAttribute("src");
        uri.value = "";
    }

    saveButton.addEventListener("click", saveSelection);
    clearButton.addEventListener("click", () => {
        additions.clear();
        removals.clear();
        renderCheckboxes();
    });
    $("copyNodeShare").addEventListener("click", copyShare);
    $("closeNodeShare").addEventListener("click", closeShare);
    $("closeNodeShareBottom").addEventListener("click", closeShare);
    dialog.addEventListener("click", event => {
        if (event.target === dialog) closeShare();
    });
    document.addEventListener("keydown", event => {
        if (event.key === "Escape" && !dialog.classList.contains("hidden")) closeShare();
    });

    const observer = new MutationObserver(() => decorateRows());
    observer.observe(root, {childList:true,subtree:true});
    const nodeTab = document.querySelector('button[data-tab="nodes"]');
    if (nodeTab) nodeTab.addEventListener("click", loadSavedSelection);
    if (!$("nodes").classList.contains("hidden")) loadSavedSelection();
})();