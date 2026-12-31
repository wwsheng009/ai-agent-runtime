package commands

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"github.com/wwsheng009/ai-agent-runtime/cmd/aicli/ui"
	config "github.com/wwsheng009/ai-agent-runtime/internal/agentconfig"
)

// NewLoginCommand creates the provider login command.
func NewLoginCommand(configProvider func() *config.Config) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "login",
		Short: "新增或更新 provider 登录凭证",
		Long: `新增或更新 provider。分别报告模型列表、默认模型调用和配置写入结果。
API key 登录先读取模型列表。仅在交互确认或指定 --probe-models 后发送补全请求，即使 --dry-run 也可能产生费用。
回车、--yes 或非交互模式（含 JSON）默认不探测。--probe-models 与 --skip-model-probe 互斥。
默认模型在选定协议上探测失败时不写配置，并返回非零退出码。--skip-model-probe 跳过探测，调用状态为未验证。

首次使用常见流程：
  aicli init --global
  aicli login --provider openai --protocol openai --base-url https://api.openai.com --api-key sk-... --set-default
  aicli doctor provider
  aicli

chat 内也可使用 /login，与本命令共用同一套登录逻辑。
排错见 docs/aicli/faq.md。`,
		Example: `  aicli login --provider openai --protocol openai --base-url https://api.openai.com --api-key sk-... --set-default
  aicli login --provider openai_image --protocol openai_image --base-url https://api.openai.com --api-key sk-...
  aicli login --provider local --protocol openai --base-url http://127.0.0.1:4000 --models-path /v1/models
  aicli login --provider codex --protocol codex-oauth --base-url https://api.openai.com --auth-ref codex --set-default
  aicli login --provider codex --protocol codex-apikey --base-url https://api.openai.com --api-key sk-...
  aicli login --provider openai --base-url https://new.example.com --dry-run --json
  aicli login --provider openai --base-url https://new.example.com --output json`,
		Run: func(cmd *cobra.Command, args []string) {
			HandleLogin(cmd, configProvider)
		},
	}
	cmd.Flags().StringP("provider", "p", "", "provider 名称；不存在时新建，存在时更新")
	cmd.Flags().String("protocol", "", "登录协议（"+strings.Join(loginProtocolOptions(), "|")+"）")
	cmd.Flags().String("mode", "", "认证模式（apikey|oauth，可由 protocol 推断）")
	cmd.Flags().String("base-url", "", "provider base URL")
	cmd.Flags().String("api-key", "", "API key；交互模式下建议留空后隐藏输入")
	cmd.Flags().String("models-path", "", "覆盖模型列表 endpoint")
	cmd.Flags().String("default-model", "", "登录成功后写入的默认模型")
	cmd.Flags().Bool("set-default", false, "登录成功后同步更新 providers.default_provider")
	cmd.Flags().Bool("dry-run", false, "不写配置；同意探测后仍可能产生费用")
	cmd.Flags().BoolP("yes", "y", false, "跳过确认，但不授权补全探测；仍校验模型列表")
	cmd.Flags().String("model-cards", "", "额外模型卡片 catalog 文件路径")
	cmd.Flags().Bool("no-model-cards", false, "禁用模型卡片元数据补齐")
	cmd.Flags().Bool("model-cards-strict", false, "模型卡片加载或校验失败时中止登录")
	cmd.Flags().Bool("probe-models", false, "同意发送可能计费的补全请求以探测模型协议，不再询问")
	cmd.Flags().Bool("skip-model-probe", false, "不询问、不发送补全请求，仅按模型卡片和列表协议分类")
	cmd.Flags().String("auth-ref", "", "OAuth auth store 引用名")
	cmd.Flags().String("oauth-issuer", "", "Codex OAuth issuer（默认 https://auth.openai.com）")
	cmd.Flags().String("oauth-client-id", "", "Codex OAuth client id")
	cmd.Flags().Int("oauth-timeout", 900, "Codex OAuth device-code 等待秒数")
	cmd.Flags().Int("timeout", 60, "模型列表与补全探测的网络超时秒数；探测最多 30 秒")
	cmd.Flags().String("site-type", "auto", "站点类型（auto|new-api|sub2api|unknown）")
	cmd.Flags().Bool("skip-site-detect", false, "跳过站点类型自动探测")
	cmd.Flags().Bool("skip-account", false, "跳过账户余额/订阅同步")
	cmd.Flags().Bool("require-account", false, "账户同步失败时使登录失败（默认 best-effort）")
	cmd.Flags().String("newapi-access-token", "", "New-API system access token（写入 auth store，不写当前配置文件）")
	cmd.Flags().String("newapi-user-id", "", "New-API subject user id（New-Api-User）")
	cmd.Flags().String("output", "", "输出格式（text|json）")
	cmd.Flags().BoolP("json", "j", false, "以 JSON 格式输出")
	return cmd
}

func HandleLogin(cmd *cobra.Command, configProvider func() *config.Config) {
	outputOptions, err := resolveStructuredOutputOptions(cmd, "text", "text", "json")
	if err != nil {
		exitCommandError("login", "json", err, nil)
	}
	cfg := (*config.Config)(nil)
	if configProvider != nil {
		cfg = configProvider()
	}
	timeoutSec, _ := cmd.Flags().GetInt("timeout")
	oauthTimeoutSec, _ := cmd.Flags().GetInt("oauth-timeout")
	req := providerLoginRequest{
		Context:              cmd.Context(),
		Config:               cfg,
		ProviderName:         stringFlag(cmd, "provider"),
		LoginProtocol:        stringFlag(cmd, "protocol"),
		AuthMode:             stringFlag(cmd, "mode"),
		BaseURL:              stringFlag(cmd, "base-url"),
		APIKey:               stringFlag(cmd, "api-key"),
		ModelsPath:           stringFlag(cmd, "models-path"),
		DefaultModel:         stringFlag(cmd, "default-model"),
		SetDefault:           boolFlag(cmd, "set-default"),
		DryRun:               boolFlag(cmd, "dry-run"),
		Yes:                  boolFlag(cmd, "yes"),
		Interactive:          !isJSONOutputFormat(outputOptions.Format),
		Timeout:              time.Duration(timeoutSec) * time.Second,
		AuthRef:              stringFlag(cmd, "auth-ref"),
		OAuthIssuer:          stringFlag(cmd, "oauth-issuer"),
		OAuthClientID:        stringFlag(cmd, "oauth-client-id"),
		OAuthTimeout:         time.Duration(oauthTimeoutSec) * time.Second,
		ModelCardCatalogPath: stringFlag(cmd, "model-cards"),
		DisableModelCards:    boolFlag(cmd, "no-model-cards"),
		ModelCardsStrict:     boolFlag(cmd, "model-cards-strict"),
		ProbeModels:          boolFlag(cmd, "probe-models"),
		SkipModelProbe:       boolFlag(cmd, "skip-model-probe"),
		SiteType:             stringFlag(cmd, "site-type"),
		SkipSiteDetect:       boolFlag(cmd, "skip-site-detect"),
		SkipAccount:          boolFlag(cmd, "skip-account"),
		RequireAccount:       boolFlag(cmd, "require-account"),
		NewAPIAccessToken:    stringFlag(cmd, "newapi-access-token"),
		NewAPIUserID:         stringFlag(cmd, "newapi-user-id"),
	}
	if req.Interactive {
		// Piped input can still supply credentials. Never consume its next
		// line as authorization for a potentially billable request.
		if !req.ProbeModels && !ui.IsInteractiveTerminal() {
			req.SkipModelProbe = true
		}
		authStorePath := strings.TrimSpace(req.AuthStorePath)
		if authStorePath == "" {
			authStorePath = config.DefaultAuthStorePath()
		}
		req.Prompter = newCLILoginPrompter(cfg, authStorePath, req.DryRun)
	}

	executeCommand("login", outputOptions, func() (*providerLoginResult, map[string]interface{}, error) {
		result, err := runProviderLogin(req)
		if err != nil && result != nil {
			return nil, map[string]any{
				"list_verified": result.ListVerified, "call_status": result.CallStatus, "config_written": result.ConfigWritten,
				"failure_category": result.FailureCategory, "model": result.DefaultModel, "protocol": result.Protocol,
			}, err
		}
		return result, nil, err
	}, renderLoginCommandResult)
}

func loginStatusLine(result *providerLoginResult) string {
	status := "模型列表已读取"
	if !result.ListVerified {
		status = "手动指定模型，列表未验证"
	}
	if result.CallStatus == "verified" {
		status += "，默认模型调用已验证"
	} else {
		status += "，调用未验证"
	}
	if result.ConfigWritten {
		return status + "，配置已写入"
	}
	return status + "，未写入配置"
}

func renderLoginCommandResult(result *providerLoginResult, outputOptions structuredOutputOptions) {
	if result == nil {
		return
	}
	if isJSONOutputFormat(outputOptions.Format) {
		printCommandJSONOutput("login", outputOptions.Envelope, result)
		return
	}
	fmt.Println(loginStatusLine(result))
	fmt.Printf("  Provider:        %s\n", result.ProviderName)
	fmt.Printf("  Protocol:        %s (%s)\n", result.Protocol, result.LoginProtocol)
	fmt.Printf("  Auth mode:       %s\n", result.AuthMode)
	if result.AuthRef != "" {
		fmt.Printf("  Auth ref:        %s\n", result.AuthRef)
	}
	if result.APIKeyRef != "" {
		fmt.Printf("  API key ref:     %s\n", result.APIKeyRef)
	}
	if result.APIKeyMasked != "" && result.AuthMode != providerAuthModeOAuth {
		fmt.Printf("  API key:         %s\n", result.APIKeyMasked)
	}
	fmt.Printf("  Base URL:        %s\n", result.BaseURL)
	fmt.Printf("  Models endpoint: %s\n", result.ModelsEndpoint)
	fmt.Printf("  Default model:   %s\n", result.DefaultModel)
	fmt.Printf("  Models:          %d\n", len(result.SupportedModels))
	for _, model := range previewModelList(result.SupportedModels, 20) {
		fmt.Printf("    - %s\n", model)
	}
	if len(result.ProviderConfigs) > 0 {
		fmt.Printf("  Provider configs: %d\n", len(result.ProviderConfigs))
		for _, item := range result.ProviderConfigs {
			template := item.ProviderTemplate
			if template == "" {
				template = item.Protocol
			}
			fmt.Printf("    - %s (%s): %d models, default %s\n", item.ProviderName, template, len(item.SupportedModels), item.DefaultModel)
		}
	}
	if len(result.ModelsSkippedByProtocol) > 0 {
		fmt.Printf("  Models skipped:  %d by provider template\n", len(result.ModelsSkippedByProtocol))
		for _, skipped := range previewModelsSkippedByProtocol(result.ModelsSkippedByProtocol, 10) {
			if skipped.RecommendedProviderTemplate == "" {
				fmt.Printf("    - %s\n", skipped.Model)
				continue
			}
			fmt.Printf("    - %s -> %s\n", skipped.Model, skipped.RecommendedProviderTemplate)
		}
	}
	if len(result.ModelCardsApplied) > 0 {
		fmt.Printf("  Model cards:     %d applied\n", len(result.ModelCardsApplied))
		for _, applied := range previewModelCardsApplied(result.ModelCardsApplied, 10) {
			if applied.CardID == "" {
				fmt.Printf("    - %s\n", applied.Model)
				continue
			}
			fmt.Printf("    - %s <- %s\n", applied.Model, applied.CardID)
		}
	}
	if len(result.ModelCardWarnings) > 0 {
		fmt.Printf("  Model warnings:  %d\n", len(result.ModelCardWarnings))
		for _, warning := range previewModelCardWarnings(result.ModelCardWarnings, 5) {
			if warning.Source != "" {
				fmt.Printf("    - %s: %s\n", warning.Source, warning.Message)
				continue
			}
			fmt.Printf("    - %s\n", warning.Message)
		}
	}
	if len(result.ModelProbes) > 0 {
		fmt.Printf("  Protocol probes: %d models\n", len(result.ModelProbes))
		for _, model := range result.ModelProbes {
			verdicts := make([]string, 0, len(model.Probes))
			for _, probe := range model.Probes {
				verdicts = append(verdicts, probe.Protocol+"="+probe.Verdict)
			}
			fmt.Printf("    - %s: %s\n", model.Model, strings.Join(verdicts, ", "))
		}
	}
	for _, warning := range result.ModelProbeWarnings {
		fmt.Printf("  Probe warning:   %s\n", warning)
	}
	if result.DryRun {
		fmt.Println("  Config:          dry-run，未写入")
	} else if result.ConfigPath != "" {
		fmt.Printf("  Config:          %s\n", result.ConfigPath)
	}
	if result.AuthStorePath != "" {
		fmt.Printf("  Auth store:      %s\n", result.AuthStorePath)
	}
	if result.SiteType != "" {
		if result.SiteTypeConfidence != "" {
			fmt.Printf("  Site type:       %s (%s)\n", result.SiteType, result.SiteTypeConfidence)
		} else {
			fmt.Printf("  Site type:       %s\n", result.SiteType)
		}
	}
	if result.BalanceLine != "" {
		fmt.Printf("  Balance:         %s\n", result.BalanceLine)
	} else if result.Account != nil && result.Account.Source != "" {
		fmt.Printf("  Account source:  %s\n", result.Account.Source)
	}
	if result.AccountAuthRef != "" {
		fmt.Printf("  Account auth:    %s\n", result.AccountAuthRef)
	}
	for _, warning := range result.SiteAccountWarnings {
		fmt.Printf("  Warning:         %s\n", warning)
	}
}

type cliLoginPrompter struct {
	reader *bufio.Reader
	// cfg carries the loaded config so the provider picker can persist
	// deletions (provider removal is written to config.yaml immediately).
	cfg *config.Config
	// authStorePath names the auth store whose orphaned refs are pruned when a
	// provider is deleted through the picker.
	authStorePath string
	// dryRun disables destructive picker actions (delete keys) entirely so
	// `aicli login --dry-run` can never mutate the config or auth store.
	dryRun bool
}

// Compile-time contract: the standalone CLI prompter participates in the
// searchable full-screen picker flow (provider/protocol selection) with the
// numbered text picker as its automatic non-TTY fallback.
var _ providerLoginSelectPrompter = (*cliLoginPrompter)(nil)

// Compile-time contract: the CLI prompter can also host raw item lists (the
// template/custom choice during new-provider login).
var _ providerLoginSelectRawPrompter = (*cliLoginPrompter)(nil)

func newCLILoginPrompter(cfg *config.Config, authStorePath string, dryRun bool) *cliLoginPrompter {
	return &cliLoginPrompter{
		reader:        bufio.NewReader(os.Stdin),
		cfg:           cfg,
		authStorePath: authStorePath,
		dryRun:        dryRun,
	}
}

// newCLILoginPrompterWithReader builds a CLI prompter that reads from a
// caller-provided reader (the startup chat flow shares one tracked reader
// across every interactive prompt; tests inject scripted input).
func newCLILoginPrompterWithReader(cfg *config.Config, authStorePath string, dryRun bool, reader *bufio.Reader) *cliLoginPrompter {
	if reader == nil {
		return newCLILoginPrompter(cfg, authStorePath, dryRun)
	}
	return &cliLoginPrompter{
		reader:        reader,
		cfg:           cfg,
		authStorePath: authStorePath,
		dryRun:        dryRun,
	}
}

func (p *cliLoginPrompter) PrintLine(line string) {
	fmt.Println(line)
}

// PromptSelect implements providerLoginSelectPrompter for the standalone CLI
// login: it opens the same full-screen searchable picker shared with /model
// (instant filtering as you type + up/down navigation + Enter to confirm,
// Esc/q to cancel). For provider lists the delete keys (x/X/Delete) close the
// list with DeleteRequested; the confirm-and-persist flow then reopens the
// list with refreshed options so the user can delete several providers in a
// row. Non-TTY environments (pipes, redirects, short terminals) return
// ui.ErrFullScreenUnavailable so the login flow falls back to the numbered
// text picker automatically.
func (p *cliLoginPrompter) PromptSelect(label, kind string, options []string, current string, allowCreate bool) (string, bool, error) {
	terminal := ui.NewTerminal()
	if !ui.CanUseFullScreenList(terminal) {
		return "", false, ui.ErrFullScreenUnavailable
	}
	deleteEnabled := kind == "provider" && p.cfg != nil && !p.dryRun
	subtitle := "输入即搜索过滤，↑/↓ 选择，Enter 确认，Esc/q 取消"
	if deleteEnabled {
		subtitle = "输入即搜索过滤，↑/↓ 选择，Enter 确认，x/Delete 删除选中，Esc/q 取消"
	}
	for {
		items, createIndex, optionIndexOffset := buildLoginPickerItems(options, current, kind, allowCreate)
		var onDelete func(int) error
		if deleteEnabled {
			// Opt-in flag: the list returns DeleteRequested and closes; the
			// confirm-and-persist flow below owns the actual deletion.
			onDelete = func(int) error { return nil }
		}
		result, err := ui.RunStartupFullScreenList(context.Background(), terminal, ui.FullScreenListOptions{
			Title:        "选择 " + label,
			Subtitle:     subtitle,
			EmptyMessage: fmt.Sprintf("没有匹配的 %s，可清空搜索或直接选择新建", kind),
			ConfirmLabel: fmt.Sprintf("使用选中 %s", kind),
			Items:        items,
			OnDelete:     onDelete,
		})
		if err != nil {
			return "", false, err
		}
		if result.Cancelled {
			return "", true, nil
		}
		if result.DeleteRequested {
			optionIndex := result.Index - optionIndexOffset
			if !deleteEnabled || optionIndex < 0 || optionIndex >= len(options) {
				continue
			}
			name := options[optionIndex]
			deleted, delErr := p.confirmAndDeleteProvider(name)
			if delErr != nil {
				p.PrintLine("删除失败: " + delErr.Error())
			}
			if deleted {
				options = loginProviderSelectionOptions(p.cfg)
				if resolved := resolveLoginProviderDefault(p.cfg, options); resolved != "" {
					current = resolved
				} else {
					current = ""
				}
			}
			continue
		}
		if result.Index == createIndex {
			name, nameErr := p.PromptText("新 "+kind+" 名称", "", true)
			if nameErr != nil {
				return "", false, nameErr
			}
			return strings.TrimSpace(name), false, nil
		}
		optionIndex := result.Index - optionIndexOffset
		if optionIndex < 0 || optionIndex >= len(options) {
			return "", false, fmt.Errorf("invalid picker selection %d", result.Index)
		}
		return options[optionIndex], false, nil
	}
}

// PromptSelectRaw hosts the full-screen picker over a caller-built item list
// (template/custom choice). It implements providerLoginSelectRawPrompter with
// the same non-TTY fallback contract as PromptSelect.
func (p *cliLoginPrompter) PromptSelectRaw(label, kind string, items []ui.FullScreenListItem) (int, bool, error) {
	terminal := ui.NewTerminal()
	if !ui.CanUseFullScreenList(terminal) {
		return 0, false, ui.ErrFullScreenUnavailable
	}
	result, err := ui.RunStartupFullScreenList(context.Background(), terminal, ui.FullScreenListOptions{
		Title:        "选择 " + label,
		Subtitle:     "输入即搜索过滤，↑/↓ 选择，Enter 确认，Esc/q 取消",
		EmptyMessage: fmt.Sprintf("没有匹配的 %s", kind),
		ConfirmLabel: fmt.Sprintf("使用选中 %s", kind),
		Items:        items,
	})
	if err != nil {
		return 0, false, err
	}
	if result.Cancelled {
		return 0, true, nil
	}
	if result.Index < 0 || result.Index >= len(items) {
		return 0, false, fmt.Errorf("invalid picker selection %d", result.Index)
	}
	return result.Index, false, nil
}

// confirmAndDeleteProvider asks for confirmation and persists the provider
// removal to config.yaml (cascading group refs / default / auth-store
// references). It returns whether the provider was actually deleted and the
// in-memory config is kept in sync so the reopened picker reflects the change.
func (p *cliLoginPrompter) confirmAndDeleteProvider(name string) (bool, error) {
	answer, err := p.PromptText(
		fmt.Sprintf("删除 provider %q？将同时清理分组引用/默认值/auth store 密钥引用（y/N）", name),
		"N", false,
	)
	if err != nil {
		return false, err
	}
	if !strings.EqualFold(strings.TrimSpace(answer), "y") {
		p.PrintLine("已取消删除 provider " + name)
		return false, nil
	}
	result, delErr := runProviderRemoveCommand(p.cfg, config.ProviderDeleteRequest{
		Names:         []string{name},
		Cascade:       true,
		ClearDefault:  true,
		PruneAuth:     true,
		AuthStorePath: p.authStorePath,
	})
	if delErr != nil {
		return false, delErr
	}
	if len(result.Deleted) == 0 {
		message := fmt.Sprintf("未能删除 provider %q", name)
		if len(result.NotFound) > 0 {
			message += "（配置中不存在）"
		}
		if len(result.Blocked) > 0 {
			message += "：" + result.Blocked[0].Message
		}
		p.PrintLine(message)
		return false, nil
	}
	// Keep the in-memory config in sync with the persisted file so the
	// reopened picker no longer offers the deleted provider.
	delete(p.cfg.Providers.Items, name)
	if strings.EqualFold(strings.TrimSpace(p.cfg.Providers.DefaultProvider), name) {
		p.cfg.Providers.DefaultProvider = ""
	}
	p.PrintLine(fmt.Sprintf("已删除 provider %q（配置文件已保存：%s）", name, result.ConfigPath))
	if len(result.RemovedGroups) > 0 {
		p.PrintLine("  已移除分组: " + strings.Join(result.RemovedGroups, ", "))
	}
	if len(result.ClearedDefaults) > 0 {
		p.PrintLine("  已清除默认 provider 设置")
	}
	if len(result.AuthPruned) > 0 {
		p.PrintLine("  已清理 auth store 引用: " + strings.Join(result.AuthPruned, ", "))
	}
	return true, nil
}

func (p *cliLoginPrompter) PromptText(label, current string, required bool) (string, error) {
	for {
		prompt := label + ": "
		if strings.TrimSpace(current) != "" {
			prompt = fmt.Sprintf("%s [%s]: ", label, current)
		}
		fmt.Print(prompt)
		_ = os.Stdout.Sync()
		line, err := p.reader.ReadString('\n')
		if err != nil && strings.TrimSpace(line) == "" {
			return "", err
		}
		value := strings.TrimSpace(line)
		if value == "" {
			value = strings.TrimSpace(current)
		}
		if value != "" || !required {
			return value, nil
		}
		fmt.Println("该字段不能为空")
	}
}

func (p *cliLoginPrompter) PromptSecret(label, currentMasked string, required bool) (string, error) {
	for {
		prompt := label + ": "
		if strings.TrimSpace(currentMasked) != "" {
			prompt = fmt.Sprintf("%s [%s，回车保持不变]: ", label, currentMasked)
		}
		fmt.Print(prompt)
		_ = os.Stdout.Sync()
		// 输入回显：以普通行读取显示用户输入的 key（不再使用无回显的
		// term.ReadPassword 密码模式，便于核对粘贴或手动输入的完整内容）。
		line, err := p.reader.ReadString('\n')
		value := strings.TrimSpace(line)
		if err != nil && value == "" {
			return "", err
		}
		if value != "" || !required {
			return value, nil
		}
		fmt.Println("该字段不能为空")
	}
}

func stringFlag(cmd *cobra.Command, name string) string {
	value, _ := cmd.Flags().GetString(name)
	return strings.TrimSpace(value)
}

func boolFlag(cmd *cobra.Command, name string) bool {
	value, _ := cmd.Flags().GetBool(name)
	return value
}

func previewModelList(models []string, limit int) []string {
	if limit <= 0 || len(models) <= limit {
		return models
	}
	out := append([]string(nil), models[:limit]...)
	out = append(out, fmt.Sprintf("... (%d more)", len(models)-limit))
	return out
}

func previewModelCardsApplied(items []providerLoginModelCardAppliedInfo, limit int) []providerLoginModelCardAppliedInfo {
	if limit <= 0 || len(items) <= limit {
		return items
	}
	out := append([]providerLoginModelCardAppliedInfo(nil), items[:limit]...)
	out = append(out, providerLoginModelCardAppliedInfo{
		Model:  fmt.Sprintf("... (%d more)", len(items)-limit),
		CardID: "",
	})
	return out
}

func previewModelsSkippedByProtocol(items []providerLoginModelSkippedByProtocolInfo, limit int) []providerLoginModelSkippedByProtocolInfo {
	if limit <= 0 || len(items) <= limit {
		return items
	}
	out := append([]providerLoginModelSkippedByProtocolInfo(nil), items[:limit]...)
	out = append(out, providerLoginModelSkippedByProtocolInfo{
		Model: fmt.Sprintf("... (%d more)", len(items)-limit),
	})
	return out
}

func previewModelCardWarnings(items []providerLoginModelCardWarning, limit int) []providerLoginModelCardWarning {
	if limit <= 0 || len(items) <= limit {
		return items
	}
	out := append([]providerLoginModelCardWarning(nil), items[:limit]...)
	out = append(out, providerLoginModelCardWarning{
		Message: fmt.Sprintf("... (%d more)", len(items)-limit),
	})
	return out
}
