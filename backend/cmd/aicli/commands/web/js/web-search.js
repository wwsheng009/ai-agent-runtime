// The host's fetch wrapper attaches the same write token as the provider editor.
const endpoint = "/web/api/config/web-search";
let busy = false;

export const searchPolicies = {
  off: {
    label: "默认使用独立适配器",
    hint: "默认按下方顺序尝试适配器。在「配置 → 模型 → 能力与契约」中单独开启原生搜索的模型，仍会先用原生搜索。"
  },
  prefer: {
    label: "优先使用模型原生搜索",
    hint: "支持搜索的模型会先用原生工具，可能额外计费。不可用或失败时按顺序尝试适配器。可为单个模型关闭原生搜索。"
  },
  adapters_only: {
    label: "强制仅使用独立适配器",
    hint: "所有模型都只能使用独立适配器。即使适配器全部失败，也不会调用原生搜索。模型设置暂时锁定，解除强制后恢复生效。"
  },
  force: {
    label: "强制尝试原生搜索（旧版 force）",
    hint: "旧版策略会先尝试原生搜索，可能额外计费，模型设置仍可覆盖。切换并保存后，无法在此页面重新选择旧版策略。"
  }
};

async function requestSettings(payload) {
  const response = await fetch(endpoint, payload ? {
    method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify(payload)
  } : { cache: "no-store" });
  const data = await response.json();
  if (!response.ok) throw new Error(data.message || "配置请求失败");
  return data;
}

export async function loadSearchMode() {
  const data = await requestSettings();
  return data.nativeMode || "off";
}

export function showSearchSettings(visible) {
  const form = document.getElementById("search-settings");
  if (!form) return;
  if (!visible) {
    if (form.elements.apiKey) form.elements.apiKey.value = "";
    return;
  }
  const refresh = document.getElementById("search-refresh");
  const status = document.getElementById("search-status");
  refresh.onclick = () => request();

  async function request(payload) {
    if (busy) return;
    busy = true;
    refresh.disabled = form.inert = true;
    status.textContent = payload ? "正在保存…" : "正在加载…";
    status.className = "";
    try {
      const data = await requestSettings(payload);
      render(form, data, request);
      form.hidden = false;
      status.textContent = payload ? "已保存，下次搜索生效。" : "";
      form.oninput = () => { status.textContent = ""; };
    } catch (error) {
      status.className = "error";
      status.textContent = "联网搜索：" + error.message;
    } finally {
      busy = refresh.disabled = form.inert = false;
    }
  }
  return request();
}

function render(form, data, request) {
  const fields = form.elements;
  const choices = document.getElementById("search-fallbacks");
  document.getElementById("search-override").hidden = !data.environmentOverride;
  fields.primary.replaceChildren(...data.adapters.map(a => new Option(a.name, a.id)));
  fields.primary.value = data.providers[0];
  fields.nativeMode.replaceChildren(...Object.entries(searchPolicies)
    .filter(([mode]) => mode !== "force" || data.nativeMode === "force")
    .map(([mode, policy]) => new Option(policy.label, mode)));
  fields.nativeMode.value = data.nativeMode || "off";
  fields.nativeMode.onchange = () => {
    document.getElementById("search-policy-hint").textContent = searchPolicies[fields.nativeMode.value].hint;
  };
  fields.nativeMode.onchange();
  for (const key of ["defaultCount", "requestTimeoutMs", "chainTimeoutMs"]) fields[key].value = data[key];
  fields.strictMultiQuery.checked = data.strictMultiQuery;
  let fallback = data.providers.slice(1);
  let adapter;

  function switchAdapter() {
    adapter = data.adapters.find(a => a.id === fields.primary.value);
    fallback = fallback.filter(id => id !== adapter.id);
    renderOptions(fields, adapter);
    choices.replaceChildren();
    for (const a of data.adapters) {
      if (a === adapter) continue;
      const label = document.createElement("label");
      label.className = "cfg-switch";
      const box = document.createElement("input");
      box.type = "checkbox";
      box.checked = fallback.includes(a.id);
      box.disabled = !a.configured && !box.checked;
      box.value = a.id;
      label.append(box, document.createElement("span"), a.name + (a.configured ? "" : "（未配置）"));
      choices.append(label);
      box.onchange = () => {
        if (box.checked) fallback.push(a.id);
        else fallback = fallback.filter(id => id !== a.id);
        box.disabled = !a.configured;
        showOrder();
      };
    }
    showOrder();
  }
  function showOrder() {
    for (const box of choices.querySelectorAll("input")) {
      box.nextElementSibling.textContent = box.checked ? (fallback.indexOf(box.value) + 1) + ". " : "";
    }
  }
  fields.primary.onchange = switchAdapter;
  switchAdapter();
  form.onsubmit = event => {
    event.preventDefault();
    const update = {
      providers: [adapter.id, ...fallback],
      nativeMode: fields.nativeMode.value,
      defaultCount: Number(fields.defaultCount.value),
      requestTimeoutMs: Number(fields.requestTimeoutMs.value),
      chainTimeoutMs: Number(fields.chainTimeoutMs.value),
      strictMultiQuery: fields.strictMultiQuery.checked
    };
    if (adapter.keyEnv) {
      const reset = !!fields.resetKey?.checked;
      update.resetKey = reset;
      update.apiKey = reset ? "" : fields.apiKey.value.trim();
      update.baseURL = reset ? adapter.defaultURL : fields.baseURL.value.trim();
      update.maxResults = Number(fields.maxResults.value);
      if (fields.summaryLimit) update.summaryLimit = Number(fields.summaryLimit.value);
      if (fields.model) update.model = fields.model.value.trim();
    }
    return request(update);
  };
}

function renderOptions(fields, adapter) {
  const panel = document.getElementById("search-options");
  if (!adapter.keyEnv) {
    panel.textContent = "此适配器无需 API Key。";
    return;
  }
  // Static markup only. Never interpolate an endpoint, model or credential.
  panel.innerHTML = `<div class="search-grid">
    <label>API Base URL<input name="baseURL" type="url" pattern="https://.*" required></label>
    <label>API Key<input name="apiKey" type="password" autocomplete="new-password"></label>
    <label>适配器返回上限（1–10）<input name="maxResults" type="number" min="1" max="10" required></label>
    ${adapter.id === "deepseek" ? '<label>长摘要字数（-1 关闭，0 默认，最多 800）<input name="summaryLimit" type="number" min="-1" max="800" required></label>' : ""}
    ${adapter.id === "perplexity" ? '<label>搜索模型<input name="model" maxlength="200" required></label>' : ""}
    </div><p></p>`;
  panel.querySelector("p").textContent = "密钥写入本机凭据库，不回显。也可以设置环境变量 " + adapter.keyEnv + "。切换前请先保存当前适配器。";
  for (const key of ["baseURL", "maxResults", "summaryLimit", "model"]) {
    if (fields[key]) fields[key].value = adapter[key] ?? "";
  }
  function keyHint() {
    const changed = fields.baseURL.value.trim().replace(/\/+$/, "") !== adapter.baseURL;
    fields.apiKey.required = changed || !adapter.configured;
    fields.apiKey.placeholder = changed ? "更换地址需重新输入密钥" : adapter.configured ? "已配置，留空保留" : adapter.keyEnv;
  }
  fields.baseURL.oninput = keyHint;
  keyHint();
  if (adapter.credential !== "env" || adapter.baseURL !== adapter.defaultURL) {
    const label = document.createElement("label");
    label.className = "cfg-switch";
    label.innerHTML = '<input type="checkbox" name="resetKey">清除已保存的密钥并恢复默认地址和环境变量';
    panel.append(label);
    fields.resetKey.onchange = () => {
      fields.apiKey.disabled = fields.baseURL.disabled = fields.resetKey.checked;
      fields.apiKey.value = "";
      fields.baseURL.value = fields.resetKey.checked ? adapter.defaultURL : adapter.baseURL;
      keyHint();
    };
  }
}
