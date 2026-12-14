package toolbroker

const cacheSafeSummaryMetadataKey = "cache_safe_summary"

// Child lifecycle is now delivered as mailbox messages. The old cache-safe
// summaries duplicated those facts into tool metadata, so they are disabled.
func attachCacheSafeSummary(metadata map[string]interface{}, _ string) map[string]interface{} {
	return metadata
}

func agentRouteReceiptLine(interface{}) string             { return "" }
func agentStatusCacheSafeSummary(interface{}) string       { return "" }
func agentListCacheSafeSummary(interface{}) string         { return "" }
func agentMessageCacheSafeSummary(interface{}) string      { return "" }
func agentApprovalCacheSafeSummary(interface{}) string     { return "" }
func agentWaitCacheSafeSummary(interface{}) string         { return "" }
func agentEventsCacheSafeSummary(interface{}) string       { return "" }
func agentWorktreeCacheSafeSummary(interface{}) string     { return "" }
func waitTeamCacheSafeSummary(interface{}) string          { return "" }
func sendTeamMessageCacheSafeSummary(interface{}) string   { return "" }
func readMailboxDigestCacheSafeSummary(interface{}) string { return "" }
func readTaskSpecCacheSafeSummary(interface{}) string      { return "" }
func readTaskContextCacheSafeSummary(interface{}) string   { return "" }
func reportTaskOutcomeCacheSafeSummary(interface{}) string {
	return ""
}
