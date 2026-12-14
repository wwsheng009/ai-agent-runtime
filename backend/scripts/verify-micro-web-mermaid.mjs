// 行为验证（Node ESM）：micro web client 的 Markdown 解析器把 ```mermaid 围栏
// 输出为占位块，同时保持非 Mermaid 代码块原有结构。
//
// 运行：node backend/scripts/verify-micro-web-mermaid.mjs
// 被测：backend/cmd/aicli/commands/web/js/markdown.js
//
// 说明：markdown.js 依赖 util.js 的 esc()；util.js 模块顶层会读取 toast 容器，
// 这里用一个最小 document 桩满足导入，不执行任何 DOM 渲染。

import { fileURLToPath, pathToFileURL } from "node:url";
import { dirname, resolve } from "node:path";

globalThis.document = {
  getElementById() { return null; },
};

const here = dirname(fileURLToPath(import.meta.url));
const webDir = resolve(here, "..", "cmd", "aicli", "commands", "web");
const markdown = await import(pathToFileURL(resolve(webDir, "js", "markdown.js")).href);

let failed = 0;
function check(name, ok, detail) {
  if (ok) {
    console.log("PASS " + name);
    return;
  }
  failed++;
  console.log("FAIL " + name + (detail === undefined ? "" : ": " + JSON.stringify(detail)));
}

const fence = "```";
const mermaidSource = [
  "flowchart TD",
  "  A[START] --> B{OK?}",
  "  B -->|Yes| C[SVG]",
].join("\n");
const mermaidHtml = markdown.renderMarkdown(
  [fence + "mermaid", mermaidSource, fence].join("\n"),
);

check("mermaid fence -> data-mermaid-block", mermaidHtml.includes('data-mermaid-block="1"'));
check("mermaid fence -> pending state", mermaidHtml.includes('data-mermaid-state="pending"'));
check("mermaid fence -> source pre", mermaidHtml.includes('class="mermaid-source"'));
check("mermaid fence -> source retained", mermaidHtml.includes("A[START]") && mermaidHtml.includes("B{OK?}"));
check("mermaid fence -> actions", mermaidHtml.includes("data-mermaid-toggle-source") &&
  mermaidHtml.includes("data-mermaid-copy"));
check("mermaid fence -> no generic copy button", !mermaidHtml.includes("copy-code-btn"));

const uppercaseHtml = markdown.renderMarkdown(
  [fence + "Mermaid", "graph LR", "  X-->Y", fence].join("\n"),
);
check("mermaid language is case-insensitive", uppercaseHtml.includes('data-mermaid-block="1"'));

const unclosedHtml = markdown.renderMarkdown(
  [fence + "mermaid", "graph LR", "  X-->Y"].join("\n"),
);
check("unclosed mermaid fence still keeps source placeholder",
  unclosedHtml.includes('data-mermaid-block="1"') && unclosedHtml.includes("X--&gt;Y"));

const escapedHtml = markdown.renderMarkdown(
  [fence + "mermaid", 'flowchart TD', '  A["<script>alert(1)</script>"]', fence].join("\n"),
);
check("mermaid source is HTML-escaped",
  escapedHtml.includes("&lt;script&gt;alert(1)&lt;/script&gt;") &&
  !escapedHtml.includes("<script>alert(1)</script>"));

const jsHtml = markdown.renderMarkdown(
  [fence + "js", "const answer = 42;", fence].join("\n"),
);
check("non-mermaid fence keeps code block", jsHtml.includes("copy-code-btn") &&
  jsHtml.includes("lang-js") && !jsHtml.includes("data-mermaid-block"));

if (failed > 0) {
  console.log(`FAILED ${failed}`);
  process.exit(1);
}
console.log("OK mermaid markdown placeholder");
