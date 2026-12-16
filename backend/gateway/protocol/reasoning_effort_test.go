package protocol

import (
	"encoding/json"
	"testing"
)

func decodeMap(t *testing.T, raw []byte) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func TestOpenAIToAnthropicRequestReasoningEffort(t *testing.T) {
	cases := []struct {
		name       string
		body       string
		wantBudget float64 // 0 表示不应开启 thinking
	}{
		{"none disables thinking", `{"messages":[],"max_tokens":64000,"reasoning_effort":"none"}`, 0},
		{"medium", `{"messages":[],"max_tokens":64000,"reasoning_effort":"medium"}`, 8192},
		{"high clamped below max_tokens", `{"messages":[],"max_tokens":10000,"reasoning_effort":"high"}`, 9999},
		{"max_tokens too small for thinking", `{"messages":[],"max_tokens":1024,"reasoning_effort":"low"}`, 0},
		{"default max_tokens", `{"messages":[],"reasoning_effort":"xhigh"}`, 4095},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out, err := OpenAIToAnthropicRequest([]byte(tc.body), "claude", false)
			if err != nil {
				t.Fatal(err)
			}
			m := decodeMap(t, out)
			thinking, has := m["thinking"].(map[string]any)
			if tc.wantBudget == 0 {
				if has {
					t.Fatalf("thinking = %v, want absent", thinking)
				}
				return
			}
			if !has || thinking["type"] != "enabled" || thinking["budget_tokens"] != tc.wantBudget {
				t.Fatalf("thinking = %v, want budget %v", thinking, tc.wantBudget)
			}
		})
	}
}

func TestOpenAIToAnthropicRequestThinkingDropsSampling(t *testing.T) {
	out, err := OpenAIToAnthropicRequest([]byte(`{"messages":[],"max_tokens":20000,"temperature":0.2,"top_p":0.5,"reasoning_effort":"low"}`), "claude", false)
	if err != nil {
		t.Fatal(err)
	}
	m := decodeMap(t, out)
	if _, ok := m["temperature"]; ok {
		t.Fatalf("temperature kept: %v", m)
	}
	if _, ok := m["top_p"]; ok {
		t.Fatalf("top_p kept: %v", m)
	}

	out, err = OpenAIToAnthropicRequest([]byte(`{"messages":[],"temperature":0.2,"reasoning_effort":"none"}`), "claude", false)
	if err != nil {
		t.Fatal(err)
	}
	if m := decodeMap(t, out); m["temperature"] != 0.2 {
		t.Fatalf("temperature = %v, want 0.2 when thinking is off", m["temperature"])
	}
}

func TestAnthropicRequestEffortToOpenAI(t *testing.T) {
	cases := []struct {
		name string
		body string
		want any
	}{
		{"output_config effort wins", `{"messages":[],"max_tokens":10,"thinking":{"type":"enabled","budget_tokens":1024},"output_config":{"effort":"high"}}`, "high"},
		{"enabled budget", `{"messages":[],"max_tokens":10,"thinking":{"type":"enabled","budget_tokens":1024}}`, "low"},
		{"adaptive default", `{"messages":[],"max_tokens":10,"thinking":{"type":"adaptive"}}`, "high"},
		{"adaptive with effort", `{"messages":[],"max_tokens":10,"thinking":{"type":"adaptive"},"output_config":{"effort":"low"}}`, "low"},
		{"max maps to xhigh", `{"messages":[],"max_tokens":10,"output_config":{"effort":"max"}}`, "xhigh"},
		{"disabled", `{"messages":[],"max_tokens":10,"thinking":{"type":"disabled"}}`, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out, err := AnthropicToOpenAIRequest([]byte(tc.body), "gpt", false)
			if err != nil {
				t.Fatal(err)
			}
			if got := decodeMap(t, out)["reasoning_effort"]; got != tc.want {
				t.Fatalf("chat reasoning_effort = %v, want %v", got, tc.want)
			}

			out, err = AnthropicToResponsesRequest([]byte(tc.body), "gpt", false)
			if err != nil {
				t.Fatal(err)
			}
			reasoning, _ := decodeMap(t, out)["reasoning"].(map[string]any)
			var got any
			if reasoning != nil {
				got = reasoning["effort"]
			}
			if got != tc.want {
				t.Fatalf("responses reasoning.effort = %v, want %v", got, tc.want)
			}
		})
	}
}
