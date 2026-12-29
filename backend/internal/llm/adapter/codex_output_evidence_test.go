package adapter

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestCodexOutputEvidenceStreamedItems(t *testing.T) {
	const item = `{"id":"fc_native","type":"function_call","name":"probe","arguments":"{}","call_id":"call_a","metadata":{"turn_id":"internal"}}`
	const added = `{"output_index":0,"item":` + item + `}`
	const done = `{"output_index":0,"item":` + item + `}`
	for _, tc := range []struct {
		name, output, extra string
		accept              bool
	}{
		{"empty_snapshot", `,"output":[]`, "", true},
		{"omitted_snapshot", "", "", true},
		{"null_snapshot", `,"output":null`, "", false},
		{"matching_snapshot", `,"output":[` + item + `]`, "", true},
		{"conflicting_snapshot", `,"output":[{"type":"function_call","name":"other","call_id":"call_a","arguments":"{}"}]`, "", false},
		{"missing_done", `,"output":[]`, `{"output_index":1,"item":{"type":"message","id":"msg_lost"}}`, false},
		{"unfinished_output", `,"output":[],"incomplete_details":{"reason":"length"}`, "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var evidence CodexOutputEvidence
			evidence.Observe("response.output_item.added", []byte(added), 4096)
			evidence.Observe("response.output_item.done", []byte(done), 4096)
			if tc.extra != "" {
				evidence.Observe("response.output_item.added", []byte(tc.extra), 4096)
			}
			data, n := evidence.Observe("response.completed", []byte(`{"response":{"id":"r","status":"completed"`+tc.output+`}}`), 4096)
			if !tc.accept {
				require.Nil(t, data)
				require.Zero(t, n)
				return
			}
			require.Equal(t, 1, n)
			var items []map[string]any
			require.NoError(t, json.Unmarshal(data, &items))
			require.Equal(t, "fc_native", items[0]["id"])
			require.Equal(t, "{}", items[0]["arguments"])
		})
	}
}

func TestCodexOutputEvidenceRequiresConsistentItems(test *testing.T) {
	const tool = `{"type":"function_call","id":"fc_original","call_id":"call_a","name":"read_logs","arguments":"{}"}`
	const added = `{"output_index":0,"item":{"type":"function_call","id":"fc_original","call_id":"call_a","arguments":""}}`
	const delta = `{"output_index":0,"item_id":"fc_original","delta":"{}"}`
	const done = `{"output_index":0,"item":` + tool + `}`
	const completed = `{"response":{"status":"completed","id":"response","output":[` + tool + `]}}`
	for _, scenario := range []struct {
		name, added, delta, done string
		valid                    bool
	}{
		{"complete", added, delta, done, true},
		{"snapshot_only", "", "", "", true},
		{"wrong_type", `{"output_index":0,"item":{"type":"message","id":"fc_original"}}`, "", done, false},
		{"wrong_call", `{"output_index":0,"item":{"type":"function_call","id":"fc_original","call_id":"call_b"}}`, "", done, false},
		{"wrong_item", `{"output_index":0,"item":{"type":"function_call","id":"fc_other"}}`, "", done, false},
		{"wrong_delta_id", added, `{"output_index":0,"item_id":"fc_other","delta":"{}"}`, done, false},
		{"orphan_delta", "", `{"output_index":1,"item_id":"fc_other","delta":"{}"}`, "", false},
		{"done_gap", "", "", `{"output_index":1,"item":` + tool + `}`, false},
		{"conflicting_done", added, delta, `{"output_index":0,"item":{"type":"function_call","id":"fc_original"}}`, false},
	} {
		test.Run(scenario.name, func(test *testing.T) {
			var evidence CodexOutputEvidence
			observe := func(kind, raw string) {
				if raw != "" {
					output, count := evidence.Observe(kind, []byte(raw), 4096)
					require.Nil(test, output)
					require.Zero(test, count)
				}
			}
			observe("response.output_item.added", scenario.added)
			observe("response.function_call_arguments.delta", scenario.delta)
			observe("response.output_item.done", scenario.done)
			output, count := evidence.Observe("response.completed", []byte(completed), 4096)
			if scenario.valid {
				require.JSONEq(test, "["+tool+"]", string(output))
				require.Equal(test, 1, count)
			} else {
				require.Nil(test, output)
				require.Zero(test, count)
			}
		})
	}
}

func TestCodexContinuationItemPreservesSemanticFields(t *testing.T) {
	for _, raw := range []string{
		`{"type":"function_call_output","call_id":"c","output":"ok","metadata":{"turn_id":"a"},"internal_chat_message_metadata_passthrough":{"turn_id":"a","tool_result":{"value":"v"}}}`,
		`{"type":"function_call","metadata":{"turn_id":"a","extension":true},"arguments":"{}"}`,
		`{"type":"reasoning","content":[{"type":"reasoning_text","text":"must compare"}],"encrypted_content":"x"}`,
		`{"type":"message","content":[{"type":"output_text","text":"a","annotations":[],"logprobs":[1]}]}`,
	} {
		var item map[string]any
		require.NoError(t, json.Unmarshal([]byte(raw), &item))
		require.Equal(t, item, CodexContinuationItem(item))
	}
	const raw = `{"type":"message","metadata":{"turn_id":"t"},"internal_chat_message_metadata_passthrough":{"create_time":1,"extension":true},"content":[{"type":"output_text","text":"a","annotations":[],"logprobs":[]}]}`
	var item map[string]any
	require.NoError(t, json.Unmarshal([]byte(raw), &item))
	got, err := json.Marshal(CodexContinuationItem(item))
	require.NoError(t, err)
	require.JSONEq(t, `{"type":"message","internal_chat_message_metadata_passthrough":{"extension":true},"content":[{"type":"output_text","text":"a","annotations":[]}]}`, string(got))
	original, err := json.Marshal(item)
	require.NoError(t, err)
	require.JSONEq(t, raw, string(original))
}
