// Run with node backend/scripts/verify-micro-web-privacy.mjs after installing frontend dependencies.
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { setImmediate as flush } from "node:timers/promises";
import { JSDOM } from "../../frontend/node_modules/jsdom/lib/api.js";

const web = new URL("../cmd/aicli/commands/web/", import.meta.url);
const { window } = new JSDOM(readFileSync(new URL("index.html", web), "utf8"), {
  url: "http://localhost/web/", pretendToBeVisual: true,
});
globalThis.window = window;
globalThis.document = window.document;
const $ = id => document.getElementById(id);
const defaults = { enabled: false, rules: [{ kind: "regex", pattern: "skey=[a-z]+", replacement: "hidden" }] };
let policy = defaults;
let reads = 0;
let failNextSave = false;
globalThis.fetch = async (url, options) => {
  assert.equal(url, "/web/api/config/privacy");
  if (options.method === "POST") {
    if (failNextSave) {
      failNextSave = false;
      return Response.json({ reason: "privacy.rules[0]: invalid pattern" }, { status: 400 });
    }
    policy = JSON.parse(options.body);
  } else {
    reads++;
  }
  return Response.json({ privacy: policy, defaults });
};

const { initMenu } = await import(new URL("js/menu.js", web));
const { initTabs } = await import(new URL("js/ui.js", web));
initMenu();
initTabs();
const list = $("global-privacy-rules");
const enabled = $("global-privacy-enabled");
const status = $("global-privacy-status");
const save = $("global-privacy-form").querySelector('[type="submit"]');
$("tab-privacy-btn").click();
assert.ok(save.matches(":disabled"));
await flush();
assert.ok($("tab-privacy").classList.contains("active"));
assert.equal(enabled.checked, false);
assert.equal(list.querySelector("[data-pattern]").value, defaults.rules[0].pattern);
enabled.click();
$("global-privacy-add").click();
const extra = list.lastElementChild;
const pattern = extra.querySelector("[data-pattern]");
assert.equal(document.activeElement, pattern);
assert.equal(pattern.checkValidity(), false);
pattern.value = " <private> ";
pattern.dispatchEvent(new window.Event("input", { bubbles: true }));
const ruleEnabled = extra.querySelector("[data-enabled]");
assert.equal(ruleEnabled.checked, true);
ruleEnabled.click();
assert.equal(pattern.required, false);
assert.ok(extra.classList.contains("cfg-privacy-disabled"));
ruleEnabled.click();
assert.equal(pattern.required, true);
extra.querySelector("[data-up]").click();
$("tab-log-btn").click();
assert.ok(!$("tab-privacy").classList.contains("active"));
document.querySelector('[data-menu-action="tab-privacy"]').click();
await flush();
assert.equal(reads, 1, "re-entering from the mobile menu must not overwrite a pending draft");
assert.ok($("tab-privacy").classList.contains("active"));
failNextSave = true;
save.click();
await flush();
assert.match(status.textContent, /privacy.rules/);
assert.equal(list.firstElementChild, extra);
assert.ok(!save.matches(":disabled"));
save.click();
await flush();
assert.deepEqual(policy, { enabled: true, rules: [
  { kind: "literal", pattern: " <private> ", replacement: "" }, ...defaults.rules,
] });
assert.match(status.textContent, /已保存/);
for (const button of list.querySelectorAll("[data-delete]")) button.click();
save.click();
await flush();
assert.deepEqual(policy, { enabled: true, rules: [] });
$("tab-privacy-btn").click();
await flush();
assert.equal(reads, 2);
assert.equal(list.childElementCount, 0);
window.confirm = () => false;
$("global-privacy-restore").click();
assert.equal(list.childElementCount, 0);
window.confirm = () => true;
$("global-privacy-restore").click();
assert.equal(policy.rules.length, 0, "restore must not implicitly save");
save.click();
await flush();
assert.deepEqual(policy, { ...defaults, enabled: true });

const { openPrivacyEditor, readPrivacyEditor } = await import(new URL("js/provider-privacy.js", web));
openPrivacyEditor({ inherit_rules: true }, "cfg-privacy-");
assert.equal($("cfg-privacy-inherit").checked, true);
assert.equal($("cfg-privacy-local").hidden, true);
assert.equal($("cfg-privacy-local").disabled, true);
openPrivacyEditor({ rules: [{ kind: "regex", pattern: "EMP-[0-9]+" }] }, "cfg-privacy-");
assert.equal($("cfg-privacy-inherit").checked, false, "local rules without inherit_rules stay local");
assert.equal($("cfg-privacy-local").hidden, false);
$("cfg-privacy-rules").replaceChildren();
$("cfg-privacy-add").click();
$("cfg-privacy-rules").querySelector("[data-pattern]").value = "EMP-[0-9]+";
assert.deepEqual(readPrivacyEditor("cfg-privacy-"), {
  inherit_rules: false,
  rules: [{ kind: "literal", pattern: "EMP-[0-9]+", replacement: "" }],
});
$("cfg-privacy-rules").querySelector("[data-enabled]").click();
assert.deepEqual(readPrivacyEditor("cfg-privacy-"), {
  inherit_rules: false,
  rules: [{ kind: "literal", pattern: "EMP-[0-9]+", replacement: "", enabled: false }],
});
$("cfg-privacy-inherit").click();
assert.equal($("cfg-privacy-local").hidden, true);
assert.deepEqual(readPrivacyEditor("cfg-privacy-"), { inherit_rules: true });

window.close();
console.log("PASS micro web privacy: desktop/mobile tabs, draft, validation, retry, clear, restore and provider rule source");
