import { configEl } from "./util.js";

// Form controls hold the current values. Never interpolate patterns into HTML.
export function openPrivacyEditor(privacy, prefix = "cfg-privacy-") {
  const list = configEl(prefix + "rules");
  const enabled = configEl(prefix + "enabled");
  if (enabled) enabled.checked = !!privacy?.enabled;
  const inherit = configEl(prefix + "inherit");
  if (inherit) {
    inherit.checked = typeof privacy?.inherit_rules === "boolean"
      ? privacy.inherit_rules
      : !(privacy?.rules?.length);
    const local = configEl(prefix + "local");
    inherit.onchange = () => { local.hidden = local.disabled = inherit.checked; };
    inherit.onchange();
  }
  list.replaceChildren();

  function refresh() {
    configEl(prefix + "empty").hidden = list.children.length > 0;
    Array.from(list.children).forEach((row, index) => {
      row.setAttribute("aria-label", "规则 " + (index + 1));
      row.querySelector("[data-up]").disabled = !row.previousElementSibling;
      row.querySelector("[data-down]").disabled = !row.nextElementSibling;
    });
  }

  function append(rule) {
    const row = document.createElement("div");
    row.className = "cfg-privacy-rule";
    row.setAttribute("role", "group");
    row.innerHTML = `
      <label>匹配方式<select data-kind>
        <option value="literal">固定文本</option>
        <option value="regex">正则表达式</option>
      </select></label>
      <label>匹配内容<textarea rows="2" data-pattern required spellcheck="false"></textarea></label>
      <label>替换为（可留空）<textarea rows="2" data-replacement placeholder="[PRIVATE_1]" spellcheck="false"></textarea></label>
      <div>
        <label class="cfg-privacy-enabled"><input type="checkbox" data-enabled checked>启用</label>
        <button type="button" class="cfg-btn" data-up aria-label="上移">↑</button>
        <button type="button" class="cfg-btn" data-down aria-label="下移">↓</button>
        <button type="button" class="cfg-btn" data-delete>删除</button>
      </div>`;
    const kind = row.querySelector("[data-kind]");
    const pattern = row.querySelector("[data-pattern]");
    const enabled = row.querySelector("[data-enabled]");
    kind.value = rule.kind || "literal";
    kind.onchange = () => {
      pattern.placeholder = kind.value === "regex" ? "例如 EMP-[0-9]+" : "例如 项目代号";
    };
    kind.onchange();
    enabled.checked = rule.enabled !== false;
    enabled.onchange = () => {
      pattern.required = enabled.checked;
      row.classList.toggle("cfg-privacy-disabled", !enabled.checked);
    };
    enabled.onchange();
    pattern.value = rule.pattern || "";
    row.querySelector("[data-replacement]").value = rule.replacement || "";
    row.querySelector("[data-up]").onclick = () => {
      list.insertBefore(row, row.previousElementSibling);
      refresh();
    };
    row.querySelector("[data-down]").onclick = () => {
      list.insertBefore(row.nextElementSibling, row);
      refresh();
    };
    row.querySelector("[data-delete]").onclick = () => {
      row.remove();
      refresh();
    };
    list.appendChild(row);
    return pattern;
  }

  (privacy?.rules || []).forEach(append);
  refresh();
  configEl(prefix + "add").onclick = () => {
    append({}).focus();
    refresh();
  };
}

export function readPrivacyEditor(prefix = "cfg-privacy-") {
  const rules = Array.from(configEl(prefix + "rules").children, (row) => ({
      kind: row.querySelector("[data-kind]").value,
      pattern: row.querySelector("[data-pattern]").value,
      replacement: row.querySelector("[data-replacement]").value,
      ...(row.querySelector("[data-enabled]").checked ? {} : { enabled: false })
  }));
  const enabled = configEl(prefix + "enabled");
  if (enabled) return { enabled: enabled.checked, rules };
  const inherit = configEl(prefix + "inherit");
  const inheritRules = inherit ? inherit.checked : true;
  return inheritRules ? { inherit_rules: true } : { inherit_rules: false, rules };
}

// Keep edits when switching tabs. Reload on re-entry if no draft is pending.
export async function loadGlobalPrivacy() {
  const prefix = "global-privacy-";
  const form = configEl(prefix + "form");
  if (!form || form.dataset.busy || form.dataset.dirty) return;
  const fields = configEl(prefix + "fields");
  const status = configEl(prefix + "status");
  function dirty() {
    form.dataset.dirty = "true";
    status.textContent = "有未保存的修改";
    status.className = "cfg-status";
  }
  const request = async (save) => {
    const body = save ? JSON.stringify(readPrivacyEditor(prefix)) : undefined;
    form.dataset.busy = "true";
    fields.disabled = true;
    status.textContent = save ? "保存中…" : "加载中…";
    try {
      const res = await fetch("/web/api/config/privacy", {
        method: save ? "POST" : "GET", cache: "no-store", body,
        headers: { "Content-Type": "application/json" }
      });
      const result = await res.json();
      if (!res.ok || !result.privacy) throw new Error(result.reason || "无法读取脱敏配置");
      openPrivacyEditor(result.privacy, prefix);
      configEl(prefix + "restore").onclick = () => {
        if (!window.confirm("用预置规则替换当前全局规则？开关状态将保留。")) return;
        openPrivacyEditor({ ...result.defaults, enabled: configEl(prefix + "enabled").checked }, prefix);
        dirty();
      };
      fields.disabled = false;
      delete form.dataset.dirty;
      status.className = "cfg-status ok";
      status.textContent = save ? "全局配置已保存" : "";
    } catch (err) {
      fields.disabled = !save;
      status.className = "cfg-status err";
      status.textContent = err.message;
    } finally {
      delete form.dataset.busy;
    }
  };
  form.oninput = dirty;
  form.onclick = (event) => {
    if (event.target.closest("#global-privacy-add, [data-up], [data-down], [data-delete]")) dirty();
  };
  form.onsubmit = (event) => { event.preventDefault(); if (!form.dataset.busy) void request(true); };
  await request(false);
}
