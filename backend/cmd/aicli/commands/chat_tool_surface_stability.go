package commands

import runtimetypes "github.com/wwsheng009/ai-agent-runtime/internal/types"

func stableSharedFunctionSelection(session, route *ChatSession) *aicliFunctionSelection {
	catalog := ensureFunctionCatalog(session)
	visible, version := catalog.stableSessionSurface(session)
	if visible == nil {
		resetStableSharedToolSurface(session)
		return nil
	}
	return session.sharedPrefixes.selectTools(currentPrefixWindow(session), chatPrefixRoute(route), version, visible)
}

func stableSharedToolDefinitions(session *ChatSession) []runtimetypes.ToolDefinition {
	if session == nil || (session.FunctionCatalog == nil && session.FunctionRegistry == nil) {
		return nil
	}
	// A checkpoint may run without a preceding business request, or after
	// a policy change. It must pass the same visibility check as chat.
	return toolDefinitionsFromSelection(stableSharedFunctionSelection(session, session))
}

func resetStableSharedToolSurface(session *ChatSession) {
	if session == nil {
		return
	}
	c := &session.sharedPrefixes
	c.mu.Lock()
	defer c.mu.Unlock()
	c.entries, c.version, c.window = nil, nil, chatPrefixWindow{}
}

func cloneFunctionSelection(input *aicliFunctionSelection) *aicliFunctionSelection {
	if input == nil {
		return nil
	}
	out := &aicliFunctionSelection{
		Mode:               input.Mode,
		IncludeBuiltin:     input.IncludeBuiltin,
		BuiltinFunctions:   append([]string(nil), input.BuiltinFunctions...),
		SkillFunctions:     append([]string(nil), input.SkillFunctions...),
		FinalFunctionNames: append([]string(nil), input.FinalFunctionNames...),
	}
	for _, schema := range input.Schemas {
		out.Schemas = append(out.Schemas, runtimetypes.CloneJSONMap(schema))
	}
	return out
}
