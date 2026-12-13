(() => {
    const section = document.getElementById("subscriptions");
    if (!section) return;
    const local = (en, ru) => document.documentElement.lang === "ru" ? ru : en;
    const panel = node("div", undefined, "panel");
    section.querySelector("h1").after(panel);
    panel.append(node("h2", local("Managed VPS", "Управление VPS")));
    const summary = node("p", "", "mut");
    const status = node("p", "", "mut");
    status.setAttribute("role", "status");
    panel.append(summary, status);
    const setup = node("details");
    setup.append(node("summary", local("SSH setup and server operations", "Настройка SSH и операции на сервере")));
    const grid = node("div", undefined, "grid");
    setup.append(grid);
    panel.append(setup);
    const elements = {};
    function input(parent, key, label, type, value = "") {
        const field = node("label", undefined, "field");
        field.append(node("span", label));
        const element = node(type === "textarea" ? "textarea" : "input");
        if (type !== "textarea") element.type = type;
        element.value = value;
        field.append(element);
        parent.append(field);
        elements[key] = element;
        return element;
    }
    input(grid, "host", local("SSH host", "Адрес SSH"), "text");
    input(grid, "port", local("SSH port", "Порт SSH"), "number", "22");
    input(grid, "user", local("SSH user", "Пользователь SSH"), "text");
    input(grid, "fingerprint", local("Verified SHA256 host fingerprint", "Проверенный отпечаток SHA256"), "text");
    input(grid, "password", local("SSH password", "Пароль SSH"), "password").autocomplete = "off";
    input(grid, "private_key", local("SSH private key", "Закрытый ключ SSH"), "textarea").spellcheck = false;
    input(grid, "passphrase", local("Key passphrase", "Пароль закрытого ключа"), "password").autocomplete = "off";
    input(grid, "origin", local("Public HTTPS origin", "Публичный HTTPS-адрес"), "url").placeholder = "https://subs.example.org";
    input(grid, "bind_port", local("Loopback publisher port", "Локальный порт издателя"), "number", "18342");
    const mode = node("select");
    const modeField = node("label", undefined, "field");
    modeField.append(node("span", local("HTTPS setup", "Настройка HTTPS")), mode);
    for (const [value, label] of [
        ["automatic", local("Automatic TLS on ports 80/443", "Автоматический TLS на портах 80/443")],
        ["proxy", local("Existing HTTPS reverse proxy", "Существующий HTTPS reverse proxy")],
    ]) {
        const option = node("option", label);
        option.value = value;
        mode.append(option);
    }
    grid.append(modeField);
    const fingerprintNote = node("p", "", "mut small");
    setup.append(fingerprintNote);
    const actions = node("div", undefined, "row toolbar");
    setup.append(actions);
    const attachPanel = node("details");
    attachPanel.append(node("summary", local("Connect an existing managed publisher", "Подключить установленный управляемый издатель")));
    const attachFields = node("div", undefined, "grid");
    attachPanel.append(attachFields);
    input(attachFields, "attach_origin", local("Publisher HTTPS origin", "HTTPS-адрес издателя"), "url");
    input(attachFields, "admin", local("Administration token", "Токен управления"), "password");
    input(attachFields, "upload", local("Upload token", "Токен публикации"), "password");
    panel.append(attachPanel);
    const publishing = node("div", undefined, "row toolbar");
    panel.append(publishing);
    const table = node("div");
    panel.append(table);
    let cfg = {}, busy = false;
    const buttons = [];
    function action(parent, label, run, enabled = () => true) {
        const b = node("button", label);
        parent.append(b);
        buttons.push([b, enabled]);
        b.onclick = async () => {
            busy = true;
            updateButtons();
            status.textContent = "";
            try {
                await run();
            } catch (e) {
                status.textContent = e.message;
            } finally {
                busy = false;
                updateButtons();
            }
        };
        return b;
    }
    function updateButtons() {
        for (const [b, enabled] of buttons) b.disabled = busy || !enabled();
    }
    function data() {
        const out = {};
        for (const [k, el] of Object.entries(elements)) {
            if (["attach_origin", "admin", "upload"].includes(k)) continue;
            out[k] = ["port", "bind_port"].includes(k) ? Number(el.value) : el.value;
        }
        out.mode = mode.value;
        return out;
    }
    async function ssh(action, payload = data()) {
        try {
            return await api("lab/vps/ssh", "POST", {...payload, action});
        } finally {
            for (const k of ["password", "private_key", "passphrase"]) elements[k].value = "";
        }
    }
    action(actions, local("Read host fingerprint", "Получить отпечаток SSH"), async () => {
        const r = await ssh("fingerprint", {host:elements.host.value, port:Number(elements.port.value)});
        fingerprintNote.textContent = r.fingerprint + " · " + local(
            "Compare with your provider’s host key, then enter the verified value above.",
            "Сверьте с ключом хоста у провайдера и введите проверенное значение выше.");
    });
    action(actions, local("Check Docker", "Проверить Docker"), async () => {
        await ssh("preflight");
        status.textContent = local("Docker and Compose are ready.", "Docker и Compose готовы.");
    }, () => !cfg.origin || !!cfg.id);
    action(actions, local("Install", "Установить"), async () => {
        try {
            await ssh("install");
            status.textContent = local("Installed. Refresh the catalog when HTTPS is ready.", "Установлено. Обновите каталог после запуска HTTPS.");
        } finally {
            await refresh(false);
        }
    }, () => !cfg.ready);
    action(actions, local("Update", "Обновить издатель"), async () => {
        await ssh("update");
        status.textContent = local("Publisher updated.", "Издатель обновлён.");
    }, () => !!cfg.id && cfg.ready);
    action(actions, local("Remove installation", "Удалить установку"), async () => {
        const id = prompt(local(
            "This permanently deletes the publisher, its subscriptions, volumes and links. Enter installation ID ",
            "Издатель, подписки, тома и ссылки будут удалены безвозвратно. Введите ID установки ") + cfg.id);
        if (id !== cfg.id) return;
        await ssh("remove", {...data(), confirm_id:id});
        table.replaceChildren();
        await refresh(false);
    }, () => !!cfg.id);
    action(attachPanel, local("Connect", "Подключить"), async () => {
        try {
            await api("lab/vps/attach", "POST", {origin:elements.attach_origin.value, admin:elements.admin.value, upload:elements.upload.value});
        } finally {
            elements.admin.value = elements.upload.value = "";
        }
        await refresh(true);
    }, () => !cfg.origin);
    action(attachPanel, local("Disconnect", "Отключить"), async () => {
        await api("lab/vps/attach", "POST", {detach:true});
        table.replaceChildren();
        await refresh(false);
    }, () => !!cfg.origin && !cfg.id);
    action(publishing, local("Refresh catalog", "Обновить каталог"), () => refresh(true), () => cfg.ready);
    const autoLabel = () => cfg.auto ? local("Disable auto-publishing", "Выключить автопубликацию") : local("Enable auto-publishing", "Включить автопубликацию");
    const autoButton = action(publishing, autoLabel(), async () => {
        await api("lab/vps/auto", "POST", {auto:!cfg.auto});
        await refresh(false);
    }, () => cfg.ready);
    action(publishing, local("Publish selected run", "Опубликовать выбранный прогон"), async () => {
        const run = document.getElementById("publishRun").value;
        if (!run) throw Error(local("Select a completed run below.", "Выберите завершённый прогон ниже."));
        if (!confirm(local("Publish this run? ", "Опубликовать прогон? ") + run)) return;
        await api("lab/vps/publish", "POST", {run, confirm:true});
        await refresh(true);
    }, () => cfg.ready);
    async function refresh(withCatalog) {
        cfg = await api("lab/vps/settings");
        for (const [key, fallback] of Object.entries({host:"",port:22,user:"",fingerprint:"",origin:"",bind_port:18342})) {
            if (cfg.origin) elements[key].value = cfg[key] || fallback;
            elements[key].readOnly = !!cfg.id;
        }
        if (cfg.mode) mode.value = cfg.mode;
        mode.disabled = !!cfg.id;
        autoButton.textContent = autoLabel();
        const last = cfg.last_run ? " · " + local("Last upload ", "Последняя отправка ") + cfg.last_run : "";
        summary.textContent = cfg.origin ? [cfg.origin, cfg.id, cfg.ready ? "" : local("Setup pending", "Установка не завершена")].filter(Boolean).join(" · ") + last : local("No publisher configured.", "Издатель не настроен.");
        if (cfg.delivery_error) status.textContent = cfg.delivery_error;
        updateButtons();
        if (!withCatalog || !cfg.ready) return;
        table.replaceChildren();
        const d = await api("lab/vps/catalog");
        for (let i = buttons.length - 1; i >= 0; i--) {
            if (!buttons[i][0].isConnected) buttons.splice(i, 1);
        }
        if (d.checked_at) table.append(node("p", local("Active generation · ", "Активная версия · ") + new Date(d.checked_at * 1000).toLocaleString()));
        for (const profile of d.profiles) {
            const row = node("div", undefined, "row toolbar");
            const link = node("a", profile.id + " · " + profile.nodes);
            link.href = profile.path;
            link.referrerPolicy = "no-referrer";
            row.append(link);
            table.append(row);
            action(row, local("Copy link", "Копировать ссылку"), async () => {
                await navigator.clipboard.writeText(profile.path);
            });
            action(row, local("Replace token", "Заменить токен"), async () => {
                if (!confirm(local("Revoke the current link?", "Отозвать текущую ссылку?"))) return;
                await api("lab/vps/profile", "POST", {id:profile.id, revision:d.revision});
                await refresh(true);
            });
            if (!["global", "preferred"].includes(profile.id)) {
                action(row, local("Remove from VPS", "Удалить с VPS"), async () => {
                    if (!confirm(local(
                        "Remove this published profile and revoke its link? For later reuse, remove the local rule and publish a run without it first.",
                        "Удалить профиль и отозвать ссылку? Для повторного использования сначала удалите локальное правило и опубликуйте прогон без него."))) return;
                    await api("lab/vps/profile", "POST", {id:profile.id, revision:d.revision, delete:true});
                    await refresh(true);
                });
            }
        }
        updateButtons();
    }
    let loaded = false;
    function loadOnce() {
        if (section.classList.contains("hidden") || loaded) return;
        loaded = true;
        refresh(false).catch(e => {status.textContent = e.message; loaded = false;});
    }
    const watch = new MutationObserver(loadOnce);
    watch.observe(section, {attributes:true, attributeFilter:["class"]});
    loadOnce();
    updateButtons();
})();
