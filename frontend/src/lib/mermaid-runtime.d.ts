export type MermaidRuntimeConfig = {
  darkMode?: boolean;
  fontFamily?: string;
  htmlLabels?: boolean;
  logLevel?: "trace" | "debug" | "info" | "warn" | "error" | "fatal";
  maxEdges?: number;
  maxTextSize?: number;
  securityLevel?: "strict" | "loose" | "antiscript" | "sandbox";
  startOnLoad?: boolean;
  suppressErrorRendering?: boolean;
  theme?: "default" | "base" | "dark" | "forest" | "neutral" | "neo";
};

export type MermaidRuntimeRenderResult = {
  svg: string;
};

export type MermaidRuntime = {
  initialize(config: MermaidRuntimeConfig): void;
  render(id: string, text: string): Promise<MermaidRuntimeRenderResult>;
};

export function loadMermaidRuntime(): Promise<MermaidRuntime>;
