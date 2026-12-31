package commands

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"github.com/wwsheng009/ai-agent-runtime/internal/sessionpurge"
)

func newStoragePruneBackgroundEventsCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "prune-background-events",
		Short: "整组回收超过保留期且任务已不存在的后台事件（默认只预演）",
		Args:  cobra.NoArgs,
		Run: func(cmd *cobra.Command, _ []string) {
			statsExit(runStoragePruneBackgroundEvents(cmd))
		},
	}
	cmd.Flags().String("older-than", "7d", "保留期（至少 7d）")
	cmd.Flags().String("db", "", "指定已有的 background.sqlite 文件")
	cmd.Flags().Bool("apply", false, "通过独占探测后分批执行")
	cmd.Flags().Bool("require-exclusive", false, "预演时也要求独占探测")
	cmd.Flags().Bool("json", false, "以 JSON 输出")
	return cmd
}

func runStoragePruneBackgroundEvents(cmd *cobra.Command) int {
	age, err := parsePruneSessionsAge(stringFlag(cmd, "older-than"))
	if err != nil || age < 7*24*time.Hour {
		fmt.Fprintln(cmd.ErrOrStderr(), "参数错误：--older-than 至少为 7d")
		return statsExitUsage
	}
	path := strings.TrimSpace(stringFlag(cmd, "db"))
	if path == "" {
		paths, err := resolvePruneSessionsPaths()
		if err != nil {
			fmt.Fprintln(cmd.ErrOrStderr(), err)
			return statsExitUsage
		}
		path = paths.Background
	}
	opts := sessionpurge.Options{OlderThan: age, DryRun: !boolFlag(cmd, "apply")}
	if !opts.DryRun || boolFlag(cmd, "require-exclusive") {
		opts.BeforeWrite = storagePruneProbe([]string{path})
		if err := opts.BeforeWrite(); err != nil {
			fmt.Fprintln(cmd.ErrOrStderr(), err)
			return statsExitDeterministic
		}
	}
	ctx, cancel := context.WithTimeout(cmd.Context(), storagePruneSessionsDefaultTimeout)
	defer cancel()
	report, err := sessionpurge.PruneOrphanEvents(ctx, path, opts)
	if boolFlag(cmd, "json") {
		if encodeErr := json.NewEncoder(cmd.OutOrStdout()).Encode(report); encodeErr != nil {
			fmt.Fprintln(cmd.ErrOrStderr(), encodeErr)
			return statsExitDeterministic
		}
	} else {
		fmt.Fprintf(cmd.OutOrStdout(), "%s db=%s cutoff=%s candidate_jobs=%d candidate_events=%d deleted_jobs=%d deleted_events=%d batches=%d\n",
			report.Status, path, report.Cutoff.Format(time.RFC3339Nano), report.CandidateJobs, report.CandidateEvents,
			report.DeletedJobs, report.DeletedEvents, report.Batches)
	}
	if err != nil {
		fmt.Fprintln(cmd.ErrOrStderr(), err)
		return statsExitDeterministic
	}
	return statsExitOK
}
