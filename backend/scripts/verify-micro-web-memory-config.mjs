// 行为验证：aicli micro web client 配置页的 Memory Provider 面板（jsdom）。
// 覆盖 HTML 结构、快照回显、模型候选联动、显式空值清空与 POST 载荷。
// 运行：node backend/scripts/verify-micro-web-memory-config.mjs
import { JSDOM } from "../../frontend/node_modules/jsdom/lib/api.js";
import { readFileSync } from "node:fs";
import { fileURLToPath, pathToFileURL } from "node:url";
import { dirname, resolve } from "node:path";

const here = dirname(fileURLToPath(import.meta.url));
const webDir = resolve(here, "..", "cmd", "aicli", "commands", "web");

let failed = 0;
function check(name, ok, detail) {
  if (ok) {
    console.log("PASS " + name);
    return;
  }
  failed++;
  console.log("FAIL " + name + ": " + JSON.stringify(detail));
}

const html = readFileSync(resolve(webDir, "index.html"), "utf8");
const start = html.indexOf('<div class="config-section" id="config-memory-section">');
const end = html.indexOf('<div class="config-section" id="config-providers-section">', start);
if (start < 0 || end < 0) {
  throw new Error("memory config section not found in index.html");
}
const sectionHTML = html.slice(start, end);

const dom = new JSDOM(`<!doctype html><html><body>
  <div id="tab-config">
    ${sectionHTML}
    <div id="config-chat-section">
      <select id="config-chat-provider"></select>
      <input id="config-chat-model">
      <datalist id="config-chat-model-options"></datalist>
      <select id="config-chat-reasoning"></select>
      <button id="config-chat-save-btn"></button>
      <span id="config-chat-status"></span>
    </div>
    <span id="config-path"></span>
    <span id="config-providers-path"></span>
    <div id="config-provider-toolbar" hidden></div>
    <div id="config-provider-list"></div>
    <button id="config-refresh-btn"></button>
    <button id="config-add-provider-btn"></button>
    <div id="config-provider-search"></div>
    <div id="config-provider-sort"></div>
    <div id="config-provider-page-size"></div>
    <div id="config-provider-prev"></div>
    <div id="config-provider-next"></div>
  </div>
</body></html>`, { pretendToBeVisual: true });

const { window } = dom;
globalThis.window = window;
globalThis.document = window.document;
Object.defineProperty(globalThis, "navigator", {
  value: window.navigator,
  configurable: true,
});
globalThis.HTMLElement = window.HTMLElement;
globalThis.Node = window.Node;
globalThis.Event = window.Event;

const snapshot = {
  config_path: "/tmp/config.yaml",
  providers: [
    {
      name: "alpha",
      enabled: true,
      default_model: "m-a",
      supported_models: ["m-a", "m-b"],
      models: [{ name: "m-a" }],
    },
    {
      name: "beta",
      enabled: false,
      default_model: "m-c",
      supported_models: ["m-c"],
      models: [],
    },
  ],
  chat: { default_provider: "alpha", default_model: "m-a", reasoning_effort: "low" },
  memory_config_path: "/tmp/runtime.yaml",
  memory: {
    mode: "shadow",
    generation: { provider: "alpha", model: "m-b", reasoning_effort: "high" },
    consolidation: { provider: "", model: "", reasoning_effort: "" },
    dreaming: { provider: "custom-old", model: "legacy-dream", reasoning_effort: "xhigh" },
  },
};

let lastSaveBody = null;
let saveResponse = {
  status: "ok",
  changed: true,
  restart_required: true,
  memory: snapshot.memory,
  memory_config_path: "/tmp/runtime.yaml",
};

globalThis.fetch = (url, opts) => {
  const target = String(url);
  if (target.endsWith("/web/api/config") && !(opts && opts.method === "POST")) {
    return Promise.resolve({ json: () => Promise.resolve(snapshot) });
  }
  if (target.endsWith("/web/api/config/memory") && opts && opts.method === "POST") {
    lastSaveBody = JSON.parse(opts.body);
    return Promise.resolve({ json: () => Promise.resolve(saveResponse) });
  }
  if (target.endsWith("/web/api/runtime")) {
    return Promise.resolve({ json: () => Promise.resolve({ provider: "alpha", model: "m-a" }) });
  }
  return Promise.resolve({ json: () => Promise.resolve({ embeddings: [], status: "ok" }) });
};

const mod = await import(pathToFileURL(resolve(webDir, "js", "config-admin.js")).href);
const $ = (id) => document.getElementById(id);
const flush = (ms = 20) => new Promise((resolvePromise) => setTimeout(resolvePromise, ms));

mod.initConfigAdmin();
await mod.loadConfigAdmin();
await flush();

check("memory write path rendered", $("config-memory-path").textContent === "/tmp/runtime.yaml",
  $("config-memory-path").textContent);
check("memory mode echoed", $("config-memory-mode").value === "shadow", $("config-memory-mode").value);
check("generation snapshot echoed",
  $("config-memory-generation-provider").value === "alpha" &&
  $("config-memory-generation-model").value === "m-b" &&
  $("config-memory-generation-reasoning").value === "high",
  [$("config-memory-generation-provider").value, $("config-memory-generation-model").value, $("config-memory-generation-reasoning").value]);
check("empty provider uses inherit/auto label",
  $("config-memory-consolidation-provider").options[0].textContent === "继承自动抽取",
  $("config-memory-consolidation-provider").options[0].textContent);
check("disabled provider shown with marker",
  Array.from($("config-memory-generation-provider").options).some((option) => option.value === "beta" && /已禁用/.test(option.textContent)),
  Array.from($("config-memory-generation-provider").options).map((option) => option.textContent));
check("custom saved provider preserved",
  $("config-memory-dreaming-provider").value === "custom-old",
  $("config-memory-dreaming-provider").value);
check("custom saved reasoning preserved",
  $("config-memory-dreaming-reasoning").value === "xhigh",
  $("config-memory-dreaming-reasoning").value);
check("generation model candidates follow provider",
  Array.from($("config-memory-generation-models").options).map((o) => o.value).join(",") === "m-a,m-b",
  Array.from($("config-memory-generation-models").options).map((o) => o.value));

const providerEl = $("config-memory-generation-provider");
providerEl.value = "beta";
providerEl.dispatchEvent(new window.Event("change", { bubbles: true }));
const betaModels = Array.from($("config-memory-generation-models").options).map((o) => o.value);
check("provider change refreshes model candidates",
  betaModels.includes("m-c") && !betaModels.includes("m-a"),
  betaModels);

providerEl.value = "alpha";
providerEl.dispatchEvent(new window.Event("change", { bubbles: true }));
$("config-memory-generation-model").value = "m-a";
$("config-memory-generation-reasoning").value = "medium";
$("config-memory-mode").value = "on";
$("config-memory-consolidation-provider").value = "";
$("config-memory-consolidation-model").value = "";
$("config-memory-consolidation-reasoning").value = "";
$("config-memory-dreaming-provider").value = "beta";
$("config-memory-dreaming-model").value = "m-c";
$("config-memory-dreaming-reasoning").value = "";

$("config-memory-save-btn").click();
await flush(30);
check("save posts to /web/api/config/memory", lastSaveBody !== null, "no POST");
check("save submits full route payload",
  lastSaveBody &&
  lastSaveBody.mode === "on" &&
  lastSaveBody.generation.provider === "alpha" &&
  lastSaveBody.generation.model === "m-a" &&
  lastSaveBody.generation.reasoning_effort === "medium" &&
  lastSaveBody.consolidation.provider === "" &&
  lastSaveBody.consolidation.model === "" &&
  lastSaveBody.consolidation.reasoning_effort === "" &&
  lastSaveBody.dreaming.provider === "beta" &&
  lastSaveBody.dreaming.model === "m-c" &&
  lastSaveBody.dreaming.reasoning_effort === "",
  lastSaveBody);
check("restart-required save status shown",
  /已保存/.test($("config-memory-status").textContent) && /重启后生效/.test($("config-memory-status").textContent),
  $("config-memory-status").textContent);

saveResponse = { status: "error", reason: "bad provider" };
$("config-memory-save-btn").click();
await flush(30);
check("save error shown near controls",
  /保存失败/.test($("config-memory-status").textContent) && /bad provider/.test($("config-memory-status").textContent),
  $("config-memory-status").textContent);

console.log(
  "verify-micro-web-memory-config: " +
    (failed === 0 ? "all assertions passed" : `${failed} assertion(s) failed`),
);
process.exit(failed === 0 ? 0 : 1);
