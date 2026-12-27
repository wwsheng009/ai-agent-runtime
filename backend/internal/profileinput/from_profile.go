package profileinput

import profilesys "github.com/wwsheng009/ai-agent-runtime/internal/profile"

// AdaptToolPolicy keeps the API and CLI projections of the resolved gates identical.
func AdaptToolPolicy(p profilesys.ResolvedToolPolicy) ResolvedToolPolicy {
	return ResolvedToolPolicy{
		Allowlist:            append([]string(nil), p.Allowlist...),
		Denylist:             append([]string(nil), p.Denylist...),
		DisabledCapabilities: append([]string(nil), p.DisabledCapabilities...),
		ReadOnly:             p.ReadOnly,
		Sandbox:              p.Sandbox,
		Sources:              append([]string(nil), p.Sources...),
	}
}

// AdaptFromProfile converts a *profile.ResolvedAgent to *profileinput.ResolvedAgent.
func AdaptFromProfile(p *profilesys.ResolvedAgent) *ResolvedAgent {
	if p == nil {
		return nil
	}
	return &ResolvedAgent{
		ProfileName:     p.ProfileName,
		ProfileRoot:     p.ProfileRoot,
		AgentID:         p.AgentID,
		DefaultProvider: p.DefaultProvider,
		Provider:        p.Provider,
		Model:           p.Model,
		RuntimeConfig:   p.RuntimeConfig,
		MCPConfig:       p.MCPConfig,
		MCPSelection: ResolvedMCPSelection{
			UseServers:     append([]string(nil), p.MCPSelection.UseServers...),
			ExcludeServers: append([]string(nil), p.MCPSelection.ExcludeServers...),
		},
		SkillDirs: append([]string(nil), p.SkillDirs...),
		Skills: ResolvedSkillSelection{
			Allowlist: append([]string(nil), p.Skills.Allowlist...),
			Denylist:  append([]string(nil), p.Skills.Denylist...),
		},
		Prompts: ResolvedPromptFiles{
			System: p.Prompts.System,
			Role:   p.Prompts.Role,
			Tools:  p.Prompts.Tools,
		},
		PromptMode: p.PromptMode,
		ToolPolicy: AdaptToolPolicy(p.ToolPolicy),
		Paths: ResolvedPaths{
			ProfileRoot:         p.Paths.ProfileRoot,
			ProfileFile:         p.Paths.ProfileFile,
			RuntimeConfigFile:   p.Paths.RuntimeConfigFile,
			ProfileMCPFile:      p.Paths.ProfileMCPFile,
			ProfileSkillsDir:    p.Paths.ProfileSkillsDir,
			AgentDir:            p.Paths.AgentDir,
			AgentConfigFile:     p.Paths.AgentConfigFile,
			AgentSkillsDir:      p.Paths.AgentSkillsDir,
			WorkspaceDir:        p.Paths.WorkspaceDir,
			WorkspaceConfigFile: p.Paths.WorkspaceConfigFile,
			WorkspaceSkillsDir:  p.Paths.WorkspaceSkillsDir,
			WorkspaceMCPFile:    p.Paths.WorkspaceMCPFile,
			PromptsDir:          p.Paths.PromptsDir,
			PromptSystemFile:    p.Paths.PromptSystemFile,
			PromptRoleFile:      p.Paths.PromptRoleFile,
			PromptToolsFile:     p.Paths.PromptToolsFile,
			ToolsDir:            p.Paths.ToolsDir,
			ToolPolicyFile:      p.Paths.ToolPolicyFile,
			SessionsDir:         p.Paths.SessionsDir,
			MemoryDir:           p.Paths.MemoryDir,
			MemoryFile:          p.Paths.MemoryFile,
			ContextDir:          p.Paths.ContextDir,
			ContextNotesFile:    p.Paths.ContextNotesFile,
		},
	}
}
