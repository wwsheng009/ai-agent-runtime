package commands

import (
	"fmt"
	"os"
	"strings"

	"github.com/spf13/cobra"
	config "github.com/wwsheng009/ai-agent-runtime/internal/agentconfig"
)

func NewExecCommand(getCfg func() *config.Config) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "exec [OPTIONS] [PROMPT]",
		Short: "非交互式执行 AI 代理",
		Long: `以 headless 模式运行 AI 代理，适用于 CI/CD、脚本集成和自动化任务。

支持：
  aicli exec [OPTIONS] [PROMPT]
  aicli exec resume [SESSION_ID] [PROMPT]
  aicli exec review [--uncommitted|--base|--commit] [指令]

用 aicli login --set-default 设置默认服务商，或显式传入 --provider 和 --model。
未确定目标时非零退出，不会自动选择首个服务商。aicli doctor provider 会发起真实请求，可能产生费用。
普通文本任务默认不向模型提供工具，也不执行工具。可用 --disable-tools 明确禁用，或用 --enable-tools 按权限策略启用。
输出契约、退出码与 CI 示例见 docs/aicli/exec.md；排错见 docs/aicli/faq.md。`,
		Example: `  aicli exec "解释什么是幂等性"
  cat main.go | aicli exec -p "分析代码质量"
  git diff --stat | aicli exec --provider openai --model gpt-4.1 -p "概括变更范围"
  aicli exec --json "创建一个 Hello World 程序"
  aicli exec resume --last
  aicli exec review --uncommitted`,
		Run: func(cmd *cobra.Command, args []string) {
			if err := runExec(cmd, getCfg(), args); err != nil {
				exitExecCommandError(cmd, err)
			}
		},
	}
	cmd.AddCommand(newExecResumeCommand(getCfg))
	cmd.AddCommand(newExecReviewCommand(getCfg))
	registerExecFlags(cmd)
	return cmd
}

func exitExecCommandError(cmd *cobra.Command, err error) {
	emitExecCommandError(cmd, err)
	runExitCleanup()
	os.Exit(execExitCode(err))
}

func emitExecCommandError(cmd *cobra.Command, err error) {
	if err == nil {
		return
	}
	code := "EXECUTION_FAILED"
	var execErr *execExitError
	if strings.TrimSpace(err.Error()) != "" && asExecExitError(err, &execErr) && execErr.Code != "" {
		code = execErr.Code
	}
	jsonMode := false
	outputFormat := "text"
	envelope := false
	if cmd != nil {
		if cmd.Flags().Lookup("json") != nil {
			jsonMode, _ = cmd.Flags().GetBool("json")
		}
		if cmd.Flags().Lookup("output") != nil {
			outputFormat, _ = cmd.Flags().GetString("output")
		}
		envelope = useJSONEnvelope(cmd)
	}
	if jsonMode {
		processor := NewExecEventProcessor(true, nil, "")
		processor.OnError(ErrorEvent{Message: err.Error(), Code: code})
		return
	}
	if strings.EqualFold(strings.TrimSpace(outputFormat), "json") {
		emitCommandError("exec", "json", err, map[string]interface{}{"code": code})
		return
	}
	_ = envelope
	fmt.Fprintf(os.Stderr, "Error: %v\n", err)
}

func asExecExitError(err error, target **execExitError) bool {
	for err != nil {
		if typed, ok := err.(*execExitError); ok {
			*target = typed
			return true
		}
		type unwrapper interface{ Unwrap() error }
		next, ok := err.(unwrapper)
		if !ok {
			return false
		}
		err = next.Unwrap()
	}
	return false
}
