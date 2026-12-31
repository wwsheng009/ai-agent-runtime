// Opt-in only: node e2e/usability-smoke.mjs <binary directory> <frontend dist>
// The CLI and runtime run against a loopback provider in a disposable home.
import assert from "node:assert/strict";
import { execFileSync, spawn } from "node:child_process";
import { once } from "node:events";
import fs from "node:fs";
import { createServer } from "node:http";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";
import { setTimeout as delay } from "node:timers/promises";
import { fileURLToPath } from "node:url";
import { chromium, expect } from "@playwright/test";
import { preview } from "vite";

const bin = resolve(process.argv[2]);
const dist = resolve(process.argv[3]);
const exe = (name) => join(bin, process.platform === "win32" ? `${name}.exe` : name);
for (const path of [exe("aicli"), exe("runtime-server"), join(dist, "index.html")]) {
  fs.accessSync(path);
}
const home = fs.mkdtempSync(join(tmpdir(), "usability-"));
const cwd = join(home, "workspace");
fs.mkdirSync(cwd);
const env = {
  HOME: home, USERPROFILE: home, LOCALAPPDATA: home, APPDATA: home,
  HTTP_PROXY: "http://127.0.0.1:1", HTTPS_PROXY: "http://127.0.0.1:1",
  NO_PROXY: "localhost,127.0.0.1", NO_COLOR: "1",
};
for (const key of ["SystemRoot", "windir", "PATH", "TEMP", "TMP", "COMSPEC"]) {
  if (process.env[key]) env[key] = process.env[key];
}
const cfg = join(cwd, "config.yaml");
const model = "ux-model";
const calls = [];
let status = 200;
let web = false;
const provider = createServer(async (req, res) => {
  const chunks = [];
  for await (const chunk of req) chunks.push(chunk);
  const body = JSON.parse(Buffer.concat(chunks).toString() || "{}");
  res.setHeader("Content-Type", "application/json");
  if (req.url.endsWith("/models")) {
    res.end(JSON.stringify({ object: "list", data: [{ id: model, object: "model" }] }));
    return;
  }
  const tools = ["tools", "tool_choice", "functions", "function_call"].some((k) => k in body);
  const user = body.messages?.findLast(m => m.role === "user");
  const probe = web && body.tools?.some(t => t.function?.name === "write") &&
    JSON.stringify(user ?? {}).match(/SCOPE_PROBE_(\d+)/)?.[1];
  if (process.env.SMOKE_TRACE) console.log({
    stream: body.stream, fields: Object.keys(body), toolCount: body.tools?.length, probe,
    roles: body.messages?.map(m => m.role), user: JSON.stringify(body.messages ?? []).includes("只回复 OK"),
    title: /title|标题/i.test(JSON.stringify(body.messages?.at(-1))),
  });
  calls.push({ model: body.model, tools, image: JSON.stringify(body.messages ?? []).includes("image_url") });
  if (!web && (tools || status !== 200)) {
    if (status === 408) return; // client deadline
    res.statusCode = tools ? 400 : status;
    res.end(JSON.stringify({ error: { message: `local HTTP ${res.statusCode}` } }));
    return;
  }
  const base = { id: "chatcmpl-ux", model };
  // Direct chat streams; the image actor can request a non-streamed completion.
  let message = { role: "assistant", content: web ? "SMOKE_FIRST" : "OK" };
  if (probe) {
    const id = `call_scope_${probe}`;
    if (body.messages.some(m => m.role === "tool" && m.tool_call_id === id)) {
      message.content = `SCOPE_DONE_${probe}`;
    } else {
      const args = { file_path: "scope-probe.txt", content: `marker-${probe}` };
      message = { role: "assistant", tool_calls: [{
        ...(body.stream && { index: 0 }), id, type: "function",
        function: { name: "write", arguments: JSON.stringify(args) },
      }] };
    }
  }
  const finish = message.tool_calls ? "tool_calls" : "stop";
  if (!body.stream) {
    res.end(JSON.stringify({ ...base, object: "chat.completion",
      choices: [{ index: 0, message, finish_reason: finish }] }));
    return;
  }
  res.writeHead(200, { "Content-Type": "text/event-stream" });
  const emit = (delta, finish_reason = null) => res.write(`data: ${JSON.stringify({
    ...base, object: "chat.completion.chunk", choices: [{ index: 0, delta, finish_reason }],
  })}\n\n`);
  emit(message);
  if (web && !probe && !calls.at(-1).image) {
    await delay(8500, undefined, { ref: false });
    if (res.destroyed) return;
    emit({ content: " SMOKE_TAIL" });
  }
  emit({}, finish);
  res.end("data: [DONE]\n\n");
});

async function cli(args, expectedSuccess, format = "json") {
  calls.length = 0;
  const child = spawn(exe("aicli"), ["--config", cfg, ...args, "--output", format],
    { cwd, env, timeout: 50000, stdio: ["ignore", "pipe", "pipe"] });
  let text = "";
  let diagnostics = "";
  child.stdout.setEncoding("utf8").on("data", (part) => { text += part; });
  child.stderr.setEncoding("utf8").on("data", (part) => { diagnostics += part; });
  const [code] = await once(child, "close");
  console.log(args[0], format, status, "exit:", code, "calls:", calls.length, "tool requests:", calls.filter(c => c.tools).length);
  assert.notEqual(code, null);
  assert.equal(code === 0, expectedSuccess);
  assert.ok(!(text + diagnostics).includes("local-placeholder"), "CLI output included the test credential");
  if (args[0] === "doctor" && calls.length) assert.match(diagnostics, /3 项诊断.*费用/);
  if (format === "text") return text;
  const parsed = JSON.parse(text);
  return parsed.data ?? parsed;
}

async function checkCli(url, config) {
  const doctor = ["doctor", "provider", "--timeout", "30s", "--request-timeout", "10s"];
  const exec = ["exec", "--ephemeral", "--fail-fast", "--timeout", "30s", "reply OK"];
  fs.writeFileSync(cfg, config.replace("  default_provider: local-ux\n", ""));
  for (const args of [doctor, exec]) {
    await cli(args, false);
    assert.equal(calls.length, 0);
  }
  fs.writeFileSync(cfg, config);
  const login = ["login", "--provider", "local-ux", "--protocol", "openai", "--base-url", url,
    "--api-key", "local-placeholder", "--default-model", model, "--yes", "--skip-site-detect", "--skip-account"];
  for (const [code, category, dryRun] of [
    [401, "authentication", false], [401, "authentication", true],
    [403, "permission", false], [429, "rate_limit", true], [503, "service", true],
  ]) {
    status = code;
    const { details } = await cli(dryRun ? [...login, "--dry-run"] : login, false);
    assert.equal(details.list_verified, true);
    assert.equal(details.config_written, false);
    assert.equal(details.call_status, "failed");
    assert.equal(details.failure_category, category);
    assert.ok(calls.length > 0);
    assert.equal(fs.readFileSync(cfg, "utf8"), config);
  }
  status = 401;
  const denied = await cli(doctor, false);
  assert.equal(denied.cases.length, 3);
  assert.ok(denied.cases.every(c => !c.ok && c.exit_code !== 0));
  assert.ok(calls.length >= 3 && calls.every(c => !c.tools && c.model === model));
  const failedReport = await cli(doctor, false, "text");
  assert.deepEqual(Array.from(failedReport.matchAll(/^\[FAIL\] (\S+)/gm), m => m[1]),
    denied.cases.map(c => c.name));
  assert.doesNotMatch(failedReport, /\[PASS\]/);
  for (status of [429, 408]) {
    // Allow the loopback connection to open even on a busy Windows runner.
    // A timeout before reaching the provider does not exercise either case.
    const result = await cli(["test", "--timeout", "5"], false);
    assert.deepEqual(calls, [{ model, tools: false, image: false }]);
    if (status === 429) assert.equal(result.status_code, 429);
    else assert.match(JSON.stringify(result), /deadline exceeded|timed? out|timeout/i);
  }
  status = 200;
  for (const skip of [true, false]) {
    const args = [...login, "--dry-run", ...(skip ? ["--skip-model-probe"] : [])];
    const result = await cli(args, true);
    assert.equal(result.list_verified, true);
    assert.equal(result.config_written, false);
    assert.equal(result.call_status, skip ? "unverified" : "verified");
    assert.equal(calls.length === 0, skip);
    const text = await cli(args, true, "text");
    assert.match(text, skip ? /模型列表已读取，调用未验证，未写入配置/ :
      /模型列表已读取，默认模型调用已验证，未写入配置/);
    assert.equal(calls.length === 0, skip);
    assert.equal(fs.readFileSync(cfg, "utf8"), config);
  }
  const report = await cli(doctor, true);
  assert.deepEqual(report.cases.map(c => c.name), ["test-direct", "exec-disable-tools", "chat-disable-tools"]);
  assert.equal(report.provider, "local-ux");
  assert.equal(report.model, model);
  assert.equal(calls.length, 3);
  assert.ok(calls.every(c => !c.tools && c.model === model));
  await cli(exec, true);
  assert.deepEqual(calls, [{ model, tools: false, image: false }]);
}

// Hold the first POST before forwarding it: stop must wait for the server
// identity, even when both the button and shortcut are used on the same turn.
async function checkEarlyStop(page) {
  const input = page.locator("textarea.app-chat-input");
  const waiting = page.getByRole("status").filter({ hasText: "等待回合身份" });
  const stopped = page.getByRole("note", { name: "响应已停止" });
  const targets = [];
  await page.route("**/runtime/commands", route => {
    const body = route.request().postDataJSON();
    if (body.type === "interrupt") targets.push(body.turn_id);
    return route.continue();
  });
  for (const reject of [true, false]) {
    await page.goto("/workspace/chats/new");
    let release;
    const gate = new Promise(resolve => { release = resolve; });
    await page.route("**/api/agent/chat", async route => {
      await gate;
      if (!reject) return route.continue();
      return route.continue({ postData: JSON.stringify({
        ...route.request().postDataJSON(), team_ref: { template_key: "retired-test-template", version: 1 },
      }) });
    }, { times: 1 });
    const draft = reject ? "Before rejection" : "Before the first byte";
    await input.fill(draft);
    const posted = page.waitForRequest("**/api/agent/chat");
    await input.press("Control+Enter");
    const { turn_id } = (await posted).postDataJSON();
    assert.ok(turn_id);
    try {
      await page.getByRole("button", { name: "停止响应", exact: true }).click({ timeout: 5000 });
      await expect(waiting).toBeVisible();
      await input.press("Control+Enter");
      assert.deepEqual(targets, []);
    } finally {
      release();
    }
    if (reject) {
      await expect(page.getByText(/任务未提交，请重新选择团队模板/)).toBeVisible();
      await expect(input).toHaveValue(draft);
      await expect(stopped).toHaveCount(0);
      assert.deepEqual(targets, []);
    } else {
      await expect(stopped).toBeVisible({ timeout: 15000 });
      await expect(stopped).toContainText("运行时已确认取消");
      await expect(page.getByRole("article").filter({ has: stopped }))
        .toHaveAccessibleDescription(/^响应已停止/);
      await expect(page).toHaveURL(/\/workspace\/sessions\//);
      const id = new URL(page.url()).pathname.split("/").at(-1);
      await expect.poll(async () => {
        const res = await page.request.get(`/api/runtime/sessions/${id}/runtime`);
        assert.ok(res.ok());
        return Boolean((await res.json()).active_turn);
      }).toBe(false);
      assert.deepEqual(targets, [turn_id]);
    }
    await expect(waiting).toHaveCount(0);
  }
  console.log("early stop zh-CN: rejected draft restored, zero interrupts; accepted turn interrupted once");
}

async function checkTurns(page) {
  const get = async (path) => {
    const res = await page.request.get(`/api/runtime/${path}`);
    assert.ok(res.ok(), `${path}: ${res.status()}`);
    return res.json();
  };
  const input = page.locator("textarea.app-chat-input");
  const stopped = page.getByText("Stopped", { exact: true });
  const prompts = [];
  const targets = [];
  await page.route("**/api/agent/chat", async (route) => {
    const body = route.request().postDataJSON();
    prompts.push(body.turn_id);
    if (prompts.length !== 1) return route.continue();
    const response = await route.fetch({ postData: {
      ...body, team_ref: { template_key: "retired-test-template", version: 1 },
    } });
    await route.fulfill({ response });
  });
  await page.route("**/runtime/commands", (route) => {
    const body = route.request().postDataJSON();
    if (body.type !== "interrupt") return route.continue();
    targets.push(body.turn_id);
    if (targets.length !== 1) return route.continue();
    return route.fulfill({ status: 503, json: { error: "unavailable" } });
  });
  await page.goto("/workspace/chats/new");
  const existing = (await get("sessions")).sessions ?? [];
  const draft = "Check draft.\n  Preserve spaces.";
  await input.fill(draft);
  const rejected = page.waitForResponse("**/api/agent/chat");
  await input.press("Control+Enter");
  assert.equal((await rejected).status(), 400);
  await expect(page.getByText(/Task not submitted.*team template/)).toBeVisible();
  await expect(input).toHaveValue(draft);
  await page.reload();
  await expect(input).toHaveValue(draft);
  assert.equal(prompts.length, 1);
  assert.equal(((await get("sessions")).sessions ?? []).length, existing.length);
  console.log("400: no new session; editable draft after reload, one POST");

  for (const cancel of [false, true]) {
    if (cancel) await page.goto("/workspace/chats/new");
    await input.fill(cancel ? "Stop now" : "Complete normally");
    await input.press("Control+Enter");
    await expect(page.getByText(/SMOKE_FIRST/).first()).toBeVisible({ timeout: 15000 });
    await expect(page).toHaveURL(/\/workspace\/sessions\//);
    const session = `sessions/${new URL(page.url()).pathname.split("/").at(-1)}`;
    const active = (await get(`${session}/runtime`)).active_turn;
    assert.ok(active?.turn_id);
    assert.equal(active.turn_id, prompts.at(-1));
    await input.press("Control+Enter");
    if (cancel) {
      await expect(stopped.first()).toBeVisible();
    } else {
      await expect(page.getByText(/Stop not confirmed/)).toBeVisible();
      await expect(stopped).toHaveCount(0);
      await expect(page.getByText(/SMOKE_TAIL/).first()).toBeVisible({ timeout: 15000 });
      await expect(stopped).toHaveCount(0);
      await expect(page.getByText(/Stop not confirmed/)).toHaveCount(0);
    }
    await expect.poll(async () => Boolean((await get(`${session}/runtime`)).active_turn)).toBe(false);
    const history = await get(`${session}/history`);
    assert.equal(JSON.stringify(history).includes("SMOKE_TAIL"), !cancel);
    assert.deepEqual(targets, prompts.slice(1));
    assert.equal(targets.length, cancel ? 2 : 1);
    console.log(cancel ? "cancel: stopped, runtime idle" : "503: completed; delayed tail present in UI and history");
  }

  // Lose the entire response, including meta, *after* a real server completed
  // the first turn. Neither a reload nor restoring the draft should replay it.
  await page.goto("/workspace/chats/new");
  const before = new Set((await get("sessions")).sessions.map(s => s.id));
  let attempts = 0;
  await page.route("**/api/agent/chat", async route => {
    if (++attempts === 1) {
      const upstream = await route.fetch();
      assert.equal(upstream.status(), 200);
      assert.ok((await upstream.text()).includes("SMOKE_TAIL"));
    }
    await route.abort("connectionreset");
  });
  const uncertain = page.getByRole("status").filter({ hasText: "Submission unconfirmed" });
  await input.fill(draft);
  await input.press("Control+Enter");
  await expect(uncertain).toBeVisible({ timeout: 25000 });
  await expect(stopped).toHaveCount(0);
  await page.reload();
  await expect(uncertain).toBeVisible();
  await uncertain.getByRole("button", { name: "Restore previous input" }).click();
  await expect(input).toHaveValue(draft);
  const created = (await get("sessions")).sessions.filter(s => !before.has(s.id));
  assert.equal(created.length, 1);
  const history = await get(`sessions/${created[0].id}/history`);
  assert.equal(history.history.filter(m => m.role === "user").length, 1);
  assert.ok(JSON.stringify(history).includes("SMOKE_TAIL"));
  assert.equal(attempts, 1);
  console.log("lost response: one completed turn; unconfirmed after reload, restored without replay");
}

async function attachPixel(page) {
  await page.locator("input[data-composer-file-input]").setInputFiles({
    name: "pixel.png", mimeType: "image/png",
    buffer: Buffer.from("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAIAAACQd1PeAAAADElEQVR4nGNgZGIGAAAOAAfXb+R4AAAAAElFTkSuQmCC", "base64"),
  });
  await expect(page.getByText(/uploaded, ready to send/i).first()).toBeVisible();
}

async function checkSuggestionWithImage(page, input) {
  const draft = "只分析，不要改代码。\n  保留缩进。";
  const card = page.getByRole("button", { name: /^Analyze project/ });
  const undo = page.getByRole("button", { name: "Undo insertion" });
  await input.fill(draft);
  await card.press("Enter");
  await expect(input).toBeFocused();
  assert.ok((await input.inputValue()).startsWith(`${draft}\nAnalyze`));
  await undo.press("Enter");
  await expect(input).toHaveValue(draft);
  await card.press("Space");
  await expect(undo).toBeVisible();
  const send = page.getByRole("button", { name: "Start conversation" });
  await expect(send).toBeInViewport({ ratio: 1 });
  await input.fill("Sample text.\n".repeat(24));
  await expect(undo).toHaveCount(0);
  for (const [width, height] of [[390, 480], [375, 667], [390, 844], [320, 568]]) {
    await page.setViewportSize({ width, height });
    await expect(input).toBeInViewport({ ratio: 1 });
    await expect(send).toBeInViewport({ ratio: 1 });
    await expect.poll(() => input.evaluate(el =>
      el.scrollHeight > el.clientHeight && getComputedStyle(el).overflowY === "auto"
    )).toBe(true);
  }
  await input.fill("Describe the pixel.");
  await expect(page.getByText(/uploaded, ready to send/i).first()).toBeVisible();
  console.log("image draft: keyboard insert and undo, edit invalidates undo, four mobile sizes");
}

async function checkLostCreation(page) {
  const input = page.locator("textarea.app-chat-input");
  const draft = "Check this image.";
  const posts = [];
  await page.route("**/api/runtime/sessions", async route => {
    if (route.request().method() !== "POST") return route.continue();
    const response = await route.fetch();
    assert.equal(response.status(), 201);
    posts.push("created");
    await route.abort("connectionreset");
  });
  page.on("request", req => {
    if (req.url().endsWith("/api/agent/chat") ||
        (req.url().endsWith("/runtime/commands") && req.postDataJSON()?.type === "submit_prompt")) {
      posts.push("sent");
    }
  });
  await page.goto("/workspace/chats/new");
  await input.fill(draft);
  await attachPixel(page);
  await input.press("Control+Enter");
  await expect.poll(() => posts).toEqual(["created"]);
  await expect(input).toHaveValue(draft);
  await input.press("Control+Enter");
  await expect(input).toHaveValue(draft);
  assert.deepEqual(posts, ["created"]);
  const notice = page.getByRole("status").filter({ hasText: "Session creation unconfirmed" });
  await expect(notice).toBeVisible();
  await expect(page.getByRole("button", { name: "Start conversation" })).toBeDisabled();
  await page.reload();
  await expect(notice).toBeVisible();
  await expect(input).toHaveValue(draft);
  await expect(notice).toContainText("Images are not stored in drafts");
  assert.deepEqual(posts, ["created"]);
  console.log("lost creation receipt: no second session or prompt, text restored after reload");
}

async function checkFirstImage(page) {
  const project = fs.mkdtempSync(join(cwd, "project-"));
  const posts = [];
  if (process.env.SMOKE_TRACE) {
    page.on("response", async (res) => {
      const path = new URL(res.url()).pathname;
      if (/\/sessions\/[^/]+\/(history|runtime|runtime\/commands)$/.test(path)) {
        const body = await res.json().catch(() => ({}));
        console.log(path.split("/").at(-1), res.status(), {
          status: body.state?.status, pending: body.pending,
          finalized: Boolean(body.state?.finalized_turn_id),
          history: body.history?.map(m => m.role),
        });
        return;
      }
      if (!res.url().endsWith("/workspace-directories")) return;
      const body = await res.json().catch(() => ({}));
      console.log("registry", res.request().method(), res.status(), {
        registered: body.directory?.id,
        listed: body.directories?.map(({ id, exists }) => ({ id, exists })),
      });
    });
  }
  page.on("request", (req) => {
    if (req.method() !== "POST") return;
    const path = new URL(req.url()).pathname;
    if (path === "/api/agent/chat") posts.push("chat");
    if (path === "/api/runtime/sessions") {
      posts.push(resolve(req.postDataJSON().workspace_path || "."));
    }
    if (path.endsWith("/runtime/commands") && req.postDataJSON().type === "submit_prompt") {
      posts.push("submit_prompt");
    }
  });
  await page.goto("/workspace/chats/new");
  const input = page.locator("textarea.app-chat-input");
  await page.getByRole("button", { name: "Add directory", exact: true }).last().tap();
  const dialog = page.getByRole("dialog", { name: "Add workspace directory" });
  await dialog.getByLabel("Directory path").fill(project);
  await dialog.locator('button[type="submit"]').tap();
  await expect(dialog).toHaveCount(0);
  await expect(page.getByLabel("workspace", { exact: true })).toHaveAttribute("title", project);
  await attachPixel(page);
  await checkSuggestionWithImage(page, input);
  assert.deepEqual(posts, []);
  const send = page.getByRole("button", { name: "Start conversation" });
  await expect(send).toBeInViewport({ ratio: 1 });
  const receipt = page.waitForResponse(res => res.url().endsWith("/runtime/commands") &&
    res.request().postDataJSON()?.type === "submit_prompt");
  await send.tap();
  const response = await receipt;
  const payload = await response.json();
  assert.ok(response.ok(), `submit_prompt: ${response.status()}`);
  assert.equal(payload.attached_images, 1);
  assert.ok(payload.turn_id);
  await expect(page).toHaveURL(/\/workspace\/sessions\//);
  const base = response.url().replace(/\/runtime\/commands$/, "");
  const readBinding = async () => {
    const detail = await page.request.get(base);
    assert.ok(detail.ok(), `session detail: ${detail.status()}`);
    const { session } = await detail.json();
    assert.equal(resolve(session.metadata.context.workspace_path), project);
    return session.id;
  };
  const sessionId = await readBinding();
  assert.equal(decodeURIComponent(new URL(page.url()).pathname.split("/").at(-1)), sessionId);
  try {
    await expect(page.getByRole("log")).toContainText("SMOKE_FIRST", { timeout: 20000 });
  } catch (error) {
    const { state } = await (await page.request.get(`${base}/runtime`)).json();
    const { history } = await (await page.request.get(`${base}/history`)).json();
    console.error("image timeline failed", {
      http: response.status(), imageCalls: calls.filter(c => c.image).length,
      status: state?.status, finalized: state?.finalized_turn_id === payload.turn_id,
      history: history?.map(m => m.role),
    });
    throw error;
  }
  await expect(page.getByText(/Waiting for the session result or approval/)).toHaveCount(0);
  const { state } = await (await page.request.get(`${base}/runtime`)).json();
  assert.equal(state.status, "idle");
  assert.equal(state.finalized_turn_id, payload.turn_id);
  assert.deepEqual(posts, [project, "submit_prompt"]);
  assert.deepEqual(calls.filter(c => c.image).map(c => c.model), [model]);
  await page.setViewportSize({ width: 568, height: 320 });
  await page.reload();
  await expect(input).toBeInViewport();
  const log = page.getByRole("log");
  await expect(log).toContainText("SMOKE_FIRST");
  await expect(log.getByText("Describe the pixel.", { exact: true })).toHaveCount(1);
  assert.deepEqual(posts, [project, "submit_prompt"]);
  assert.equal(await readBinding(), sessionId);
  console.log(`touch viewport: image ${response.status()}, one image request, idle; history and binding restored after rotation`);

  const followUp = "Continue after rotation.";
  await input.fill(followUp);
  const next = page.waitForResponse("**/api/agent/chat");
  await input.press("Control+Enter");
  const reply = await next;
  assert.ok(reply.ok());
  const body = reply.request().postDataJSON();
  assert.equal(body.session_id, sessionId);
  assert.equal(body.workspace_path, undefined);
  await reply.finished();
  await expect(log.getByText(followUp, { exact: true })).toHaveCount(1);
  await expect(log).toContainText(/SMOKE_FIRST[\s\S]*SMOKE_FIRST/);
  assert.equal(await readBinding(), sessionId);
  assert.deepEqual(posts, [project, "submit_prompt", "chat"]);
  console.log("follow-up: same session and directory, no second creation");
}

// All writes are synthetic markers in disposable, initially empty directories.
// An HTTP approval receipt alone does not establish which later calls ran.
async function checkApprovals(page) {
  const project = fs.mkdtempSync(join(cwd, "approval-"));
  const other = fs.mkdtempSync(join(cwd, "other-"));
  const bar = page.getByTestId("pending-interaction");
  const input = page.locator("textarea.app-chat-input");
  let sequence = 0;
  async function openSession(root) {
    const response = await page.request.post("/api/runtime/sessions", { data: { workspace_path: root } });
    assert.equal(response.status(), 201);
    const { session } = await response.json();
    assert.equal(resolve(session.metadata.context.workspace_path), root);
    await page.goto(`/workspace/sessions/${session.id}`);
    await expect(input).toBeVisible();
  }
  async function check(root, choice, submit = () => input.press("Control+Enter")) {
    const n = ++sequence;
    const path = join(root, "scope-probe.txt");
    assert.ok(!fs.existsSync(path));
    await input.fill(`SCOPE_PROBE_${n}`);
    await submit();
    const done = page.getByRole("log").getByText(`SCOPE_DONE_${n}`, { exact: true });
    await expect(bar.or(done).first()).toBeVisible({ timeout: 15000 });
    assert.equal(await bar.isVisible(), choice !== "remembered", `approval ${n}: expected ${choice}`);
    if (choice !== "remembered") {
      const allow = choice !== "deny";
      const scope = ["session", "project"].includes(choice) ? choice : undefined;
      if (choice !== "once") await bar.getByRole("checkbox").check({ timeout: 5000 });
      if (choice === "project") {
        await bar.getByRole("button", { name: "Remember scope" }).click();
        await page.getByRole("option", { name: /This project/ }).click();
      }
      await bar.getByRole("textbox").fill("Test marker only");
      const receipt = page.waitForResponse(r => r.url().endsWith("/runtime/commands") &&
        r.request().postDataJSON()?.type === "approve_tool");
      await bar.getByRole("button", { name: allow ? "Approve" : "Deny", exact: true }).click();
      const response = await receipt;
      assert.ok(response.ok());
      const request = response.request().postDataJSON();
      assert.equal(request.remember_scope, scope);
      assert.equal(request.feedback, "Test marker only");
      const result = await response.json();
      assert.equal(result.request_id, request.request_id);
      assert.equal(result.resolved, true);
      assert.equal(result.allowed, allow);
    }
    await expect(done).toBeVisible({ timeout: 15000 });
    await expect(bar).toHaveCount(0);
    if (choice === "deny") {
      assert.ok(!fs.existsSync(path));
    } else {
      assert.equal(fs.readFileSync(path, "utf8"), `marker-${n}`);
      fs.unlinkSync(path);
    }
    console.log(`approval ${n}: ${choice}, marker verified`);
  }
  await openSession(project);
  await check(project, "project");
  await openSession(project);
  await check(project, "remembered");
  await openSession(other);
  await check(other, "deny");
  await check(other, "once");
  await check(other, "session");
  await check(other, "remembered");
  await openSession(other);
  await check(other, "deny");
  await checkImageApproval(page, check);
}

async function checkImageApproval(page, check) {
  const project = fs.mkdtempSync(join(cwd, "image-approval-"));
  await page.goto("/workspace/chats/new");
  await page.getByRole("button", { name: "Add directory", exact: true }).last().click();
  const dialog = page.getByRole("dialog", { name: "Add workspace directory" });
  await dialog.getByLabel("Directory path").fill(project);
  await dialog.locator('button[type="submit"]').click();
  await expect(page.getByLabel("workspace", { exact: true })).toHaveAttribute("title", project);
  const posts = [];
  const record = req => {
    if (req.method() !== "POST") return;
    const path = new URL(req.url()).pathname;
    if (path === "/api/runtime/sessions") posts.push(resolve(req.postDataJSON().workspace_path));
    if (path === "/api/agent/chat") posts.push("chat");
    if (path.endsWith("/runtime/commands")) posts.push(req.postDataJSON().type);
  };
  page.on("request", record);
  let turnId, base;
  await check(project, "once", async () => {
    await attachPixel(page);
    const receipt = page.waitForResponse(r => r.url().endsWith("/runtime/commands") &&
      r.request().postDataJSON()?.type === "submit_prompt");
    await page.getByRole("button", { name: "Start conversation" }).dblclick();
    const response = await receipt;
    assert.equal(response.status(), 202);
    const payload = await response.json();
    assert.equal(payload.pending, true);
    assert.equal(payload.attached_images, 1);
    turnId = payload.turn_id;
    assert.ok(turnId);
    base = response.url().replace(/\/runtime\/commands$/, "");
    await expect(page.getByTestId("pending-interaction")).toBeVisible({ timeout: 15000 });
    const { state } = await (await page.request.get(`${base}/runtime`)).json();
    assert.equal(state.current_turn_id, turnId);
    assert.equal(state.status, "waiting_approval");
    assert.ok(!fs.existsSync(join(project, "scope-probe.txt")));
    await page.reload();
    await expect(page.getByTestId("pending-interaction")).toBeVisible();
    assert.deepEqual(posts, [project, "submit_prompt"]);

    // The reloaded page must target the actor receipt, not a client-generated
    // turn ID. A failed stop must leave the pending decision actionable.
    await page.route(`${base}/runtime/commands`, route =>
      route.fulfill({ status: 503, json: { error: "unavailable" } }), { times: 1 });
    const interrupt = page.waitForRequest(`${base}/runtime/commands`);
    await page.getByRole("button", { name: "Stop response", exact: true }).click({ timeout: 10000 });
    assert.equal((await interrupt).postDataJSON().turn_id, turnId);
    await expect(page.getByText(/Stop not confirmed/)).toBeVisible();
    await expect(page.getByText("Stopped", { exact: true })).toHaveCount(0);
    await expect(page.getByTestId("pending-interaction")).toBeVisible();
  });
  await expect(page.getByText(/Stop not confirmed/)).toHaveCount(0);
  const { state } = await (await page.request.get(`${base}/runtime`)).json();
  assert.equal(state.status, "idle");
  assert.equal(state.finalized_turn_id, turnId);
  assert.deepEqual(posts, [project, "submit_prompt", "interrupt", "approve_tool"]);
  page.off("request", record);
  console.log("image approval: double click, 202, reload, stop 503, one decision, idle");
}

async function checkModelSources(page) {
  const api = "/api/runtime/models";
  const catalog = await (await page.request.get(api)).json();
  const provider = catalog.providers.find(p => p.name === "local-ux");
  assert.equal(provider.model_sources[model], "configured");
  const examples = provider.models.filter(id => provider.model_sources[id] === "example");
  assert.equal(examples.length, 6);
  assert.equal(provider.model_count, examples.length + 1);
  for (const legacy of [false, true]) {
    if (legacy) {
      delete provider.model_sources;
      await page.route(`**${api}`, route => route.fulfill({ json: catalog }), { times: 1 });
    }
    await page.goto("/workspace/chats/new");
    await page.getByRole("button", { name: /Model & reasoning:.*ux-model/ }).click({ timeout: 10000 });
    await page.locator('[data-composer-model-panel-row="model"]').click({ timeout: 5000 });
    const options = page.locator('[data-composer-model-panel-option="model"]');
    await expect(options).toHaveCount(legacy ? provider.model_count : 1);
    const current = options.filter({ hasText: model });
    await expect(current).toHaveAttribute("aria-selected", "true");
    await expect(current).toContainText(legacy ? "Source unknown" : "Configured");
    if (!legacy) {
      const details = page.locator("[data-composer-model-panel] details");
      await expect(details).toHaveJSProperty("open", false);
      await expect(details.locator("summary")).toHaveText("Protocol examples · not verified");
      for (const example of examples) await expect(details).toContainText(example);
    }
    assert.equal(calls.length, 0);
  }
  console.log("models: one configured, six collapsed examples; legacy source unknown, no probes");
}

async function checkWeb() {
  web = true;
  calls.length = 0;
  const script = fileURLToPath(new URL("./probe-ports.mjs", import.meta.url));
  const { mockPort, previewPort } = JSON.parse(execFileSync(process.execPath, [script]));
  const api = `http://127.0.0.1:${mockPort}`;
  const server = spawn(exe("runtime-server"), ["serve", "--config", cfg, "--listen",
    `127.0.0.1:${mockPort}`, "--pid-file", join(home, "server.pid")], { cwd, env, stdio: "ignore" });
  const closed = once(server, "close");
  let site, browser;
  try {
    await expect.poll(async () => {
      assert.equal(server.exitCode, null);
      return fetch(`${api}/api/runtime/models`).then(r => r.ok).catch(() => false);
    }, { timeout: 30000 }).toBe(true);
    site = await preview({ configFile: false, build: { outDir: dist },
      preview: { host: "127.0.0.1", port: previewPort, strictPort: true, proxy: { "/api": api } } });
    browser = await chromium.launch({ channel: "chrome" });
    const page = await browser.newPage({ baseURL: `http://127.0.0.1:${previewPort}`,
      locale: "en-US", viewport: { width: 1366, height: 768 } });
    await checkModelSources(page);
    const mobile = await browser.newPage({ baseURL: `http://127.0.0.1:${previewPort}`,
      locale: "en-US", viewport: { width: 320, height: 568 }, isMobile: true, hasTouch: true });
    await checkFirstImage(mobile);
    await checkLostCreation(mobile);
    await mobile.close();
    const zh = await browser.newPage({ baseURL: `http://127.0.0.1:${previewPort}`, locale: "zh-CN" });
    await checkEarlyStop(zh);
    await zh.close();
    await checkApprovals(page);
    await checkTurns(page);
  } finally {
    server.kill();
    await Promise.all([closed, browser?.close(), site?.close()]);
  }
}

try {
  provider.listen(0, "127.0.0.1");
  await once(provider, "listening");
  const url = `http://127.0.0.1:${provider.address().port}`;
  const config = `providers:
  default_provider: local-ux
  items:
    local-ux:
      enabled: true
      protocol: openai
      api_key: "local-placeholder"
      base_url: "${url}"
      default_model: ${model}
`;
  fs.writeFileSync(cfg, config);
  if (!process.argv.includes("--web-only")) await checkCli(url, config);
  if (!process.argv.includes("--cli-only")) await checkWeb();
} finally {
  provider.close();
  provider.closeAllConnections();
  fs.rmSync(home, { recursive: true, force: true, maxRetries: 5 });
}
