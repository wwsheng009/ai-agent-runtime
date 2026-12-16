// 由 src/i18n/resources/en-US.ts 机械拆分而来（P0-6），仅搬迁不改语义。
import type { DeepStringShape } from "../shape";
import type { zhSettings } from "../zh-CN/settings";

export const enSettings = {
  dialog: {
    title: "Settings",
    backendConfig: "Backend config",
    resetFrontendDefaults: "Reset frontend defaults",
    resetFrontendDefaultsConfirm:
      "Reset all frontend defaults? Current appearance, workspace, and chat preferences will be overwritten immediately.",
    resetFrontendDefaultsDone: "Frontend defaults restored.",
    close: "Close settings",
  },
  sections: {
    appearance: {
      label: "Appearance",
    },
    workspace: {
      label: "Workspace",
    },
    chat: {
      label: "Chat defaults",
    },
    notifications: {
      label: "Notifications",
    },
    harness: {
      label: "Harness",
    },
    gateway: {
      label: "Gateway",
    },
    about: {
      label: "About",
    },
  },
  gateway: {
    title: "External session gateway",
    description:
      "Inspect the connection status, connect / disconnect / reconnect manually, and configure the endpoint and device token.",
    state: "State",
    nodeId: "Node ID",
    consoleUrl: "Console URL",
    sessions: "Sessions",
    reconnects: "Reconnects",
    mode: "Mode",
    notConfigured: "Gateway is not configured: enter the gateway URL and device token, then save.",
    connect: "Connect",
    disconnect: "Disconnect",
    reconnect: "Reconnect",
    configTitle: "Connection config",
    configDescription:
      "Gateway endpoint and device token. The token is never echoed; leave it blank to keep the stored value.",
    url: "Gateway URL",
    urlPlaceholder: "wss://gw.example.com",
    name: "Node name",
    namePlaceholder: "e.g. vince-laptop",
    token: "Device token",
    tokenPlaceholder: "agw_… (leave blank to keep)",
    tokenHint: "Configured: {{hint}}",
    autoConnect: "Connect on startup",
    autoConnectDescription:
      "Register with the gateway automatically on startup; a manual disconnect does not change this.",
    save: "Save config",
  },
  localization: {
    title: "Language and region",
    description: "Controls interface language, date/time, and relative time formats.",
    system: "Follow system",
    simplifiedChinese: "Simplified Chinese",
    english: "English",
  },
  appearance: {
    theme: "Theme",
    themeDescription:
      "Controls the entire frontend color mode, including workspace, settings, and landing page.",
    themeApplied: "Applied",
    currentlySetTo: "Currently set to",
    themeSystemResolved: "Follow system (currently resolves to {{resolved}})",
    themeOptions: {
      system: {
        label: "Follow system",
        description: "Listen to the system color preference and sync automatically when it changes.",
      },
      light: {
        label: "Light",
        description: "Best for daytime use, documentation, and bright environments.",
      },
      dark: {
        label: "Dark",
        description: "Best for terminal-style workflows, nights, and low light.",
      },
    },
    accent: "Accent",
    accentDescription:
      "Affects the settings dialog, primary action buttons, and any workspace surfaces wired to variables.",
    accentOptions: {
      gold: {
        label: "Amber relay",
        description: "Keep the current gold-highlighted workspace tone.",
      },
      cyan: {
        label: "Cool signal",
        description: "Switch the main accent to a cooler system-state tone.",
      },
      violet: {
        label: "Route focus",
        description: "Use a violet accent closer to routing and planning semantics.",
      },
    },
    fontFamily: "Font family",
    fontFamilyDescription:
      "Switch the typeface consistently between interface body copy and code surfaces.",
    bodyFont: "Interface and body",
    bodyFontDescription:
      "Applies to the landing page, workspace, settings panel, and serif display headings.",
    codeFont: "Code and logs",
    codeFontDescription:
      "Applies to code blocks, log JSON previews, and monospace editor surfaces.",
    fontFamilyOptions: {
      system: {
        label: "System UI",
        description: "Segoe UI / Helvetica Neue / system-ui",
        sample: "Operational detail stays readable during long sessions.",
      },
      humanist: {
        label: "Readable humanist",
        description: "Trebuchet MS / Verdana / Palatino",
        sample: "Comfortable for dense workspace copy and settings text.",
      },
      editorial: {
        label: "Editorial modern",
        description: "Aptos / Cambria / Georgia",
        sample: "Softer rhythm for landing copy and long-form reading.",
      },
    },
    codeFontOptions: {
      jetbrains: {
        label: "JetBrains stack",
        description: "JetBrains Mono / Cascadia Code / Consolas",
        sample: 'const traceId = receipts.latest()?.trace_id ?? "";',
      },
      cascadia: {
        label: "Cascadia stack",
        description: "Cascadia Code / JetBrains Mono / Consolas",
        sample: "await runtime.follow({ requestId, sessionId });",
      },
      classic: {
        label: "Classic console",
        description: "Consolas / SFMono / Menlo / Monaco",
        sample: 'if (event.level === "error") return halt(event);',
      },
    },
    size: "Size",
    sizeDescription:
      "Controls the base rhythm of the entire site; chat and code sizes override their own high-frequency reading areas.",
    sizeHint: "You can type an exact size directly, in the range {{min}}-{{max}}px.",
    decreaseFontSize: "Decrease font size",
    increaseFontSize: "Increase font size",
    customPixels: "Custom pixel value",
    customPixelsUnit: "px",
    restoreDefaultWithValue: "Restore default {{value}}",
    motion: "Motion",
    motionDescription:
      "Useful for remote desktops, screen recordings, or when you want a more restrained interface.",
    reducedMotion: "Reduce motion",
    reducedMotionDescription:
      "Turns off pulses, floating effects, and most transitions, and makes scrolling immediate.",
    preview: "Live preview",
    previewDescription:
      "The sample below refreshes immediately with your current font and size choices.",
    workspaceSample: "Workspace reading sample",
    chatSample: "Chat reading sample",
    codeSample: "Code and font stack preview",
    previewSampleText: "Operational detail stays readable in long sessions.",
    previewWorkspaceBody:
      "Task threads, runtime context, and artifacts stay readable in this area.",
    currentUIStack: "Current interface font stack:",
    currentSerifStack: "Current heading serif stack:",
    currentCodeStack: "Current code font stack:",
    currentScope: "Current scope",
    immediate: "Immediate",
    browserPersistence: "Browser persistence",
    uiTypography: "Interface and body",
    codeTypography: "Code and logs",
  },
  workspace: {
    density: "Interface density",
    densityDescription:
      "Controls the vertical spacing of the sidebar, message area, and input area.",
    densityOptions: {
      comfortable: {
        label: "Comfortable",
        description: "Keep larger paragraph spacing and sidebar breathing room for long reading sessions.",
      },
      compact: {
        label: "Compact",
        description: "Reduce message and navigation spacing to fit more content on smaller screens.",
      },
    },
    compact: "Compact",
    comfortable: "Comfortable",
    fileBar: "File bar behavior",
    fileBarDescription:
      "Controls how the right-side file panel opens when the runtime produces a new artifact.",
    autoOpenArtifacts: "Auto open file panel",
    autoOpenArtifactsDescription:
      "When enabled, the right-side panel expands automatically for newly selected artifacts; when disabled, the selection is recorded without forcing the panel open.",
  },
  chat: {
    title: "Default model routing",
    description:
      "Updates the provider and model attached when the workspace starts a new turn.",
    defaultProvider: "Provider",
    defaultModel: "Model",
    loadingProvider: "Loading provider...",
    noProvider: "No provider available",
    loadingModel: "Loading models...",
    noModel: "This provider has no selectable models",
    summaryLoading: "Runtime model catalog is loading.",
    summaryTemplate:
      "Detected {{providerCount}} providers. The default session now routes to {{provider}} / {{model}}.",
    openBackendConfig: "Open backend config page",
    manageProviders: "Manage Provider list",
    executionMode: "Execution mode",
    executionModeDescription:
      "Controls whether workspace chat enters the backend ReAct tool loop.",
    enableReact: "Enable ReAct tool loop",
    enableReactDescription:
      "When enabled, requests carry <code>enable_react: true</code>, the backend exposes tool definitions to the model, and the agent enters the tool-calling loop. When disabled, skill routes or direct LLM fallback still work, but the model itself will not trigger tool calls.",
    currentMode: "Current mode",
    reactMode: "ReAct tool mode",
    routeDirectMode: "Route / direct mode",
    reasoning: "Reasoning effort",
    reasoningDescription:
      "Choose the default reasoning level that shapes planning depth and tool budget for new turns.",
    reasoningOptions: {
      default: {
        label: "Runtime default",
        description: "Let the backend default strategy handle reasoning effort completely.",
      },
      minimal: {
        label: "Minimal",
        description: "Uses the smallest reasoning budget for simple follow-ups and very short turns.",
      },
      low: {
        label: "Low",
        description: "Returns faster and suits normal Q&A and small edits.",
      },
      medium: {
        label: "Medium",
        description: "Balances speed and quality for most daily tasks.",
      },
      high: {
        label: "High",
        description: "Favors deeper decomposition and multi-step reasoning.",
      },
    },
    maxSteps: "Max steps",
    maxStepsDescription:
      "Limits the maximum number of planning / routing / tool execution steps per turn; set 0 for no limit.",
    currentMaxSteps: "Current value: {{count}}.",
    maxStepsAdvice:
      "Defaults to 0 (no limit) so the model decides when a run is done; when constraining, 8 to 12 usually covers common workspace tasks.",
    maxStepsSave: "Save to backend",
    maxStepsSaving: "Saving…",
    maxStepsSaveHint:
      "Saving updates the backend runtime default in memory and writes it to the runtime config file (agent.maxSteps); local edits already apply to the next turn.",
    maxStepsSaved: "Saved: max steps {{count}}, written to {{path}}.",
    maxStepsSaveFailed: "Save failed: {{message}}",
    backendMaxStepsLoading: "Loading the backend default…",
    backendMaxStepsDefault: "Backend default: {{count}}",
    backendMaxStepsUnavailable:
      "Could not load the backend default: {{message}}",
    backendMaxStepsAdopt: "Use backend default",
    backendMaxStepsClamped:
      "Backend default {{count}} exceeds the workspace limit of 20; adopting it uses {{applied}}.",
    backendMaxStepsShadowed:
      "The per-turn value is 0 (no limit), which overrides the backend default {{count}}; click “Use backend default” to follow the server default.",
    approvalExplain: "Approval explanation mode",
    approvalExplainDescription:
      "Controls whether and when the approval “Explain” button actually calls a model. This is a process-level temporary switch: changes apply immediately to subsequent explanations but are never written to a config file, so a runtime restart falls back to the environment variable (AICLI_APPROVAL_EXPLAIN_MODE) or the on_demand default.",
    approvalExplainCurrent: "Current mode: {{mode}}",
    approvalExplainLoading: "Loading explanation mode…",
    approvalExplainUnavailableShort: "Unavailable",
    approvalExplainUnavailable:
      "Could not load the explanation mode: {{message}}",
    approvalExplainUnavailableHint:
      "If the connected runtime predates this endpoint, the switch stays unavailable; upgrade the runtime and retry. Chat and other settings are unaffected.",
    approvalExplainModes: {
      off: {
        label: "Off",
        description:
          "Never calls a model: “Explain” only returns the local rule summary. Suited to cost-sensitive deployments or setups that do not need model explanations.",
      },
      onDemand: {
        label: "On demand",
        description:
          "Calls the model once when you click “Explain”; repeated clicks on the same approval hit the cache and are billed once.",
      },
      preGenerate: {
        label: "Pre-generate",
        description:
          "Pre-generates the explanation in the background as soon as an approval appears; “Explain” then hits the cache, and a failed pre-generation never affects the approval itself.",
      },
    },
    approvalExplainSave: "Save explanation mode",
    approvalExplainSaving: "Saving…",
    approvalExplainPersistenceHint:
      "This switch is not persisted: after a runtime restart it returns to AICLI_APPROVAL_EXPLAIN_MODE or the on_demand default.",
    approvalExplainSaved:
      "Switched to “{{mode}}”: applies to subsequent explanations immediately; the switch is not persisted, so a runtime restart restores the default.",
    approvalExplainSaveFailed: "Switch failed: {{message}}",
  },
  notifications: {
    title: "Workspace notifications",
    description:
      "Only used when the current tab is hidden, to notify you when a response completes or the runtime errors.",
    desktop: "Desktop alerts",
    masterSwitch: "Notification master switch",
    desktopDescription:
      "If turned off, no desktop notification will appear even when browser permission is granted.",
    permission: "Permission status",
    browserPermission: "Browser permission",
    permissionDescription: "Browser permission is required. It will not interrupt you while the page is visible.",
    permissionStates: {
      granted: "Granted. Background completion or error notifications can appear.",
      denied: "Blocked by the browser. Re-enable the site permission manually.",
      default: "Not requested yet. Click the button on the right to ask the browser for permission.",
      unsupported: "This environment does not support browser desktop notifications.",
    },
    currentConfig: "Current configuration",
    effectiveCondition: "Effective conditions",
    effectiveConditionDescription:
      "Notifications only actually appear when the master switch is on, desktop alerts are enabled, permission is granted, and the page is in the background.",
    requestPermission: "Request permission",
    enableDesktop: "Enable desktop alerts",
    disableDesktop: "Disable desktop alerts",
    enabled: "On",
    disabled: "Off",
    currentConfigMasterSwitch: "Notification master switch",
    currentConfigDesktopSwitch: "Desktop alerts",
  },
  harness: {
    title: "Project harness",
    description:
      "Inspect project permission rules, durable remembered grants, project memory notes, and local plugins for the current workspace.",
    workspaceTitle: "Current workspace",
    workspaceMissing: "Workspace path is not set for this runtime client.",
    loading: "Loading",
    ready: "Ready",
    refresh: "Refresh",
    notAvailable: "not available",
    permissionsTitle: "Permission rules",
    permissionsDescription:
      "Read-only view of project `.aicli/permissions.yaml`. Edit the file on disk to change rules.",
    permissionsFile: "Permissions file",
    permissionsExists: "Loaded version {{version}}",
    permissionsMissing: "No project permissions file found yet.",
    denyTools: "Deny tools",
    allowTools: "Allow tools",
    noDenyTools: "No hard deny tools configured.",
    noAllowTools: "No hard allowlist configured.",
    rulesTitle: "Static rules",
    noRules: "No named rules in permissions.yaml.",
    unnamedRule: "Rule {{index}}",
    grantsTitle: "Remembered grants",
    grantsDescription:
      "Durable always-allow grants stored in project `.aicli/grants.json`. Dangerous tools cannot be remembered.",
    grantsStore: "Grants store",
    rememberGrant: "Remember grant",
    grantToolPlaceholder: "Tool name, e.g. write",
    grantPatternPlaceholder: "Optional path/pattern",
    grantHint:
      "Pattern is optional. Empty pattern remembers a tool-wide grant for safer tools only.",
    remember: "Remember",
    revoke: "Revoke",
    toolWideGrant: "(tool-wide)",
    noGrants: "No durable grants remembered yet.",
    grantRememberFailed: "Failed to remember grant",
    grantRevokeFailed: "Failed to revoke grant",
    memoryTitle: "Project memory",
    memoryDescription:
      "Memory v2 extracts and consolidates automatically after session end or idle, then recalls it in later sessions. The explicit note controls below are only for user-requested memory and legacy compatibility.",
    memorySearch: "Search notes",
    memorySearchPlaceholder: "Keyword query",
    search: "Search",
    memoryAppend: "Explicit memory (optional)",
    memoryTextPlaceholder: "Write a durable project note",
    memoryTagsPlaceholder: "Optional tags, comma separated",
    append: "Append",
    noMemoryNotes: "No memory notes yet.",
    noMemoryHits: "No notes matched this query.",
    memoryAppendFailed: "Failed to append memory note",
    memoryProviderTitle: "Memory configuration",
    memoryProviderDescription:
      "Configure the memory mode, memory tools switch, and the provider / model / reasoning used by extraction, project summary and Dreaming. Reads merge the user layer ~/.aicli/runtime.yaml with the project layer .aicli/runtime.yaml; saves go to the highest writable layer.",
    memoryProviderMode: "Memory mode (memory.mode)",
    memoryProviderModeOff: "off (disabled)",
    memoryProviderModeShadow: "shadow (extract / observe, no injection)",
    memoryProviderModeOn: "on (extract and inject)",
    memoryProviderModeHint:
      "off does not open the memory store; shadow only extracts and observes; on enables injection. Memory tools also require the switch below and only take effect in on mode. A running runtime picks this up after restart or a new session.",
    memoryProviderToolsEnabled: "Enable memory tools (memory.tools.enabled)",
    memoryProviderToolsHint:
      "Exposes memory tools to the LLM only when Memory mode is on; tool calls still follow the current session permission policy.",
    memoryProviderToolsModeWarning:
      "Enabled, but Memory mode is currently {{mode}}; set the mode to on before memory tools are exposed to the LLM.",
    memoryProviderGeneration: "Extraction & window summary (generation)",
    memoryProviderConsolidation: "Project summary (consolidation)",
    memoryProviderDreaming: "Dreaming reflection (dreaming)",
    memoryProviderProvider: "Provider",
    memoryProviderModel: "Model",
    memoryProviderReasoning: "Reasoning",
    memoryProviderAutoRoute: "Automatic routing",
    memoryProviderInheritExtraction: "Inherit extraction",
    memoryProviderInheritUpstream: "Inherit summary / extraction",
    memoryProviderDefaultReasoning: "Default (low)",
    memoryProviderSave: "Save memory configuration",
    memoryProviderSaving: "Saving…",
    memoryProviderSaved: "Memory configuration saved.",
    memoryProviderLoadFailed: "Failed to load memory configuration",
    memoryProviderSaveFailed: "Failed to save memory configuration",
    memoryProviderRestartRequired:
      "Saved to runtime.yaml; already started memory runtimes use the new memory configuration after restart or reinitialization.",
    memoryProviderConfigPath: "Write target: {{path}}",
    memoryProviderDisabled: "disabled",
    memoryProviderCurrent: "current",
    memoryProviderLoading: "Loading…",
    memoryV2Title: "Memory v2 status and audit",
    memoryAdvanced: "Maintenance and audit",
    memoryV2Description:
      "Automatic-learning status, summary revisions, pinned budget, freshness, usage/exposure and destructive controls for the current workspace.",
    memoryMode: "Mode",
    memoryScope: "Scope",
    memoryRecordCount: "Records",
    memoryInjectionMode: "Injection",
    memoryAutoLearning: "Automatic learning",
    memoryAutoLearningEnabled: "Enabled · {{trigger}}",
    memoryManualMode: "Explicit memory",
    memoryManualExplicit: "User-requested writes / legacy notes only",
    memoryDisabled: "Disabled",
    memorySummary: "Summary",
    memoryJobs: "Jobs",
    memoryTurnDigests: "Turn digests",
    memoryTurnWindows: "Turn windows",
    memoryPendingDigestAge: "Oldest pending: {{seconds}}s",
    memoryPendingDigestSessions: "Pending sessions: {{count}}",
    memoryBacklogBatches: "Backlog batches: {{count}}",
    memoryRecoveredSessions: "Recovered sessions: {{count}}",
    memoryRevision: "r{{revision}}",
    memorySummaryMeta: "r{{revision}} · {{tokens}} tokens · {{items}} items",
    memoryActivateSummary: "Activate revision",
    memoryActivateSummaryDone: "Activated summary revision {{revision}}.",
    memorySessionGovernance: "Session memory mode / L1 windows",
    memorySessionGovernanceHint:
      "Session mode applies to later automatic extraction; purging L1 never deletes L2 memory.",
    memorySessionIDPlaceholder: "Session ID",
    memorySessionMode: "Session memory mode",
    memorySessionModeEnabled: "enabled",
    memorySessionModeDisabled: "disabled",
    memorySessionModePolluted: "polluted",
    memorySessionModeApply: "Apply session mode",
    memorySessionModeApplied: "Session {{session}} mode set to {{mode}}.",
    memorySessionIDRequired: "Enter a session ID.",
    memoryPurgeSessionWindows: "Purge session L1",
    memoryPurgeAllWindows: "Purge all L1",
    memoryPurgeSessionWindowsConfirm:
      "Purge L1 turn windows for session {{session}}? L2 memory is not deleted.",
    memoryPurgeAllWindowsConfirm:
      "Purge all L1 turn windows in this workspace? L2 memory is not deleted.",
    memoryPurgeWindowsDone: "Purged {{windows}} L1 windows and released {{digests}} digests.",
    memoryUseCount: "use {{count}}",
    memoryPinnedBudget: "Pinned / budget",
    memoryPinned: "pinned",
    memoryPin: "Pin",
    memoryUnpin: "Unpin",
    memoryPrivate: "private",
    memorySourceSession: "session:{{id}}",
    memoryRebuildSummary: "Rebuild summary",
    memoryExport: "Export",
    memoryExportJsonl: "Export JSONL",
    memoryExportMarkdown: "Export Markdown",
    memoryRevalidate: "Revalidate",
    memoryRestore: "Restore",
    memoryReset: "Reset all",
    memoryResetConfirm: "Reset all v2 memory in this workspace? This cannot be undone.",
    memoryCorrect: "Correct",
    memoryCorrectPrompt: "Corrected memory text",
    memoryForget: "Forget",
    memoryForgetConfirm: "Forget this memory permanently?\n\n{{text}}",
    memoryUsageTitle: "Recent usage / exposure",
    memoryJobErrors: "Recent job errors",
    memoryRecallTraceTitle: "Recent recall traces",
    memoryRecallTraceMeta:
      "{{candidates}} candidates · {{filtered}} filtered · {{tokens}}/{{budget}} tokens",
    memoryRecallDropped: "Dropped: {{reason}}",
    memoryWhyNotTitle: "Recall diagnostics / why-not",
    memoryWhyNotPlaceholder: "Enter a query to inspect selected and dropped records",
    memoryWhyNotRun: "Explain recall",
    memoryWhyNotSummary:
      "{{candidates}} candidates · {{filtered}} filtered · {{selected}} selected · {{tokens}}/{{budget}} tokens",
    memoryWhyNotDropped: "Not selected because",
    memoryWhyNotNoDrops: "No records were filtered.",
    memoryWhyNotForbidden: "why-not requires an admin token.",
    memoryDeletedTitle: "Deleted records",
    memoryV2Empty: "No active v2 memory records in this workspace.",
    memoryV2Unavailable:
      "Memory v2 is not active for this workspace ({{reason}}). Governance actions are disabled.",
    pluginsTitle: "Local plugins",
    pluginsDescription:
      "Local plugin catalog discovered under project/user plugin roots. Marketplace install is out of scope for this panel.",
    pluginNoDescription: "No description provided.",
    pluginActive: "active",
    pluginInactive: "inactive",
    pluginVersion: "v{{version}}",
    capabilityBadge: "cap:{{capability}}",
    trust: "Trust",
    untrust: "Untrust",
    enable: "Enable",
    disable: "Disable",
    noPlugins: "No local plugins discovered.",
    pluginUpdateFailed: "Failed to update plugin",
    hooksTitle: "Lifecycle hooks",
    hooksDescription:
      "Effective Codex-compatible hooks for this workspace (runtime/user/project/plugin/managed). Read-only diagnostics; handlers are not executed.",
    hookSources: "{{count}} hooks files loaded",
    hookNoMatcher: "No matcher (matches all)",
    hookEnabled: "enabled",
    hookDisabled: "disabled",
    hookTimeout: "timeout {{seconds}}s",
    hookEnable: "Enable",
    hookDisable: "Disable",
    noHooks: "No effective hooks for this workspace.",
    hookRecentRuns: "Recent runs",
  },
  about: {
    currentWorkspace: "Current workspace",
    description:
      "These details quickly confirm where the frontend is sending requests and where local preferences are stored.",
    runtimeIdentityDescription:
      "The frontend creates a persistent runtime client id for the current browser and uses it to derive the userId. Resetting switches to a new session namespace.",
    apiBase: "API base",
    apiBaseFallback: "same-origin /api proxy",
    currentRoute: "Current route",
    runtimeIdentity: "Runtime identity",
    runtimeUserId: "Runtime user id",
    workspacePath: "Workspace path",
    resetRuntimeClientId: "Reset local runtime client id",
    runtimeOverview: "Runtime overview",
    runtimeOverviewDescription:
      "This reads the runtime summary already loaded on the page and does not send any extra request.",
    localStorage: "Local storage",
    localStorageDescription:
      "Settings are stored in browser localStorage and are not written back to the repo config file.",
    settingsKey: "settings localStorage key",
    runtimeClientKey: "runtime client localStorage key",
    selectedProvider: "Available providers",
    selectedModel: "Current model",
    sessionCount: "Session count",
    recoverableSessions: "Recoverable sessions",
    activeTeams: "Active teams",
    activeTeamsSummary: "Loaded {{count}} team summaries",
    sessionBreakdown: "{{active}} active / {{archived}} archived",
    latestUpdated: "Updated {{time}}",
    noSessions: "No sessions found yet",
    runtimeDefault: "runtime default",
    scopeLabel: "scope",
    notSet: "not set",
  },
} satisfies DeepStringShape<typeof zhSettings>;
