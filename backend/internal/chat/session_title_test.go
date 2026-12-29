package chat

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/agent"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentconfig"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

func TestSessionTitleActor(t *testing.T) {
	for _, prewritten := range []bool{false, true} {
		t.Run(fmt.Sprintf("prewritten=%t", prewritten), func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			var mainCalls, titleCalls atomic.Int32
			release := make(chan struct{})
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var req struct {
					Model    string
					Stream   bool
					Messages []struct{ Role, Content string }
					Tools    []any
				}
				if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
					t.Error(err)
					w.WriteHeader(400)
					return
				}
				if req.Model == "mini" {
					titleCalls.Add(1)
					if len(req.Tools) != 0 || len(req.Messages) != 2 || req.Messages[1].Content != "检查数据库连接" {
						t.Errorf("unexpected title request: %+v", req)
					}
					select {
					case <-release:
					case <-ctx.Done():
						return
					}
					fmt.Fprint(w, `{"choices":[{"message":{"role":"assistant","content":"{\"title\":\"数据库排查\"}"},"finish_reason":"stop"}]}`)
					return
				}
				mainCalls.Add(1)
				if req.Stream {
					w.Header().Set("Content-Type", "text/event-stream")
					fmt.Fprint(w, `data: {"choices":[{"delta":{"role":"assistant","content":"answer"},"finish_reason":"stop"}]}`+"\n\ndata: [DONE]\n\n")
				} else {
					fmt.Fprint(w, `{"choices":[{"message":{"role":"assistant","content":"answer"},"finish_reason":"stop"}]}`)
				}
			}))
			defer server.Close()
			defer cancel()
			provider, err := llm.NewProvider(&llm.ProviderConfig{Name: "test", Type: "openai", BaseURL: server.URL, APIKey: "test", DefaultModel: "chat", SessionTitle: agentconfig.SessionTitleConfig{Model: "mini"}})
			require.NoError(t, err)
			rt := llm.NewLLMRuntime(&llm.RuntimeConfig{DefaultProvider: "test", DefaultModel: "chat", MaxRetries: 1})
			require.NoError(t, rt.RegisterProvider("test", provider))
			store := newTestSQLiteSessionStorage(t, nil)
			states := NewInMemoryRuntimeStore(128)
			session := NewSession("title-test")
			const prompt = "检查数据库连接"
			var opts []SubmitPromptOption
			if prewritten {
				session.AddMessage(*types.NewUserMessage(prompt))
				opts = append(opts, SubmitPromptOption{TurnIDSelected: func(string) {}})
			}
			require.NoError(t, store.Save(ctx, session))
			actor, err := NewSessionActor(session.ID, SessionActorConfig{Agent: agent.NewAgentWithLLM(&agent.Config{Name: "test", Provider: "test", Model: "chat"}, nil, rt), LLMRuntime: rt, SessionStore: store, StateStore: states, EventStore: states, CheckpointInterval: -1, LoopConfig: &agent.LoopReActConfig{MaxSteps: 2}})
			require.NoError(t, err)
			defer actor.Stop()
			_, err = actor.SubmitPrompt(ctx, prompt, nil, opts...)
			require.NoError(t, err)
			// The main turn must finish even with the title response held open.
			before, err := store.Load(ctx, session.ID)
			require.NoError(t, err)
			require.Equal(t, sessionTitleSourceDerived, before.Metadata.TitleSource)
			close(release)
			require.Eventually(t, func() bool {
				events, _ := states.ListEvents(ctx, session.ID, 0, 128)
				for _, ev := range events {
					if ev.Type == EventSessionTitleUpdated {
						return true
					}
				}
				return false
			}, 3*time.Second, 10*time.Millisecond, "title requests: %d", titleCalls.Load())
			after, err := store.Load(ctx, session.ID)
			require.NoError(t, err)
			require.Equal(t, "数据库排查", after.Metadata.Title)
			require.Equal(t, sessionTitleSourceGenerated, after.Metadata.TitleSource)
			require.Equal(t, before.UpdatedAt, after.UpdatedAt)
			require.Len(t, after.History, 2)
			require.Equal(t, "answer", after.History[1].Content)
			_, err = actor.SubmitPrompt(ctx, "继续", nil)
			require.NoError(t, err)
			require.EqualValues(t, 2, mainCalls.Load())
			require.EqualValues(t, 1, titleCalls.Load())
		})
	}
}

func TestSessionTitleConditionalWrite(t *testing.T) {
	ctx := t.Context()
	file, err := NewFileStorage(t.TempDir())
	require.NoError(t, err)
	for name, store := range map[string]SessionStorage{"file": file, "memory": NewInMemoryStorage(), "sqlite": newTestSQLiteSessionStorage(t, nil)} {
		t.Run(name, func(t *testing.T) {
			s := NewSession("title-owner")
			s.AddMessage(*types.NewUserMessage("first message"))
			require.NoError(t, store.Save(ctx, s))
			load := func() *Session { t.Helper(); got, err := store.Load(ctx, s.ID); require.NoError(t, err); return got }
			original := load()
			target := newTitleTarget(original)
			writer := store.(generatedTitleStore)
			// Two delayed responses must not race each other or replace a later checkpoint.
			type outcome struct {
				changed bool
				err     error
			}
			results := make(chan outcome, 2)
			for range 2 {
				go func() {
					ok, err := writer.setGeneratedTitle(ctx, target, "generated title")
					results <- outcome{ok, err}
				}()
			}
			a, b := <-results, <-results
			require.NoError(t, a.err)
			require.NoError(t, b.err)
			require.NotEqual(t, a.changed, b.changed)
			generated := load()
			require.Equal(t, "generated title", generated.Metadata.Title)
			require.Equal(t, sessionTitleSourceGenerated, generated.Metadata.TitleSource)
			require.True(t, generated.UpdatedAt.Equal(original.UpdatedAt))
			original.AddMessage(*types.NewAssistantMessage("reply"))
			require.NoError(t, store.Save(ctx, original))
			current := load()
			require.Equal(t, "generated title", current.Metadata.Title)
			require.Len(t, current.History, 2)
			current.UpdateTitle("renamed")
			require.NoError(t, store.Update(ctx, current))
			require.NoError(t, store.Save(ctx, original))
			require.Equal(t, "renamed", load().Metadata.Title)
			// Manual rename to the same text before the request returns must still win.
			other := NewSession("other")
			other.AddMessage(*types.NewUserMessage("unchanged text"))
			require.NoError(t, store.Save(ctx, other))
			pending := newTitleTarget(other)
			other.UpdateTitle(other.Metadata.Title)
			require.NoError(t, store.Update(ctx, other))
			changed, err := writer.setGeneratedTitle(ctx, pending, "late result")
			require.NoError(t, err)
			require.False(t, changed)
		})
	}
}

func TestSessionTitleEligibility(t *testing.T) {
	s := NewSession("owner")
	msg := types.NewUserMessage("fix tests")
	StampMessageTurnID(msg, "turn-1")
	s.AddMessage(*msg)
	require.True(t, firstTitlePrompt(s, "turn-1"))
	require.False(t, firstTitlePrompt(s, "turn-2"))
	for _, key := range []string{ContextForkParentSessionID, ContextCompactParentSessionID, "agent_parent_session_id"} {
		child := s.Clone()
		child.SetContext(key, "parent")
		require.False(t, firstTitlePrompt(child, "turn-1"))
	}
	manual := s.Clone()
	manual.UpdateTitle("mine")
	require.False(t, firstTitlePrompt(manual, "turn-1"))
	s.AddMessage(*types.NewAssistantMessage("answer"))
	StampMessageTurnID(msg, "turn-2")
	s.AddMessage(*msg)
	require.False(t, firstTitlePrompt(s, "turn-2"))
}
