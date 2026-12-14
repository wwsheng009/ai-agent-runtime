// Mermaid's ESM build splits into 1500+ modules; letting Rolldown walk that
// graph exhausts the build process. Load the official pre-bundled runtime as a
// lazily injected static asset instead. Vite only emits the asset URL here.
import mermaidScriptUrl from "mermaid/dist/mermaid.min.js?url";

let mermaidPromise = null;

function getGlobalMermaid() {
  const runtime = globalThis.mermaid;
  return runtime &&
    typeof runtime.initialize === "function" &&
    typeof runtime.render === "function"
    ? runtime
    : null;
}

function loadMermaidScript() {
  const existing = getGlobalMermaid();
  if (existing) {
    return Promise.resolve(existing);
  }

  return new Promise((resolve, reject) => {
    const script = document.createElement("script");
    script.async = true;
    script.dataset.aicliMermaid = "true";
    script.src = mermaidScriptUrl;
    script.onload = () => {
      const runtime = getGlobalMermaid();
      if (runtime) {
        resolve(runtime);
        return;
      }
      script.remove();
      reject(new Error("Mermaid runtime did not initialize"));
    };
    script.onerror = () => {
      script.remove();
      reject(new Error("Failed to load the Mermaid runtime"));
    };
    document.head.appendChild(script);
  });
}

export function loadMermaidRuntime() {
  if (!mermaidPromise) {
    mermaidPromise = loadMermaidScript().catch((error) => {
      mermaidPromise = null;
      throw error;
    });
  }
  return mermaidPromise;
}
