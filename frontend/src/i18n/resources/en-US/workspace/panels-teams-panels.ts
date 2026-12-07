// P0-6：workspace.panels.teams-panels 英文文案模块；形状由 zh-CN 同名模块经 satisfies 编译期约束。
export const enWorkspacePanelsTeamsPanels = {
  fallback: {
    loading: "Loading {{label}}…",
    teamDetails: "Team details",
  },
  formDialog: {
    close: "Close panel",
    openCreate: "Create",
    openEdit: "Edit",
    openClone: "Clone",
    cancel: "Cancel",
  },
  directory: {
    title: "Team directory",
    selectTeam: "Select a team",
    empty:
      "No teams available. Switch to `quick dispatch` to provision runnable teams.",
    noSelectionTitle: "No team selected",
    noSelectionHint:
      "Pick a team from the directory to inspect its snapshot, mailbox, path claims, timeline, and final summary.",
  },
  teams: {
    tasksCount: "{{count}} tasks",
    teammatesCount: "{{count}} teammates",
  },
  summary: {
    teamsBadge: "{{count}} teams",
    activeBadge: "{{count}} active",
    modeBoundary:
      "An ordinary subagent is one child session; independent parallel work uses separate child runs. team workspace puts multiple teammates and tasks in one Team, while quick dispatch/fan-out creates multiple independent Teams. Teams shows legacy team records, while Runs shows independent snapshot-backed runs.",
    studioDraftSupported:
      "team workspace draft roster/task-graph editing is available because this service advertises run_draft_create. Starting still requires the server's run_start capability and a blocker-free preflight; lifecycle controls, the event timeline, attempts, budget, deliverables, and checkpoints open only when their capabilities are advertised.",
    studioDraftUnsupported:
      "team workspace draft roster/task-graph editing is unavailable because this service does not advertise run_draft_create. run start is exposed only when the server advertises it; lifecycle controls, the event timeline, attempts, budget, artifacts, and checkpoints remain independently capability-gated.",
    studioDraftUnknown:
      "This service has not reported whether team workspace draft editing is available. No draft capability is assumed; run start and other actions remain gated by their server capabilities.",
    dispatchView: "Dispatch view",
    navigationLabel: "runtime team views",
    stages: {
      define: "1. Define capabilities",
      defineHint: "Roles first, then workflows, then a team template",
      plan: "2. Generate a plan",
      planHint: "Compile the template into a reviewable execution plan",
      run: "3. Create and run",
      runHint: "Build the team with the wizard, dispatch, watch results",
      more: "More",
      moreHint:
        "Low-frequency and legacy entries: bulk dispatch, legacy team records",
      nextStep: "Next: {{label}}",
    },
    teamsTab: "Teams (legacy)",
    runsTab: "Runs",
    dispatchTab: "Quick dispatch",
    profilesTab: "Roles",
    plansTab: "Execution plans",
    workflowsTab: "Collaboration flows",
    blueprintsTab: "Team templates",
    runsBadge: "{{count}} runs",
    activeRunsBadge: "{{count}} active runs",
    loading: "Loading runtime teams...",
    empty: "No runtime teams available.",
  },
  profiles: {
    eyebrow: "Role catalog",
    title: "Roles",
    description:
      "Manage reusable role definitions separately from runs and session Agent roles.",
    newProfile: "New role",
    refresh: "Refresh roles",
    customTitle: "Workspace roles",
    builtInTitle: "Built-in templates",
    builtInDescription:
      "Built-ins are immutable templates. Clone one to create a workspace-owned draft.",
    builtInBadge: "built-in",
    cloneBuiltIn: "Clone to workspace",
    empty: "No workspace roles yet. Create one or clone a built-in template.",
    loading: "Loading roles…",
    loadingDetails: "Loading role and immutable version history…",
    loadFailed: "The role catalog could not be loaded.",
    loadDetailsFailed: "The selected role could not be loaded.",
    noSelection: "Select a role or create one",
    noSelectionHint:
      "Built-in templates are read-only. Clone a template before editing it.",
    noProfileSelected: "Select a role before saving.",
    versionsTitle: "Immutable version history",
    versionsHint:
      "Each saved revision is retained. Publishing marks a revision without mutating its content.",
    inspectionHint:
      "Select a version to inspect its immutable content and compare it with the previous revision without changing the editor.",
    versionBadge: "version {{version}}",
    publishedBadge: "published",
    inspectVersion: "Inspect immutable role version {{version}}",
    diffTitle: "Read-only revision comparison",
    diffAgainst: "Changes from version {{version}}",
    initialRevision:
      "Initial revision; all configured fields are shown as added.",
    loadingVersion: "Loading immutable revision…",
    loadVersionFailed:
      "This immutable revision could not be loaded. Try selecting it again.",
    invalidVersionResponse:
      "The service returned a different role revision than requested.",
    clearVersionInspection: "Close revision comparison",
    closeDiff: "Close comparison",
    versionCreated: "Saved {{date}}",
    contentHash: "Content hash {{hash}}",
    noChanges: "No field-level changes in this revision.",
    before: "Previous value",
    after: "This revision",
    changeKinds: {
      added: "added",
      changed: "changed",
      removed: "removed",
    },
    saveSucceeded: "Role revision saved.",
    saveFailed: "The role could not be saved.",
    cloneSucceeded: "Role cloned as a workspace draft.",
    cloneFailed: "The role could not be cloned.",
    publishSucceeded: "Role version published.",
    publishFailed: "The role version could not be published.",
    archiveSucceeded: "Role archived.",
    archiveFailed: "The role could not be archived.",
    editor: {
      eyebrow: "Role",
      newTitle: "New role",
      version: "version {{version}}",
      unsaved: "unsaved changes",
      description:
        "Define a reusable professional role for Team composition. Published revisions remain immutable; edits create a new draft revision.",
      immutability:
        "Saving creates a new immutable revision. Tool policy can narrow the service/session tool set, but never grants additional authorization.",
    },
    actions: {
      clone: "Clone",
      cancel: "Cancel",
      archive: "Archive",
      publish: "Publish",
      create: "Create role",
      save: "Save Revision",
      edit: "Edit role",
    },
    detailEyebrow: "Role",
    summary: {
      role: "Role prompt",
      roleEmpty: "No role prompt yet",
      responsibilities: "Responsibilities",
      responsibilitiesEmpty: "No responsibilities declared",
      model: "Model preference",
      modelUnset: "Not set (resolved by the service)",
      toolPolicy: "Allowed tools",
      toolPolicyInherit: "Inherits Team and Session authorization",
      listSeparator: ", ",
      hint: "This is a summary only. Choose Edit role to change the config, publish or archive in a dialog.",
    },
    status: {
      draft: "draft",
      published: "published",
      archived: "archived",
    },
    validation: {
      profileKey:
        "Role key must be lowercase kebab-case (up to 64 characters), for example backend-engineer.",
      name: "Role name is required.",
      toolOverlap:
        "A tool cannot be present in both the allowlist and denylist.",
      contextBudget:
        "Context budget must be an integer between 1 and 1,000,000.",
    },
    sections: {
      basicsBadge: "2 required",
      optionalBadge: "optional",
      basics: "Basics",
      basicsDescription:
        "Stable identity and human-readable metadata for this reusable role.",
      prompt: "Role prompt and expertise",
      promptDescription:
        "Describe what the role should do, what it knows, and how it makes decisions.",
      behavior: "Output and working style",
      behaviorDescription:
        "Shape the role's working style and the contract expected from its responses.",
      guardrails: "Review and tool guardrails",
      guardrailsDescription:
        "Set review expectations and restriction-only tool policy for this role.",
      routing: "Skills, model, and context",
      routingDescription:
        "Declare preferences that the service may resolve within its own authorization and availability boundaries.",
      routingHint:
        "Usually no change needed: leave it empty to inherit the runtime defaults. Expand only when necessary.",
    },
    fields: {
      profileKey: "Role key",
      profileKeyHint:
        "Stable key used when composing a Team; it cannot change after creation.",
      profileKeyPlaceholder: "backend-engineer",
      name: "Name",
      namePlaceholder: "Backend Engineer",
      description: "Description",
      rolePrompt: "Role prompt",
      rolePromptPlaceholder:
        "Explain the role's mission, boundaries, and expected reasoning.",
      responsibilities: "Responsibilities",
      expertise: "Expertise",
      decisionPolicy: "Decision policy",
      listHint: "One item per line; commas are also accepted.",
      listPlaceholder: "Add one item per line",
      approach: "Approach",
      verbosity: "Verbosity",
      autonomy: "Autonomy",
      outputFormat: "Output format",
      requiredSections: "Required output sections",
      toolPolicyBoundary:
        "Tool Policy is restriction-only: the service and Session authorization remains the upper bound.",
      selfReview: "Require self-review",
      selfReviewHint:
        "Ask the role to review its own work before reporting completion.",
      evidence: "Require evidence",
      evidenceHint:
        "Ask the role to include concrete evidence for its conclusions.",
      allowedTools: "Allowed tools",
      allowedToolsPlaceholder: "read_file",
      deniedTools: "Denied tools",
      deniedToolsPlaceholder: "shell",
      inheritTeamPolicy: "Inherit Team tool policy",
      inheritTeamPolicyHint:
        "Keep the team-level restrictions in force in addition to this role.",
      skillMode: "Skill resolution mode",
      provider: "Preferred provider",
      model: "Preferred model",
      preferredSkills: "Preferred skills",
      requiredSkills: "Required skills",
      reasoningEffort: "Reasoning effort",
      tokensHint: "Press Enter to add one, click × to remove.",
      tokenPlaceholder: "Type then press Enter",
      removeToken: "Remove",
      approachHint: "For example: plan first, or verify as you go.",
      providerHint: "Leave empty to inherit the runtime default provider.",
      modelHint:
        "Suggestions come from the runtime model catalog; free text still works.",
      optionalPlaceholder: "Optional",
      includeTaskContext: "Include task context",
      includeTeamDigest: "Include Team digest",
      includeDependencyOutcomes: "Include dependency outcomes",
      contextBudget: "Maximum context budget",
      contextBudgetHint:
        "Optional positive integer; service may apply a lower effective limit.",
    },
    presets: {
      approach: {
        plan: "Plan first",
        verify: "Verify as you go",
        reproduce: "Reproduce before fixing",
      },
      verbosity: {
        concise: "Concise",
        normal: "Normal",
        detailed: "Detailed",
      },
      autonomy: {
        advise: "Advise only",
        confirm: "Confirm before acting",
        autonomous: "Act autonomously",
      },
      effort: {
        minimal: "minimal (cheapest)",
        low: "low",
        medium: "medium",
        high: "high",
        max: "max (slowest, most thorough)",
      },
    },
    formats: {
      markdown: "Markdown",
      json: "JSON",
      text: "Plain text",
    },
    skillModes: {
      auto: "Automatic",
      preferred: "Preferred when available",
      required: "Required",
    },
  },
  plans: {
    eyebrow: "Execution plans",
    title: "Execution plans",
    description:
      "Inspect immutable execution plan revisions, task dependencies, role assignments, and checkpoints without changing run execution.",
    refresh: "Refresh execution plans",
    loadFailed: "The execution plan catalog could not be loaded.",
    loadDetailsFailed: "The selected execution plan could not be loaded.",
    catalogTitle: "Execution plan catalog",
    loading: "Loading execution plans…",
    empty: "No execution plans are available.",
    emptyAction: "Compile the first plan from a team template",
    compileOpen: "Compile from template",
    compileTitle: "Compile an execution plan from a team template",
    compileHint:
      "Pick a published team template, describe what this run should accomplish, and an immutable plan revision will be generated.",
    compileBlueprintLabel: "Team template",
    compileGoalLabel: "What should this run accomplish",
    compileGoalPlaceholder:
      "For example: export user master data into an offline table and generate a field reference document",
    compileLoadingCatalog: "Loading published team templates…",
    compileCatalogFailed: "The team template catalog could not be loaded.",
    compileNoBlueprint:
      "No published team template yet. Create and publish one on the Templates page first, then come back to compile a plan.",
    compileSelectRequired: "Select a team template.",
    compileGoalRequired: "Describe the goal for this run.",
    compileSubmit: "Compile plan",
    compileSubmitting: "Compiling…",
    compileCancel: "Cancel",
    compileFailed: "The execution plan could not be compiled.",
    latestRevision: "latest revision {{revision}}",
    loadingDetails: "Loading execution plan details and revisions…",
    noSelection: "Select an execution plan to inspect",
    noSelectionHint:
      "Choose an execution plan to view its immutable revision metadata, task graph, assignments, and checkpoints.",
    detailEyebrow: "Immutable execution plan",
    planId: "Execution plan ID: {{id}}",
    sourceBlueprint: "Source team template",
    latestRevisionLabel: "Latest revision",
    createdAt: "Created",
    updatedAt: "Updated",
    immutableHint:
      "execution plan revisions are immutable snapshots. This view is read-only and does not change Run execution or the legacy Team engine.",
    clearSelection: "Clear selection",
    createRunFromPlan: "Create a run from this plan →",
    revisionsTitle: "Execution plan revisions",
    revisionsHint:
      "Select a revision to inspect the frozen task graph and planning inputs.",
    inspectRevision: "Inspect immutable execution plan revision {{revision}}",
    revisionBadge: "revision {{revision}}",
    loadingRevision: "Loading immutable revision…",
    loadRevisionFailed:
      "This immutable execution plan revision could not be loaded. Try selecting it again.",
    invalidRevisionResponse:
      "The service returned a different execution plan revision than requested.",
    revisionId: "Revision ID: {{id}}",
    contentHash: "Content hash: {{hash}}",
    sourceBlueprintRevision: "Source team template revision",
    createdBy: "Created by",
    configSchema: "Config schema",
    gateRuntimeUnsupported:
      "Checkpoint execution is not supported by this service; checkpoints are shown as declared metadata only.",
    taskGraphTitle: "Task graph",
    taskGraphHint:
      "Read-only task nodes show dependency edges, ownership, deliverables, acceptance conditions, and path claims.",
    noTasks: "This execution plan revision contains no task nodes.",
    priority: "priority {{priority}}",
    dependencies: "Dependencies",
    deliverables: "Deliverables",
    acceptance: "Acceptance",
    paths: "Paths",
    none: "None",
    roleAssignmentsTitle: "Role assignments",
    noAssignments: "No role assignments were returned.",
    capacity: "capacity {{capacity}}",
    gatesTitle: "Checkpoints",
    noGates: "No checkpoints were declared in this revision.",
    status: {
      compiled: "compiled",
    },
  },
  workflows: {
    eyebrow: "Collaboration flows",
    title: "Collaboration flows",
    description:
      "Inspect immutable collaboration flow versions, phases, task templates, dependencies, deliverables, and checkpoint declarations without implying runtime checkpoint execution.",
    refresh: "Refresh collaboration flows",
    loadFailed: "The collaboration flow catalog could not be loaded.",
    loadDetailsFailed: "The selected collaboration flow could not be loaded.",
    invalidDetailsResponse:
      "The service returned collaboration flow details that do not match the selected collaboration flow.",
    invalidVersionsResponse:
      "The service returned collaboration flow versions that do not match the selected collaboration flow.",
    invalidVersionResponse:
      "The service returned a different collaboration flow version than requested.",
    catalogTitle: "Collaboration flow catalog",
    loading: "Loading collaboration flows…",
    empty: "No collaboration flows are available.",
    latestVersion: "latest version {{version}}",
    loadingDetails: "Loading collaboration flow details and versions…",
    noSelection: "Select a collaboration flow to inspect",
    noSelectionHint:
      "Choose a collaboration flow to view its immutable version metadata, phases, task templates, dependencies, deliverables, and checkpoints.",
    detailEyebrow: "Immutable collaboration flow",
    workflowId: "Collaboration flow ID: {{id}}",
    workflowKey: "Collaboration flow key",
    latestVersionLabel: "Latest version",
    publishedVersion: "Published version",
    updatedAt: "Updated",
    readOnlyHint:
      "collaboration flow registry content is read-only here. Phase and gate declarations are metadata; this surface does not execute collaboration flow checkpoints or change run behavior.",
    clearSelection: "Clear selection",
    versionsTitle: "Collaboration flow versions",
    versionsHint:
      "Select a version to inspect its immutable phase and task-template configuration.",
    inspectVersion: "Inspect immutable collaboration flow version {{version}}",
    versionBadge: "version {{version}}",
    publishedBadge: "published",
    loadingVersion: "Loading immutable version…",
    loadVersionFailed:
      "This immutable collaboration flow version could not be loaded. Try selecting it again.",
    versionId: "Version ID: {{id}}",
    contentHash: "Content hash",
    createdBy: "Created by",
    createdAt: "Created",
    configSchema: "Config schema",
    maxFixCycles: "Maximum fix cycles",
    maxDynamicTasks: "Maximum dynamic tasks",
    phasesTitle: "Phases and task templates",
    phasesHint:
      "Read-only phases show task-template roles, goal templates, dependencies, deliverables, requiredness, and declared checkpoints.",
    noPhases: "This collaboration flow version contains no phases.",
    dependencies: "Dependencies",
    deliverables: "Deliverables",
    gate: "checkpoint",
    required: "required",
    optional: "optional",
    none: "None",
    editor: {
      eyebrow: "Collaboration flow editor",
      createTitle: "Create collaboration flow",
      editTitle: "Edit collaboration flow draft",
      cloneTitle: "Clone collaboration flow",
      createDescription:
        "Create a validated draft. Publishing is a separate, compare-and-swap operation.",
      editDescription:
        "Update the current draft. Each successful update appends an immutable version.",
      cloneDescription:
        "Choose new metadata for a draft copied from an immutable collaboration flow version.",
      createAction: "Create collaboration flow",
      editAction: "Edit draft",
      cloneAction: "Clone collaboration flow",
      archiveAction: "Archive",
      saveAction: "Save draft",
      publishAction: "Publish",
      cancel: "Cancel",
      working: "Working…",
      createFailed: "The collaboration flow draft could not be created.",
      updateFailed: "The collaboration flow draft could not be saved.",
      publishFailed: "The collaboration flow could not be published.",
      archiveFailed: "The collaboration flow could not be archived.",
      archiveConfirm:
        "Archive this collaboration flow? It will remain readable but cannot be edited or published.",
      cloneFailed: "The collaboration flow could not be cloned.",
      createUnsupported:
        "collaboration flow creation is not supported by this service; no local draft will be treated as persisted.",
      updateUnsupported:
        "collaboration flow draft updates are not supported by this service.",
      draftOnlyHint:
        "Published and archived collaboration flows are immutable here. Clone this collaboration flow to create a new editable draft.",
      reloadLatest: "Reload latest version",
      metadataTitle: "Collaboration flow metadata",
      limitsTitle: "Execution limits",
      phasesTitle: "Phases and task templates",
      addPhase: "Add phase",
      removePhase: "Remove phase",
      addTask: "Add task template",
      removeTask: "Remove task template",
      phaseLabel: "Phase",
      taskLabel: "Task template",
      workflowKey: "Collaboration flow key",
      workflowKeyStable:
        "The collaboration flow key is stable after creation and cannot be changed by an update.",
      name: "Name",
      description: "Description",
      phaseKey: "Phase key",
      phaseName: "Phase name",
      taskKey: "Task key",
      role: "Role slot",
      goalTemplate: "Goal template",
      deliverables: "Deliverables",
      dependencies: "Dependencies",
      dependencyPlaceholder: "One phase-key.task-key reference per line",
      required: "Required task",
      maxFixCycles: "Maximum fix cycles",
      maxDynamicTasks: "Maximum dynamic tasks",
      enableGate: "Declare a review checkpoint for this phase",
      gateKey: "checkpoint key",
      gateCondition: "checkpoint condition",
      reviewerRole: "Reviewer role",
      gateFailurePolicy:
        "On failure: bounded fix cycle (max fix cycles must be greater than zero).",
      approved: "Review approved",
      changesRequested: "Review changes requested",
      blocked: "Review blocked",
      cloneHint:
        "Only metadata is editable during cloning. The selected immutable collaboration flow configuration is copied by the server.",
      validation: {
        dependency:
          "Dependencies must reference existing tasks without cycles.",
        duplicate: "This key or list value must be unique.",
        gate: "Use a supported review gate condition and failure policy.",
        key: "Use a lowercase kebab-case key.",
        limit: "This limit is outside the supported range.",
        phase_count: "Add between 1 and 32 phases.",
        required: "This field is required.",
        task_count:
          "The collaboration flow exceeds the supported task or list limit.",
      },
    },
    status: {
      draft: "draft",
      published: "published",
      archived: "archived",
    },
  },
  blueprints: {
    eyebrow: "Team templates",
    title: "Team templates",
    description:
      "Create and validate team template drafts. A template config is stored in the definition; publishing freezes its role and collaboration flow references.",
    refresh: "Refresh team templates",
    loadFailed: "The team template catalog could not be loaded.",
    loadDetailsFailed: "The selected team template could not be loaded.",
    invalidDetailsResponse:
      "The service returned a team template that does not match the selection.",
    loading: "Loading team templates…",
    catalogTitle: "Team template catalog",
    empty: "No team templates are available.",
    latestVersion: "version {{version}}",
    loadingDetails: "Loading Definition details…",
    noSelection: "Select a Definition to inspect",
    noSelectionHint:
      "Choose a Definition to edit its team template v1 config, validate its references, or publish a frozen revision.",
    detailEyebrow: "Team template",
    definitionId: "Definition ID: {{id}}",
    version: "version {{version}}",
    updatedAt: "Updated",
    configTitle: "Team template configuration",
    configHint:
      "The team template is persisted as team template config. Publish only after server validation succeeds.",
    findingsTitle: "Validation findings",
    findingsEmpty: "The service returned no validation findings.",
    findingPath: "Path",
    findingCode: "Code",
    findingMessage: "Message",
    findingSeverity: "Severity",
    validationSucceeded: "The Definition passed server validation.",
    validationFailed: "The Definition has validation findings.",
    saveSucceeded: "Team template draft saved.",
    saveFailed: "The team template draft could not be saved.",
    publishSucceeded: "Team template published as version {{version}}.",
    publishFailed: "The team template could not be published.",
    archiveSucceeded: "Team template archived.",
    archiveFailed: "The team template could not be archived.",
    publishNextEyebrow: "Next step after publishing",
    publishNextTitle: "Published as version {{version}}",
    publishNextHint:
      "Compile an execution plan from it next, then start a run on that plan — a template does not run by itself.",
    publishNextAction: "Compile an execution plan from it",
    publishNextCompiled:
      "Plan {{plan}} created. Switched to the execution plans view.",
    createUnsupported:
      "Creating team templates is unavailable because this service did not advertise definition_create.",
    updateUnsupported:
      "Definition updates are unavailable because this service did not advertise definition_update.",
    validateUnsupported:
      "Server validation is unavailable because this service did not advertise definition_validate. Publishing remains disabled.",
    publishUnsupported:
      "Publishing is unavailable because this service did not advertise definition_publish.",
    archiveUnsupported:
      "Archiving is unavailable because this service did not advertise definition_archive.",
    versionConflict:
      "The Definition changed on the server. Your action was not applied; reload the latest Definition before continuing.",
    reloadLatest: "Reload latest Definition",
    profileUnresolved:
      "A referenced role could not be resolved. Check the selected Role key and version, then validate again.",
    profileNotPublished:
      "A referenced role version is not published. Publish that role version before validating this team template.",
    workflowUnresolved:
      "The referenced collaboration flow could not be resolved. Check the collaboration flow key and version, then validate again.",
    workflowNotPublished:
      "A referenced collaboration flow version is not published. Publish that flow version before validating this team template.",
    archiveConfirm:
      "Archive this team template? It will remain readable but cannot be edited or published.",
    loadVersionFailed:
      "The team template version could not be loaded. Select another revision.",
    referenceCatalogFailed:
      "The role or collaboration flow catalog could not be loaded; reference choices may be incomplete.",
    reloaded: "Reloaded the latest Definition.",
    validateFailed:
      "Team template validation failed. Fix the findings and try again.",
    publishedRevision: "Published version {{version}} · content hash {{hash}}",
    actions: {
      create: "New team template",
      edit: "Edit team template",
      save: "Save draft",
      cancel: "Cancel",
      validate: "Validate",
      publish: "Publish",
      archive: "Archive",
      addMember: "Add member",
      removeMember: "Remove",
    },
    summary: {
      goal: "Goal template",
      lead: "Lead profile",
      leadEmpty: "No lead profile set",
      members: "Role slots",
      membersEmpty: "No role slots yet",
      workflow: "Collaboration flow reference",
      workflowNone: "No workflow bound",
      hint: "This is a summary only. Choose Edit team template to change the full config, validate and publish in a dialog.",
      legacyNotice:
        "This definition still uses the legacy config (members and tasks only). It has been mapped to a team template v1 draft; complete the blueprint key, goal template and profile references before saving.",
    },
    editor: {
      eyebrow: "Team template v1",
      title: "Team template",
      newTitle: "New team template",
      version: "version {{version}}",
      unsaved: "unsaved changes",
      description:
        "Edit a reusable team template. role and collaboration flow references resolve when the draft is published.",
      immutability:
        "Publishing creates an immutable team template version; it never starts a run. Version compare-and-swap remains with the parent.",
      jsonHint:
        "Enter a JSON object or value; the original field is preserved until changed.",
      saveUnsupported:
        "Saving is unavailable because the service has not advertised the required Definition capability.",
      publishDraftOnly: "Only draft Definitions can be published.",
    },
    validation: {
      title: "Validation findings",
      invalidJson: "Enter valid JSON before saving.",
      severityError: "Error",
      severityBlocker: "Blocker",
      severityWarning: "Warning",
      severityInfo: "Info",
      finding: {
        profile_unresolved:
          "The referenced role is unavailable in this workspace. Use a published role or publish it first.",
        profile_version_unpinned:
          "The role version is not pinned. Pick a concrete version before publishing.",
        profile_version_unpublished:
          "The referenced role version is not published yet. Publish it first.",
        profile_version_unresolved:
          "The referenced role version does not exist. Check the role key and version.",
        workflow_unresolved:
          "The referenced collaboration flow is unavailable in this workspace. Check the flow key and version.",
        workflow_version_unpublished:
          "The referenced collaboration flow version is not published yet. Publish it first.",
        workflow_version_unresolved:
          "The referenced collaboration flow version does not exist. Check the flow key and version.",
      },
    },
    sections: {
      basics: "Team template identity",
      basicsDescription:
        "Stable key and human-readable details for this reusable team template.",
      lead: "Lead role",
      leadDescription:
        "Pin the Role key and optional immutable version used by the Team lead.",
      members: "Member role slots",
      membersDescription:
        "Each slot pins a role revision and declares capacity and task assignment behavior.",
      workflow: "Collaboration flow reference",
      workflowDescription:
        "collaboration flow selection is optional. When present, the API requires a positive version.",
      limits: "Execution limits",
      limitsDescription:
        "Limits are checked by the server before a team template can be published.",
      settings: "Advanced policy settings",
      settingsHint: "Advanced settings, usually no change needed",
      settingsDescription:
        "Leave these untouched unless you need expert-level control; unchanged values are kept as-is.",
    },
    fields: {
      schemaVersion: "Schema version",
      blueprintKey: "Team template key",
      name: "Name",
      description: "Description",
      goalTemplate: "Goal template",
      profileKey: "Role key",
      selectProfile: "Select a published role",
      unresolvedReference: "Not in catalog",
      versionZeroHint: "Zero leaves the role version unpinned.",
      version: "Version",
      workflowKey: "Collaboration flow key",
      selectWorkflow: "Select a published collaboration flow",
      workflowVersion: "Collaboration flow version",
      maxTeammates: "Max teammates",
      maxTasks: "Max tasks",
      maxReplanCycles: "Max replan cycles",
      policy: "Policy JSON",
      preferences: "Preferences JSON",
      skillPolicy: "Skill policy JSON",
      toolPolicy: "Tool policy JSON",
      outputContract: "Output contract JSON",
      memberCard: "Role slot card",
      memberTitle: "Role slot",
      memberKey: "Member key",
      displayName: "Display name",
      memberProfileKey: "Role key",
      memberBinding: "Assigned workspace member",
      memberBindingHint:
        "Optional: attribute this role to a workspace user. Each Team Run still receives a fresh isolated Session.",
      unassignedMember: "Unassigned (system-created Session)",
      profileVersion: "Role version",
      capacity: "Capacity",
      capacityHint: "Disabled slots may use zero; enabled slots require 1–128.",
      taskAssignmentMode: "Task assignment mode",
      assignmentHint:
        "Controls how execution plan tasks are matched to this role slot.",
      assignmentDefault: "Server default",
      assignmentPinnedOrRoleMatch: "Pinned or role match",
      assignmentRoleMatch: "Role match",
      enabled: "Enabled",
    },
    status: {
      draft: "draft",
      published: "published",
      archived: "archived",
    },
  },
  memberBindings: {
    createForRole: "+ Bind a workspace member",
    dialogTitle: "Bind a workspace member",
    dialogHint:
      "A binding attributes a role to a user. Each Team Run still receives a fresh isolated Session.",
    profile: "Role",
    userId: "User ID",
    displayName: "Display name",
    capacity: "Capacity",
    creating: "Creating…",
    create: "Create binding",
    createFailed: "The member binding could not be created.",
  },
  quickCreate: {
    profile: {
      title: "New role",
      hint: "Only a key and a name are required. It is saved and published as v1, then selected in the role dropdown above.",
      key: "Role key",
      keyInvalid: "Use lowercase letters, digits and hyphens only.",
      name: "Name",
      description: "Description (also used as the role prompt)",
      submit: "Create and use",
      submitting: "Creating…",
      failed: "The role could not be created.",
      trigger: "+ New role",
    },
    workflow: {
      title: "New collaboration flow",
      hint: "Only a key and a name are required. A basic single-phase flow is created and published as v1, then selected in the flow dropdown above.",
      key: "Flow key",
      keyInvalid: "Use lowercase letters, digits and hyphens only.",
      name: "Name",
      description: "Description",
      submit: "Create and use",
      submitting: "Creating…",
      failed: "The collaboration flow could not be created.",
      trigger: "+ New collaboration flow",
    },
  },
  studio: {
    quickStartEyebrow: "Team workspace",
    quickStart:
      "Configure a snapshot-backed draft with multiple teammates, tasks, and dependency edges. service preflight remains the source of truth.",
    quickStartUnsupported:
      "This service does not support creating teams here yet. Contact your administrator.",
    open: "Open team workspace",
    close: "Close Studio",
    wizard: {
      open: "Create with wizard",
      advancedEntry: "Advanced (all fields)",
      eyebrow: "New team",
      title: "Create a team in three steps",
      hint: "Pick a scenario and state the goal, then confirm teammates and tasks. Full fields stay in advanced mode.",
      stepperLabel: "Creation steps",
      steps: {
        goal: {
          label: "Goal",
          title: "Step 1: what should the team do",
          hint: "Pick the closest scenario; the template seeds default teammates and tasks.",
        },
        members: {
          label: "Teammates",
          title: "Step 2: who does the work",
          hint: "Confirm display names only; roles and the rest live in advanced mode.",
        },
        tasks: {
          label: "Tasks",
          title: "Step 3: confirm and adjust tasks",
          hint: "Tasks come from the chosen scenario template. Rename, reassign, add or remove them; order is execution order.",
        },
      },
      goalLabel: "Run goal",
      goalPlaceholder:
        "e.g. Turn the sign-in page into a stepped check and add regression tests",
      templateTitle: "Start from a scenario template",
      templateHint:
        "The template only seeds teammates and tasks; it never limits your goal.",
      membersHint:
        "Sessions are assigned by the system; just confirm each display name.",
      memberName: "Teammate name",
      memberNamePlaceholder: "e.g. Implementer",
      newMemberName: "New teammate",
      addMember: "Add teammate",
      removeMember: "Remove teammate {{name}}",
      summaryGoal: "Goal",
      summaryCounts: "{{members}} teammates · {{tasks}} tasks",
      tasksHint:
        "Titles and owners are editable inline; order is execution order and dependencies chain automatically.",
      taskOrder: "Task {{index}}",
      taskTitle: "Task title",
      taskTitlePlaceholder: "e.g. Clarify scope",
      taskOwner: "Owner",
      taskOwnerUnassigned: "Unassigned",
      addTask: "Add task",
      removeTask: "Remove task {{title}}",
      newTaskTitle: "New task",
      newTaskGoal: "Describe what this task must deliver.",
      taskAssignee: "Owner: {{name}}",
      draftNote: "Server preflight still decides whether this team can run.",
      sessionHint:
        "Each teammate gets a runtime session on create, so the run can start without pasting session IDs.",
      sessionProvisionFailed:
        "Could not create runtime sessions for teammates: {{error}}",
      back: "Back",
      next: "Next",
      create: "Create team run",
      creating: "Creating…",
      createFailed: "Failed to create the team run.",
      advanced: "Switch to full form (advanced)",
      validation: {
        goal: "Enter the run goal first.",
        members: "At least one teammate is required.",
        memberName: "Teammate name cannot be empty.",
        tasks: "At least one task is required.",
        taskTitle: "Task title cannot be empty.",
      },
      templates: {
        feature: {
          name: "Build a feature",
          hint: "A reviewer scopes it, then an implementer builds it.",
          members: { reviewer: "Reviewer", implementer: "Implementer" },
          tasks: {
            scope: {
              title: "Clarify scope",
              goal: "Clarify the scope and acceptance criteria, then list constraints.",
            },
            build: {
              title: "Implement the change",
              goal: "Implement within the agreed scope and add verification.",
            },
          },
        },
        debug: {
          name: "Debug a defect",
          hint: "Locate the cause first, then fix and regress.",
          members: { investigator: "Investigator", fixer: "Fixer" },
          tasks: {
            locate: {
              title: "Locate the failure",
              goal: "Reproduce the issue, find the root cause and show evidence.",
            },
            fix: {
              title: "Fix and regress",
              goal: "Fix the root cause and get regression checks green.",
            },
          },
        },
        review: {
          name: "Review a change set",
          hint: "A reviewer reads the diff, the author confirms fixes.",
          members: { reviewer: "Reviewer", author: "Author" },
          tasks: {
            read: {
              title: "Read the diff and list risks",
              goal: "Check each change and list risks plus required fixes.",
            },
            confirm: {
              title: "Confirm issues are fixed",
              goal: "Confirm each review comment has been addressed.",
            },
          },
        },
        research: {
          name: "Run technical research",
          hint: "Collect options first, then produce a comparison.",
          members: { researcher: "Researcher", synthesizer: "Synthesizer" },
          tasks: {
            collect: {
              title: "Collect candidate options",
              goal: "Collect viable options with supporting evidence.",
            },
            summarize: {
              title: "Publish comparison and advice",
              goal: "Compare options and recommend an actionable path.",
            },
          },
        },
        migration: {
          name: "Migrate or rewrite a module",
          hint: "Migrate the module, then verify equivalence.",
          members: { migrator: "Migrator", verifier: "Verifier" },
          tasks: {
            move: {
              title: "Migrate the target module",
              goal: "Migrate the module while keeping behaviour identical.",
            },
            check: {
              title: "Verify the migration",
              goal: "Compare behaviour before and after, confirm no regressions.",
            },
          },
        },
      },
    },
    eyebrow: "Draft configuration",
    title: "Configure a run draft",
    description:
      "This editor writes one immutable run snapshot. It does not provision worker sessions or claim paths; those facts are checked by server preflight.",
    planBindingTitle: "Optional execution plan binding",
    planBindingHint:
      "Bind this draft to a published execution plan revision, or leave it standalone to use the legacy inline roster and task graph.",
    planBindingPlan: "Published Plan",
    planBindingStandalone: "Standalone draft (no Plan)",
    planBindingPlanOption: "{{goal}} · {{id}} · latest revision {{revision}}",
    planBindingRevision: "Immutable execution plan revision",
    planBindingRevisionPlaceholder: "Select a revision",
    planBindingRevisionOption: "revision {{revision}} · {{hash}}…",
    planBindingLoading: "Loading published Plans…",
    planBindingLoadingRevisions: "Loading revisions…",
    planBindingCatalogFailed:
      "The published execution plan catalog could not be loaded.",
    planBindingCatalogUnavailable:
      "Published execution plan binding is unavailable: {{error}}. You can still create a standalone draft.",
    planBindingRevisionsFailed:
      "The selected execution plan revisions could not be loaded.",
    planBindingInvalidRevisionResponse:
      "The service returned an execution plan revision that does not match the selected Plan.",
    planBindingNoRevisions:
      "The selected execution plan has no immutable revisions available.",
    planBindingEmpty:
      "No published Plans are available; this draft will stay standalone.",
    planBindingSelected:
      "Bound to execution plan {{plan}}, revision {{revision}}.",
    goal: "Run goal",
    goalPlaceholder: "Describe the outcome this Team should produce",
    membersTitle: "Teammate roster",
    membersHint:
      "Sessions are assigned automatically; you normally do not need to fill this in. Readiness comes from the pre-run check.",
    memberLabel: "Teammate {{count}}",
    addMember: "Add teammate",
    removeMember: "Remove teammate {{count}}",
    tasksTitle: "Task graph nodes",
    tasksHint:
      "Use the exact teammate IDs in assignee and add dependency edges below. Cycles and unknown references are rejected by the server preflight.",
    taskLabel: "Task {{count}}",
    addTask: "Add task",
    removeTask: "Remove task {{count}}",
    dependenciesTitle: "Dependency edges",
    dependenciesHint:
      "Each edge means the first task depends on the second task.",
    addDependency: "Add dependency",
    removeDependency: "Remove dependency {{count}}",
    id: "ID",
    name: "Name",
    role: "Role",
    profile: "role",
    capabilities: "Capabilities",
    sessionId: "Worker session ID",
    state: "Snapshot state",
    assignee: "Assignee ID",
    priority: "Priority",
    difficulty: "Difficulty",
    difficultyRationale: "Difficulty rationale",
    taskType: "Task type",
    taskTypeNone: "Not specified",
    taskSubject: "Task subject",
    titleField: "Title",
    goalField: "Task goal",
    inputs: "Inputs",
    readPaths: "Read paths",
    writePaths: "Write paths",
    deliverables: "Deliverables",
    stateOptions: {
      idle: "idle",
      busy: "busy",
      blocked: "blocked",
      offline: "offline",
    },
    difficultyOptions: {
      easy: "Easy",
      normal: "Normal",
      hard: "Hard",
      expert: "Expert",
    },
    taskTypeOptions: {
      config: "Config",
      explore: "Explore",
      generate: "Generate",
      implement: "Implement",
      integration: "Integration",
      migrate: "Migrate",
      modify: "Modify",
      refactor: "Refactor",
      security: "Security",
      test: "Test",
      understand: "Understand",
      verify: "Verify",
    },
    taskIdField: "Task ID",
    dependsOnField: "Depends on ID",
    remove: "Remove",
    policyTitle: "Team policy",
    settingsAdvancedTitle: "Advanced settings",
    settingsAdvancedHint: "defaults usually suffice",
    policyHint:
      "Hard constraints are enforced by service. More specific preferences cannot weaken these requirements.",
    policyBroadcast: "Allow mailbox broadcast",
    policyEvidence: "Require evidence for completion",
    policyReview: "Require review for code changes",
    policyTest: "Require tests when applicable",
    policyMaxRetries: "Maximum retries",
    preferencesTitle: "run preferences",
    preferencesHint:
      "Defaults for this draft can be adjusted safely by more specific Run or task settings.",
    executionMode: "Execution mode",
    executionModeOptions: {
      dependency_aware_parallel: "Dependency-aware parallel",
      sequential: "Sequential",
      parallel: "Parallel",
    },
    planningDepth: "Planning depth",
    planningDepthOptions: {
      light: "Light",
      standard: "Standard",
      deep: "Deep",
    },
    maxConcurrency: "Maximum concurrency",
    maxWriters: "Maximum writers",
    reasoningEffort: "Reasoning effort",
    reasoningEffortOptions: {
      low: "Low",
      medium: "Medium",
      high: "High",
      max: "Max",
    },
    tokenBudget: "Token budget (optional)",
    toolCallBudget: "Tool-call budget (optional)",
    wallTimeBudget: "Wall-time budget (seconds, optional)",
    outputDetailLevel: "Output detail",
    outputDetailOptions: {
      concise: "Concise",
      normal: "Normal",
      detailed: "Detailed",
    },
    serverBoundary:
      "Create only persists the draft. Start stays disabled until the server returns a matching, blocker-free preflight report.",
    cancel: "Cancel",
    create: "Create draft",
    creating: "Creating draft…",
    createFailed: "The run draft could not be created.",
    unsupported:
      "Draft creation is unavailable in this service. No client-side draft or execution state will be fabricated.",
    validation: {
      goal: "Enter a goal before creating the draft.",
      members: "Add at least one teammate.",
      tasks: "Add at least one task.",
      memberId: "Every teammate needs an ID.",
      duplicateMember: "Teammate ID is duplicated: {{id}}.",
      taskId: "Every task needs an ID.",
      duplicateTask: "Task ID is duplicated: {{id}}.",
      taskGoal: "Task {{id}} needs a title or goal.",
      taskPriority: "Task {{id}} priority must be an integer.",
      maxRetries: "Maximum retries must be an integer from 0 to 10.",
      maxConcurrency: "Maximum concurrency must be an integer from 1 to 128.",
      maxWriters:
        "Maximum writers must be an integer from 1 to 128 and cannot exceed concurrency.",
      tokenBudget: "Token budget must be an integer from 1 to 1,000,000,000.",
      toolCallBudget:
        "Tool-call budget must be an integer from 1 to 1,000,000,000.",
      wallTimeSeconds:
        "Wall-time budget must be an integer from 1 to 1,000,000,000 seconds.",
      unknownAssignee: "Task {{id}} references unknown teammate {{assignee}}.",
      dependencyPair: "Complete both IDs for every dependency edge.",
      selfDependency: "Task {{id}} cannot depend on itself.",
      unknownDependency: "A dependency edge references an unknown task.",
      dependencyCycle:
        "Dependency edges contain a cycle. Remove an edge so the task graph can be ordered.",
      planBindingLoading:
        "Wait for the selected execution plan revision to finish loading, or clear the execution plan binding.",
      planBindingRevision:
        "Select an immutable execution plan revision, or clear the execution plan binding.",
    },
  },
  runs: {
    title: "Run directory",
    selectRun: "Select a Run",
    empty: "No independent runs are available.",
    emptyAction: "Create the first run",
    loading: "Loading independent runs...",
    unavailable:
      "The independent run view is unavailable: {{error}}. Legacy Team details remain separate.",
    retry: "Retry run list",
    untitled: "Untitled run",
    currentSession: "Runs from the selected chat session",
    summaryShort: "summary {{state}}",
    statusLabels: {
      draft: "Draft",
      active: "Active",
      done: "Done",
      failed: "Failed",
      canceled: "Canceled",
      cancelled: "Canceled",
      terminal: "Finished",
    },
    phaseLabels: {
      pending: "Pending",
      planning: "Planning",
      executing: "Executing",
      running: "Running",
      terminal: "Finished",
    },
    noSelection: "Select a run to inspect its server state.",
    loadingLinkedRun: "Loading linked Run {{id}} from service…",
    linkedRunUnavailable:
      "Run {{id}} could not be loaded from service: {{error}}",
    selectedRunUnavailable: "the selected run could not be loaded",
    monitorEyebrow: "Independent run monitor",
    executionEyebrow: "Run execution projection",
    executionTitle: "Teammates and tasks",
    executionBoundary:
      "Both lists are read from this Run's own endpoints. The legacy Team id stays an internal scheduler detail.",
    executionCounts: "{{teammates}} teammates · {{tasks}} tasks",
    executionRefresh: "Refresh execution",
    executionUnsupported:
      "This service does not expose Run-scoped teammates and tasks yet.",
    executionError: "Execution projection could not be loaded: {{error}}",
    executionLoading: "Loading teammates and tasks…",
    executionEmpty: "No teammates or tasks recorded for this Run yet.",
    executionEmptyDraft:
      "This Run is still a draft. Start it to project teammates and tasks.",
    executionTeammates: "Teammates",
    executionTasks: "Tasks",
    executionLoadFailed: "the execution projection request failed",
    attentionTitle: "This run did not finish normally: {{status}} · {{phase}}",
    attentionHint:
      "review checkpoints and deliverables are expanded below so you can see the failing step and outputs directly; expand the event timeline if you need the full sequence.",
    lineageLabel: "Run lineage",
    lineageBlueprint: "Template {{id}} v{{version}}",
    lineagePlan: "Execution plan {{id}} rev{{revision}}",
    lineageRun: "Run {{id}}",
    stale:
      "The latest Run read failed; showing last-known-good state: {{error}}",
    temporarilyUnavailable:
      "The service is temporarily unavailable; showing the last-known-good Run state: {{error}}",
    refreshFailed: "failed to refresh this run",
    startFailed: "failed to start this run",
    startFailedWithReason: "Start was not accepted: {{error}}",
    start: "Start Run",
    starting: "Starting…",
    startUnsupported:
      "Start is hidden because this service did not advertise the run_start capability.",
    preflightTitle: "Server preflight",
    preflightBoundary:
      "Read-only checks for this immutable run snapshot. Start remains server-authoritative.",
    workerSessionLivenessUnsupported:
      "Worker-session liveness is unsupported. A blocker-free snapshot preflight does not prove that a worker is currently alive.",
    preflightLoading: "Checking the run snapshot…",
    preflightChecking: "Checking…",
    retryPreflight: "Refresh preflight",
    preflightUnsupported:
      "Preflight is unavailable in this service, so Start stays disabled.",
    preflightUnavailable: "Preflight is unavailable: {{error}}",
    preflightError: "Preflight could not be loaded: {{error}}",
    preflightLastKnownGood:
      "The last successful preflight is shown for context only; Start remains disabled until the current preflight succeeds.",
    preflightStale:
      "The preflight result is for an older run version. Refresh it before starting.",
    preflightReady: "Ready to start",
    preflightBlocked: "Start blocked",
    preflightCounts:
      "{{blockers}} blocker(s), {{warnings}} warning(s), {{infos}} info item(s)",
    preflightShowDetails: "View {{count}} finding(s)",
    preflightFirstBlocker: "First blocker: {{message}}",
    preflightDetailsTitle: "Preflight findings",
    preflightDetailsHint:
      "Read-only snapshot checks. Route preview capability: {{capability}}.",
    preflightDetailsClose: "Close preflight findings",
    startBlockedByFindings:
      "Start stays disabled while {{blockers}} preflight blocker(s) remain.",
    startBlockedByPreflightError:
      "Start stays disabled until the current preflight succeeds.",
    preflightBlockers: "Blockers",
    preflightWarnings: "Warnings",
    preflightInfos: "Info",
    preflightNoFindings: "No preflight findings were returned.",
    routePreviewCapability: "Route preview capability: {{capability}}.",
    routePreviews: "Route previews",
    routePreviewTask: "task: {{id}}",
    routePreviewTeammate: "teammate: {{id}}",
    routePreviewSession: "session: {{id}}",
    routePreviewFallback: "Fallback: {{reason}}",
    routePreviewWarnings: "Warnings: {{warnings}}",
    routePreviewError: "Route preview error: {{error}}",
    promptPreviewEyebrow: "Prompt composition",
    promptPreviewTitle: "Read-only prompt preview",
    promptPreviewBoundary:
      "Preview composes only the immutable run snapshot. It does not read mutable roles, legacy Team state, mailbox messages, files, or live service policy.",
    promptPreviewSnapshotOnly:
      "The selection and result are checked against this run version. Sensitive system instructions and authorization secrets are not displayed.",
    promptPreviewUnsupported:
      "Prompt preview is unavailable because this service did not advertise run_prompt_preview.",
    promptPreviewEmpty:
      "No valid member and task selection can be derived from this run snapshot. Nothing was requested from the server.",
    promptPreviewOpen: "Preview effective prompt",
    promptPreviewClose: "Close prompt preview",
    promptPreviewMember: "Snapshot member",
    promptPreviewTask: "Snapshot task",
    promptPreviewSubmit: "Compose preview",
    promptPreviewLoading: "Composing preview…",
    promptPreviewError: "Prompt preview could not be loaded.",
    promptPreviewErrorWithReason: "Prompt preview failed: {{error}}",
    promptPreviewInvalidResponse:
      "The service returned a preview for a different run version or task.",
    promptPreviewReady: "Preview ready",
    promptPreviewMeta:
      "run version {{version}} · task {{task}} · about {{tokens}} token(s)",
    promptPreviewEffectivePrompt: "Effective prompt",
    promptPreviewSections: "Safe section manifest",
    promptPreviewIncluded: "included",
    promptPreviewOmitted: "omitted",
    promptPreviewTruncated: "truncated",
    promptPreviewSectionMeta:
      "{{chars}} characters · about {{tokens}} token(s)",
    promptPreviewUnavailable: "Unavailable sections",
    promptPreviewUnavailableItem: "{{key}} — {{reason}}",
    promptPreviewTruncation: "Budget notes",
    promptPreviewProfileVersion: "Frozen role version: {{value}}",
    promptPreviewYes: "yes",
    promptPreviewNo: "no",
    findingTask: "task: {{id}}",
    findingTeammate: "teammate: {{id}}",
    refresh: "Refresh Run",
    openLegacyTeam: "Open linked Team details",
    readOnlyBoundary:
      "This monitor reads the independent run resource. Lifecycle controls, the event timeline, attempt history, and checkpoints are exposed only when the server advertises the matching capability; this surface never fabricates state or writes review verdicts.",
    controlsEyebrow: "Lifecycle controls",
    controlsTitle: "Run actions",
    controlsBoundary:
      "Actions are derived from the current state and server capability, and carry CAS plus idempotency keys. Retry and Replan create a new Draft attempt without mutating the old execution snapshot.",
    controlsUnsupported:
      "This service did not advertise run lifecycle controls. The client will not offer local pseudo-actions.",
    controlsNoActions: "No lifecycle action applies to the current run state.",
    controlOperation: "{{kind}} · {{status}}",
    controlActions: {
      pause: "Pause",
      resume: "Resume",
      cancel: "Cancel",
      retry: "Retry as Draft",
      replan: "Replan as Draft",
    },
    controlPending: {
      pause: "Pausing…",
      resume: "Resuming…",
      cancel: "Canceling…",
      retry: "Creating retry Draft…",
      replan: "Creating replan Draft…",
    },
    controlFailed: "Lifecycle action failed: {{error}}",
    controlFailedUnknown: "unknown service error",
    controlVersionConflict:
      "The run version changed and this action was not applied. The latest state was requested; review it before retrying.",
    timelineEyebrow: "Execution events",
    timelineTitle: "Run event timeline",
    timelineBoundary:
      "Read-only projection of the Run's linked legacy Team events. SSE is preferred; cursor polling is the fallback when the stream or capability is unavailable. Events never mutate Run state.",
    timelineUnsupported:
      "The event timeline is unavailable because this service did not advertise run_event_cursor.",
    timelineError: "The event timeline could not be read: {{error}}",
    timelineLoading: "Loading Run events…",
    timelineEmpty: "No Run events are available.",
    timelineSeq: "seq {{seq}}",
    timelineRefresh: "Refresh events",
    timelineConnection: {
      streaming: "live stream",
      polling: "polling",
      reconnecting: "reconnecting",
      loading: "connecting",
      error: "read failed",
      idle: "paused while hidden",
      unsupported: "unavailable",
    },
    gatesEyebrow: "Review checkpoints",
    gatesTitle: "Review checkpoints",
    gatesBoundary:
      "Read-only durable checkpoint state, review verdicts, and findings. Verdicts can only be written by the structured outcome of the bound review task.",
    gatesRefresh: "Refresh checkpoints",
    gatesUnsupported:
      "review checkpoint state is unavailable because this service did not advertise gate_read.",
    gatesRuntimeSupported:
      "checkpoint runtime is advertised. Review verdicts come from review tasks and are never mutated by this panel.",
    gatesRuntimeUnsupported:
      "checkpoint runtime is not fully advertised. Existing projections may be declarations or waiting state; they do not prove the review loop is complete.",
    gatesBoundedFixUnsupported:
      "Bounded fix cycles are not advertised, so a closed changes_requested rework loop cannot be assumed.",
    gatesError: "checkpoint state could not be read: {{error}}",
    gatesInvalidResponse:
      "The service returned checkpoint state for a different Run.",
    gatesLoadFailed: "checkpoint state could not be loaded",
    gatesLoading: "Loading checkpoint state…",
    gatesEmpty:
      "This run has no materialized checkpoints. checkpoint rows are created after start; a draft may have none.",
    gateCondition: "Condition",
    gateOnFail: "On fail",
    gateReviewer: "Reviewer member",
    gateReviewTask: "Review task",
    gateFixCycle: "Fix cycle",
    gateVersion: "checkpoint version",
    gateFindings: "Findings ({{count}})",
    gateNoFindings: "No findings were recorded for this checkpoint.",
    gateStatus: {
      pending: "pending",
      waiting_review: "waiting review",
      approved: "approved",
      fix_required: "fix required",
      failed: "failed",
      unknown: "unknown",
    },
    attemptsEyebrow: "Attempt lineage",
    attemptsTitle: "Run attempt chain",
    attemptsBoundary:
      "Read-only view of the retry/replan attempt chain, state, phase, and immutable execution snapshot references. It never switches or mutates the current run.",
    attemptsRefresh: "Refresh attempts",
    attemptsUnsupported:
      "Attempt history is unavailable because this service did not advertise attempt_lineage.",
    attemptsError: "Attempt history could not be read: {{error}}",
    attemptsInvalidResponse:
      "The service returned attempt history for a different Run.",
    attemptsLoadFailed: "Attempt history could not be loaded",
    attemptsLoading: "Loading attempt history…",
    attemptsEmpty: "No attempt history is available for this Run.",
    attemptNumber: "attempt {{number}}",
    attemptParent: "Source Run",
    attemptPlanRevision: "execution plan edit revision",
    attemptSnapshot: "Execution snapshot hash",
    attemptCreatedAt: "Created",
    attemptStartedAt: "Started",
    attemptTerminalAt: "Terminal",
    phase: "Phase",
    version: "Version",
    compatibilityTeamEventSequence:
      "Legacy Team event sequence (compatibility projection)",
    summary: "Summary readiness",
    createdAt: "Created",
    startedAt: "Started",
    terminalAt: "Terminal",
    planBindingTitle: "Pinned planning inputs",
    planBindingBoundary:
      "This run is bound to an immutable execution plan revision. The team template reference, when present, identifies its source revision; later edits cannot change this snapshot.",
    planId: "execution plan ID",
    planRevision: "execution plan revision",
    planRevisionId: "execution plan revision ID",
    planContentHash: "execution plan content hash",
    blueprintDefinitionId: "team template ID",
    blueprintVersion: "team template version",
    blueprintRevisionId: "team template revision ID",
    blueprintContentHash: "team template content hash",
    planEyebrow: "Run-scoped Plan",
    planTitle: "Execution plan and task graph",
    planBoundary:
      "Read-only display of an immutable execution plan or a Run-scoped manual edit. A draft may save a new revision when run_plan_edit is advertised; Start freezes the execution snapshot so no later edit can change execution.",
    planRefresh: "Refresh Plan",
    planUnsupported:
      "The Run-scoped execution plan cannot be read because this service did not advertise run_plan_read.",
    planEditUnsupported:
      "This service did not advertise run_plan_edit, so the execution plan is read-only.",
    planFrozen:
      "This run has a frozen execution snapshot. Its execution plan is read-only and cannot be edited.",
    planError: "The execution plan could not be read: {{error}}",
    planBoundRevisionError:
      "The bound execution plan revision could not be loaded: {{error}}",
    planBoundRevisionLoadFailed:
      "The bound execution plan revision could not be loaded",
    planBoundRevisionInvalid:
      "The bound execution plan revision does not match the run reference.",
    planLoading: "Loading the run Plan…",
    planEmpty:
      "No execution plan content is available. This run may have no execution plan binding and no manual plan edit yet.",
    planInvalidResponse:
      "The service returned an execution plan for a different Run.",
    planLoadFailed: "The Run execution plan could not be loaded",
    planEditBadge: "edit revision {{revision}}",
    planBoundBadge: "bound execution plan · read-only",
    planOpenEditor: "Edit execution plan JSON",
    planCloseEditor: "Close editor",
    planTaskCount: "Tasks",
    planGateCount: "Checkpoints",
    planRoleCount: "Role assignments",
    planFixLimit: "Max fix cycles",
    planSource: "Source {{source}} · content hash {{hash}}",
    planTasksTitle: "Task graph",
    planTasksEmpty: "The execution plan has no tasks.",
    planReviewTask: "review_gate",
    planTaskAssignment: "{{role}} · {{assignee}}",
    planTaskDependencies: "Depends on: {{dependencies}}",
    planTasksTruncated: "Showing the first {{shown}} of {{total}} task(s).",
    planGatesTitle: "Execution plan checkpoints",
    planGatesEmpty: "The execution plan declares no checkpoints.",
    planEditorBoundary:
      "Editing submits the complete canonical execution plan JSON. The server revalidates schema, member/role coherence, dependencies, reviewer independence, and limits; client checks never replace the server verdict.",
    planEditorLabel: "Run execution plan JSON",
    planSave: "Save execution plan revision",
    planSaving: "Saving Plan…",
    planSaveFailed: "The execution plan could not be saved: {{error}}",
    planVersionConflict:
      "The run version changed and the execution plan was not saved. The latest Run state was requested; reopen the editor to retry.",
    planInvalidJson: "Enter a valid JSON object.",
    budgetEyebrow: "Run budget",
    budgetTitle: "Budget Hard-Stop",
    budgetBoundary:
      "Limits are read from the frozen effective settings. Remaining budget is checked before dispatch; exhaustion stops claims and fails unstarted tasks. Running tasks are bounded by the token/tool/wall window captured at their start.",
    budgetRefresh: "Refresh budget",
    budgetUnsupported:
      "This service did not advertise budget_hard_stop; no client-derived budget state is shown.",
    budgetExhausted: "budget exhausted",
    budgetHealthy: "budget active",
    budgetInactive: "budget inactive",
    budgetError: "Budget state could not be read: {{error}}",
    budgetLoading: "Loading budget state…",
    budgetInvalidResponse:
      "The service returned budget state for a different Run.",
    budgetLoadFailed: "The Run budget could not be loaded",
    budgetUnlimited:
      "This run has no token, tool-call, or wall-time limit configured.",
    budgetNotActive:
      "The budget is frozen and activated with the execution snapshot at Start.",
    budgetExhaustedWithReason: "Budget exhausted: {{reason}}",
    budgetTokens: "Tokens",
    budgetToolCalls: "Tool calls",
    budgetWallTime: "Wall time",
    budgetUsage: "used {{used}} / limit {{limit}}",
    budgetRemaining: "remaining {{remaining}}",
    budgetUnlimitedValue: "unlimited",
    budgetSeconds: "{{seconds}}s",
    budgetReasons: {
      token_budget: "token budget",
      tool_call_budget: "tool-call budget",
      wall_time: "wall-time budget",
      unknown: "unknown budget reason",
    },
    artifactsEyebrow: "Run artifacts",
    artifactsTitle: "deliverables",
    artifactsBoundary:
      "Read-only artifact metadata for this Run with owner/workspace-checked downloads. Upload, delete, and prune controls appear only when artifact_retention is advertised; storage paths are never returned.",
    artifactsUnsupported:
      "This service did not advertise artifact_download, so no client-derived artifacts or download controls are shown.",
    artifactsRetentionUnsupported:
      "This service did not advertise artifact_retention. Existing metadata can be inspected, but upload, delete, and prune controls are hidden.",
    artifactsRefresh: "Refresh artifacts",
    artifactsPrune: "Prune expired",
    artifactsPruning: "Pruning…",
    artifactsPruneFailed: "Expired artifacts could not be pruned",
    artifactsPruneResult: "Pruned {{count}} artifact(s), reclaiming {{bytes}}.",
    artifactsFile: "File",
    artifactsRetentionClass: "Retention",
    artifactsRetentionStandard: "Standard",
    artifactsRetentionEphemeral: "Ephemeral",
    artifactsRetentionPermanent: "Permanent",
    artifactsTaskId: "Task ID (optional)",
    artifactsTaskIdPlaceholder: "Task in this Run",
    artifactsUpload: "Upload artifact",
    artifactsUploading: "Uploading…",
    artifactsUploaded: "deliverable uploaded and registered.",
    artifactsUploadReplayed:
      "The idempotent upload replayed the existing artifact.",
    artifactsUploadFailed: "The artifact could not be uploaded",
    artifactsPolicy:
      "Per-file {{maxFile}}; Run total {{maxRun}}; Standard retention {{standard}}; Ephemeral retention {{ephemeral}}.",
    artifactsError: "deliverable operation failed: {{error}}",
    artifactsInvalidResponse:
      "The service returned artifacts for a different Run.",
    artifactsLoadFailed: "deliverables could not be loaded",
    artifactsLoading: "Loading artifacts…",
    artifactsEmpty: "This run has no available App deliverables.",
    artifactsExpired: "retention expired",
    artifactsMediaType: "Media type",
    artifactsTask: "Task",
    artifactsCreatedAt: "Registered",
    artifactsCreatedBy: "Registered by",
    artifactsExpires: "Retained until",
    artifactsNever: "Permanent",
    artifactsHash: "SHA-256",
    artifactsLineage: "Lineage: Run {{run}} · Task {{task}}",
    artifactsDownload: "Download",
    artifactsDownloading: "Downloading…",
    artifactsDownloaded: "Downloading {{name}}.",
    artifactsDownloadFailed: "The artifact could not be downloaded",
    artifactsDelete: "Delete",
    artifactsDeleting: "Deleting…",
    artifactsDeleted:
      "deliverable {{name}} was tombstoned and future downloads are denied.",
    artifactsDeleteFailed: "The artifact could not be deleted",
    summaryPending:
      "The final summary is not ready. run status remains authoritative; an observation timeout does not change it.",
    summaryReady:
      "service reports that the final summary is ready. The content is shown only by a linked Team summary endpoint when available.",
    summaryFailed:
      "service reports that final summary generation failed. This does not change the Run's terminal status.",
    summaryNotApplicable: "No summary is applicable to this Run.",
    summaryStates: {
      pending: "pending",
      ready: "ready",
      failed: "failed",
      not_applicable: "not applicable",
      unknown: "unknown",
    },
  },
  details: {
    statusUnknown: "unknown",
    groups: {
      overview: "Overview",
      execution: "Execution",
      executionHint: "Who is working, on what",
      diagnostics: "Diagnostics",
    },
    verdict: {
      failed: "{{count}} task(s) failed",
      blocked: "{{count}} blocker(s) need attention",
      running: "Running ({{count}} task(s) in progress)",
      done: "All tasks finished ({{count}})",
      unknown: "No run status yet",
      taskBreakdown:
        "Tasks {{total}} total · {{ready}} ready · {{running}} running · {{done}} done · {{failed}} failed",
      preflightBreakdown:
        "Preflight {{blockers}} blocker(s) · {{warnings}} warning(s)",
      nextStepNewTeam:
        "This Team is in a terminal state. Create a new Team to continue working.",
      nextStepFixBlocker:
        "Resolve the blocker above before the Team can schedule more work.",
      nextStepWait: "No action needed. Wait for the run to progress.",
    },
    showMore: "Showing first {{shown}} of {{total}}",
    collapsibleHint: "Expand",
    snapshot: {
      title: "Team snapshot",
      staleDetails:
        "Some Team details are stale. The last-known-good data is still shown.",
      segmentErrors: {
        title: "Some details could not be refreshed:",
        labels: {
          team: "Team status",
          summary: "Task summary",
          finalSummary: "Final summary",
          teammates: "Teammates",
          tasks: "Tasks",
          graph: "Task graph",
          events: "Events",
          mailbox: "Mailbox",
          pathClaims: "Path claims",
          preflight: "Preflight",
        },
      },
      preflightBlocked: "Preflight reports {{count}} blocker(s).",
      tasksTitle: "Tasks",
      ready: "Ready",
      running: "Running",
      done: "Done",
      failed: "Failed",
      teammatesTitle: "Teammates",
      total: "Total",
      cap: "cap {{count}}",
      graphTitle: "Task Graph",
      nodes: "Nodes",
      edges: "Edges",
      missing: "Missing",
      workspace: "workspace:",
      leadSession: "lead session:",
      strategy: "strategy:",
      workspacePill: "workspace {{id}}",
      leadPill: "lead {{id}}",
    },
    roster: {
      title: "Teammate roster",
      empty: "No teammates registered.",
    },
    taskQueue: {
      title: "Task queue",
      priority: "priority {{count}}",
      assignee: "assignee {{name}}",
      parent: "parent {{id}}",
      root: "root",
      empty: "No tasks available.",
    },
    preflight: {
      title: "Preflight",
      subtitle: "Read-only readiness checks for this Team",
      ready: "Ready",
      blocked: "Blocked",
      counts:
        "{{blockers}} blocker(s), {{warnings}} warning(s), {{infos}} info item(s)",
      blockers: "Blockers",
      warnings: "Warnings",
      infos: "Info",
      otherFindings: "Other findings",
      workerSessionLivenessBoundary:
        "Worker-session liveness capability: {{capability}}. This preflight checks roster/session fields and stored state only; it does not probe whether a worker session is currently alive.",
      routePreviews: "Route previews",
      team: "team: {{id}}",
      task: "task: {{id}}",
      teammate: "teammate: {{id}}",
      path: "path: {{id}}",
      relatedTask: "related task: {{id}}",
      relatedTeammate: "related teammate: {{id}}",
      dependsOn: "depends on: {{id}}",
      relatedPath: "related path: {{id}}",
      existingOwner: "existing owner: {{id}}",
      existingMode: "existing claim mode: {{id}}",
      provider: "provider",
      model: "model",
      reasoningEffort: "reasoning effort",
      routeSource: "route source",
      routeReasoningEffort: "route reasoning effort",
      permissionMode: "permission mode",
      toolProfile: "tool profile",
      disabled: "disabled",
      strict: "strict",
      fallbackUsed: "fallback used",
      routeCapability: {
        notRequested: "not requested",
        resolved: "resolved",
        disabled: "disabled",
        unavailable: "unavailable",
        failed: "failed",
        partial: "partially resolved",
      },
      codes: {
        team_not_found: {
          message: "The team referenced by this run snapshot no longer exists.",
          remediation: "Select a valid team and generate the run draft again.",
        },
        team_empty: {
          message: "The team has no runnable teammate or task.",
          remediation: "Add at least one teammate and one task.",
        },
        team_not_runnable: {
          message: "The team status does not allow starting.",
          remediation: "Move the team to a runnable status and retry.",
        },
        team_active_teammates_at_limit: {
          message: "Active teammates reached the concurrency limit.",
          remediation:
            "Wait for an idle teammate to free a slot, or raise the teammate limit.",
        },
        team_active_teammates_limit_exceeded: {
          message: "Active teammates exceed the concurrency limit.",
          remediation: "Take teammates offline or raise the limit, then retry.",
        },
        team_active_writers_limit_exceeded: {
          message: "Concurrent writers exceed the writer limit.",
          remediation: "Reduce concurrent writers or raise the writer limit.",
        },
        team_writer_limit_will_serialize: {
          message: "More writers than the limit, so write tasks run serially.",
          remediation:
            "Split the tasks or raise the writer limit to write in parallel.",
        },
        team_teammates_empty: {
          message: "The team has no teammates.",
          remediation: "Add at least one teammate.",
        },
        team_tasks_empty: {
          message: "The team has no tasks.",
          remediation: "Add at least one task.",
        },
        teammate_id_missing: {
          message: "A teammate is missing its ID.",
          remediation: "Give every teammate a unique ID.",
        },
        teammate_duplicate_id: {
          message: "Two teammates share the same ID.",
          remediation: "Use distinct teammate IDs.",
        },
        teammate_team_mismatch: {
          message: "This teammate belongs to another team.",
          remediation: "Remove the foreign teammate or use one from this team.",
        },
        teammate_session_missing: {
          message: "This teammate has no bound runtime session.",
          remediation: "Bind the teammate to a valid runtime session.",
        },
        teammate_duplicate_session: {
          message: "Several teammates share one runtime session.",
          remediation: "Give each teammate its own session.",
        },
        teammate_offline: {
          message: "This teammate is offline.",
          remediation:
            "Bring the teammate session online, or set the teammate to idle.",
        },
        teammate_blocked: {
          message: "This teammate is blocked.",
          remediation: "Clear the blocker on this teammate first.",
        },
        teammate_busy: {
          message: "This teammate is busy with no free concurrency.",
          remediation: "Wait for its current task, or add an idle teammate.",
        },
        teammate_state_unknown: {
          message: "This teammate state is not recognised.",
          remediation: "Reset the teammate state to idle.",
        },
        task_id_missing: {
          message: "A task is missing its ID.",
          remediation: "Give every task a unique ID.",
        },
        task_duplicate_id: {
          message: "Two tasks share the same ID.",
          remediation: "Use distinct task IDs.",
        },
        task_team_mismatch: {
          message: "This task belongs to another team.",
          remediation: "Remove the foreign task or use one from this team.",
        },
        task_unassigned: {
          message: "This task has no assignee.",
          remediation: "Pick a teammate as the assignee.",
        },
        task_assignee_unknown: {
          message: "The assignee is not in the team roster.",
          remediation: "Change the assignee to a team member.",
        },
        task_assignee_session_missing: {
          message: "The assigned teammate has no runtime session.",
          remediation:
            "Bind a valid runtime session to that teammate; the wizard assigns sessions to new teammates automatically.",
        },
        task_assignee_offline: {
          message: "The assigned teammate is offline.",
          remediation: "Bring the teammate online, or reassign the task.",
        },
        task_assignee_blocked: {
          message: "The assigned teammate is blocked.",
          remediation:
            "Clear the teammate blocker first, or reassign the task.",
        },
        task_assignee_busy: {
          message: "The assigned teammate is busy with no free concurrency.",
          remediation: "Wait for free concurrency, or reassign the task.",
        },
        dependency_self: {
          message: "A task depends on itself.",
          remediation: "Remove the self dependency.",
        },
        dependency_task_missing: {
          message: "A dependency points to a missing task.",
          remediation:
            "Point the dependency at an existing task, or delete it.",
        },
        dependency_cross_team: {
          message: "A dependency crosses the team boundary.",
          remediation: "Dependencies may only target tasks in this team.",
        },
        dependency_cycle: {
          message: "Task dependencies form a cycle.",
          remediation: "Break the cycle so dependencies can run in order.",
        },
        path_write_conflict: {
          message: "Several tasks declare writes to the same path.",
          remediation:
            "Split the write paths or reorder tasks to avoid concurrent writes.",
        },
        path_claim_conflict: {
          message: "The path is already claimed by another worker.",
          remediation:
            "Wait for the lease to be released, or use another path.",
        },
        route_preview_unavailable: {
          message: "Route preview is unavailable.",
          remediation:
            "You can still start; enable route preview on the server if you need to inspect routing.",
        },
        route_preview_disabled: {
          message: "Route preview is turned off.",
          remediation:
            "You can still start; turn route preview on if you need to inspect routing.",
        },
        route_preview_error: {
          message: "Route preview failed.",
          remediation:
            "Check the model and provider settings and retry, or start and let the server decide routing.",
        },
        team_run_invalid_limit: {
          message: "The run concurrency limit is invalid.",
          remediation:
            "Set the concurrency limit to an integer greater than zero.",
        },
        team_run_no_ready_teammate: {
          message: "No idle teammate can take this work.",
          remediation:
            "Bind runtime sessions to teammates and free a concurrency slot, then retry.",
        },
        task_goal_missing: {
          message: "This task has no goal description.",
          remediation: "Describe what the task must achieve.",
        },
        task_difficulty_invalid: {
          message: "This task difficulty value is invalid.",
          remediation: "Use a supported difficulty such as normal or hard.",
        },
        task_status_invalid_for_start: {
          message: "This task status cannot start with the run.",
          remediation: "Reset the task status to pending before starting.",
        },
        team_run_not_draft: {
          message: "This run is no longer a draft and cannot be started.",
          remediation: "Start a new attempt from a draft copy.",
        },
        team_run_snapshot_invalid: {
          message: "The run snapshot failed validation.",
          remediation:
            "Regenerate the run draft; inspect the snapshot shape if it keeps failing.",
        },
      },
      severity: {
        blocker: "Blocker",
        warning: "Warning",
        info: "Info",
      },
      notLoaded: "Preflight data is not available for this Team.",
      noFindings: "No preflight findings.",
    },
    mailbox: {
      title: "Mailbox",
      subtitle: "Recent team messages with broadcast included",
      compose: "Compose mailbox message",
      fromAgent: "From agent",
      fromPlaceholder: "lead",
      toAgent: "To agent",
      kind: "Kind",
      kindPlaceholder: "info",
      taskId: "Task id",
      taskIdPlaceholder: "optional task id",
      body: "Body",
      bodyPlaceholder:
        "Ask a teammate to confirm scope, deliver an artifact, or acknowledge a task boundary...",
      broadcastHint: "Use `*` in `to agent` for broadcast delivery.",
      send: "Send mailbox message",
      createdAt: "created {{time}}",
      ackedAt: "acked {{time}}",
      ack: "Ack message",
      empty: "No mailbox activity available.",
      pending: "pending",
      acked: "acked",
      fallbackKind: "message",
    },
    pathClaims: {
      title: "Path claims",
      subtitle: "Active filesystem leases for runtime writers and readers",
      conflictCheck: "Conflict check",
      readPaths: "Read paths",
      readPlaceholder: "src/components/workspace/runtime-teams.tsx",
      writePaths: "Write paths",
      writePlaceholder: "frontend/src/lib/runtime-api.ts",
      pathsHint: "Separate multiple paths with new lines or commas.",
      check: "Check conflicts",
      conflictsCount: "{{count}} conflicts",
      noConflicts: "No conflicts detected",
      conflictsDetected: "Conflicts detected",
      canAcquire:
        "Requested reads and writes can be acquired at the current runtime snapshot.",
      owner: "owner {{id}}",
      task: "task {{id}}",
      lease: "lease {{time}}",
      leaseOpenEnded: "lease open-ended",
      empty: "No active path claims available.",
      active: "active",
      expired: "expired",
      fallbackMode: "claim",
    },
    timeline: {
      title: "Team timeline",
      seq: "seq {{seq}}",
      empty: "No team events available.",
    },
    results: {
      title: "Task results",
      subtitle:
        "Current task state only. Historical attempts and artifact downloads are not available.",
      attempt: "current attempt {{count}}",
      retries: "retry count {{count}}",
      referenceLabel: "Opaque result reference",
      opaqueReference:
        "Reference only; it is not a verified artifact or a download link.",
      noReference: "No result reference is recorded for this task.",
      empty: "No task results available.",
    },
    finalSummary: {
      title: "Final summary",
      empty: "No final summary available yet.",
      state: "Summary state: {{state}}",
      states: {
        pending: "pending",
        ready: "ready",
        failed: "failed",
        notApplicable: "not applicable",
        unknown: "unknown",
      },
    },
  },
};
