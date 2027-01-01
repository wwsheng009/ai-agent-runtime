// 模型编辑器 DOM 回归测试（jsdom）：用真实 DOM 驱动 provider-editor.js 的
// 模型编辑器，验证「点击模型 → 面板回显 → 编辑 → 保存载荷」全链路。
// 被测：backend/cmd/aicli/commands/web/js/provider-editor.js + web/index.html
//       后端契约：POST /web/api/config/providers 的 model_capabilities 字段
//
// 运行：node backend/scripts/verify-micro-web-model-editor.mjs
// 依赖：frontend/node_modules 里的 jsdom（仓库已装，无需额外安装）。
import { JSDOM } from "../../frontend/node_modules/jsdom/lib/api.js";
import { readFileSync } from "node:fs";
import { fileURLToPath, pathToFileURL } from "node:url";
import { dirname, resolve } from "node:path";

const here = dirname(fileURLToPath(import.meta.url));
const webDir = resolve(here, "..", "cmd", "aicli", "commands", "web");

let failed = 0;
function check(name, ok, detail) {
  if (ok) { console.log("PASS " + name); return; }
  failed++;
  console.log("FAIL " + name + ": " + JSON.stringify(detail));
}

// ---- 用真实 index.html 片段搭出 provider 弹窗 DOM ----
const html = readFileSync(resolve(webDir, "index.html"), "utf8");
const start = html.indexOf('<div id="config-editor-overlay"');
const end = html.indexOf("<!-- Provider 自动导入", start);
if (start < 0 || end < 0) { throw new Error("provider editor not found in index.html"); }

const dom = new JSDOM(`<!doctype html><html><body>
  ${html.slice(start, end)}
  <datalist id="cfg-provider-protocol-options"></datalist>
</body></html>`, { pretendToBeVisual: true });

const { window } = dom;
globalThis.window = window;
globalThis.document = window.document;
// Node 24 的 globalThis.navigator 只有 getter，用 defineProperty 覆盖。
Object.defineProperty(globalThis, "navigator", { value: window.navigator, configurable: true });
globalThis.HTMLElement = window.HTMLElement;
globalThis.Option = window.Option;
globalThis.Node = window.Node;
globalThis.Event = window.Event;
window.HTMLElement.prototype.scrollIntoView = function () {};

// ---- fetch 桩：返回固定配置快照 / 保存响应 ----
const snapshot = {
  codex_user_agent_context: { os: "windows", os_version: "10.0.26300", architecture: "x86_64", terminal: "WindowsTerminal" },
  config_path: "/tmp/config.yaml",
  default_provider: "alpha",
  chat: { default_provider: "alpha", default_model: "m-a", reasoning_effort: "" },
  providers: [
    {
      name: "alpha", protocol: "openai", enabled: true,
      privacy: { inherit_rules: false, rules: [{ kind: "literal", pattern: " <private> ", replacement: "safe" }] },
      base_url: "https://api.example.com", api_path: "/v1/chat/completions",
      forward_url: "", default_model: "m-a",
      supported_models: ["m-a", "m-b", "m-c"],
      models: [
        {
          name: "m-a", user_agent: "saved-model-agent/1", prefer_websockets: true, privacy_enabled: true,
          reasoning_model: true, reasoning_efforts: ["low", "high"],
          reasoning_effort_budgets: { high: 16000 }, default_reasoning_effort: "high",
          compact_reasoning_effort: "low", max_context_tokens: 200000, max_tokens: 32000,
          auto_compact_ratio: 0.85, auto_compact_token_limit: 150000, auto_compact_mode: "native",
          auto_compact_round_limit: 8, auto_compact_round_mode: "request",
          supports_remote_compact: true, replay_reasoning_content: true,
          inline_reasoning: {
            mode: "auto",
            tags: ["analysis", "thinking"],
            answer_tags: ["final answer", "summary"],
            unclosed_policy: "tool_calls",
          },
          input_modalities: ["text", "image"],
          native_tools: { image_generation: true, images_generations_api: false,
            web_search: { supported: true, enabled: false, protocol: "responses" } },
        },
        { name: "m-b" },
        {
          name: "m-c", reasoning_model: true, reasoning_efforts: ["minimal"],
          auto_compact_round_limit: 4,
          user_agent_mode: "codex", codex_version: "0.170.0",
          replay_reasoning_content: false, prefer_websockets: false, input_modalities: ["text"],
        },
      ],
    },
  ],
};

let lastSaveBody = null;
let nativeMode = "prefer";
globalThis.fetch = (url, opts) => {
  if (String(url).endsWith("/web/api/config/providers/fetch-models")) {
    return Promise.resolve({ json: async () => ({
      status: "ok", models: ["m-b", "m-new"],
      model_metadata: { "m-b": { max_context_tokens: 300000 } },
    }) });
  }
  if (String(url).endsWith("/web/api/config/web-search")) {
    return Promise.resolve({ ok: nativeMode !== "error", json: async () => ({ nativeMode }) });
  }
  if (String(url).endsWith("/web/api/config") && !(opts && opts.method === "POST")) {
    return Promise.resolve({ json: () => Promise.resolve(snapshot) });
  }
  if (String(url).endsWith("/web/api/config/providers") && opts && opts.method === "POST") {
    lastSaveBody = JSON.parse(opts.body);
    return Promise.resolve({ json: () => Promise.resolve({ status: "ok", provider: lastSaveBody.name }) });
  }
  if (String(url).endsWith("/web/api/runtime")) {
    return Promise.resolve({ json: () => Promise.resolve({ provider: "alpha", model: "m-a" }) });
  }
  return Promise.resolve({ json: () => Promise.resolve({ status: "error", reason: "unexpected " + url }) });
};

const mod = await import(pathToFileURL(resolve(webDir, "js", "provider-editor.js")).href);
const cfgAdmin = await import(pathToFileURL(resolve(webDir, "js", "config-admin.js")).href);

const $ = (id) => document.getElementById(id);
// loadConfigAdmin() 不返回 promise（fire-and-forget），手动等微任务/宏任务跑完。
const flush = (ms = 20) => new Promise((r) => setTimeout(r, ms));
mod.initProviderEditor();
await cfgAdmin.loadConfigAdmin();
await flush();
mod.openProviderEditor("alpha");
await flush();

// ---- 1. 模型列表渲染 ----
const listEl = $("cfg-model-list");
const items = listEl.querySelectorAll("[data-model]");
check("model list renders all models", items.length === 3, items.length);
check("model count shown", /\b3\b/.test($("cfg-model-count").textContent), $("cfg-model-count").textContent);

// 未配置的 m-b 显示“未配置”，已配置的 m-a 有摘要 chip。
const mA = listEl.querySelector('[data-model="m-a"]');
const mB = listEl.querySelector('[data-model="m-b"]');
check("configured model marked", mA.classList.contains("configured"), mA.className);
check("unconfigured model shows empty chip",
  /未配置/.test(mB.textContent), mB.textContent);
check("summary chips include context size",
  /ctx\s*200K/.test(mA.textContent) && /out\s*32K/.test(mA.textContent), mA.textContent);
check("summary chip shows replay contract",
  /回传 reasoning/.test(mA.textContent), mA.textContent);
check("summary distinguishes requests from legacy turns",
  mA.textContent.includes("每 8 次请求压缩") &&
  listEl.querySelector('[data-model="m-c"]').textContent.includes("每 4 条消息压缩"));

// 旧的“每模型一行内联表单”容器应已不存在。
check("legacy inline editor removed", !$("cfg-model-reasoning-editors"), "still present");

// ---- 2. 点击模型打开面板并回显已保存配置 ----
mA.click();
const panel = $("cfg-model-editor");
check("panel opened on click", /m-a/.test(panel.textContent), panel.textContent.slice(0, 80));
check("panel marks default model", /默认模型/.test(panel.textContent), "no default chip");

const policy = $("cfg-policy-panel");
const apply = () => policy.querySelector("[data-policy-apply]");
const cancelPolicy = () => policy.querySelector("[data-policy-cancel]").click();
function applyPolicy() {
  if (apply().disabled) throw new Error($("cfg-policy-error").textContent);
  apply().click();
}
function section(name) {
  policy.querySelector(`[data-policy-section="${name}"]`).click();
}
function field(model, name) {
  // 重新选中模型后取面板字段当前值
  const item = $("cfg-model-list").querySelector(`[data-model="${model}"]`);
  if (!item.classList.contains("active")) {
    if (!policy.hidden) throw new Error(`close policy before switching to ${model}`);
    item.click();
  }
  if (/^(auto_compact_|supports_remote_compact|compact_session_strategy|min_|require_)/.test(name)) {
    if (policy.hidden) panel.querySelector("[data-policy-open]").click();
    const group = /^(min_|require_)/.test(name) ? "checks" : /prompt$/.test(name) ? "prompts"
      : /^(auto_compact_mode|supports_remote_compact|compact_session_strategy)$/.test(name) ? "method" : "conditions";
    if (!policy.querySelector(`[data-policy-section="${group}"][aria-current]`)) section(group);
    return policy.querySelector(`[data-field="${name}"]`);
  }
  return $("cfg-model-editor").querySelector(`[data-field="${name}"]`);
}
function selectUA(model, mode) {
  const select = field(model, "user_agent_mode");
  select.value = mode;
  select.dispatchEvent(new window.Event("change", { bubbles: true }));
}
function editCompact(model, name, value) {
  const input = field(model, name);
  input.value = value;
  input.dispatchEvent(new window.Event("change", { bubbles: true }));
}
check("legacy UA is custom", field("m-a", "user_agent_mode").value === "custom");
check("model User-Agent echoed", field("m-a", "user_agent").value === "saved-model-agent/1", field("m-a", "user_agent").value);
check("unconfigured model inherits without editable UA",
  field("m-b", "user_agent_mode").value === "inherit" &&
  field("m-b", "user_agent").disabled && field("m-b", "codex_version").disabled);
check("Codex mode and version echoed", field("m-c", "user_agent_mode").value === "codex" &&
  field("m-c", "codex_version").value === "0.170.0" && field("m-c", "user_agent").disabled);
check("privacy override echoed", field("m-a", "privacy_enabled").value === "true");
check("privacy inherits by default", field("m-b", "privacy_enabled").value === "");
const privacyList = document.getElementById("cfg-privacy-rules");
check("literal rule echoed as text", privacyList.querySelector("[data-pattern]").value === " <private> ");
document.getElementById("cfg-privacy-add").click();
privacyList.lastElementChild.querySelector("[data-kind]").value = "regex";
privacyList.lastElementChild.querySelector("[data-pattern]").value = "EMP-[0-9]+";
privacyList.lastElementChild.querySelector("[data-up]").click();
document.getElementById("cfg-privacy-add").click();
privacyList.lastElementChild.querySelector("[data-delete]").click();
field("m-c", "privacy_enabled").value = "false";
check("Codex WebSocket enabled echoed", field("m-a", "prefer_websockets").value === "true", field("m-a", "prefer_websockets").value);
check("Codex WebSocket false echoed", field("m-c", "prefer_websockets").value === "false", field("m-c", "prefer_websockets").value);
check("Codex WebSocket unset echoed", field("m-b", "prefer_websockets").value === "", field("m-b", "prefer_websockets").value);
check("context tokens echoed", field("m-a", "max_context_tokens").value === "200000", field("m-a", "max_context_tokens").value);
check("max output echoed", field("m-a", "max_tokens").value === "32000", field("m-a", "max_tokens").value);
check("summary replaces inline policy fields", !panel.querySelector('[data-field="auto_compact_mode"]') &&
  panel.querySelector(".cfg-policy-summary").textContent.includes("150000 tokens"));
check("auto compact ratio echoed", field("m-a", "auto_compact_ratio").value === "0.85", field("m-a", "auto_compact_ratio").value);
check("auto compact limit echoed", field("m-a", "auto_compact_token_limit").value === "150000", field("m-a", "auto_compact_token_limit").value);
const modeSelect = field("m-a", "auto_compact_mode");
check("compact mode includes local rules but not read-only handoff",
  modeSelect.tagName === "SELECT" && modeSelect.value === "native" &&
  Array.from(modeSelect.options, opt => opt.value).join("|") === "|auto|summary|native|deterministic|custom" &&
  policy.textContent.includes("普通模型接口") && policy.textContent.includes("V1 / V2"), modeSelect.outerHTML);
editCompact("m-a", "auto_compact_mode", "summary");
check("policy draft isolated until apply", $("config-editor-modal-body").hidden && !listEl.textContent.includes("模型摘要压缩"));
applyPolicy();
check("compact mode chip distinguishes summary from native capability",
  listEl.querySelector('[data-model="m-a"]').textContent.includes("模型摘要压缩") &&
  listEl.querySelector('[data-model="m-a"]').textContent.includes("支持原生协议压缩"));
check("request mode and threshold echoed with visible explanation",
  field("m-a", "auto_compact_round_limit").value === "8" &&
  policy.textContent.includes("上游配额") && policy.textContent.includes("下次业务请求前"));
cancelPolicy();
check("legacy threshold appears as message fallback", field("m-c", "auto_compact_message_limit").placeholder.includes("4"));
cancelPolicy();
check("empty requests by default", field("m-b", "auto_compact_round_limit").value === "");
cancelPolicy();
check("reasoning efforts echoed", field("m-a", "reasoning_efforts").value === "low, high", field("m-a", "reasoning_efforts").value);
check("effort budgets echoed", field("m-a", "reasoning_effort_budgets").value === "high: 16000", field("m-a", "reasoning_effort_budgets").value);
check("input modalities echoed", field("m-a", "input_modalities").value === "text, image", field("m-a", "input_modalities").value);
check("replay tri-state true selected", field("m-a", "replay_reasoning_content").value === "true", field("m-a", "replay_reasoning_content").value);
check("inline reasoning mode echoed", field("m-a", "inline_reasoning_mode").value === "auto", field("m-a", "inline_reasoning_mode").value);
check("inline reasoning tags echoed",
  field("m-a", "inline_reasoning_tags").value === "analysis, thinking", field("m-a", "inline_reasoning_tags").value);
check("inline reasoning answer tags echoed",
  field("m-a", "inline_reasoning_answer_tags").value === "final answer, summary", field("m-a", "inline_reasoning_answer_tags").value);
check("inline reasoning unclosed policy echoed",
  field("m-a", "inline_reasoning_unclosed_policy").value === "tool_calls", field("m-a", "inline_reasoning_unclosed_policy").value);
check("native tool image_generation checked", field("m-a", "image_generation").checked === true, "unchecked");
const searchField = field("m-a", "web_search");
const searchHint = $(searchField.getAttribute("aria-describedby"));
check("native search explicitly off", searchField.value === "false" && searchHint.textContent.includes("不会调用原生工具"));
check("inherit label shows global policy", searchField.options[0].text.includes("当前：优先使用模型原生搜索"));
searchField.value = "true";
searchField.dispatchEvent(new window.Event("change", { bubbles: true }));
check("native opt-in explains fees", searchHint.textContent.includes("额外计费"));
async function refreshPolicy(mode) {
  nativeMode = mode;
  window.dispatchEvent(new window.Event("focus"));
  await flush();
}
await refreshPolicy("adapters_only");
check("adapter lock preserves override", searchField.disabled && searchField.value === "true" &&
  searchHint.textContent.includes("解除强制") && listEl.textContent.includes("原生搜索优先（已暂停）"));
await refreshPolicy("error");
check("policy error does not imply off", searchField.disabled && searchHint.textContent.includes("无法读取"));
await refreshPolicy("off");
check("unlock restores model override", !searchField.disabled && searchField.value === "true" &&
  searchField.options[0].text.includes("当前：默认使用独立适配器"));
check("native tool images_api unchecked", field("m-a", "images_generations_api").checked === false, "checked");
check("native capability stays enabled", field("m-a", "supports_remote_compact").value === "true");
cancelPolicy();
check("missing native capability stays unset", field("m-b", "supports_remote_compact").value === "");
cancelPolicy();

// m-c 的 replay_reasoning_content=false 必须与“未声明”区分开。
check("replay tri-state false selected", field("m-c", "replay_reasoning_content").value === "false", field("m-c", "replay_reasoning_content").value);
check("replay tri-state unset for m-b", field("m-b", "replay_reasoning_content").value === "", field("m-b", "replay_reasoning_content").value);
check("inline reasoning unset for m-b",
  field("m-b", "inline_reasoning_mode").value === "" && field("m-b", "inline_reasoning_tags").value === "",
  field("m-b", "inline_reasoning_mode").value);

// ---- 3. 编辑上下文大小并保存 ----
editCompact("m-c", "auto_compact_mode", "custom");
check("custom fields visible", !!field("m-c", "auto_compact_prompt"));
check("both editable prompts default to the same workspace path",
  field("m-c", "auto_compact_prompt").value === "请将当前会话的交接文档保存到工作区根目录下的 ./.tmp/{{file}}，简要说明任务目标、已完成工作、未完成事项、关键注意事项及下一步操作。" &&
  field("m-c", "auto_compact_resume_prompt").value === "阅读工作区根目录下的 ./.tmp/{{file}}，了解之前的工作进度，继续执行未完成的任务。");
editCompact("m-c", "auto_compact_prompt", "  交接目标\n验证结果写入 notes/next.md\n");
editCompact("m-c", "auto_compact_resume_prompt", "  ");
$("config-provider-form").dispatchEvent(new window.Event("submit", { cancelable: true, bubbles: true }));
check("blank resume prompt blocks apply and save", lastSaveBody === null && apply().disabled &&
  field("m-c", "auto_compact_resume_prompt").getAttribute("aria-invalid") === "true");
editCompact("m-c", "auto_compact_resume_prompt", "读取 notes/next.md 继续");
editCompact("m-c", "auto_compact_mode", "summary");
editCompact("m-c", "auto_compact_mode", "custom");
editCompact("m-c", "auto_compact_round_limit", "2.5");
section("method");
$("config-provider-form").dispatchEvent(new window.Event("submit", { cancelable: true, bubbles: true }));
check("invalid count blocks apply and save even on another section",
  lastSaveBody === null && apply().disabled && $("cfg-policy-error").textContent.includes("压缩条件"));
editCompact("m-c", "auto_compact_round_limit", "12");
check("request and legacy message triggers preview together", /12 次成功请求.*4 条窗口消息/.test($("cfg-policy-preview").textContent));
applyPolicy();
check("count edits update both summary chips on apply",
  listEl.querySelector('[data-model="m-c"]').textContent.includes("每 12 次请求压缩") &&
  listEl.querySelector('[data-model="m-c"]').textContent.includes("每 4 条消息压缩"));
check("custom fields hidden on other model", !field("m-a", "auto_compact_prompt"));
cancelPolicy();
field("m-a", "user_agent").value = "codex_cli_rs/1.2.3 (old host)";
selectUA("m-a", "codex");
check("only explicit switch prefills old Codex version", field("m-a", "codex_version").value === "1.2.3");
field("m-a", "codex_version").value = "invalid";
field("m-c", "user_agent_mode");
$("config-provider-form").dispatchEvent(new window.Event("submit", { cancelable: true, bubbles: true }));
check("invalid version blocks save and focuses affected model",
  lastSaveBody === null && document.activeElement === panel.querySelector('[data-field="codex_version"]') &&
  document.activeElement.getAttribute("aria-invalid") === "true");
const version = field("m-a", "codex_version");
version.value = "0.180.0";
version.dispatchEvent(new window.Event("input", { bubbles: true }));
check("preview reflects runtime host", $("cfg-model-ua-note").textContent.includes(
  "codex_cli_rs/0.180.0 (Windows 10.0.26300; x86_64; WindowsTerminal)"), $("cfg-model-ua-note").textContent);
selectUA("m-c", "custom");
field("m-c", "user_agent").value = "0.180.0";
const ctx = field("m-a", "max_context_tokens");
ctx.value = "400000";
field("m-a", "prefer_websockets").value = "true";
const out = field("m-a", "max_tokens");
out.value = "64000";
const replay = field("m-a", "replay_reasoning_content");
replay.value = "";
replay.dispatchEvent(new window.Event("change", { bubbles: true }));
const inlineMode = field("m-a", "inline_reasoning_mode");
inlineMode.value = "tags";
inlineMode.dispatchEvent(new window.Event("change", { bubbles: true }));
const inlineTags = field("m-a", "inline_reasoning_tags");
inlineTags.value = "analysis, custom";
const inlineAnswerTags = field("m-a", "inline_reasoning_answer_tags");
inlineAnswerTags.value = "final answer";
const inlineUnclosed = field("m-a", "inline_reasoning_unclosed_policy");
inlineUnclosed.value = "keep";
inlineUnclosed.dispatchEvent(new window.Event("change", { bubbles: true }));
await refreshPolicy("adapters_only");
check("search stays locked during unrelated edits", field("m-a", "web_search").disabled);
$("config-provider-form").dispatchEvent(new window.Event("submit", { cancelable: true, bubbles: true }));
await flush(30);
nativeMode = "off";

check("save issued", lastSaveBody !== null, "no POST");
if (lastSaveBody) {
  const caps = lastSaveBody.model_capabilities;
  check("ordered redaction rules saved", JSON.stringify(lastSaveBody.privacy) === JSON.stringify({
    inherit_rules: false, rules: [{ kind: "regex", pattern: "EMP-[0-9]+", replacement: "" }, ...snapshot.providers[0].privacy.rules]
  }), lastSaveBody.privacy);
  check("privacy overrides saved", caps["m-a"].privacy_enabled === true &&
    caps["m-b"].privacy_enabled === null && caps["m-c"].privacy_enabled === false);
  const search = caps["m-a"].native_tools.web_search;
  check("native search enabled and protocol preserved", search.enabled && search.supported && search.protocol === "responses", search);
  check("model_capabilities payload used", !!caps && !lastSaveBody.reasoning, Object.keys(lastSaveBody));
  check("Codex saves version without host or stale custom UA", caps["m-a"].user_agent_mode === "codex" &&
    caps["m-a"].codex_version === "0.180.0" && !("user_agent" in caps["m-a"]), caps["m-a"]);
  check("custom numeric UA stays literal", caps["m-c"].user_agent_mode === "custom" &&
    caps["m-c"].user_agent === "0.180.0" && !("codex_version" in caps["m-c"]), caps["m-c"]);
  check("unset UA remains unconfigured", !caps["m-b"].user_agent_mode && !caps["m-b"].user_agent, caps["m-b"]);
  check("Codex WebSocket preference submitted", caps["m-a"].prefer_websockets === true, caps["m-a"].prefer_websockets);
  check("explicit false WebSocket preference preserved", caps["m-c"].prefer_websockets === false, caps["m-c"].prefer_websockets);
  check("unset WebSocket preference remains null", caps["m-b"].prefer_websockets === null, caps["m-b"].prefer_websockets);
  check("edited context tokens submitted", caps["m-a"].max_context_tokens === 400000, caps["m-a"].max_context_tokens);
  check("edited max tokens submitted", caps["m-a"].max_tokens === 64000, caps["m-a"].max_tokens);
  check("preserved reasoning fields submitted",
    caps["m-a"].reasoning_model === true &&
    JSON.stringify(caps["m-a"].reasoning_efforts) === JSON.stringify(["low", "high"]) &&
    caps["m-a"].default_reasoning_effort === "high", caps["m-a"]);
  check("preserved budgets submitted",
    caps["m-a"].reasoning_effort_budgets.high === 16000, caps["m-a"].reasoning_effort_budgets);
  check("preserved auto compact submitted",
    caps["m-a"].auto_compact_ratio === 0.85 && caps["m-a"].auto_compact_token_limit === 150000 &&
    caps["m-a"].auto_compact_mode === "summary" && caps["m-a"].supports_remote_compact === true, caps["m-a"]);
  check("custom handoff prompts stay model scoped",
    caps["m-c"].auto_compact_mode === "custom" && caps["m-b"].auto_compact_mode === "" &&
    caps["m-c"].auto_compact_prompt === "  交接目标\n验证结果写入 notes/next.md\n" && caps["m-c"].auto_compact_resume_prompt === "读取 notes/next.md 继续" &&
    !caps["m-a"].auto_compact_prompt && !caps["m-b"].auto_compact_resume_prompt, caps);
  check("request setting saved independently and untouched defaults stay empty",
    caps["m-a"].auto_compact_round_mode === "request" && caps["m-a"].auto_compact_round_limit === 8 &&
    caps["m-c"].auto_compact_round_mode === "request" && caps["m-c"].auto_compact_round_limit === 12 &&
    caps["m-c"].auto_compact_message_limit === 4 &&
    caps["m-b"].auto_compact_round_mode === "" && caps["m-b"].auto_compact_round_limit === 0, caps);
  check("preserved native tools submitted",
    caps["m-a"].native_tools.image_generation === true && caps["m-a"].native_tools.images_generations_api === false, caps["m-a"].native_tools);
  check("preserved input modalities submitted",
    JSON.stringify(caps["m-a"].input_modalities) === JSON.stringify(["text", "image"]), caps["m-a"].input_modalities);
  check("cleared replay contract submitted as null",
    caps["m-a"].replay_reasoning_content === null, caps["m-a"].replay_reasoning_content);
  check("inline reasoning edits submitted",
    caps["m-a"].inline_reasoning.mode === "tags" &&
    JSON.stringify(caps["m-a"].inline_reasoning.tags) === JSON.stringify(["analysis", "custom"]) &&
    JSON.stringify(caps["m-a"].inline_reasoning.answer_tags) === JSON.stringify(["final answer"]) &&
    caps["m-a"].inline_reasoning.unclosed_policy === "keep",
    caps["m-a"].inline_reasoning);
  check("disabled inline reasoning submitted as off",
    caps["m-c"].inline_reasoning.mode === "off", caps["m-c"].inline_reasoning);
  check("replay false preserved for m-c",
    caps["m-c"].replay_reasoning_content === false, caps["m-c"].replay_reasoning_content);
  check("unconfigured model cleared on submit",
    caps["m-b"].max_context_tokens === 0 && caps["m-b"].reasoning_efforts.length === 0, caps["m-b"]);
  check("supported models submitted",
    JSON.stringify(lastSaveBody.supported_models) === JSON.stringify(["m-a", "m-b", "m-c"]), lastSaveBody.supported_models);
}

mod.openProviderEditor("alpha");
editCompact("m-a", "auto_compact_message_limit", "8");
editCompact("m-a", "auto_compact_round_limit", "");
editCompact("m-a", "supports_remote_compact", "false");
applyPolicy();
check("switching to messages disables requests",
  listEl.querySelector('[data-model="m-a"]').textContent.includes("每 8 条消息压缩") &&
  !listEl.querySelector('[data-model="m-a"]').textContent.includes("次请求压缩"));
editCompact("m-c", "auto_compact_message_limit", "0");
applyPolicy();
selectUA("m-c", "inherit");
$("config-provider-form").dispatchEvent(new window.Event("submit", { cancelable: true, bubbles: true }));
await flush(30);
const inherited = lastSaveBody.model_capabilities["m-c"];
const turns = lastSaveBody.model_capabilities["m-a"];
check("explicit native opt-out persists", turns.supports_remote_compact === false && !turns.clear_supports_remote_compact, turns);
check("unset native is not an opt-out", inherited.supports_remote_compact === null && inherited.clear_supports_remote_compact, inherited);
check("explicit messages replace request without changing compact strategy",
  turns.auto_compact_round_mode === "request" && turns.auto_compact_round_limit === 0 && turns.auto_compact_message_limit === 8 &&
  turns.auto_compact_mode === "native", turns);
check("zero disables the count trigger without adding a mode to a legacy model",
  inherited.auto_compact_round_limit === 4 && inherited.auto_compact_round_mode === "" && inherited.auto_compact_message_limit === 0, inherited);
check("explicit inherit clears previous values", inherited.user_agent_mode === "inherit" &&
  !("user_agent" in inherited) && !("codex_version" in inherited), inherited);

// ---- 4. 过滤 + 从列表移除 + 设为默认模型 ----
mod.openProviderEditor("alpha");
const filter = $("cfg-model-filter");
filter.value = "m-b";
filter.dispatchEvent(new window.Event("input", { bubbles: true }));
check("filter narrows list",
  $("cfg-model-list").querySelectorAll("[data-model]").length === 1, "count");
check("filter count text", /1 \/ 3/.test($("cfg-model-count").textContent), $("cfg-model-count").textContent);
filter.value = "";
filter.dispatchEvent(new window.Event("input", { bubbles: true }));

$("cfg-model-list").querySelector('[data-model="m-b"]').click();
$("cfg-model-editor").querySelector('[data-action="set-default-model"]').click();
check("set default model action", $("cfg-provider-default-model").value === "m-b", $("cfg-provider-default-model").value);

$("cfg-model-editor").querySelector('[data-action="remove-model"]').click();
check("remove model from list",
  !$("cfg-model-list").querySelector('[data-model="m-b"]') &&
  $("cfg-provider-models").value.indexOf("m-b") < 0, $("cfg-provider-models").value);
check("panel closed after remove",
  /点击左侧任一模型/.test($("cfg-model-editor").textContent), $("cfg-model-editor").textContent.slice(0, 60));

// ---- 5. 手工新增模型后可在编辑器中打开 ----
const ta = $("cfg-provider-models");
ta.value = ta.value + "\nm-new";
ta.dispatchEvent(new window.Event("input", { bubbles: true }));
check("new model appears in list",
  !!$("cfg-model-list").querySelector('[data-model="m-new"]'), "missing");
$("cfg-model-list").querySelector('[data-model="m-new"]').click();
check("new model panel shows empty config",
  field("m-new", "max_context_tokens").value === "" && field("m-new", "replay_reasoning_content").value === "",
  field("m-new", "max_context_tokens").value);
// 编辑新模型后保存应带上它。
field("m-new", "max_context_tokens").value = "8000";
$("config-provider-form").dispatchEvent(new window.Event("submit", { cancelable: true, bubbles: true }));
await flush(30);
check("new model capabilities submitted",
  lastSaveBody && lastSaveBody.model_capabilities["m-new"].max_context_tokens === 8000,
  lastSaveBody && lastSaveBody.model_capabilities["m-new"]);

// ---- 6. 输入模态 chip 多选（取代逗号分隔自由文本框）----
mod.openProviderEditor("alpha");
$("cfg-model-list").querySelector('[data-model="m-a"]').click();

function modChip(code) {
  return $("cfg-model-editor").querySelector(`[data-modality="${code}"]`);
}
function modNote() {
  return $("cfg-model-editor").querySelector("[data-modality-note]").textContent;
}
function clickMod(code) {
  const box = modChip(code);
  box.checked = !box.checked;
  box.dispatchEvent(new window.Event("change", { bubbles: true }));
}

// 词表 5 项全部渲染，已保存值（text, image）对应 chip 处于勾选态。
check("modality chips render full vocabulary",
  ["text", "image", "audio", "video", "file"].every((c) => !!modChip(c)),
  Array.from($("cfg-model-editor").querySelectorAll("[data-modality]"))
    .map((b) => b.getAttribute("data-modality")).join(","));
check("saved modalities checked as chips",
  modChip("text").checked === true && modChip("image").checked === true &&
  modChip("audio").checked === false, `text=${modChip("text").checked} image=${modChip("image").checked}`);

// 点 chip 必须同步隐藏输入（草稿收集器读它），提交载荷随之变化。
clickMod("audio");
check("chip click syncs hidden field",
  field("m-a", "input_modalities").value === "text, image, audio", field("m-a", "input_modalities").value);
check("inert modality flagged in note",
  /audio/.test(modNote()) && /不生效/.test(modNote()), modNote());

// 跨字段约束：image_generation 开着但缺 image 时必须给出警告（images.go 要求
// text 与 image 同时存在才生效）。
clickMod("image");
check("image_generation without image warns",
  /需要同时勾选/.test(modNote()), modNote());
clickMod("image");
check("warning clears when constraint satisfied",
  !/需要同时勾选/.test(modNote()), modNote());

// 全部取消 = 回到「未声明」，而不是写成空字符串。
// 注意优先级：image_generation 仍开着时，警告比「未声明」更可操作，优先显示。
clickMod("text"); clickMod("image"); clickMod("audio");
check("all modalities cleared to undeclared",
  field("m-a", "input_modalities").value === "", JSON.stringify(field("m-a", "input_modalities").value));
check("warning outranks undeclared note while image_generation on",
  /需要同时勾选/.test(modNote()), modNote());

// 关掉 image_generation 后，「未声明」提示才露出来。
const genBox = $("cfg-model-editor").querySelector('[data-field="image_generation"]');
genBox.checked = false;
genBox.dispatchEvent(new window.Event("change", { bubbles: true }));
check("undeclared modalities note", /未声明/.test(modNote()), modNote());
genBox.checked = true;
genBox.dispatchEvent(new window.Event("change", { bubbles: true }));

// 词表外的值（手写配置 / 将来新增的模态）必须原样保留，不能被 chip 组吃掉。
clickMod("text");
const unknownBox = document.createElement("input");
unknownBox.type = "checkbox";
unknownBox.setAttribute("data-modality", "pdf");
unknownBox.checked = true;
$("cfg-model-editor").querySelector(".cfg-modalities").appendChild(unknownBox);
unknownBox.dispatchEvent(new window.Event("change", { bubbles: true }));
check("out-of-vocabulary value preserved",
  field("m-a", "input_modalities").value === "text, pdf", field("m-a", "input_modalities").value);

$("config-provider-form").dispatchEvent(new window.Event("submit", { cancelable: true, bubbles: true }));
await flush(30);
check("chip edits submitted",
  lastSaveBody && JSON.stringify(lastSaveBody.model_capabilities["m-a"].input_modalities) ===
    JSON.stringify(["text", "pdf"]), lastSaveBody && lastSaveBody.model_capabilities["m-a"].input_modalities);

// ---- 7. 手动添加 / 移除模型 ----
mod.openProviderEditor("alpha");
$("cfg-model-list").querySelector('[data-model="m-a"]').click();

function addInput() { return $("cfg-model-add"); }
function pressAdd(value) {
  addInput().value = value;
  addInput().dispatchEvent(new window.KeyboardEvent("keydown", { key: "Enter", bubbles: true }));
}
function modelIds() {
  return Array.from($("cfg-model-list").querySelectorAll("[data-model]"))
    .map((n) => n.getAttribute("data-model"));
}
function notice() {
  const n = $("cfg-model-notice");
  return n.hidden ? "" : n.textContent;
}
function rowRemove(model) {
  return $("cfg-model-list").querySelector(`[data-remove-model="${model}"]`);
}

// 手动添加单个模型：回车即可，不需要去上方文本域。
check("add input exists", !!addInput(), "missing #cfg-model-add");
pressAdd("gpt-5-mini");
check("manual add appends model", modelIds().join(",") === "m-a,m-b,m-c,gpt-5-mini", modelIds().join(","));
check("manual add writes models textarea",
  $("cfg-provider-models").value.split(/\r?\n/).pop() === "gpt-5-mini",
  JSON.stringify($("cfg-provider-models").value));
check("manual add opens new model panel",
  /gpt-5-mini/.test($("cfg-model-editor").textContent), "panel did not open");
check("manual add notice", /已添加 gpt-5-mini/.test(notice()), notice());

// 粘贴多个（空格分隔）应一次全部加入，并点名跳过的重复项。
pressAdd("claude-x claude-y m-a");
check("paste multiple adds all",
  modelIds().join(",") === "m-a,m-b,m-c,gpt-5-mini,claude-x,claude-y", modelIds().join(","));
check("paste multiple reports skipped duplicate",
  /跳过：m-a/.test(notice()), notice());

// 重复添加不产生重复行。
pressAdd("m-a");
check("duplicate add is a no-op", modelIds().filter((m) => m === "m-a").length === 1, modelIds().join(","));
check("duplicate add explains", /已在列表中/.test(notice()), notice());

// 行内 × 直接移除，不必先打开面板；且点 × 不能被当成「选中该模型」。
// 此时选中的是 claude-x（上一次批量添加把它打开了），移除 m-c 不该动它。
check("row remove button exists per row",
  ["m-a", "m-b", "m-c"].every((m) => !!rowRemove(m)), "missing ×");
rowRemove("m-c").click();
check("row remove drops model", !modelIds().includes("m-c"), modelIds().join(","));
check("row remove drops from textarea",
  !$("cfg-provider-models").value.split(/\r?\n/).includes("m-c"),
  JSON.stringify($("cfg-provider-models").value));
check("removing another model leaves open panel alone",
  /claude-x/.test($("cfg-model-editor").textContent), $("cfg-model-editor").textContent.slice(0, 40));
check("row remove offers undo", /已移除 m-c/.test(notice()), notice());

// 撤销：模型回到原位置（插在 m-b 之后，而不是追加到末尾）。
$("cfg-model-notice").querySelector('[data-action="undo-remove-model"]').click();
check("undo restores model at original index",
  modelIds().join(",") === "m-a,m-b,m-c,gpt-5-mini,claude-x,claude-y", modelIds().join(","));

// 移除当前选中的模型时，面板要收起来。
rowRemove("claude-x").click();
check("removing selected model closes panel",
  /点击左侧任一模型/.test($("cfg-model-editor").textContent), $("cfg-model-editor").textContent.slice(0, 40));
$("cfg-model-notice").querySelector('[data-action="undo-remove-model"]').click();

// 移除会连带丢掉草稿：提示要点名，撤销要把草稿一起还回来。
$("cfg-model-list").querySelector('[data-model="m-a"]').click();
field("m-a", "max_context_tokens").value = "123456";
rowRemove("m-a").click();
check("remove of configured model warns about losing config",
  /含已填配置/.test(notice()), notice());
$("cfg-model-notice").querySelector('[data-action="undo-remove-model"]').click();
check("undo restores draft too",
  field("m-a", "max_context_tokens").value === "123456", field("m-a", "max_context_tokens").value);
check("undo clears the undo button",
  !$("cfg-model-notice").querySelector('[data-action="undo-remove-model"]'), "undo still offered");

// 新增的模型在保存时必须真的进 payload；移除的（这次不撤销）必须不在里面。
rowRemove("m-c").click();
$("config-provider-form").dispatchEvent(new window.Event("submit", { cancelable: true, bubbles: true }));
await flush(30);
check("added models submitted",
  lastSaveBody && ["gpt-5-mini", "claude-x", "claude-y"].every((m) => lastSaveBody.supported_models.includes(m)),
  lastSaveBody && lastSaveBody.supported_models);
check("removed model not submitted",
  lastSaveBody && !lastSaveBody.supported_models.includes("m-c"),
  lastSaveBody && lastSaveBody.supported_models);

// 换 provider 重开编辑器：待添加的 id 和提示行都不能从上一个 provider 残留。
// （这行为本来是漏的：只重置了过滤框，添加框留着上一个 provider 的半截输入。）
addInput().value = "leftover-id";
mod.openProviderEditor("beta");
check("reopen clears pending add input", addInput().value === "", JSON.stringify(addInput().value));
check("reopen clears notice", notice() === "", notice());

// ---- 8. Codex WebSocket 三态：切换模型后提交，再用配置快照重开 ----
// 此处只验证 DOM/载荷/快照回显；真实落盘和 GET 回读由 Go handler 测试覆盖。
for (const choice of ["true", "false", "", "true"]) {
  mod.openProviderEditor("alpha");
  const transport = field("m-b", "prefer_websockets");
  transport.value = choice;
  transport.dispatchEvent(new window.Event("change", { bubbles: true }));
  field("m-a", "prefer_websockets"); // 让当前编辑面板离开 m-b，检查草稿是否保留。
  lastSaveBody = null;
  $("config-provider-form").dispatchEvent(new window.Event("submit", { cancelable: true, bubbles: true }));
  await flush(30);
  const expected = choice === "" ? null : choice === "true";
  check(`WebSocket ${JSON.stringify(choice)} submitted after switching models`,
    lastSaveBody?.model_capabilities["m-b"].prefer_websockets === expected,
    lastSaveBody?.model_capabilities["m-b"]);

  // GET 快照对未声明值省略该键，对显式 false 必须保留。
  const savedModel = snapshot.providers[0].models.find((model) => model.name === "m-b");
  if (expected === null) delete savedModel.prefer_websockets;
  else savedModel.prefer_websockets = expected;
  cfgAdmin.loadConfigAdmin();
  await flush();
  mod.openProviderEditor("alpha");
  check(`WebSocket ${JSON.stringify(choice)} restored after reopening`,
    field("m-b", "prefer_websockets").value === choice,
    field("m-b", "prefer_websockets").value);
}

// Provider settings use sparse patches. A null preference or empty websocket
// section clears an override, while an omitted section leaves it alone.
const ws = (key) => $("cfg-codex-" + key);
function setWS(key, value) {
  ws(key).value = value;
  ws(key).dispatchEvent(new window.Event("change", { bubbles: true }));
}
async function submitProvider() {
  lastSaveBody = null;
  $("config-provider-form").dispatchEvent(new window.Event("submit", { cancelable: true, bubbles: true }));
  await flush(30);
  if (!lastSaveBody) throw new Error("provider submit failed");
  return lastSaveBody;
}
async function submitWS() {
  return (await submitProvider()).codex;
}
mod.openProviderEditor("alpha");
check("WS settings hidden for OpenAI", ws("ws").hidden && !lastSaveBody?.codex);
check("non-Codex hides the provider compaction protocol", ws("compaction").hidden);
check("non-Codex hides session strategy", !field("m-a", "compact_session_strategy"));
check("non-Codex only shows window triggers", field("m-a", "auto_compact_message_limit") &&
  !policy.querySelector('[data-field^="auto_compact_call_"], [data-field^="auto_compact_assistant_turn_"], [data-action="budget-template"]'));
cancelPolicy();
$("cfg-provider-protocol").value = "codex";
$("cfg-provider-protocol").dispatchEvent(new window.Event("input", { bubbles: true }));
check("strategy inherits by default", field("m-a", "compact_session_strategy").value === "");
section("conditions");
check("four policy sections for Codex", Array.from(policy.querySelectorAll("[data-policy-section]"),
  node => node.dataset.policySection).join("|") === "conditions|method|checks|prompts");
check("window and upstream limits share the conditions page", policy.querySelector('[data-field="auto_compact_message_limit"]') &&
  policy.querySelector('[data-field="auto_compact_call_limit"]').closest("fieldset").querySelector("legend").textContent === "上游会话限额（Codex）");
policy.querySelector('[data-action="budget-template"]').click();
check("template does not silently change the session strategy", apply().disabled &&
  $("cfg-policy-error").textContent.startsWith("压缩方式：") && field("m-a", "compact_session_strategy").value === "");
cancelPolicy();
const protocolVersion = ws("remote-compaction");
check("Codex reveals default V1 and both explicit versions", !ws("compaction").hidden &&
  protocolVersion.value === "" && protocolVersion.selectedOptions[0].textContent.includes("V1") &&
  Array.from(protocolVersion.options, option => option.value).join("|") === "|v1|v2");
editCompact("m-a", "auto_compact_mode", "native");
editCompact("m-a", "compact_session_strategy", "new_session");
lastSaveBody = null;
$("config-provider-form").dispatchEvent(new window.Event("submit", { cancelable: true, bubbles: true }));
await flush();
check("native cannot change sessions", !lastSaveBody && apply().disabled && $("cfg-policy-error").textContent.includes("原生压缩"));
editCompact("m-a", "auto_compact_mode", "summary");
applyPolicy();
field("m-b", "auto_compact_mode");
cancelPolicy();
check("model switch keeps session strategy", field("m-a", "compact_session_strategy").value === "new_session");
cancelPolicy();
check("Codex protocol reveals WS defaults", !ws("ws").hidden &&
  ws("reuse").selectedOptions[0].textContent.includes("同一会话") &&
  ws("incremental").selectedOptions[0].textContent.includes("开启") &&
  ws("startup").selectedOptions[0].textContent.includes("预热"));
check("inherited WS defaults not written", await submitWS() === undefined);
check("session change submitted", lastSaveBody.model_capabilities["m-a"].compact_session_strategy === "new_session");

async function reopenWS(codex) {
  Object.assign(snapshot.providers[0], { protocol: "codex", codex });
  cfgAdmin.loadConfigAdmin();
  await flush();
  mod.openProviderEditor("alpha");
}
const provider = snapshot.providers[0];
provider.wildcard_model = { name: "*", compact_session_strategy: "new_session", auto_compact_call_limit: 95,
  auto_compact_call_reserve: 5, session_requirements: { require_system_instruction: true } };
Object.assign(provider.models[1], { auto_compact_message_limit: 12, session_requirements: {
  require_system_instruction: false, min_user_interactions: 0,
} });
await reopenWS({});
$("config-provider-form").dispatchEvent(new window.Event("submit", { cancelable: true, bubbles: true }));
check("save reopens the invalid model's method and focuses its strategy", !policy.hidden &&
  document.activeElement.dataset.field === "compact_session_strategy" && apply().disabled);
editCompact("m-a", "auto_compact_mode", "summary");
applyPolicy();
check("wildcard is a separate editable card", field("*", "auto_compact_call_limit").value === "95");
policy.querySelector("[data-policy-reset]").click();
check("reset only changes the draft", field("*", "auto_compact_call_limit").value === "");
cancelPolicy();
check("cancel restores wildcard and focus", document.activeElement === panel.querySelector("[data-policy-open]") &&
  field("*", "auto_compact_call_limit").value === "95");
cancelPolicy();
check("wildcard preview and field source",
  field("m-b", "auto_compact_call_limit").placeholder.includes("*") &&
  $("cfg-policy-preview").textContent.includes("90"));
check("saved zero and false echoed", field("m-b", "min_user_interactions").value === "0" &&
  field("m-b", "require_system_instruction").value === "false");
editCompact("m-b", "auto_compact_message_limit", "");
editCompact("m-b", "auto_compact_call_limit", "5");
lastSaveBody = null;
$("config-provider-form").dispatchEvent(new window.Event("submit", { cancelable: true, bubbles: true }));
await flush();
check("inherited reserve blocks invalid save", !lastSaveBody && apply().disabled &&
  $("cfg-policy-error").textContent.startsWith("压缩条件：") &&
  field("m-b", "auto_compact_call_reserve").getAttribute("aria-invalid") === "true");
editCompact("m-b", "auto_compact_call_limit", "0");
editCompact("m-b", "min_user_interactions", "");
applyPolicy();
editCompact("m-c", "auto_compact_message_limit", "42");
policy.querySelector('[data-action="budget-template"]').click();
check("template preserves the window limit in the same preview row",
  /42 条窗口消息 或 上游助手 75 轮.*或 上游调用 90 次/.test($("cfg-policy-preview").querySelector("dd").textContent));
section("checks");
policy.querySelector('[data-action="requirements-template"]').click();
check("soft thresholds preview", /75.*90/.test($("cfg-policy-preview").textContent));
editCompact("m-c", "min_history_assistant_messages", "75");
check("impossible history flagged", apply().disabled && $("cfg-policy-error").textContent.includes("无法满足"));
editCompact("m-c", "min_history_assistant_messages", "15");
applyPolicy();
const policySave = await submitProvider();
const policyCards = policySave.model_capabilities;
check("wildcard not advertised", !policySave.supported_models.includes("*") && policyCards["*"].auto_compact_call_limit === 95);
check("zero, false, null and omission remain distinct", policyCards["m-b"].auto_compact_call_limit === 0 &&
  policyCards["m-b"].session_requirements.require_system_instruction === false &&
  policyCards["m-b"].session_requirements.min_user_interactions === null &&
  policyCards["m-b"].auto_compact_message_limit === null && !("auto_compact_call_limit" in policyCards["m-a"]));
check("both templates submitted without migrating request mode", policyCards["m-c"].session_requirements.min_history_assistant_messages === 15 &&
  policyCards["m-c"].auto_compact_assistant_turn_limit === 80 && policyCards["m-a"].auto_compact_round_mode === "request");
provider.supported_models.push("*");
await reopenWS({});
editCompact("m-b", "auto_compact_call_limit", "0");
applyPolicy();
$("cfg-provider-fetch-models-btn").click();
await flush();
check("refresh updates endpoint metadata", field("m-b", "max_context_tokens").value === "300000");
check("refresh keeps editable wildcard but not as default action",
  field("*", "auto_compact_call_limit").value === "95" && !panel.querySelector('[data-action="set-default-model"]'));
cancelPolicy();
const refreshed = await submitProvider();
check("refresh preserves explicit supported wildcard and local zero/false",
  refreshed.supported_models.includes("*") && refreshed.model_capabilities["m-b"].auto_compact_call_limit === 0 &&
  refreshed.model_capabilities["m-b"].session_requirements.require_system_instruction === false &&
  refreshed.model_capabilities["*"].auto_compact_call_limit === 95);
provider.supported_models.pop();
delete provider.wildcard_model;
delete provider.models[1].session_requirements;
delete provider.models[1].auto_compact_message_limit;
await reopenWS({ supports_websockets: false });
check("forced HTTP does not disable compaction", !protocolVersion.disabled);
setWS("remote-compaction", "v2");
const v2Patch = await submitWS();
check("only the changed protocol is submitted", JSON.stringify(v2Patch) === '{"remote_compaction":"v2"}');
await reopenWS({ ...v2Patch, supports_websockets: false });
check("V2 restored after reopen", protocolVersion.value === "v2");
setWS("transport", "true");
check("transport change does not rewrite V2", JSON.stringify(await submitWS()) === '{"supports_websockets":true}');
await reopenWS({ remote_compaction: "v2" });
setWS("remote-compaction", "v1");
setWS("transport", "false");
const v1Patch = await submitWS();
check("explicit V1 and HTTP submitted together", v1Patch?.remote_compaction === "v1" && v1Patch.supports_websockets === false);
await reopenWS(v1Patch);
check("explicit V1 differs from the default", protocolVersion.value === "v1");
setWS("remote-compaction", "");
check("reset clears just the protocol override", JSON.stringify(await submitWS()) === '{"remote_compaction":""}');
const advanced = { compression: false, connect_timeout: 5000000000 };
await reopenWS({ identity_mode: "headers", websocket: advanced });
setWS("transport", "true");
setWS("incremental", "false");
setWS("startup", "off");
let patchWS = await submitWS();
check("WS explicit off and hidden tuning saved", patchWS?.supports_websockets === true &&
  patchWS.websocket.incremental === false && patchWS.websocket.startup === "off" &&
  patchWS.websocket.connect_timeout === advanced.connect_timeout && patchWS.websocket.compression === false &&
  !("reuse" in patchWS.websocket), patchWS);
await reopenWS(patchWS);
check("provider WS choices restored", ws("transport").value === "true" &&
  ws("incremental").value === "false" && ws("startup").value === "off");
setWS("transport", "false");
check("HTTP locks WS controls", ws("reuse").disabled && ws("startup").disabled);
patchWS = await submitWS();
check("HTTP preserves existing tuning", patchWS?.supports_websockets === false && !patchWS.websocket, patchWS);
await reopenWS({ supports_websockets: true, websocket: { startup: "connect", incremental: true } });
setWS("reuse", "false");
check("single use disables prewarming and incremental", ws("incremental").disabled &&
  ws("startup").disabled && !ws("startup").value && !ws("incremental").value);
patchWS = await submitWS();
check("single use clears incompatible options", JSON.stringify(patchWS) === '{"websocket":{"reuse":false}}', patchWS);
await reopenWS({ supports_websockets: false, websocket: { reuse: false } });
setWS("transport", "");
setWS("reuse", "");
check("restoring defaults unlocks fields", !ws("incremental").disabled && !ws("startup").disabled);
patchWS = await submitWS();
check("reset sends null and empty section", patchWS?.supports_websockets === null &&
  Object.keys(patchWS.websocket).length === 0, patchWS);

// A listed Codex model is a suggestion only. Clearing an override must
// explicitly remove it from the provider on the next save.
const luna = "gpt-5.6-luna";
snapshot.providers[0].supported_models.push(luna);
cfgAdmin.loadConfigAdmin();
await flush();
mod.openProviderEditor("alpha");
const titleModel = $("cfg-title-model");
titleModel.focus();
check("Codex lists Luna without selecting it", titleModel.value === "" &&
  Array.from($("cfg-title-models").options).some(option => option.value === luna));
const titleDefault = (await submitProvider()).session_title;
check("default title follows the session", titleDefault?.enabled && titleDefault.model === "", titleDefault);
snapshot.providers[0].session_title = { enabled: true, model: luna };
cfgAdmin.loadConfigAdmin();
await flush();
mod.openProviderEditor("alpha");
check("explicit title model restored", titleModel.value === luna, titleModel.value);
titleModel.value = "";
const titleReset = (await submitProvider()).session_title;
check("clearing title model restores session default", titleReset?.enabled && titleReset.model === "", titleReset);

if (failed) { console.log("\n" + failed + " FAILED"); process.exit(1); }
console.log("\nALL PASS");
