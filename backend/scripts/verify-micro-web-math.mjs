// 行为验证（Node ESM）：micro web client 的 Markdown 解析器输出数学公式占位，
// 覆盖 \[...\]、$$...$$、\(...\)、$...$，并避免误伤代码/货币/转义美元。
//
// 运行：node backend/scripts/verify-micro-web-math.mjs
// 被测：backend/cmd/aicli/commands/web/js/markdown.js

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

function count(html, needle) {
  return html.split(needle).length - 1;
}

const fence = "```";
const displayTex = [
  "S_{\\mathrm{soft}}^{(k,\\ell)} := \\bigl(V^{(k,\\ell)},L^{(k,\\ell)},R^{(k,\\ell)}\\bigr).",
];
const displayHtml = markdown.renderMarkdown(
  ["\\[", ...displayTex, "\\]"].join("\n"),
);
check("\\[...\\] -> math block", displayHtml.includes('data-math-block="1"'));
check("\\[...\\] -> block pending", displayHtml.includes('data-math-state="pending"'));
check("\\[...\\] -> source pre", displayHtml.includes('class="math-source"'));
check("\\[...\\] -> formula retained",
  displayHtml.includes("S_{\\mathrm{soft}}") && displayHtml.includes("\\bigl"));

const singleLineDisplay = markdown.renderMarkdown("\\[ x^2 + y^2 \\]");
check("single-line \\[...\\] -> one math block",
  count(singleLineDisplay, 'data-math-block="1"') === 1 &&
  singleLineDisplay.includes("x^2 + y^2"));

const dollarDisplay = markdown.renderMarkdown(["$$", "a^2 + b^2 = c^2", "$$"].join("\n"));
check("$$...$$ -> math block",
  dollarDisplay.includes('data-math-block="1"') && dollarDisplay.includes("a^2 + b^2 = c^2"));

const inlineParen = markdown.renderMarkdown("Euler: \\(e^{i\\pi}+1=0\\).");
check("\\(...\\) -> inline math",
  inlineParen.includes('data-math-inline="1"') &&
  inlineParen.includes("e^{i\\pi}+1=0"));

const inlineDisplay = markdown.renderMarkdown("Inline \\[x^2\\] formula.");
check("inline \\[...\\] -> display math span",
  inlineDisplay.includes('data-math-display="1"') && inlineDisplay.includes("x^2"));

const inlineDollar = markdown.renderMarkdown("Energy $E=mc^2$.");
check("$...$ -> inline math",
  inlineDollar.includes('data-math-inline="1"') && inlineDollar.includes("E=mc^2"));

const currency = markdown.renderMarkdown("It costs $5 and $10.");
check("currency is not treated as math", !currency.includes('data-math-inline="1"'));

const currencyRange = markdown.renderMarkdown("It ranges from $5-$10.");
check("currency range is not treated as math", !currencyRange.includes('data-math-inline="1"'));

const escapedDollar = markdown.renderMarkdown("Price is \\$5 today.");
check("escaped dollar is not treated as math",
  !escapedDollar.includes('data-math-inline="1"') && escapedDollar.includes("$5"));

const codeMath = markdown.renderMarkdown("Keep `$x$` literal.");
check("inline code protects $...$",
  !codeMath.includes('data-math-inline="1"') && codeMath.includes("$x$"));

const escapedMath = markdown.renderMarkdown("Inline $a < b$\n\n\\[ c > d \\]");
check("math content is HTML-escaped before DOM text extraction",
  escapedMath.includes("a &lt; b") && escapedMath.includes("c &gt; d"));

const codeBlock = markdown.renderMarkdown([fence + "js", "const x = '$y$';", fence].join("\n"));
check("non-math code fence unchanged",
  codeBlock.includes("copy-code-btn") && !codeBlock.includes("data-math"));

const emptyDisplay = markdown.renderMarkdown(["\\[", "\\]"].join("\n"));
check("empty display math still produces a block", emptyDisplay.includes('data-math-block="1"'));

const unclosedDisplay = markdown.renderMarkdown(["\\[", "x^2", "", "after"].join("\n"));
check("unclosed display math does not swallow following content",
  !unclosedDisplay.includes('data-math-block="1"') && unclosedDisplay.includes("after"));

if (failed > 0) {
  console.log(`FAILED ${failed}`);
  process.exit(1);
}
console.log("OK math markdown placeholders");
