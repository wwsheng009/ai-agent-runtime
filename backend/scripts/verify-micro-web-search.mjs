// Offline DOM contract test for the embedded tab, no user configuration or network.
import assert from "node:assert/strict";
import { readFile } from "node:fs/promises";
import { JSDOM } from "../../frontend/node_modules/jsdom/lib/api.js";
import { showSearchSettings } from "../cmd/aicli/commands/web/js/web-search.js";

const html = await readFile(new URL("../cmd/aicli/commands/web/index.html", import.meta.url), "utf8");
const { window } = new JSDOM(html);
globalThis.document = window.document;
globalThis.Option = window.Option;
const form = document.getElementById("search-settings");
const fields = form.elements;
const baseURL = "https://api.deepseek.com/v1";
const view = {
  providers: ["bing", "duckduckgo"], defaultCount: 5, chainTimeoutMs: 60000, requestTimeoutMs: 30000,
  adapters: [
    { id: "bing", name: "Bing", configured: true },
    { id: "duckduckgo", name: "DuckDuckGo", configured: true },
    { id: "deepseek", name: "DeepSeek Search", baseURL, defaultURL: baseURL, maxResults: 10,
      keyEnv: "DEEPSEEK_SEARCH_API_KEY", credential: "env", summaryLimit: 500, configured: false },
  ],
};
let last;
globalThis.fetch = async (url, opts) => {
  assert.equal(url, "/web/api/config/web-search");
  if (opts.method === "POST") {
    last = JSON.parse(opts.body);
    view.providers = last.providers;
    view.nativeMode = last.nativeMode;
    view.adapters[2].configured = true;
    view.adapters[2].credential = "store";
  }
  return { ok: true, json: async () => view };
};
await showSearchSettings(true);
assert.equal(form.hidden, false);
assert.equal(fields.apiKey, undefined);
assert.equal(fields.nativeMode.value, "off");
const hint = document.getElementById(fields.nativeMode.getAttribute("aria-describedby"));
assert.deepEqual(Array.from(fields.nativeMode.options, o => o.value), ["off", "prefer", "adapters_only"]);
assert.match(hint.textContent, /仍会先用原生搜索/);
function chooseMode(mode) {
  fields.nativeMode.value = mode;
  fields.nativeMode.dispatchEvent(new window.Event("change", { bubbles: true }));
}
chooseMode("prefer");
assert.match(hint.textContent, /可能额外计费/);
function select(id) {
  fields.primary.value = id;
  fields.primary.dispatchEvent(new window.Event("change", { bubbles: true }));
}
select("deepseek");
assert.equal(fields.baseURL.value, baseURL);
assert.equal(fields.apiKey.required, true);
fields.apiKey.value = "discard-on-switch";
select("bing");
select("deepseek");
assert.equal(fields.apiKey.value, "");
fields.apiKey.value = "fake-secret";
fields.summaryLimit.value = "210";
fields.defaultCount.value = "6";
await form.onsubmit(new window.Event("submit"));
assert.deepEqual(last.providers, ["deepseek", "duckduckgo"]);
assert.equal(last.nativeMode, "prefer");
assert.equal(fields.nativeMode.value, "prefer");
assert.equal(last.apiKey, "fake-secret");
assert.equal(last.summaryLimit, 210);
assert.equal(last.defaultCount, 6);
assert.equal(fields.apiKey.value, "");
assert.equal(fields.apiKey.required, false);
fields.baseURL.value = "https://different.example/v1";
fields.baseURL.dispatchEvent(new window.Event("input"));
assert.equal(fields.apiKey.required, true);
fields.resetKey.click();
await form.onsubmit(new window.Event("submit"));
assert.equal(last.baseURL, baseURL);
assert.equal(last.resetKey, true);
assert.equal(last.apiKey, "");
chooseMode("adapters_only");
assert.match(hint.textContent, /全部失败，也不会调用原生搜索/);
await form.onsubmit(new window.Event("submit"));
assert.equal(last.nativeMode, "adapters_only");
assert.equal(fields.nativeMode.value, "adapters_only");
view.nativeMode = "force";
await showSearchSettings(true);
assert.equal(fields.nativeMode.value, "force");
assert.match(hint.textContent, /旧版策略/);
console.log("PASS micro web search: policies, hints, switching, credential rotation and reset");
