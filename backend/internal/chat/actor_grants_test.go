package chat

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/agent"
	runtimepolicy "github.com/wwsheng009/ai-agent-runtime/internal/policy"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolctx"
)

// Exercise the actor approval channel without executing any file tool. All
// actors share the server anchor, but file arguments resolve in their project.
func TestSessionActorApprovalScopeWithBoundWorkspace(t *testing.T) {
	for _, tc := range []struct {
		name, scope             string
		allow, same, newSession bool
	}{
		{"once", "", true, false, false},
		{"session", "session", true, true, false},
		{"project", "project", true, true, true},
		{"deny", "project", false, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			anchor, project, other := t.TempDir(), t.TempDir(), t.TempDir()
			newActor := func(root string) *SessionActor {
				t.Helper()
				store, session := NewInMemoryStorage(), NewSession("user")
				session.SetContext("workspace_path", root)
				require.NoError(t, store.Save(ctx, session))
				a := agent.NewAgentWithLLM(&agent.Config{Name: "approval",
					Options: map[string]any{"tool_base_path": root}}, nil, nil)
				t.Cleanup(func() { require.NoError(t, a.Close()) })
				a.SetToolExecutionPolicy(runtimepolicy.NewToolExecutionPolicy(nil, false).SetPathAnchorRoot(anchor))
				actor, err := NewSessionActor(session.ID, SessionActorConfig{Agent: a, SessionStore: store})
				require.NoError(t, err)
				t.Cleanup(actor.Stop)
				return actor
			}
			actor := newActor(project)
			evaluate := func(a *SessionActor, root, call string) (runtimepolicy.Decision, error) {
				return a.agent.GetPermissionEngine().Evaluate(toolctx.WithWorkspaceRoot(ctx, root), runtimepolicy.EvalRequest{
					SessionID: a.id, ToolCallID: call, ToolName: "write",
					Args: map[string]any{"file_path": "note.txt", "content": "example"},
				})
			}
			done := make(chan struct{})
			var first runtimepolicy.Decision
			var err error
			go func() {
				defer close(done)
				first, err = evaluate(actor, project, "initial")
			}()
			require.Eventually(t, func() bool { return actor.hasApprovalWaiter("initial") }, 5*time.Second, 10*time.Millisecond)
			require.NoError(t, actor.ApproveToolWithDecision(ctx, "initial", ApproveToolDecision{
				Allow: tc.allow, RememberScope: tc.scope, Feedback: "note only",
			}))
			<-done
			require.NoError(t, err)
			require.Equal(t, tc.allow, first.Type == runtimepolicy.DecisionAllow)
			require.Contains(t, first.Reason, "note only")

			check := func(a *SessionActor, root string, remembered bool) {
				t.Helper()
				asks := &externalDirApprovalRecorder{}
				a.agent.GetPermissionEngine().AskHandler = asks
				result, err := evaluate(a, root, "repeat")
				require.NoError(t, err)
				if remembered {
					require.Equal(t, runtimepolicy.StageGrants, result.Stage)
					require.Equal(t, runtimepolicy.DecisionAllow, result.Type)
					require.Zero(t, asks.calls)
				} else {
					require.Equal(t, 1, asks.calls)
					require.Equal(t, runtimepolicy.DecisionDeny, result.Type)
				}
			}
			check(actor, project, tc.same)
			check(newActor(project), project, tc.newSession)
			check(newActor(other), other, false)
		})
	}
}

func TestNewPermissionGrantStores(t *testing.T) {
	session, project := newPermissionGrantStores("")
	if session == nil {
		t.Fatal("expected a session grant store")
	}
	if project != nil {
		t.Fatalf("empty root must not create a project store, got %#v", project)
	}

	root := t.TempDir()
	session, project = newPermissionGrantStores(root)
	if session == nil || project == nil {
		t.Fatalf("expected both stores, got session=%v project=%v", session, project)
	}
	fileStore, ok := project.(*runtimepolicy.FileGrantStore)
	if !ok {
		t.Fatalf("project store = %T, want *FileGrantStore", project)
	}
	want := filepath.Join(root, ".aicli", runtimepolicy.DefaultGrantsFileName)
	if fileStore.Path() != want {
		t.Fatalf("project store path = %q, want %q", fileStore.Path(), want)
	}
}

func TestAttachPermissionGrantStores(t *testing.T) {
	session, project := newPermissionGrantStores(t.TempDir())
	engine := &runtimepolicy.Engine{}
	attachPermissionGrantStores(engine, session, project)
	if engine.Grants != runtimepolicy.GrantStore(session) {
		t.Fatal("session store was not attached")
	}
	if engine.ProjectGrants != project {
		t.Fatal("project store was not attached")
	}

	// Host-provided stores win: attach must not clobber them.
	hostSession := &runtimepolicy.MemoryGrantStore{}
	hostProject, err := runtimepolicy.OpenProjectGrantStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	engine = &runtimepolicy.Engine{Grants: hostSession, ProjectGrants: hostProject}
	attachPermissionGrantStores(engine, session, project)
	if engine.Grants != runtimepolicy.GrantStore(hostSession) {
		t.Fatal("attach overwrote a host-provided session store")
	}
	if engine.ProjectGrants != runtimepolicy.GrantStore(hostProject) {
		t.Fatal("attach overwrote a host-provided project store")
	}

	// Nil engine and nil stores are no-ops.
	attachPermissionGrantStores(nil, session, project)
	attachPermissionGrantStores(&runtimepolicy.Engine{}, nil, nil)
}

func TestSessionActorPermissionGrantStoresAreLazyAndStable(t *testing.T) {
	actor := &SessionActor{}
	session, project := actor.permissionGrantStores()
	if session == nil {
		t.Fatal("expected a session store")
	}
	// The actor has no agent, so the workspace root falls back to the process
	// working directory and a project store is still available.
	if project == nil {
		t.Fatal("expected a project store from the working directory fallback")
	}
	session2, project2 := actor.permissionGrantStores()
	if session2 != session || project2 != project {
		t.Fatal("grant stores must be created once per actor")
	}
}
