package background

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func BenchmarkOutputBufferSteadyWrites(b *testing.B) {
	buffer := newOutputBuffer(1 << 20)
	chunk := make([]byte, 4096)
	_, _ = buffer.Write(make([]byte, 1<<20))
	b.SetBytes(int64(len(chunk)))
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_, _ = buffer.Write(chunk)
	}
}

func TestTerminalOutputBufferWraparoundPages(t *testing.T) {
	buffer := newOutputBuffer(37)
	all := ""
	for i := 1; i <= 100; i++ {
		chunk := strings.Repeat(string(rune('a'+i%26)), i%13+1)
		_, err := buffer.Write([]byte(chunk))
		require.NoError(t, err)
		all += chunk
		start := max(0, len(all)-37)
		for j := start; j < len(all); j++ {
			page := buffer.readWindow(int64(j), 7)
			end := min(j+7, len(all))
			require.Equal(t, all[j:end], page.Output)
			require.Equal(t, int64(end), page.NextOffset)
			require.Equal(t, int64(start), page.OutputBaseOffset)
			require.Equal(t, int64(len(all)), page.TotalOutputBytes)
		}
	}
}

func TestTerminalOutputBufferWritesAndAbsoluteOffsets(t *testing.T) {
	for _, tc := range []struct {
		name   string
		writes []string
	}{
		{name: "empty_write", writes: []string{""}},
		{name: "under_capacity", writes: []string{"ab", "cd"}},
		{name: "exact_capacity", writes: []string{"12345678"}},
		{name: "accumulated_overflow", writes: []string{"abcd", "EFGHIJ"}},
		{name: "single_oversized_write", writes: []string{"0123456789abcdef"}},
		{name: "oversized_with_old_data", writes: []string{"old", "0123456789abcdef"}},
		{name: "oversized_with_full_old_data", writes: []string{"old-data", "0123456789abcdef"}},
		{name: "oversized_after_prior_pruning", writes: []string{"abcdefghijkl", "0123456789abcdef"}},
		{name: "append_after_oversized", writes: []string{"old", "0123456789abcdef", "XY"}},
		{name: "empty_write_after_pruning", writes: []string{"old", "", "0123456789abcdef", ""}},
		{name: "binary_bytes", writes: []string{"old", string([]byte{0, 1, 2, 3, 4, 5, 0xff, 7, 8, 9})}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const capacity = 8
			buffer := newOutputBuffer(capacity)
			var writer io.Writer = buffer
			var all []byte
			for _, chunk := range tc.writes {
				input := []byte(chunk)
				written, err := writer.Write(input)
				require.NoError(t, err)
				require.Equal(t, len(input), written, "io.Writer must report the original input length, not retained bytes")
				require.Equal(t, chunk, string(input), "compacting retained data must not mutate the caller's slice")
				all = append(all, input...)
				base := len(all) - capacity
				if base < 0 {
					base = 0
				}
				require.Equal(t, int64(base), buffer.baseOffset, "discarded old data and the oversized input prefix both advance the absolute offset")
				require.Equal(t, len(all)-base, len(buffer.data))
				require.LessOrEqual(t, len(buffer.data), capacity)
				output, next := buffer.Read(0, 0)
				require.Equal(t, string(all[base:]), output)
				require.Equal(t, int64(len(all)), next)
				output, end := buffer.Read(next, 0)
				require.Empty(t, output)
				require.Equal(t, next, end)
			}
		})
	}
}

func TestTerminalOutputBufferReadBoundaries(t *testing.T) {
	buffer := newOutputBuffer(8)
	_, err := buffer.Write([]byte("old"))
	require.NoError(t, err)
	_, err = buffer.Write([]byte("0123456789abcdef"))
	require.NoError(t, err)
	// Nineteen bytes were written; only bytes [11, 19) remain.
	for _, tc := range []struct {
		name   string
		offset int64
		limit  int
		output string
		next   int64
	}{
		{name: "negative_offset", offset: -10, output: "89abcdef", next: 19},
		{name: "pruned_prefix", offset: 0, limit: 3, output: "89a", next: 14},
		{name: "before_base", offset: 10, limit: 1, output: "8", next: 12},
		{name: "at_base", offset: 11, limit: 3, output: "89a", next: 14},
		{name: "inside_buffer", offset: 13, limit: 2, output: "ab", next: 15},
		{name: "zero_limit", offset: 13, output: "abcdef", next: 19},
		{name: "negative_limit", offset: 13, limit: -1, output: "abcdef", next: 19},
		{name: "large_limit", offset: 13, limit: 1 << 20, output: "abcdef", next: 19},
		{name: "last_byte", offset: 18, limit: 2, output: "f", next: 19},
		{name: "EOF", offset: 19, limit: 1, next: 19},
		{name: "beyond_EOF", offset: 100, limit: 1, next: 19},
	} {
		t.Run(tc.name, func(t *testing.T) {
			output, next := buffer.Read(tc.offset, tc.limit)
			require.Equal(t, tc.output, output)
			require.Equal(t, tc.next, next)
		})
	}
}

func TestTerminalOutputLogReadBoundaries(t *testing.T) {
	for _, tc := range []struct {
		name    string
		content string
		offset  int64
		limit   int
		output  string
		next    int64
	}{
		{name: "empty_log"},
		{name: "empty_negative_offset", offset: -5, limit: 2},
		{name: "empty_beyond_EOF", offset: 5, limit: 2, next: 5},
		{name: "empty_large_limit", limit: 1 << 20},
		{name: "negative_offset", content: "abcdef", offset: -5, limit: 2, output: "ab", next: 2},
		{name: "zero_limit_uses_config", content: "abcdef", output: "abcd", next: 4},
		{name: "negative_limit_uses_config", content: "abcdef", limit: -1, output: "abcd", next: 4},
		{name: "offset_with_default_limit", content: "abcdef", offset: 2, output: "cdef", next: 6},
		{name: "explicit_limit_exceeds_default", content: "abcdef", limit: 6, output: "abcdef", next: 6},
		{name: "large_limit_small_log", content: "abcdef", limit: 1 << 20, output: "abcdef", next: 6},
		{name: "inside_log", content: "abcdef", offset: 2, limit: 2, output: "cd", next: 4},
		{name: "last_byte", content: "abcdef", offset: 5, limit: 9, output: "f", next: 6},
		{name: "EOF", content: "abcdef", offset: 6, limit: 2, next: 6},
		{name: "EOF_default_limit", content: "abcdef", offset: 6, next: 6},
		{name: "beyond_EOF", content: "abcdef", offset: 20, limit: 2, next: 20},
		{name: "beyond_EOF_negative_limit", content: "abcdef", offset: 20, limit: -1, next: 20},
		{name: "binary_output", content: string([]byte{'a', 0, 0xff, 'b'}), limit: 9, output: string([]byte{'a', 0, 0xff, 'b'}), next: 4},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "job.log")
			require.NoError(t, os.WriteFile(path, []byte(tc.content), 0o600))
			config := DefaultConfig()
			config.MaxOutputBytes = 4
			manager := &Manager{config: config} // No store, goroutines or real job manager.
			exit := 7
			result, err := manager.readOutputFromLog(path, "job-log", StatusCompleted, &exit, tc.offset, tc.limit)
			require.NoError(t, err, "a stable EOF is a successful empty read, not io.EOF/io.ErrUnexpectedEOF")
			require.Equal(t, TaskOutputResult{
				JobID: "job-log", Status: string(StatusCompleted), ExitCode: &exit,
				Output: tc.output, NextOffset: tc.next, TotalOutputBytes: int64(len(tc.content)),
			}, result)
		})
	}
}

func TestTerminalOutputLogReadErrors(t *testing.T) {
	for _, tc := range []struct {
		name    string
		path    string
		missing bool
	}{
		{name: "empty_path"},
		{name: "blank_path", path: " \t "},
		{name: "missing_file", missing: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := tc.path
			if tc.missing {
				path = filepath.Join(t.TempDir(), "missing.log")
			}
			manager := &Manager{config: DefaultConfig()}
			result, err := manager.readOutputFromLog(path, "job-log", StatusCompleted, nil, 0, 1)
			require.Error(t, err)
			require.Equal(t, TaskOutputResult{}, result)
			if tc.missing {
				require.ErrorIs(t, err, os.ErrNotExist)
			} else {
				require.ErrorContains(t, err, "log path not available for job job-log")
			}
		})
	}
}
