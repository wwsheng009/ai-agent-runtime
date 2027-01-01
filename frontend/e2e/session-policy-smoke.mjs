// Opt in: node e2e/session-policy-smoke.mjs <binary directory> <frontend dist>
// Exercise both full applications with a shared disposable config, no model calls.
// On restricted Windows hosts, point TEMP and TMP at a writable scratch directory.
import assert from "node:assert/strict";
import { execFileSync, spawn } from "node:child_process";
import { once } from "node:events";
import fs from "node:fs";
import { createServer } from "node:http";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";
import { fileURLToPath } from "node:url";
import { chromium, expect } from "@playwright/test";
import { preview } from "vite";

const bin = resolve(process.argv[2]);
const dist = resolve(process.argv[3]);
const exe = name => join(bin, process.platform === "win32" ? `${name}.exe` : name);
for (const path of [exe("aicli"), exe("runtime-server"), join(dist, "index.html")]) fs.accessSync(path);
const probe = fileURLToPath(new URL("./probe-ports.mjs", import.meta.url));
const { mockPort: apiPort, previewPort: webPort } = JSON.parse(execFileSync(process.execPath, [probe]));
const api = `http://127.0.0.1:${apiPort}`;
const web = `http://127.0.0.1:${webPort}`;
const home = fs.mkdtempSync(join(tmpdir(), "session-policy-"));
const cwd = join(home, "workspace");
const cfg = join(cwd, "config.yaml");
const env = {
  HOME: home, USERPROFILE: home, LOCALAPPDATA: home, APPDATA: home,
  HTTP_PROXY: "http://127.0.0.1:1", HTTPS_PROXY: "http://127.0.0.1:1", NO_PROXY: "localhost,127.0.0.1",
};
for (const key of ["SystemRoot", "windir", "PATH", "TEMP", "TMP", "COMSPEC"]) {
  if (process.env[key]) env[key] = process.env[key];
}
let calls = 0;
const provider = createServer((_, response) => {
  calls++;
  response.writeHead(503).end();
});

function writeFixture(url) {
  fs.mkdirSync(cwd);
  fs.writeFileSync(cfg, `providers:
  default_provider: budget_lab
  items:
    budget_lab:
      enabled: true
      protocol: codex
      base_url: "${url}"
      api_key: local-placeholder
      default_model: test-main
      supported_models: [test-main, test-small]
      model_capabilities:
        "*":
          auto_compact_mode: deterministic
          compact_session_strategy: new_session
          auto_compact_assistant_turn_limit: 80
          auto_compact_assistant_turn_reserve: 5
          auto_compact_call_limit: 95
          auto_compact_call_reserve: 5
          session_requirements:
            min_user_interactions: 2
            min_history_assistant_messages: 15
            require_system_instruction: true
            require_valid_tool_definition: true
            min_paired_tool_calls: 1
        test-main:
          auto_compact_round_mode: request
          auto_compact_round_limit: 31
        test-small:
          auto_compact_round_mode: turn
          auto_compact_round_limit: 37
          session_requirements:
            require_valid_tool_definition: false
            min_paired_tool_calls: 0
`);
}

const children = [];
function start(name, args) {
  const child = spawn(exe(name), args, { cwd, env, windowsHide: true });
  let diagnostic = "";
  for (const stream of [child.stdout, child.stderr]) {
    stream.setEncoding("utf8").on("data", text => { diagnostic = (diagnostic + text).slice(-600); });
  }
  child.once("close", code => { if (code && !child.killed) console.warn(name, diagnostic); });
  children.push({ child, closed: once(child, "close") });
  return child;
}

async function ready(child, url, pathOf) {
  await expect.poll(async () => {
    assert.equal(child.exitCode, null, `${child.spawnfile} exited early`);
    const response = await fetch(url).catch(() => null);
    if (!response?.ok) return "";
    const path = pathOf(await response.json());
    return path ? resolve(path) : "";
  }, { timeout: 20000 }).toBe(cfg);
}

const documentPath = "/api/runtime/config/document";
const inherited = { reserve: undefined, system: undefined, preview: /助手 75 轮.*80.*调用 90 次.*95/ };
const overridden = { reserve: 0, system: false, preview: /助手 75 轮.*80.*调用 95 次.*95/ };

async function checkConfig(expected) {
  const { document } = await (await fetch(api + documentPath)).json();
  assert.equal(resolve(document.path), cfg);
  const cards = document.parsed.providers.items.budget_lab.model_capabilities;
  const main = cards["test-main"], small = cards["test-small"];
  assert.equal(main.auto_compact_call_reserve, expected.reserve);
  assert.equal(main.session_requirements?.require_system_instruction, expected.system);
  assert.deepEqual([main.auto_compact_round_mode, main.auto_compact_round_limit], ["request", 31]);
  assert.deepEqual([small.auto_compact_round_mode, small.auto_compact_round_limit], ["turn", 37]);
  assert.equal(main.auto_compact_message_limit, undefined);
  assert.equal(small.auto_compact_message_limit, undefined);
  assert.equal(small.session_requirements.require_valid_tool_definition, false);
  assert.equal(small.session_requirements.min_paired_tool_calls, 0);
  assert.equal(cards["*"].auto_compact_call_reserve, 5);
  assert.deepEqual(cards["*"].session_requirements, {
    min_user_interactions: 2,
    min_history_assistant_messages: 15,
    require_system_instruction: true,
    require_valid_tool_definition: true,
    min_paired_tool_calls: 1,
  });
}

function button(page, name) {
  return page.getByRole("button", { name, exact: true });
}

async function openReact(page) {
  await page.goto("/settings");
  await button(page, "Provider 配置").click();
  await button(page, "编辑 budget_lab").click();
  await page.getByRole("tab", { name: /^模型配置/ }).click();
  await page.locator('[data-model-row="test-main"] [data-model-select]').click();
}

function policyEditor(page) {
  const trigger = page.locator("[data-policy-open]");
  const dialog = page.getByRole("dialog").filter({ has: trigger });
  const panel = dialog.locator("[data-policy-panel]");
  const section = name => panel.locator(`[data-policy-section="${name}"]`);
  const field = key => panel.locator(`[name="${key}"], [data-field="${key}"]`);
  const summary = dialog.locator("section:has([data-policy-open]) > dl");
  return {
    panel, section, field,
    close: dialog.locator("[data-dialog-close], #cfg-provider-close-btn"),
    apply: panel.locator("[data-policy-apply]"),
    cancel: panel.locator("[data-policy-cancel]"),
    preview: panel.getByRole("status"),
    async open(expected) {
      await expect(summary.locator("dd").first()).toContainText(expected);
      await trigger.click();
      await expect(trigger).toBeHidden();
      await expect(section("conditions")).toBeFocused();
      await expect(field("auto_compact_round_limit")).toHaveValue("31");
      await expect(panel.getByRole("status").locator("dd").first()).toContainText(expected);
    },
    async returned(expected) {
      await expect(panel).toBeHidden();
      await expect(trigger).toBeFocused();
      await expect(trigger).toBeInViewport();
      await expect(summary).toContainText(expected);
    },
  };
}

async function checkLayout(panel, name) {
  await expect.poll(() => panel.evaluate(root => {
    const dialog = root.closest('[role="dialog"]');
    const { left, right } = dialog.getBoundingClientRect();
    const errors = left < -1 || right > innerWidth + 1 ? [`dialog ${left}..${right} of ${innerWidth}`] : [];
    for (const node of [dialog, root, ...root.querySelectorAll("div, nav, dl, footer, label, fieldset, legend")]) {
      if (node.clientWidth && node.scrollWidth > node.clientWidth + 1) {
        errors.push(`${node.tagName}.${node.className}: ${node.scrollWidth} > ${node.clientWidth}`);
      }
    }
    return errors;
  }), { message: `horizontal overflow in ${name}` }).toEqual([]);
}

async function exercisePanel(page, ui, expected) {
  const desktop = page.viewportSize();
  await ui.open(expected);
  await expect(ui.panel.locator("[data-policy-section]")).toHaveText(["压缩条件", "压缩方式", "最低要求", "交接提示词"]);
  await expect(ui.panel.locator("legend")).toHaveText(["Token 用量", "消息与请求次数", "上游会话限额（Codex）"]);
  const limits = ui.panel.getByRole("group", { name: "上游会话限额（Codex）" });
  await expect(limits.locator("input")).toHaveCount(4);
  await expect(limits).toContainText("新建上游会话");
  await page.keyboard.press("Shift+Tab");
  await expect(ui.close).toBeFocused();
  await page.keyboard.press("Shift+Tab");
  await expect(ui.apply).toBeFocused();
  await page.keyboard.press("Tab");
  await expect(ui.close).toBeFocused();
  await page.keyboard.press("Tab");
  await expect(ui.section("conditions")).toBeFocused();
  for (const [width, height] of [[760, 375], [320, 568], [375, 760]]) {
    await page.setViewportSize({ width, height });
    await ui.section("conditions").click();
    for (const name of ["conditions", "method", "checks", "prompts"]) {
      if (name !== "conditions") await page.keyboard.press("Tab");
      await expect(ui.section(name)).toBeFocused();
      await page.keyboard.press("Enter");
      await expect(ui.section(name)).toHaveAttribute("aria-current", "page");
      await checkLayout(ui.panel, `${name} at ${width}x${height}`);
    }
  }
  await ui.section("conditions").click();
  const messages = ui.field("auto_compact_message_limit");
  await messages.fill("42");
  await messages.press("Tab");
  const template = button(limits, "填入 80 轮 / 95 次，各预留 5");
  await expect(template).toBeFocused();
  await page.keyboard.press("Enter");
  await expect(template).toBeFocused();
  await expect(template).toBeInViewport();
  await expect(ui.preview.locator("dd").first()).toContainText(/31 次成功请求 或 42 条窗口消息 或 上游助手 75 轮.*或 上游调用 90 次/);
  const reserve = ui.field("auto_compact_call_reserve");
  await expect(reserve).toHaveValue("5");
  await reserve.fill("95");
  await expect(ui.apply).toBeDisabled();
  await expect(ui.panel.getByRole("alert")).toContainText("压缩条件：预留必须小于");
  await expect(ui.preview).toBeHidden();
  await reserve.fill("7");
  await reserve.press("Enter");
  await expect(ui.preview).toContainText(/调用 88 次/);
  await page.keyboard.press("Escape");
  await ui.returned(expected);
  await page.setViewportSize(desktop);

  await ui.open(expected);
  await ui.field("auto_compact_round_limit").fill("42");
  await ui.close.click();
  await ui.returned(expected);
  await ui.open(expected);
  await ui.panel.locator("[data-policy-reset]").click();
  await expect(ui.field("auto_compact_round_limit")).toHaveValue("");
  await ui.cancel.click();
  await ui.returned(expected);
}

async function editPolicy(page, { before, after }) {
  const writes = [];
  const record = request => {
    if (["POST", "PUT"].includes(request.method()) &&
        [documentPath, "/web/api/config/providers"].includes(new URL(request.url()).pathname)) {
      writes.push(request.url());
    }
  };
  page.on("request", record);
  const ui = policyEditor(page);
  if (after) await exercisePanel(page, ui, before.preview);
  await ui.open(before.preview);
  const reserve = ui.field("auto_compact_call_reserve");
  await expect(reserve).toHaveValue(String(before.reserve ?? ""));
  if (after) await reserve.fill(String(after.reserve ?? ""));
  await expect(reserve).toHaveAttribute("placeholder", /5.*\*/);
  await ui.section("checks").click();
  const system = ui.field("require_system_instruction");
  await expect(system).toHaveValue(String(before.system ?? ""));
  await expect(system.locator('option[value=""]')).toHaveText(/必须有.*\*/);
  if (after) await system.selectOption(String(after.system ?? ""));
  const expected = after ?? before;
  await expect(system).toHaveValue(String(expected.system ?? ""));
  await expect(ui.preview).toBeVisible();
  await expect(ui.preview).toContainText(expected.preview);
  await (after ? ui.apply : ui.cancel).click();
  await ui.returned(expected.preview);
  await checkConfig(before);
  page.off("request", record);
  assert.deepEqual(writes, [], "policy editing must not save the Provider");
}

async function save(page, method, path, control) {
  const [response] = await Promise.all([
    page.waitForResponse(r => new URL(r.url()).pathname === path && r.request().method() === method),
    control.click(),
  ]);
  assert.equal(response.status(), 200, `${method} ${path}`);
}

// Compare the rendered desktop panels, not hard-coded pixel values: both should
// follow changes to the Micro Web model editor's typography and spacing.
async function checkMicroEditorStyles(page, preview) {
  const measure = (root, button) => root.evaluate((panel, buttonSelector) => {
    const style = selector => getComputedStyle(panel.querySelector(selector));
    const fonts = [".cfg-model-editor-name", ".cfg-label-text", ".cfg-key", ".cfg-num", buttonSelector]
      .map(selector => {
        const { fontFamily, fontSize, lineHeight } = style(selector);
        return [fontFamily, fontSize, lineHeight];
      });
    const { height, padding, textAlign } = style(".cfg-num");
    return { fonts, height, padding, textAlign, buttonHeight: style(buttonSelector).height,
      gap: style(".cfg-model-grid").gap, inset: style(".cfg-model-editor-body").padding };
  }, button);
  const model = await measure(page.locator("#cfg-model-editor"), '[data-action="remove-model"]');
  const ui = policyEditor(page);
  await ui.open(preview);
  assert.deepEqual(await measure(ui.panel, "[data-policy-section]"), model, "Micro Web editor style mismatch");
  await ui.cancel.click();
  await ui.returned(preview);

  // Shrink the Provider dialog before opening the policy panel, as with browser zoom.
  const desktop = page.viewportSize();
  await page.setViewportSize({ width: 375, height: 760 });
  const trigger = page.locator("[data-policy-open]");
  await trigger.scrollIntoViewIfNeeded();
  await expect(trigger).toBeInViewport({ ratio: 1 });
  await ui.open(preview);
  for (const control of [ui.section("conditions"), ui.field("auto_compact_ratio"), ui.field("auto_compact_call_reserve"), ui.apply]) {
    assert.ok((await control.boundingBox()).height >= 44, "Micro Web touch target too short");
  }
  await page.setViewportSize(desktop);
  await ui.cancel.click();
  await ui.returned(preview);
  console.log("PASS Micro Web editor desktop styles, resized entry and touch targets");
}

async function roundTrip(react, micro) {
  await checkConfig(inherited);
  await micro.goto("/web/");
  await micro.locator("#tab-analysis-btn").click();
  await micro.locator("#analysis-monitor summary").click();
  const lines = micro.locator("#analysis-monitor-lines");
  await expect(lines).toBeVisible();
  await expect(lines).toContainText(/暂无上游会话快照.*模型编辑器.*压缩条件.*上游会话限额/);
  await micro.locator("#analysis-scope-btn").click();
  await expect(micro.locator("#analysis-status")).toContainText("范围：全局");
  await expect(micro.locator("#analysis-monitor")).toBeHidden();
  console.log("PASS Micro Web fresh session guidance and global scope");

  await openReact(react);
  await editPolicy(react, { before: inherited, after: overridden });
  console.log("PASS React narrow panel, keyboard, validation and draft isolation");
  await button(react, "保存 provider").click();
  await save(react, "PUT", documentPath, button(react, "保存到文件"));
  await expect(react.getByRole("status").filter({ hasText: "配置已写回" })).toContainText(cfg);
  await checkConfig(overridden);
  console.log("PASS React saved explicit 0 and false");

  await micro.reload();
  await micro.locator("#tab-config-btn").click();
  await micro.locator('#config-provider-list [data-action="edit"][data-name="budget_lab"]').click();
  await micro.locator('#cfg-model-list .cfg-model-open[title="test-main"]').click();
  await checkMicroEditorStyles(micro, overridden.preview);
  await editPolicy(micro, { before: overridden, after: inherited });
  console.log("PASS Micro Web narrow panel, keyboard, validation and draft isolation");
  await save(micro, "POST", "/web/api/config/providers", micro.locator("#cfg-provider-save-btn"));
  await expect(micro.getByText("已保存 provider: budget_lab", { exact: true })).toBeVisible();
  await checkConfig(inherited);
  console.log("PASS Micro Web reloaded overrides and cleared them, preserving both legacy cards");
  await openReact(react);
  await editPolicy(react, { before: inherited });
  console.log("PASS React reloaded inherited values and 75/90 handoff preview");
}

let browser, site;
try {
  provider.listen(0, "127.0.0.1");
  await once(provider, "listening");
  writeFixture(`http://127.0.0.1:${provider.address().port}`);
  const runtime = start("runtime-server", ["serve", "--config", cfg, "--listen", `127.0.0.1:${apiPort}`,
    "--pid-file", join(home, "server.pid")]);
  await ready(runtime, api + documentPath, data => data.document.path);
  const cli = start("aicli", ["--config", cfg, "--web-port", String(webPort), "chat", "--headless",
    "--runtime-mode", "local", "--compat-mode", "--disable-tools", "--no-skills"]);
  // The loopback server can initially return 200 before chat attaches a session.
  await ready(cli, `${web}/web/api/config`, data => data.config_path);
  site = await preview({ configFile: false, envFile: false, build: { outDir: dist },
    preview: { host: "127.0.0.1", port: 0, proxy: { "/api": api } } });
  browser = await chromium.launch(fs.existsSync(chromium.executablePath()) ? {} : { channel: "chrome" });
  async function pageFor(baseURL) {
    const page = await browser.newPage({ baseURL, locale: "zh-CN", viewport: { width: 1440, height: 900 } });
    page.setDefaultTimeout(10000);
    await page.route("**/*", route => new URL(route.request().url()).origin === baseURL
      ? route.continue() : route.abort());
    return page;
  }
  await roundTrip(await pageFor(new URL(site.resolvedUrls.local[0]).origin), await pageFor(web));
  assert.equal(calls, 0, "unexpected provider traffic");
  console.log("PASS zero provider calls");
} finally {
  for (const { child } of children) child.kill();
  provider.close();
  provider.closeAllConnections();
  await Promise.all([browser?.close(), site?.close(), ...children.map(c => c.closed)]);
  await fs.promises.rm(home, { recursive: true, force: true, maxRetries: 8 });
}
