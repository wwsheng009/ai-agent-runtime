import { configEl } from "./util.js";

let original;
const control = (name) => configEl("cfg-codex-" + name);
const choice = (value) => String(value ?? "").trim().toLowerCase();

export function openCodexEditor(codex) {
  original = codex || {};
  control("remote-compaction").value = choice(original.remote_compaction);
  control("transport").value = choice(original.supports_websockets);
  for (const key of ["reuse", "incremental", "startup"]) {
    control(key).value = choice(original.websocket?.[key]);
  }
  control("transport").onchange = refreshCodexEditor;
  control("reuse").onchange = refreshCodexEditor;
  refreshCodexEditor();
}

export function refreshCodexEditor() {
  const protocol = configEl("cfg-provider-protocol").value.trim().toLowerCase();
  control("compaction").hidden = protocol !== "codex";
  control("ws").hidden = protocol !== "codex";
  const http = control("transport").value === "false";
  const single = control("reuse").value === "false";
  const incremental = control("incremental");
  const startup = control("startup");
  control("reuse").disabled = http;
  incremental.disabled = startup.disabled = http || single;
  if (single) {
    if (incremental.value === "true") incremental.value = "";
    if (startup.value !== "off") startup.value = "";
  }
  incremental.options[0].textContent = single ? "默认（随复用关闭）" : "默认（开启）";
  startup.options[0].textContent = single ? "默认（随复用关闭）" : "默认（预热）";
  control("ws-hint").textContent = http
    ? "所有模型仅使用 HTTP。WebSocket 配置会保留，重新启用后生效。"
    : single
      ? "每次请求新建连接时，增量传输和启动预热都会关闭。"
      : "启用预热后，首次请求前会发送空输入。增量传输要求历史匹配。若中转服务丢失上下文，可单独关闭增量传输。";
}

// The API patches supports_websockets separately but replaces websocket as a
// unit. Keep existing timeouts and compression, and omit unchanged sections.
export function readCodexEditor() {
  if (control("ws").hidden) return undefined;
  const patch = {};
  const version = control("remote-compaction").value;
  if (version !== choice(original.remote_compaction)) patch.remote_compaction = version;
  const transport = control("transport").value;
  if (transport !== choice(original.supports_websockets)) {
    patch.supports_websockets = transport === "" ? null : transport === "true";
  }
  for (const key of ["reuse", "incremental", "startup"]) {
    const value = control(key).value;
    if (value === choice(original.websocket?.[key])) continue;
    patch.websocket ??= { ...original.websocket };
    if (!value) delete patch.websocket[key];
    else patch.websocket[key] = key === "startup" ? value : value === "true";
  }
  return Object.keys(patch).length ? patch : undefined;
}
