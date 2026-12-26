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
      defineHint: "Roles first, then a team template with optional embedded workflow",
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
    templatesTab: "Team templates",
    runsBadge: "{{count}} runs",
    activeRunsBadge: "{{count}} active runs",
    loading: "Loading runtime teams...",
    empty: "No runtime teams available.",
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
    compileTemplateLabel: "Team template",
    compileGoalLabel: "What should this run accomplish",
    compileGoalPlaceholder:
      "For example: export user master data into an offline table and generate a field reference document",
    compileLoadingCatalog: "Loading published team templates…",
    compileCatalogFailed: "The team template catalog could not be loaded.",
    compileNoTemplate:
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
    sourceTemplate: "Source team template",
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
    sourceTemplateRevision: "Source team template revision",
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
  templates: {
    eyebrow: "Team templates",
    title: "Team templates",
    description:
      "Create and validate team template drafts. Team roles are embedded RoleSpecs; publishing freezes the config, roles, and embedded workflow.",
    refresh: "Refresh team templates",
    loadFailed: "The team template catalog could not be loaded.",
    loadDetailsFailed: "The selected team template could not be loaded.",
    invalidDetailsResponse:
      "The service returned a team template that does not match the selection.",
    loading: "Loading team templates…",
    catalogTitle: "Team template catalog",
    empty: "No team templates are available.",
    latestVersion: "version {{version}}",
    loadingDetails: "Loading team template details…",
    noSelection: "Select a team template to inspect",
    noSelectionHint:
      "Choose a team template to edit its config, validate it, or publish a frozen revision.",
    detailEyebrow: "Team template",
    definitionId: "Team template ID: {{id}}",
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
    validationSucceeded: "The team template passed server validation.",
    validationFailed: "The team template has validation findings.",
    saveSucceeded: "Team template draft saved.",
    saveFailed: "The team template draft could not be saved.",
    publishSucceeded: "Team template published as version {{version}}.",
    publishFailed: "The team template could not be published.",
    archiveSucceeded: "Team template archived.",
    archiveFailed: "The team template could not be archived.",
    publishNextEyebrow: "Next step after publishing",
    publishNextTitle: "{{name}} · Published version {{version}}",
    createRunFromPublished: "Create a draft from this template",
    runHint: "Save a draft in the workspace using this published version. You can review the plan before starting the run.",
    runGoalLabel: "Run goal",
    runGoalRequired: "Enter a goal for this run.",
    runGoalPlaceholder: "Describe the task and expected result",
    runCreateFailed: "Failed to create the run draft.",
    publishNextHint:
      "Next, use it when creating a Run. Embedded workflow configurations compile directly into the Run snapshot — publishing never starts a run.",
    createUnsupported:
      "Creating team templates is unavailable because this service did not advertise template_create.",
    updateUnsupported:
      "Team template updates are unavailable because this service did not advertise template_update.",
    validateUnsupported:
      "Server validation is unavailable because this service did not advertise template_validate. Publishing remains disabled.",
    publishUnsupported:
      "Publishing is unavailable because this service did not advertise template_publish.",
    archiveUnsupported:
      "Archiving is unavailable because this service did not advertise template_archive.",
    versionConflict:
      "The team template changed on the server. Your action was not applied; reload the latest team template before continuing.",
    reloadLatest: "Reload latest team template",
    archiveConfirm:
      "Archive this team template? It will remain readable but cannot be edited or published.",
    loadVersionFailed:
      "The team template version could not be loaded. Select another revision.",
    referenceCatalogFailed:
      "The role catalog could not be loaded; reference choices may be incomplete.",
    reloaded: "Reloaded the latest team template.",
    validateFailed:
      "Team template validation failed. Fix the findings and try again.",
    publishedRevision: "Published version {{version}} · content hash {{hash}}",
    actions: {
      create: "New team template",
      composeNew: "AI compose template",
      compose: "AI refine template",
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
      workflow: "Embedded workflow",
      workflowNone: "No embedded workflow",
      hint: "This is a summary only. Choose Edit team template to change the full config, validate and publish in a dialog.",
      legacyNotice:
        "This team template still uses the legacy config (members and tasks only). It has been mapped to a team template v1 draft; complete the template key and goal template before saving.",
    },
    editor: {
      eyebrow: "Team template v1",
      title: "Team template",
      newTitle: "New team template",
      version: "version {{version}}",
      unsaved: "unsaved changes",
      description:
        "Edit a reusable team template. Team roles are embedded RoleSpecs; embedded workflow config is validated and frozen with the template.",
      immutability:
        "Publishing creates an immutable team template version; it never starts a run. Version compare-and-swap remains with the parent.",
      jsonHint:
        "Enter a JSON object or value; the original field is preserved until changed.",
      saveUnsupported:
        "Saving is unavailable because the service has not advertised the required template capability.",
      publishDraftOnly: "Only draft team templates can be published.",
    },
    composer: {
      eyebrow: "AI Team Composer",
      newTitle: "Compose a team template with AI",
      editTitle: "Refine a team template with AI",
      newHint:
        "Describe the goal, roles and collaboration style in natural language. AI drafts a reviewable team template using the published roles.",
      editHint:
        "Describe what to change in “{{name}}”. AI drafts a new revision from the current template and published role catalog; you still save it manually after applying.",
      requestLabel: "Request",
      requestPlaceholder:
        "e.g. Create a backend review team with one lead and two reviewers focused on security and tests, delivering an actionable review checklist.",
      requestDescription:
        "Up to {{limit}} characters. The more specific the goal, role split, deliverables and constraints, the closer the proposal.",
      requestCount: "{{count}} / {{limit}}",
      generating: "Generating a proposal…",
      resultAnnouncement: "The AI team template proposal is ready.",
      appliedNotice:
        "AI proposal applied but not saved yet. Review it and save the draft manually.",
      validation: {
        promptRequired: "Describe what the team template should do first.",
        promptTooLong: "The request must be at most {{limit}} characters.",
      },
      errors: {
        generationFailed:
          "AI team template generation failed. Try again or adjust the model settings.",
      },
      actions: {
        cancel: "Cancel",
        generate: "Generate proposal",
        regenerate: "Regenerate",
        regenerating: "Regenerating…",
        apply: "Apply to draft",
      },
      modelSettings: {
        summary: "Model settings",
        hint: "Optional; uses the current runtime config by default",
        provider: "Provider",
        providerDescription:
          "Leave empty to use the runtime's default provider.",
        providerPlaceholder: "e.g. mdkj",
        model: "Model",
        modelDescription:
          "Leave empty to use the selected provider's default model.",
        modelPlaceholder: "e.g. gpt-6.3-astra",
        reasoning: "Reasoning effort",
        reasoningDescription:
          "Controls how deeply the model thinks before answering; leave empty to use the current chat setting.",
        reasoningDefault: "Use default",
        reasoningLow: "Low",
        reasoningMedium: "Medium",
        reasoningHigh: "High",
        reasoningMax: "Max",
      },
      result: {
        title: "AI proposal result",
        aiBadge: "AI generated",
        ready: "Ready to apply",
        needsFix: "Needs fixes",
        fallbackName: "Team template proposal",
        model: "Generated by",
        invalidApplyHint:
          "This proposal did not pass validation and cannot be applied. Review the findings below and regenerate.",
        templateKey: "Template key",
        templateKeyEmpty: "No template key provided",
        lead: "Lead role",
        leadEmpty: "No lead role set",
        workflow: "Embedded workflow",
        workflowValue: "{{key}}",
        workflowNone: "No embedded workflow",
        limits: "Execution limits",
        limitsValue:
          "Max teammates {{teammates}} · Max tasks {{tasks}} · Max replan cycles {{replan}}",
        members: "Role slots",
        membersEmpty: "The proposal has no role slots yet",
        memberMeta:
          "{{memberKey}} · {{roleName}} · capacity {{capacity}}",
        contentHash: "Proposal content hash",
        suggestions: "Role suggestions",
        suggestionRationale: "Rationale: {{rationale}}",
        findings: "Validation findings",
        risks: "Risks",
        gaps: "Gaps",
        advisoryNote:
          "Role suggestions, risks and gaps are advisory and are not written into the template automatically. Review them in the editor after applying.",
      },
    },
    validation: {
      title: "Validation findings",
      invalidJson: "Enter valid JSON before saving.",
      severityError: "Error",
      severityBlocker: "Blocker",
      severityWarning: "Warning",
      severityInfo: "Info",
      finding: {
        invalid_role:
          "The embedded RoleSpec is invalid. Fix the role fields and try again.",
        invalid_role_name: "Each embedded role requires a name.",
      },
    },
    roles: {
      embeddedTitle: "Embedded RoleSpec",
      preset: "Role preset",
      presetHint:
        "Copies the preset RoleSpec into this template member; the preset is not referenced at runtime.",
      applyPreset: "Apply role preset…",
      agentDefinition: "Agent Definition",
      agentDefinitionHint:
        "Imports a file Agent Definition as a copy; subagent_spawn.agent_ref remains the only live file reference.",
      applyAgentDefinition: "Import Agent Definition…",
      agentDefinitionLoadFailed: "Could not load the Agent Definition.",
      name: "Role name",
      description: "Role summary",
      rolePrompt: "Role prompt",
      rolePromptHint:
        "Instructions embedded into this member's projected role snapshot.",
      provider: "Provider preference",
      model: "Model preference",
      reasoningEffort: "Reasoning effort",
      permissionMode: "Permission mode",
      sandbox: "Sandbox",
      completionRequirement: "Completion requirement",
      maxTurns: "Max turns",
      readOnly: "Read-only role",
    },
    sections: {
      basics: "Team template identity",
      basicsDescription:
        "Stable key and human-readable details for this reusable team template.",
      lead: "Lead role",
      leadDescription:
        "Embed the RoleSpec used by the Team lead. Presets and Agent Definitions are copied, never referenced.",
      members: "Member role slots",
      membersDescription:
        "Each slot embeds its RoleSpec and declares capacity and task assignment behavior.",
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
      templateKey: "Team template key",
      name: "Name",
      description: "Description",
      goalTemplate: "Goal template",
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
      memberBinding: "Assigned workspace member",
      memberBindingHint:
        "Optional: attribute this role to a workspace user. Each Team Run still receives a fresh isolated Session.",
      unassignedMember: "Unassigned (system-created Session)",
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
    memberKey: "Member key",
    userId: "User ID",
    displayName: "Display name",
    capacity: "Capacity",
    creating: "Creating…",
    create: "Create binding",
    createFailed: "The member binding could not be created.",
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
    scope: "Run scope",
    currentSession: "Runs from the selected chat session",
    workspace: "All workspace runs",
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
    executionTitle: "Workers and tasks",
    executionBoundary:
      "Workers and tasks are read directly from this Run's scoped endpoints.",
    executionCounts: "{{workers}} workers · {{tasks}} tasks",
    executionRefresh: "Refresh execution",
    executionUnsupported:
      "This service does not expose Run-scoped workers and tasks yet.",
    executionError: "Execution projection could not be loaded: {{error}}",
    executionLoading: "Loading workers and tasks…",
    executionEmpty: "No workers or tasks recorded for this Run yet.",
    executionEmptyDraft:
      "This Run is still a draft. Start it to project workers and tasks.",
    executionWorkers: "Workers",
    executionTasks: "Tasks",
    executionLoadFailed: "the execution projection request failed",
    attentionTitle: "This run did not finish normally: {{status}} · {{phase}}",
    attentionHint:
      "review checkpoints and deliverables are expanded below so you can see the failing step and outputs directly; expand the event timeline if you need the full sequence.",
    lineageLabel: "Run lineage",
    lineageTemplate: "Template {{id}} v{{version}}",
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
    routePreviewWorker: "worker: {{id}}",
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
    promptPreviewYes: "yes",
    promptPreviewNo: "no",
    findingTask: "task: {{id}}",
    findingWorker: "worker: {{id}}",
    refresh: "Refresh Run",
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
      "This timeline shows history. See Run details for the current summary. Live updates use streaming or polling and stop when the Run ends. Refresh events to check for later entries.",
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
      settled: "Caught up. Live updates stopped.",
      more: "More events may be available. Refresh to continue.",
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
    attemptSnapshot: "Run snapshot hash",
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
    planBindingTitle: "Run snapshot provenance",
    planBindingBoundary:
      "This Run snapshot freezes its Plan content hash and, when present, the team template ID, version, and revision used at creation. Later edits cannot change this Run snapshot.",
    planId: "execution plan ID",
    planRevision: "execution plan revision",
    planRevisionId: "execution plan revision ID",
    planContentHash: "execution plan content hash",
    templateId: "team template ID",
    templateVersion: "team template version",
    templateRevisionId: "team template revision ID",
    templateContentHash: "team template content hash",
    planEyebrow: "Run-scoped Plan",
    planTitle: "Execution plan and task graph",
    planBoundary:
      "Read-only display of the Plan embedded in the Run snapshot. A draft may save a new Plan when run_plan_edit is advertised; Start freezes the Run snapshot so no later edit can change execution.",
    planRefresh: "Refresh Plan",
    planUnsupported:
      "The Run-scoped execution plan cannot be read because this service did not advertise run_plan_read.",
    planEditUnsupported:
      "This service did not advertise run_plan_edit, so the execution plan is read-only.",
    planFrozen:
      "This Run snapshot is frozen after Start. Its execution plan is read-only and cannot be edited.",
    planError: "The execution plan could not be read: {{error}}",
    planBoundRevisionError:
      "The bound execution plan revision could not be loaded: {{error}}",
    planBoundRevisionLoadFailed:
      "The bound execution plan revision could not be loaded",
    planBoundRevisionInvalid:
      "The bound execution plan revision does not match the run reference.",
    planLoading: "Loading the run Plan…",
    planEmpty:
      "No execution plan content is available in this Run snapshot.",
    planInvalidResponse:
      "The service returned an execution plan for a different Run.",
    planLoadFailed: "The Run execution plan could not be loaded",
    planBoundBadge: "frozen plan · read-only",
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
    planProposal: {
      title: "AI plan proposal",
      readOnlyBadge: "read-only proposal",
      boundary:
        "The Lead model drafts a reviewable task graph from the current goal and frozen team roles. A proposal is not saved, applied, or started automatically; applying it still requires manual confirmation.",
      open: "Generate AI plan proposal",
      close: "Close AI plan proposal",
      instructionLabel: "Additional instructions (optional)",
      instructionCount: "{{count}} / {{limit}}",
      instructionHelp:
        "Add priorities, task breakdown guidance, review requirements, or constraints. Leave empty to plan from the Run goal only.",
      instructionTooLong:
        "Additional instructions must be at most {{limit}} characters.",
      modelSettings: "Model settings",
      modelSettingsHint: "Optional; defaults to the current runtime configuration",
      provider: "Provider",
      providerDescription:
        "Leave empty to use the runtime default provider.",
      model: "Model",
      modelDescription:
        "Leave empty to use the selected provider's default model.",
      reasoning: "Reasoning effort",
      reasoningDescription:
        "Controls how deeply the Lead thinks before proposing. Leave empty to use the current chat configuration.",
      reasoningOptions: {
        default: "Use default",
        low: "Low",
        medium: "Medium",
        high: "High",
        max: "Max",
      },
      generate: "Generate proposal",
      regenerate: "Regenerate",
      generating: "Generating proposal…",
      generateFailed: "AI plan proposal generation failed: {{error}}",
      missingCanonical:
        "The proposal has no applicable canonical plan. Regenerate it.",
      generatedAnnouncement:
        "AI plan proposal generated. Review it before applying.",
      appliedNotice:
        "The AI proposal was applied to the current Run plan draft. Review the task graph and start the Run manually.",
      resultTitle: "AI plan proposal result",
      aiBadge: "AI generated",
      ready: "ready to apply",
      needsFix: "needs fixes",
      stale: "stale",
      staleHint:
        "The Run version changed. This proposal was generated from an older version and cannot be applied directly; regenerate it.",
      invalidApplyHint:
        "This proposal did not pass server validation and cannot be applied directly. Review the findings and regenerate it.",
      providerModel: "Generation model",
      baseVersion: "Base Run version",
      taskGraph: "Task graph",
      taskCounts: "{{tasks}} task(s) · {{gates}} checkpoint(s) · {{roles}} role(s)",
      contentHash: "Proposal content hash",
      rationale: "Planning rationale",
      questions: "Open questions",
      findings: "Validation findings",
      apply: "Apply to plan draft",
      applying: "Applying…",
      applyFailed: "The AI proposal could not be applied: {{error}}",
    },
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
    summaryReady: "The final summary is ready.",
    summaryFallback: "Fallback summary",
    summaryLoading: "Loading summary text…",
    summaryUnavailable: "The Run details did not include summary text.",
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
        run_not_found: {
          message: "The team referenced by this run snapshot no longer exists.",
          remediation: "Select a valid team and generate the run draft again.",
        },
        run_empty: {
          message: "The team has no runnable teammate or task.",
          remediation: "Add at least one teammate and one task.",
        },
        run_not_runnable: {
          message: "The team status does not allow starting.",
          remediation: "Move the team to a runnable status and retry.",
        },
        run_active_workers_at_limit: {
          message: "Active teammates reached the concurrency limit.",
          remediation:
            "Wait for an idle teammate to free a slot, or raise the teammate limit.",
        },
        run_active_workers_limit_exceeded: {
          message: "Active teammates exceed the concurrency limit.",
          remediation: "Take teammates offline or raise the limit, then retry.",
        },
        run_active_writers_limit_exceeded: {
          message: "Concurrent writers exceed the writer limit.",
          remediation: "Reduce concurrent writers or raise the writer limit.",
        },
        run_writer_limit_will_serialize: {
          message: "More writers than the limit, so write tasks run serially.",
          remediation:
            "Split the tasks or raise the writer limit to write in parallel.",
        },
        run_workers_empty: {
          message: "The team has no teammates.",
          remediation: "Add at least one teammate.",
        },
        run_tasks_empty: {
          message: "The team has no tasks.",
          remediation: "Add at least one task.",
        },
        worker_id_missing: {
          message: "A teammate is missing its ID.",
          remediation: "Give every teammate a unique ID.",
        },
        worker_duplicate_id: {
          message: "Two teammates share the same ID.",
          remediation: "Use distinct teammate IDs.",
        },
        worker_run_mismatch: {
          message: "This teammate belongs to another team.",
          remediation: "Remove the foreign teammate or use one from this team.",
        },
        worker_session_missing: {
          message: "This teammate has no bound runtime session.",
          remediation: "Bind the teammate to a valid runtime session.",
        },
        worker_duplicate_session: {
          message: "Several teammates share one runtime session.",
          remediation: "Give each teammate its own session.",
        },
        worker_offline: {
          message: "This teammate is offline.",
          remediation:
            "Bring the teammate session online, or set the teammate to idle.",
        },
        worker_blocked: {
          message: "This teammate is blocked.",
          remediation: "Clear the blocker on this teammate first.",
        },
        worker_busy: {
          message: "This teammate is busy with no free concurrency.",
          remediation: "Wait for its current task, or add an idle teammate.",
        },
        worker_state_unknown: {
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
        task_run_mismatch: {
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
        dependency_cross_run: {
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
        team_run_no_ready_worker: {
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
