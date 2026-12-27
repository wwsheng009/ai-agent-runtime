// Run with node scripts/verify-micro-web-memory-diagnostics.mjs from backend/.
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { JSDOM } from "../../frontend/node_modules/jsdom/lib/api.js";

const web = new URL("../cmd/aicli/commands/web/", import.meta.url);
const dom = new JSDOM(readFileSync(new URL("index.html", web), "utf8"));
globalThis.window = dom.window;
globalThis.document = dom.window.document;
const { refreshMemory } = await import(new URL("js/memory.js", web));
const el = id => document.getElementById(id);
const cards = el("memory-cards");

async function refresh(payload, status = 200) {
  globalThis.fetch = async path => {
    if (path.startsWith("/web/api/memory/records?")) return Response.json({ items: [] });
    assert.equal(path, "/web/api/memory");
    return Response.json(payload, { status });
  };
  refreshMemory();
  await new Promise(resolve => setImmediate(resolve));
}

const receipts = {
  scanned: 2, complete: false, limit: 2, by_state: { deferred: 1, materialized: 1 },
  deferred_reasons: { capture_workspace_mismatch: 1 }, outcomes_available: true,
  due: 0, not_due: 1, oldest_wait_seconds: 50, policy_excluded: 0, manual_review: 0,
  no_job: 1, deferred_no_job: 1, ack_pending: 0, failed: 0, zero_candidates: 1,
  with_candidates: 0, missing_output: 0, materialization_p95_ms: 0
};
const backlog = { receipts, jobs_available: true, jobs_complete: true, scanned: 0, limit: 2, promoted: 1 };
const project = { available: true, mode: "on", status: { summary: { revision: 2, text: "prior summary" } } };
await refresh({ ...project, backlog });
assert.match(cards.textContent, /回执 2 份（部分/);
assert.match(cards.textContent, /尚未建 Job 1（延期 1）/);
assert.match(cards.textContent, /零候选 1/);
assert.match(cards.textContent, /物化延迟 p95：0 毫秒/);
assert.match(cards.textContent, /Job 积压 0.*不与回执相加/);
assert.doesNotMatch(cards.textContent, /undefined/);

await refresh({ ...project, backlog: { ...backlog, receipts: null } });
assert.match(cards.textContent, /回执数据不可用/);
assert.doesNotMatch(cards.textContent, /已捕获|尚未建 Job/);
await refresh({ ...project, status: { fallback: true },
  backlog: { receipts: { ...receipts, outcomes_available: false } } });
assert.match(cards.textContent, /已延期 1/);
assert.match(cards.textContent, /回执与项目任务关联不可用/);
assert.match(cards.textContent, /Job 数据不可用/);
assert.doesNotMatch(cards.textContent, /记忆总数|尚未建 Job|零候选/);
assert.equal(el("memory-recall-count").textContent, "不可用");
assert.match(el("memory-summary-text").textContent, /不可用/);

await refresh({ ...project, backlog });
await refresh({ error: { code: "unavailable" } }, 503);
assert.equal(cards.textContent, "");
assert.doesNotMatch(el("memory-summary-text").textContent, /prior summary/);
await refresh({ available: false, mode: "off" });
assert.equal(cards.textContent, "");
assert.equal(el("memory-recall-count").textContent, "未启用");
dom.window.close();
console.log("PASS memory diagnostics: partial, unavailable, error and disabled states");
