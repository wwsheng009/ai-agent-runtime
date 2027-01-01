package agentconfig

import (
	"os"
	"reflect"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestSessionPolicyExample(t *testing.T) {
	f, err := os.Open("../../docs/config/examples/codex-session-budget.yaml")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var cfg Config
	decoder := yaml.NewDecoder(f)
	decoder.KnownFields(true)
	if err := decoder.Decode(&cfg); err != nil {
		t.Fatal(err)
	}
	const name = "CODEX_BUDGET_EXAMPLE"
	p := cfg.Providers.Items[name]
	if err := p.validateCompactSessions(name); err != nil {
		t.Fatal(err)
	}
	for _, model := range []string{"example-main", "example-small"} {
		card := p.ModelCapabilities[model]
		policy := card.SessionPolicy.WithDefaults(p.ModelCapabilities["*"].SessionPolicy)
		want := SessionPolicy{
			AutoCompactMessageLimit:       new(0),
			AutoCompactAssistantTurnLimit: new(80), AutoCompactAssistantTurnReserve: new(5),
			AutoCompactCallLimit: new(95), AutoCompactCallReserve: new(5),
			SessionRequirements: &SessionRequirements{
				MinUserInteractions: new(2), MinHistoryAssistantMessages: new(15),
				RequireSystemInstruction: new(true), RequireValidToolDefinition: new(true), MinPairedToolCalls: new(1),
			},
		}
		if model == "example-small" {
			want.SessionRequirements.RequireValidToolDefinition = new(false)
			want.SessionRequirements.MinPairedToolCalls = new(0)
		}
		if card.AutoCompactMode != "deterministic" || !reflect.DeepEqual(policy, want) {
			t.Errorf("example %s: unexpected mode or policy", model)
		}
	}
}

func TestSessionPolicyRoundTripAndValidation(t *testing.T) {
	var p Provider
	if err := yaml.Unmarshal([]byte(`
protocol: codex
model_capabilities:
  "*":
    compact_session_strategy: new_session
    auto_compact_assistant_turn_limit: 80
    auto_compact_call_limit: 95
    auto_compact_call_reserve: 5
    session_requirements:
      min_history_assistant_messages: 15
      require_valid_tool_definition: true
  x:
    auto_compact_call_reserve: 0
    session_requirements:
      require_valid_tool_definition: false
`), &p); err != nil {
		t.Fatal(err)
	}
	cards := p.ModelCapabilities
	var got map[string]ModelCapabilitySpec
	if err := modelCapabilitiesYAMLNode(cards).Decode(&got); err != nil || !reflect.DeepEqual(cards, got) {
		t.Fatalf("round trip: %v %+v", err, got)
	}
	if err := p.validateCompactSessions("test"); err != nil {
		t.Fatal(err)
	}
	x := got["x"].SessionPolicy.WithDefaults(got["*"].SessionPolicy)
	if *x.AutoCompactCallReserve != 0 || *x.SessionRequirements.RequireValidToolDefinition || *x.SessionRequirements.MinHistoryAssistantMessages != 15 {
		t.Fatalf("inheritance: %+v", x)
	}
	*x.AutoCompactCallLimit = 3
	if *got["*"].AutoCompactCallLimit != 95 {
		t.Fatal("shared wildcard pointer")
	}
	bad := cards["x"]
	bad.AutoCompactCallReserve = new(95)
	cards["x"] = bad
	if err := p.validateCompactSessions("test"); err == nil || !strings.Contains(err.Error(), "test.model_capabilities.x.auto_compact_call_reserve") {
		t.Fatal(err)
	}
	bad.AutoCompactCallReserve = nil
	bad.CompactSessionStrategy = "codex"
	cards["x"] = bad
	if err := p.validateCompactSessions("test"); err == nil {
		t.Fatal("accepted retained upstream thread")
	}
}
