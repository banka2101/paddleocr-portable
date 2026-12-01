"use strict";

const byId = (id) => document.getElementById(id);
const bridge = window.chrome?.webview;
const pending = new Map();
const selected = new Set();
const views = new Map();
let requestId = 0;
let data = { rows: [], running: false, stopping: false };
let current = 0;
let previewKey = "";
let toastTimer;

function ask(op, args = {}, files) {
  if (!bridge) return Promise.reject(new Error("桌面连接不可用"));
  const id = ++requestId;
  const message = JSON.stringify({ id, op, args });
  return new Promise((resolve, reject) => {
    pending.set(id, { resolve, reject });
    try {
      if (files) bridge.postMessageWithAdditionalObjects(message, files);
      else bridge.postMessage(message);
    } catch (error) {
      pending.delete(id);
      reject(error);
    }
  });
}

bridge?.addEventListener("message", ({ data: message }) => {
  if (message.state) {
    data = message.state;
    if (data.notice) note(data.notice);
    render();
    return;
  }
  const request = pending.get(message.id);
  if (!request) return;
  pending.delete(message.id);
  if (message.error) request.reject(new Error(message.error));
  else request.resolve(message.value);
});

function note(message, pop = false) {
  byId("notice").textContent = message;
  if (pop) {
    byId("toast").textContent = message;
    byId("toast").hidden = false;
    clearTimeout(toastTimer);
    toastTimer = setTimeout(() => { byId("toast").hidden = true; }, 3200);
  }
}

function action(task) {
  return async (event) => {
    try { await task(event); }
    catch (error) { note(error.message, true); }
  };
}

function choose(id) {
  current = id;
  render();
}

function makeRow(row) {
  const item = document.createElement("li");
  item.className = "file-row";
  const checkbox = document.createElement("input");
  checkbox.type = "checkbox";
  checkbox.addEventListener("change", () => {
    if (checkbox.checked) selected.add(row.id);
    else selected.delete(row.id);
    choose(row.id);
  });
  const nameButton = document.createElement("button");
  nameButton.className = "file-preview";
  nameButton.type = "button";
  const icon = document.createElement("i");
  icon.setAttribute("aria-hidden", "true");
  const title = document.createElement("span");
  nameButton.append(icon, title);
  nameButton.addEventListener("click", () => choose(row.id));
  const status = document.createElement("span");
  item.append(checkbox, nameButton, status);
  const view = { item, checkbox, nameButton, icon, title, status };
  views.set(row.id, view);
  return view;
}

function syncRows() {
  const root = byId("fileList");
  const visibleIDs = new Set(data.rows.map(row => row.id));
  for (const id of selected) if (!visibleIDs.has(id)) selected.delete(id);
  for (const [id, view] of views) {
    if (!visibleIDs.has(id)) {
      view.item.remove();
      views.delete(id);
    }
  }
  if (!visibleIDs.has(current)) current = data.rows[0]?.id ?? 0;
  for (const [index, row] of data.rows.entries()) {
    const view = views.get(row.id) ?? makeRow(row);
    view.item.classList.toggle("current", row.id === current);
    view.checkbox.checked = selected.has(row.id);
    view.checkbox.setAttribute("aria-label", `选择 ${row.name}`);
    view.nameButton.title = row.name;
    view.nameButton.setAttribute("aria-current", row.id === current ? "true" : "false");
    view.title.textContent = row.name;
    view.icon.textContent = row.name.toLowerCase().endsWith(".pdf") ? "description" : "image";
    view.status.textContent = row.state;
    view.status.className = "status-chip " + row.kind;
    view.status.title = row.error || row.state;
    if (root.children[index] !== view.item) root.insertBefore(view.item, root.children[index] ?? null);
  }
}

function render() {
  syncRows();
  const count = data.rows.length;
  const checked = selected.size;
  const done = data.rows.filter(row => row.hasText).length;
  const selectedText = data.rows.some(row => row.hasText && selected.has(row.id));
  const failed = data.rows.filter(row => row.kind === "error").length;
  byId("queueSummary").textContent = count > 0 ? `${count} 个文件 · 选中 ${checked} · 完成 ${done}${failed ? ` · 失败 ${failed}` : ""}` : "0 个文件";
  byId("emptyQueue").hidden = count > 0;
  byId("listArea").hidden = count === 0;
  byId("selectAll").checked = count > 0 && checked === count;
  byId("selectAll").indeterminate = checked > 0 && checked < count;
  for (const id of ["addFiles", "addFolder", "orientation", "unwarp", "settings"]) byId(id).disabled = data.running;
  for (const id of ["moveUp", "moveDown", "remove", "runSelected"]) byId(id).disabled = data.running || checked === 0;
  byId("runAll").disabled = data.running || count === 0;
  byId("stop").hidden = !data.running;
  byId("stop").disabled = data.stopping;
  for (const id of ["copySelected", "exportSelected"]) byId(id).disabled = !selectedText;
  for (const id of ["copyAll", "exportAll"]) byId(id).disabled = done === 0;
  renderPreview(data.rows.find(row => row.id === current));
}

async function renderPreview(row) {
  byId("previewName").textContent = row?.name ?? "选择队列中的文件查看结果";
  const key = row?.hasText ? `${row.id}:${row.revision}` : "";
  if (!key) {
    previewKey = "";
    byId("previewText").hidden = true;
    byId("previewEmpty").hidden = false;
    byId("previewMessage").textContent = row?.state ?? "等待识别结果";
    byId("previewDetail").textContent = row?.error || "完成后可复制或保存 Markdown";
    return;
  }
  if (previewKey === key) return;
  previewKey = key;
  byId("previewText").hidden = true;
  byId("previewEmpty").hidden = false;
  byId("previewMessage").textContent = "正在读取预览";
  byId("previewDetail").textContent = "";
  try {
    const preview = await ask("preview", { file: row.id });
    if (previewKey !== key) return;
    byId("previewText").textContent = preview;
    byId("previewEmpty").hidden = true;
    byId("previewText").hidden = false;
    byId("previewText").scrollTop = 0;
  } catch (error) {
    if (previewKey !== key) return;
    byId("previewMessage").textContent = "无法显示预览";
    byId("previewDetail").textContent = error.message;
  }
}

const add = async (op, files) => {
  const ids = await ask(op, {}, files);
  if (ids?.length) {
    selected.clear();
    for (const id of ids) selected.add(id);
    current = ids[0];
    render();
  }
};

byId("addFiles").addEventListener("click", action(() => add("files")));
byId("emptyQueue").addEventListener("click", action(() => {
  if (!data.running) return add("files");
}));
byId("emptyQueue").addEventListener("keydown", action(event => {
  if (event.key === "Enter" || event.key === " ") {
    event.preventDefault();
    if (!data.running) return add("files");
  }
}));
byId("addFolder").addEventListener("click", action(() => add("folder")));
let dragDepth = 0;
window.addEventListener("dragenter", event => {
  event.preventDefault();
  if (!event.dataTransfer.types.includes("Files") || data.running) return;
  dragDepth++;
  byId("dropZone").classList.add("dropping");
});
window.addEventListener("dragover", event => {
  event.preventDefault();
  event.dataTransfer.dropEffect = data.running ? "none" : "copy";
});
window.addEventListener("dragleave", () => {
  dragDepth = Math.max(0, dragDepth - 1);
  if (!dragDepth) byId("dropZone").classList.remove("dropping");
});
window.addEventListener("drop", action(async event => {
  event.preventDefault();
  dragDepth = 0;
  byId("dropZone").classList.remove("dropping");
  if (data.running || !event.dataTransfer.files.length) return;
  if (!bridge?.postMessageWithAdditionalObjects) {
    note("当前系统组件无法读取拖入文件。请用「添加文件」。", true);
    return;
  }
  await add("drop", Array.from(event.dataTransfer.files));
}));

byId("selectAll").addEventListener("change", event => {
  selected.clear();
  if (event.target.checked) for (const row of data.rows) selected.add(row.id);
  render();
});
for (const [id, direction] of [["moveUp", -1], ["moveDown", 1], ["remove", 0]]) {
  byId(id).addEventListener("click", action(() => ask("reorder", { ids: [...selected], direction })));
}

const run = async all => {
  const response = await ask("run", {
    ids: all ? data.rows.map(row => row.id) : [...selected],
    orientation: byId("orientation").checked,
    unwarp: byId("unwarp").checked,
  });
  if (response === "needsToken") await openSettings();
};

byId("runSelected").addEventListener("click", action(() => run(false)));
byId("runAll").addEventListener("click", action(() => run(true)));
byId("stop").addEventListener("click", action(() => ask("stop")));
for (const [id, op, all] of [["copySelected", "copy", false], ["copyAll", "copy", true], ["exportSelected", "export", false], ["exportAll", "export", true]]) {
  byId(id).addEventListener("click", action(async () => {
    const message = await ask(op, { ids: all ? data.rows.map(row => row.id) : [...selected] });
    note(message, true);
  }));
}
byId("exports").addEventListener("click", action(() => ask("exports")));

const dialog = byId("settingsDialog");
const tokenField = byId("accessToken");
const modelField = byId("modelInput");
const settingsForm = byId("settingsForm");
const snippetField = byId("snippet");
const prefersDark = matchMedia("(prefers-color-scheme: dark)");

function applyTheme(theme = document.documentElement.dataset.theme) {
  document.documentElement.dataset.theme = theme;
  const dark = theme === "dark" || (theme === "system" && prefersDark.matches);
  document.documentElement.dataset.color = dark ? "dark" : "light";
  return ask("windowTheme", { dark });
}

prefersDark.addEventListener("change", action(() => {
  if (document.documentElement.dataset.theme === "system") return applyTheme();
}));

async function openSettings() {
  const cfg = await ask("settings");
  settingsForm.reset();
  tokenField.value = cfg.token || "";
  settingsForm.elements.appearance.value = cfg.theme;
  byId("agentCommand").textContent = cfg.agentCommand;
  byId("copyAgentCommand").textContent = "复制命令";
  modelField.value = cfg.model;
  byId("advanced").open = false;
  byId("snippetState").textContent = "";
  byId("tokenState").textContent = cfg.status;
  byId("settingsError").hidden = true;
  tokenField.type = "password";
  byId("showToken").setAttribute("aria-pressed", "false");
  byId("showToken").setAttribute("aria-label", "显示输入的令牌");
  byId("showToken").querySelector("i").textContent = "visibility";
  if (!dialog.open) dialog.showModal();
  tokenField.focus();
}

byId("settings").addEventListener("click", action(openSettings));
byId("copyAgentCommand").addEventListener("click", action(async () => {
  await ask("copyAgentCommand");
  byId("copyAgentCommand").textContent = "已复制";
}));
for (const id of ["dismissSettings", "cancelSettings"]) byId(id).addEventListener("click", () => dialog.close());
byId("tokenLink").addEventListener("click", action(() => ask("tokenLink")));
dialog.addEventListener("close", () => {
  tokenField.value = "";
  tokenField.type = "password";
  snippetField.value = "";
});
byId("showToken").addEventListener("click", () => {
  const show = tokenField.type !== "text";
  tokenField.type = show ? "text" : "password";
  byId("showToken").setAttribute("aria-pressed", String(show));
  byId("showToken").setAttribute("aria-label", show ? "隐藏输入的令牌" : "显示输入的令牌");
  byId("showToken").querySelector("i").textContent = show ? "visibility_off" : "visibility";
});
byId("importSnippet").addEventListener("click", async () => {
  const button = byId("importSnippet");
  const status = byId("snippetState");
  button.disabled = true;
  status.textContent = "";
  try {
    const token = await ask("importSnippet", { snippet: snippetField.value });
    if (!dialog.open) return;
    tokenField.type = "password";
    byId("showToken").setAttribute("aria-pressed", "false");
    byId("showToken").setAttribute("aria-label", "显示输入的令牌");
    byId("showToken").querySelector("i").textContent = "visibility";
    tokenField.value = token;
    snippetField.value = "";
    status.textContent = "已填入令牌，保存设置后生效。";
    byId("tokenState").textContent = status.textContent;
  } catch (error) {
    status.textContent = error.message;
  } finally {
    button.disabled = false;
  }
});
settingsForm.addEventListener("submit", async event => {
  event.preventDefault();
  byId("settingsError").hidden = true;
  const save = byId("saveSettings");
  save.disabled = true;
  try {
    const theme = settingsForm.elements.appearance.value;
    await ask("saveSettings", { token: tokenField.value.trim(), model: modelField.value.trim(), theme });
    dialog.close();
    await applyTheme(theme);
    note("设置已应用", true);
  } catch (error) {
    byId("settingsError").textContent = error.message;
    byId("settingsError").hidden = false;
  } finally {
    save.disabled = false;
  }
});

render();
action(async () => {
  await ask("ready");
  await applyTheme();
})();
