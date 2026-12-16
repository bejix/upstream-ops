package gateway

import "testing"

func TestUsageBucketsForUpstream(t *testing.T) {
	cases := []struct {
		name     string
		proto    string
		in       UsageTokens
		wantIn   int
		wantRead int
	}{
		// OpenAI / Gemini：输入含缓存，需扣除
		{"openai_chat", "openai_chat", UsageTokens{InputTokens: 1000, CacheReadTokens: 400}, 600, 400},
		{"openai_responses", "openai_responses", UsageTokens{InputTokens: 1000, CacheReadTokens: 400}, 600, 400},
		{"gemini", "gemini", UsageTokens{InputTokens: 1000, CacheReadTokens: 400}, 600, 400},
		// Anthropic：input_tokens 已不含缓存，原样保留
		{"anthropic", "anthropic", UsageTokens{InputTokens: 600, CacheReadTokens: 400, CacheCreationTokens: 50}, 600, 400},
		// 未知协议沿用 OpenAI 口径
		{"empty", "", UsageTokens{InputTokens: 1000, CacheReadTokens: 400}, 600, 400},
	}
	for _, tc := range cases {
		got := usageBucketsForUpstream(tc.in, tc.proto)
		if got.InputTokens != tc.wantIn || got.CacheReadTokens != tc.wantRead {
			t.Fatalf("%s: got in=%d read=%d, want in=%d read=%d", tc.name, got.InputTokens, got.CacheReadTokens, tc.wantIn, tc.wantRead)
		}
	}
}
