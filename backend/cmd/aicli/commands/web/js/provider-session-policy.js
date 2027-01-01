import { esc } from "./util.js";

// Keep blank, "0" and "false" distinct throughout editing. Only an explicit
// clear of a saved value produces null in the partial-update API.
const limits = {
  auto_compact_message_limit: "窗口消息上限（用户 + 助手）",
  auto_compact_assistant_turn_limit: "助手轮数上限",
  auto_compact_assistant_turn_reserve: "预留轮数",
  auto_compact_call_limit: "累计调用上限",
  auto_compact_call_reserve: "预留次数",
};
const checks = {
  min_user_interactions: "最少用户交互次数",
  min_history_assistant_messages: "最少有效历史助手消息",
  require_system_instruction: "系统指令",
  require_valid_tool_definition: "有效工具声明",
  min_paired_tool_calls: "最少工具调用与结果配对",
};
const labels = { ...limits, ...checks };
const templates = {
  "budget-template": {
    auto_compact_assistant_turn_limit: "80", auto_compact_assistant_turn_reserve: "5",
    auto_compact_call_limit: "95", auto_compact_call_reserve: "5",
  },
  "requirements-template": {
    min_user_interactions: "2", min_history_assistant_messages: "15", require_system_instruction: "true",
    require_valid_tool_definition: "true", min_paired_tool_calls: "1",
  },
};

export function readPolicy(card) {
  const policy = {};
  for (const key of Object.keys(labels)) {
    const value = (key in checks ? card.session_requirements : card)?.[key];
    if (value != null) policy[key] = String(value);
  }
  return policy;
}

export function policyPatch(draft) {
  const patch = {};
  for (const key of Object.keys(labels)) {
    const value = draft.policy[key];
    if (!value && !draft.originalPolicy?.[key]) continue;
    const target = key in checks ? (patch.session_requirements ??= {}) : patch;
    target[key] = !value ? null : key.startsWith("require_") ? value === "true" : Number(value);
  }
  return patch;
}

const modes = {
  "": "继承 / 清空", auto: "自动选择", summary: "模型摘要压缩", native: "原生协议压缩",
  deterministic: "本地规则摘要", custom: "自定义文件交接",
};
export function compactModeOption(value) {
  const mode = String(value || "").trim().toLowerCase();
  return { value: Object.hasOwn(modes, mode) ? mode : "", label: modes[mode] || modes[""] };
}

const sessionLabel = value => value === "new_session" ? "新建上游会话" : "沿用会话（Codex）";
const inheritedSession = (draft, wildcard) => wildcard ? wildcard.compact_session_strategy :
  draft.compact_session_source === "wildcard" ? draft.effective_compact_session_strategy : "";

function counts(draft, wildcard) {
  const request = draft.auto_compact_round_mode === "request";
  const inherited = wildcard?.policy.auto_compact_message_limit;
  const legacy = !request && !inherited ? draft.auto_compact_round_limit : 0;
  return {
    legacy,
    requests: request ? draft.auto_compact_round_limit : 0,
    messages: Number(draft.policy.auto_compact_message_limit || inherited || legacy),
  };
}

const invalidCount = raw => !!raw && (!/^\d+$/.test(raw) || !Number.isSafeInteger(Number(raw)));

export function policyState(draft, wildcard, codex) {
  const strategy = draft.compact_session_strategy || inheritedSession(draft, wildcard);
  const value = (key) => draft.policy[key] || wildcard?.policy[key] || "";
  const { requests, messages } = counts(draft, wildcard);
  const chips = [];
  const token = draft.auto_compact_token_limit;
  const ratio = draft.auto_compact_ratio;
  const triggers = [token > 0 ? token + " tokens" : ratio || draft.max_context_tokens
    ? `上下文 ${Number(((ratio || 0.8) * 100).toPrecision(10))}%` : "默认 Token 预算"];
  if (requests > 0) { chips.push(`每 ${requests} 次请求压缩`); triggers.push(`${requests} 次成功请求`); }
  if (messages > 0) { chips.push(`每 ${messages} 条消息压缩`); triggers.push(`${messages} 条窗口消息`); }
  const mode = draft.auto_compact_mode ? compactModeOption(draft.auto_compact_mode).label : "默认";
  if (draft.auto_compact_mode) chips.push(mode);
  if (codex && strategy) chips.push(sessionLabel(strategy));
  if (draft.supports_remote_compact != null) chips.push(draft.supports_remote_compact ? "支持原生协议压缩" : "已关闭原生压缩");
  const enabled = Object.keys(checks).filter(key => value(key) === "true" || Number(value(key)) > 0).length;
  const result = { chips, preview: "", triggers: triggers.join(" 或 "), enabled,
    method: codex ? mode + " · " + sessionLabel(strategy) : mode };
  const fail = (field, error) => ({ ...result, field, error });
  if (invalidCount(draft.auto_compact_round_limit)) return fail("auto_compact_round_limit", "压缩计数阈值必须是非负整数。");
  if (invalidCount(token)) return fail("auto_compact_token_limit", "Token 阈值必须是非负整数。");
  if (ratio && !(ratio > 0 && ratio < 1)) return fail("auto_compact_ratio", "比例必须大于 0 且小于 1，或留空。");
  if (!codex && strategy) return fail("compact_session_strategy", "只有 Codex 协议支持会话策略。请恢复继承或检查默认卡。");
  for (const key of Object.keys(labels)) {
    const raw = value(key);
    if (!raw) continue;
    if (key.startsWith("require_") ? !["true", "false"].includes(raw) : invalidCount(raw)) {
      return fail(key, labels[key] + "：请填写非负安全整数或留空继承。");
    }
  }
  const history = Math.max(Number(value("min_history_assistant_messages")), Number(value("min_paired_tool_calls")) > 0 ? 1 : 0);
  const preview = [];
  for (const [dimension, label, unit] of [["assistant_turn", "助手", "轮"], ["call", "调用", "次"]]) {
    const prefix = "auto_compact_" + dimension;
    const limit = Number(value(prefix + "_limit"));
    if (!limit) continue;
    const start = limit - Number(value(prefix + "_reserve"));
    result.chips.push(`${label}上限 ${limit} ${unit}`);
    if (!codex) return fail(prefix + "_limit", "只有 Codex 协议支持上游会话硬上限。");
    if (strategy !== "new_session") return fail("compact_session_strategy", "启用硬上限时请选择新建上游会话。");
    if (start <= 0) return fail(prefix + "_reserve", "预留必须小于对应的有效上限。");
    if (start <= history) return fail(prefix + "_limit", "交接前无法满足历史或配对要求，请调整预留、上限或最低要求。");
    preview.push(`上游${label} ${start} ${unit}交接（上限 ${limit}）`);
  }
  if (codex && strategy === "new_session" && draft.auto_compact_mode === "native") {
    return fail("compact_session_strategy", "原生压缩不能新建上游会话。");
  }
  if (draft.auto_compact_mode === "custom") {
    if (!draft.auto_compact_prompt.trim()) return fail("auto_compact_prompt", "请填写交接提示词。");
    if (!draft.auto_compact_resume_prompt.trim()) return fail("auto_compact_resume_prompt", "请填写续接提示词。");
  }
  result.preview = preview.join(" 或 ");
  return result;
}

const sections = { conditions: "压缩条件", method: "压缩方式", checks: "最低要求", prompts: "交接提示词" };
const prompts = {
  auto_compact_prompt: "请将当前会话的交接文档保存到工作区根目录下的 ./.tmp/{{file}}，简要说明任务目标、已完成工作、未完成事项、关键注意事项及下一步操作。",
  auto_compact_resume_prompt: "阅读工作区根目录下的 ./.tmp/{{file}}，了解之前的工作进度，继续执行未完成的任务。",
};

export function policySummary(state, codex) {
  const conditions = [state.triggers, codex && state.preview].filter(Boolean).join(" 或 ");
  const rows = { conditions, method: state.method };
  rows.checks = state.enabled ? `已启用 ${state.enabled} 项` : "未启用";
  return `<dl class="cfg-policy-summary">${Object.entries(rows).map(([key, text]) =>
    `<dt>${sections[key]}</dt><dd>${esc(text)}</dd>`).join("")}</dl>` +
    (state.error ? `<p class="cfg-policy-error">${esc(state.error)}</p>` : "");
}

function sectionFor(key) {
  if (Object.hasOwn(checks, key)) return "checks";
  if (Object.hasOwn(prompts, key)) return "prompts";
  if (["auto_compact_mode", "supports_remote_compact", "compact_session_strategy"].includes(key)) return "method";
  return "conditions";
}

function policyFields(section, draft, wildcard, codex, requests) {
  const grid = text => `<div class="cfg-model-grid">${text}</div>`;
  const field = (key, title, control) => `<label class="cfg-item"><span class="cfg-label">
    <span class="cfg-label-text">${title}</span><span class="cfg-key">${key}</span></span>${control}</label>`;
  const input = (key, title, raw, hint, mode = "numeric") => field(key, title,
    `<input class="cfg-num" data-field="${key}" inputmode="${mode}" autocomplete="off" value="${esc(raw)}" placeholder="${esc(hint)}">`);
  const select = (key, title, raw, options) => field(key, title,
    `<select data-field="${key}">${Object.entries(options).map(([value, label]) =>
      `<option value="${value}"${String(raw ?? "") === value ? " selected" : ""}>${esc(label)}</option>`).join("")}</select>`);
  function setting(key) {
    const inherited = wildcard?.policy[key];
    const raw = draft.policy[key] || "";
    const source = inherited ? "（*）" : "（默认）";
    if (key.startsWith("require_")) return select(key, labels[key], raw, {
      "": `继承：${inherited === "true" ? "必须有" : "不要求"}${source}`, true: "必须有", false: "不要求",
    });
    const legacy = key === "auto_compact_message_limit" && counts(draft, wildcard).legacy;
    return input(key, labels[key], raw, legacy ? `继承：${legacy}（旧消息阈值）` : `继承：${inherited || 0}${source}`);
  }
  switch (section) {
    case "conditions": {
      const group = (title, content) => `<fieldset><legend class="cfg-model-section-title">${title}</legend>${content}</fieldset>`;
      return `<p>任一条件满足时，系统会在下次业务请求前按「压缩方式」处理。</p>` +
        group("Token 用量", grid(
          input("auto_compact_ratio", "自动压缩比例", draft.auto_compact_ratio || "", "0.8", "decimal") +
          input("auto_compact_token_limit", "Token 阈值", draft.auto_compact_token_limit || "", "如 150000")
        ) + '<p data-token-hint></p>') +
        group("消息与请求次数", grid(
          input("auto_compact_round_limit", "成功业务请求次数", requests, "未启用") + setting("auto_compact_message_limit")
        ) + `<p>请求数留空关闭，窗口消息留空继承。填 0 关闭对应条件。</p>
          <p>当前窗口按提供商和模型统计成功请求，含工具回传后的请求，不含工具执行、失败或摘要请求。压缩成功后计数归零，不代表上游配额。</p>
          <p>窗口消息包括待发送的 user 消息和已提交的助手消息。以 user 发送的上下文也计入，工具结果不计。此设置优先于旧 turn 阈值。</p>`) +
        (codex ? group("上游会话限额（Codex）", `
          <p>启用任一上限，需在「压缩方式」选择或继承「新建上游会话」。即使其他条件先触发，压缩成功后也会换会话。</p>
          <p>同一上游会话达到「上限 − 预留」时交接。留空继承，填 0 关闭上限或不预留。</p>
          <button type="button" class="cfg-btn" data-action="budget-template">填入 80 轮 / 95 次，各预留 5</button>` +
          grid(Object.keys(limits).slice(1).map(setting).join("")) +
          `<p>助手轮数按生成计，不按窗口消息数计。累计调用按实际发送计数：执行工具不计，合并回传算一次，分开发送和重发分别计次。</p>`) : "");
    }
    case "method": {
      const inherited = inheritedSession(draft, wildcard);
      return grid(select("auto_compact_mode", "自动压缩模式", draft.auto_compact_mode, modes) +
        (codex ? select("compact_session_strategy", "压缩后会话", draft.compact_session_strategy, {
          "": `继承：${sessionLabel(inherited)}${inherited ? "（*）" : "（默认）"}`,
          codex: sessionLabel("codex"), new_session: sessionLabel("new_session"),
        }) : "") + select("supports_remote_compact", "原生压缩接口", draft.supports_remote_compact,
          { "": "继承 / 清空", true: "启用", false: "关闭" })) +
        (codex ? '<p>默认沿用 Codex 会话。新建上游会话只带摘要或文件续接提示及未处理输入。两种策略都保留本地记录，下次成功压缩后生效。</p>' : "") +
        '<p>关闭原生压缩接口后，自动和手动压缩都不会使用原生协议。Codex 的 V1 / V2 在供应商中选择。模型摘要使用普通模型接口；本地规则摘要不请求模型。</p>';
    }
    case "checks":
      return `<p>仅用于验收，全部满足才达标。不触发也不推迟压缩。留空继承，0 或「不要求」关闭。</p>
        <p>只检查同一线程的真实提交、已发送的有效助手历史、指令、工具声明及执行后回传的结果。不为达标补发。</p>
        <button type="button" class="cfg-btn" data-action="requirements-template">填入五项模板（2 / 15 / 是 / 是 / 1）</button>` +
        grid(Object.keys(checks).map(setting).join(""));
    case "prompts":
      if (draft.auto_compact_mode !== "custom") return "<p>在「压缩方式」中选择自定义文件交接后可编辑提示词。</p>";
      return '<p>需允许读写交接文件。{{file}} 只替换为文件名 HANDOFF-*.md，不含目录。两段提示词默认使用工作区根目录下的 ./.tmp/{{file}}。如需更改，请在两段中使用同一路径，例如 notes/next.md。</p>' +
        Object.keys(prompts).map(key => field(key, key === "auto_compact_prompt" ? "交接提示词" : "续接提示词",
          `<textarea rows="4" data-field="${key}" placeholder="${esc(prompts[key])}">\n${esc(draft[key])}</textarea>`)).join("");
  }
}

// The panel is a sibling of the provider form. Keep raw, even invalid, edits
// local; never use them as provider fields or mutate the saved patch baseline.
export function mountPolicyPanel(panel, { model, original, wildcard, codex, isEmpty, close, focusField }) {
  let draft = { ...original, policy: { ...original.policy } };
  let requests = String(counts(original, wildcard).requests || "");
  let section = sectionFor(focusField);
  const root = document.createElement("div");
  root.className = "cfg-policy-layout";
  panel.replaceChildren(root);
  root.innerHTML = `<nav aria-label="自动压缩与会话策略"><strong class="cfg-model-editor-name">${esc(model)}</strong>${Object.entries(sections)
    .map(([key, text]) =>
      `<button type="button" class="cfg-btn" data-policy-section="${key}">${text}</button>`).join("")}</nav>
    <div class="cfg-model-editor-body"><div data-policy-content></div><div role="status" id="cfg-policy-preview"></div></div>
    <footer><div role="alert" class="cfg-policy-error" id="cfg-policy-error"></div>
      <span>应用仅更新当前模型草稿，仍需保存 Provider。</span>
      <div class="cfg-policy-actions"><button type="button" data-policy-reset>恢复继承</button>
        <button type="button" data-policy-cancel>取消</button><button type="button" data-policy-apply class="primary-btn">应用配置</button></div>
    </footer>`;
  const get = selector => root.querySelector(selector);
  function candidate() {
    const next = { ...draft, policy: { ...draft.policy }, auto_compact_ratio: Number(draft.auto_compact_ratio),
      auto_compact_token_limit: Number(draft.auto_compact_token_limit) };
    // Reuse the old slot only when necessary. A message override (even an
    // inherited zero) takes priority over the legacy turn threshold.
    if (draft.auto_compact_round_mode === "request" || Number(requests) > 0) {
      const { legacy } = counts(draft, wildcard);
      if (legacy && !draft.policy.auto_compact_message_limit) next.policy.auto_compact_message_limit = String(legacy);
      next.auto_compact_round_mode = "request";
      next.auto_compact_round_limit = Number(requests);
    }
    return next;
  }
  function validate(next) {
    const ratio = draft.auto_compact_ratio;
    if (ratio && (!/^0?\.\d+$/.test(ratio) || !(ratio > 0 && ratio < 1))) {
      return { field: "auto_compact_ratio", error: "比例必须大于 0 且小于 1，或留空。" };
    }
    if (invalidCount(requests)) return { field: "auto_compact_round_limit", error: "成功业务请求次数必须是非负整数。" };
    if (invalidCount(draft.auto_compact_token_limit)) return { field: "auto_compact_token_limit", error: "Token 阈值必须是非负整数。" };
    return policyState(wildcard && isEmpty(next) ? wildcard : next, wildcard, codex);
  }
  function refresh() {
    const next = candidate();
    const state = validate(next);
    const hint = get("[data-token-hint]");
    if (hint) hint.textContent = next.auto_compact_token_limit > 0 ? "已设置 Token 阈值，比例不生效。清空阈值可恢复比例。" :
      "比例填 0 到 1 之间的小数，如 0.8 表示 80%。留空使用默认比例。";
    const preview = get("#cfg-policy-preview");
    preview.hidden = !!state.error;
    preview.innerHTML = state.error ? "" : "<strong>策略预览</strong>" + policySummary(state, codex);
    const errorSection = sectionFor(state.field);
    get("#cfg-policy-error").textContent = state.error ? `${sections[errorSection]}：${state.error}` : "";
    get("[data-policy-apply]").disabled = !!state.error;
    for (const input of root.querySelectorAll("[data-field]")) {
      if (state.field === input.dataset.field) {
        input.setAttribute("aria-invalid", "true");
        input.setAttribute("aria-describedby", "cfg-policy-error");
      } else {
        input.removeAttribute("aria-invalid");
        input.removeAttribute("aria-describedby");
      }
    }
    return state.error ? null : next;
  }
  function render(target) {
    get("[aria-current]")?.removeAttribute("aria-current");
    const active = get(`[data-policy-section="${section}"]`);
    active.setAttribute("aria-current", "page");
    get("[data-policy-content]").innerHTML = `<h3>${sections[section]}</h3>` + policyFields(section, draft, wildcard, codex, requests);
    get(".cfg-model-editor-body").scrollTop = 0;
    refresh();
    (get(target) || active).focus();
  }
  function edit({ target }) {
    const key = target.dataset.field;
    if (!key) return;
    const value = target.value;
    if (Object.hasOwn(labels, key)) draft.policy[key] = value;
    else if (key === "auto_compact_round_limit") requests = value;
    else if (key === "supports_remote_compact") draft[key] = value === "" ? null : value === "true";
    else draft[key] = value;
    if (key === "auto_compact_mode" && value === "custom" && !draft.auto_compact_prompt && !draft.auto_compact_resume_prompt) {
      Object.assign(draft, prompts);
    }
    if (key === "compact_session_strategy" && draft.compact_session_source === "legacy_custom") draft.compact_session_source = "";
    refresh();
  }
  root.addEventListener("input", edit);
  root.addEventListener("change", edit);
  root.addEventListener("click", event => {
    const button = event.target.closest("button");
    if (!button) return;
    const { policySection, action } = button.dataset;
    if (policySection) {
      section = policySection;
      render("[aria-current]");
    } else if (Object.hasOwn(templates, action)) {
      // Keep the focused template button and the current scroll position.
      for (const [key, value] of Object.entries(templates[action])) {
        draft.policy[key] = value;
        get(`[data-field="${key}"]`).value = value;
      }
      refresh();
    } else if (button.hasAttribute("data-policy-reset")) {
      draft = { ...original, policy: {}, auto_compact_ratio: 0, auto_compact_token_limit: 0,
        auto_compact_round_mode: "", auto_compact_round_limit: 0, auto_compact_mode: "", compact_session_strategy: "",
        compact_session_source: "", supports_remote_compact: null, auto_compact_prompt: "", auto_compact_resume_prompt: "" };
      requests = "";
      section = "conditions";
      render("[aria-current]");
    } else if (button.hasAttribute("data-policy-cancel")) close();
    else if (button.hasAttribute("data-policy-apply")) {
      const next = refresh();
      if (next) close(next);
    }
  });
  render(focusField ? `[data-field="${focusField}"]` : "[aria-current]");
}
