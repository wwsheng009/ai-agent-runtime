import {
  CheckIcon,
  Code2Icon,
  CopyIcon,
  EyeIcon,
  LoaderCircleIcon,
  TriangleAlertIcon,
  WorkflowIcon,
} from "lucide-react";
import {
  useEffect,
  useId,
  useRef,
  useState,
  useSyncExternalStore,
} from "react";
import { useTranslation } from "react-i18next";

import { Button } from "@/components/ui/button";
import { CodeBlock } from "@/components/ui/code-block";
import { useViewportActivation } from "@/components/ui/use-viewport-activation";
import {
  loadMermaidRuntime,
  type MermaidRuntimeConfig,
} from "@/lib/mermaid-runtime";
import { cn } from "@/lib/utils";

type ResolvedTheme = "light" | "dark";

type MermaidRenderState = {
  error: string | null;
  source: {
    code: string;
    theme: ResolvedTheme;
  } | null;
  svg: string;
};

type MermaidDiagramProps = {
  className?: string;
  code: string;
};

function subscribeToResolvedTheme(callback: () => void) {
  if (
    typeof document === "undefined" ||
    typeof MutationObserver === "undefined"
  ) {
    return () => undefined;
  }

  const observer = new MutationObserver(callback);
  observer.observe(document.documentElement, {
    attributeFilter: ["data-theme"],
    attributes: true,
  });
  return () => observer.disconnect();
}

function getResolvedTheme(): ResolvedTheme {
  if (typeof document === "undefined") {
    return "dark";
  }
  return document.documentElement.dataset.theme === "light" ? "light" : "dark";
}

function getServerResolvedTheme(): ResolvedTheme {
  return "dark";
}

function readFontFamily() {
  if (typeof document === "undefined") {
    return "sans-serif";
  }

  return (
    getComputedStyle(document.documentElement)
      .getPropertyValue("--font-sans")
      .trim() || "sans-serif"
  );
}

function buildMermaidConfig(theme: ResolvedTheme): MermaidRuntimeConfig {
  return {
    startOnLoad: false,
    // `strict` sanitizes generated HTML/SVG and disables diagram click handlers.
    // Do not relax this for model-authored content.
    securityLevel: "strict",
    suppressErrorRendering: true,
    htmlLabels: false,
    logLevel: "fatal",
    maxEdges: 500,
    maxTextSize: 50_000,
    theme: theme === "light" ? "neutral" : "dark",
    darkMode: theme === "dark",
    fontFamily: readFontFamily(),
  };
}

function summarizeRenderError(error: unknown) {
  const message = error instanceof Error ? error.message : String(error);
  const summary = message.replace(/\s+/g, " ").trim().slice(0, 600);
  return summary || (error instanceof Error ? error.name : "Unknown error");
}

/**
 * Mermaid diagrams are rendered only after the fenced block is settled. During
 * streaming the caller keeps showing the source code, so a partial definition
 * never causes parse errors or repeated layout jumps.
 */
export function MermaidDiagram({ className, code }: MermaidDiagramProps) {
  const { t } = useTranslation("common");
  const reactId = useId();
  const renderSequence = useRef(0);
  const resolvedTheme = useSyncExternalStore(
    subscribeToResolvedTheme,
    getResolvedTheme,
    getServerResolvedTheme,
  );
  const { activated, targetRef } =
    useViewportActivation<HTMLDivElement>(Boolean(code.trim()));
  const [copied, setCopied] = useState(false);
  const [showSource, setShowSource] = useState(false);
  const [state, setState] = useState<MermaidRenderState>({
    error: null,
    source: null,
    svg: "",
  });
  const idPrefix =
    reactId.replace(/[^A-Za-z0-9_-]/g, "") || "diagram";
  const sourceThemeMatches =
    state.source?.code === code && state.source.theme === resolvedTheme;
  const codeMatches = state.source?.code === code;
  const svg = codeMatches ? state.svg : "";
  const error = sourceThemeMatches ? state.error : null;
  const loading = !sourceThemeMatches && !error;

  useEffect(() => {
    if (!copied) {
      return;
    }
    const timer = window.setTimeout(() => setCopied(false), 1500);
    return () => window.clearTimeout(timer);
  }, [copied]);

  useEffect(() => {
    if (!activated || !code.trim()) {
      return;
    }

    let cancelled = false;
    renderSequence.current += 1;
    const renderId = `aicli-mermaid-${idPrefix}-${renderSequence.current}`;

    void (async () => {
      try {
        const mermaid = await loadMermaidRuntime();
        if (cancelled) {
          return;
        }

        mermaid.initialize(buildMermaidConfig(resolvedTheme));
        const result = await mermaid.render(renderId, code);
        if (cancelled) {
          return;
        }

        setState({
          error: null,
          source: { code, theme: resolvedTheme },
          svg: result.svg,
        });
      } catch (error) {
        if (cancelled) {
          return;
        }
        setState({
          error: summarizeRenderError(error),
          source: { code, theme: resolvedTheme },
          svg: "",
        });
      }
    })();

    return () => {
      cancelled = true;
    };
  }, [activated, code, idPrefix, resolvedTheme]);

  async function handleCopy() {
    try {
      await navigator.clipboard.writeText(code);
      setCopied(true);
    } catch {
      setCopied(false);
    }
  }

  if (error) {
    return (
      <>
        <div
          className="my-4 rounded-panel border border-accent-orange/24 bg-accent-orange/8 px-3 py-2.5"
          data-mermaid-error="true"
          role="alert"
        >
          <div className="flex items-start gap-2">
            <TriangleAlertIcon
              aria-hidden
              className="mt-0.5 shrink-0 text-accent-orange"
              size={14}
            />
            <div className="min-w-0">
              <p className="app-text-12 text-foreground">
                {t("mermaid.renderFailed")}
              </p>
              <p className="mt-1 break-words font-mono app-text-10 text-muted-foreground">
                {error}
              </p>
            </div>
          </div>
        </div>
        <CodeBlock
          className="my-4"
          code={code}
          collapsible
          language="mermaid"
        />
      </>
    );
  }

  return (
    <div
      ref={targetRef}
      className={cn(
        "app-mermaid-surface my-4 overflow-hidden rounded-panel border border-border bg-code-block-bg",
        className,
      )}
      data-mermaid-diagram="true"
    >
      <div className="flex items-center justify-between gap-3 border-b border-border bg-code-block-header-bg px-3 py-2">
        <div className="flex min-w-0 items-center gap-2">
          <WorkflowIcon
            aria-hidden
            className="shrink-0 text-accent-secondary"
            size={14}
          />
          <span className="truncate app-text-10 uppercase tracking-[0.14em] text-code-block-foreground">
            {t("mermaid.title")}
          </span>
          {loading && svg ? (
            <LoaderCircleIcon
              aria-hidden
              className="animate-spin text-muted-foreground"
              size={12}
            />
          ) : null}
        </div>
        <div className="flex shrink-0 items-center gap-1">
          {svg ? (
            <Button
              aria-expanded={showSource}
              aria-label={t(
                showSource ? "mermaid.hideSource" : "mermaid.showSource",
              )}
              onClick={() => setShowSource((current) => !current)}
              size="icon"
              variant="ghost"
            >
              {showSource ? <EyeIcon size={16} /> : <Code2Icon size={16} />}
            </Button>
          ) : null}
          <Button
            aria-label={t(copied ? "mermaid.copied" : "mermaid.copy")}
            onClick={() => void handleCopy()}
            size="icon"
            variant="ghost"
          >
            {copied ? <CheckIcon size={16} /> : <CopyIcon size={16} />}
          </Button>
        </div>
      </div>

      {svg ? (
        // Mermaid runs with `securityLevel: "strict"`, which sanitizes this SVG
        // before it reaches us. Never inject unrendered model text here.
        <div
          className="app-mermaid-canvas overflow-x-auto px-3 py-4"
          dangerouslySetInnerHTML={{ __html: svg }}
        />
      ) : (
        <div
          aria-busy="true"
          className="flex min-h-[9rem] items-center justify-center gap-2 px-3 py-4 text-muted-foreground"
        >
          <LoaderCircleIcon aria-hidden className="animate-spin" size={16} />
          <span className="app-text-11">{t("mermaid.rendering")}</span>
        </div>
      )}

      {showSource ? (
        <div className="border-t border-border">
          <CodeBlock
            className="rounded-none border-0"
            code={code}
            collapsible
            language="mermaid"
          />
        </div>
      ) : null}
    </div>
  );
}
