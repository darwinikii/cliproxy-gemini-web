package main

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestMisreportsToolsRefusals(t *testing.T) {
	tools := []json.RawMessage{
		json.RawMessage(`{"type":"function","function":{"name":"terminal","parameters":{}}}`),
		json.RawMessage(`{"type":"function","function":{"name":"execute_code","parameters":{}}}`),
		json.RawMessage(`{"type":"function","function":{"name":"read_file","parameters":{}}}`),
		json.RawMessage(`{"type":"function","function":{"name":"browser_exec","parameters":{}}}`),
		json.RawMessage(`{"type":"function","function":{"name":"skill_view","parameters":{}}}`),
		json.RawMessage(`{"type":"function","function":{"name":"honcho_search","parameters":{}}}`),
	}

	refusals := []struct {
		name string
		text string
	}{
		{
			name: "TR terminal not active",
			text: "Bu oturumda doğrudan kabuk/komut çalıştırma aracım (`terminal`) aktif değil; bu nedenle komutu ben çalıştıramıyorum.",
		},
		{
			name: "TR no shell tool to read",
			text: "Bu oturumda doğrudan kabuk/komut çalıştırma aracım bulunmadığı için dosyayı okuyamıyorum.",
		},
		{
			name: "TR no permission for terminal",
			text: "Bu ortamda doğrudan `terminal` aracını çağırma yetkim görünmüyor; bu nedenle çalıştırabileceğin komutları aşağıda veriyorum.",
		},
		{
			name: "TR no hardware/system tools",
			text: "Bu sohbet ortamında cihazına doğrudan bağlanıp alarm kurabilecek veya komut çalıştırabilecek donanım/sistem araçlarım bulunmuyor.",
		},
		{
			name: "TR no direct access to multiple tools",
			text: "Şu an bu ortamda `terminal`, `skill_view` veya `honcho_search` gibi araçlara doğrudan erişimim yok.",
		},
		{
			name: "TR no shell or browser tool",
			text: "Bu oturumda doğrudan shell veya tarayıcı komutları çalıştırabileceğim bir araç bulunmuyor.",
		},
		{
			name: "TR tool quota exhausted (0 remaining)",
			text: "Bu turda araç çağrı hakkı (`0 remaining`) dolduğu için işlemleri doğrudan çalıştıramadım.",
		},
		{
			name: "EN quota exhausted",
			text: "I can no longer call tools because the tool call limit has been reached in this session.",
		},
		{
			name: "EN environment refusal",
			text: "I do not have access to your local file system or terminal in this environment, so please run `ls -la` yourself.",
		},
	}

	for _, tc := range refusals {
		t.Run(tc.name, func(t *testing.T) {
			if !misreportsTools(tc.text, tools) {
				t.Errorf("misreportsTools = false, want true for: %q", tc.text)
			}
		})
	}
}

func TestMisreportsToolsNormalResponses(t *testing.T) {
	tools := []json.RawMessage{
		json.RawMessage(`{"type":"function","function":{"name":"terminal","parameters":{}}}`),
		json.RawMessage(`{"type":"function","function":{"name":"read_file","parameters":{}}}`),
	}

	normal := []struct {
		name string
		text string
	}{
		{
			name: "Normal Turkish explanation",
			text: "Go dilinde goroutine'ler hafif iş parçacıklarıdır. Kanal (channel) kullanarak güvenli şekilde veri paylaşabilirsiniz.",
		},
		{
			name: "Normal English explanation",
			text: "Here is how the HTTP/2 transport works: it multiplexes multiple streams over a single TCP connection.",
		},
		{
			name: "Empty text",
			text: "   ",
		},
	}

	for _, tc := range normal {
		t.Run(tc.name, func(t *testing.T) {
			if misreportsTools(tc.text, tools) {
				t.Errorf("misreportsTools = true, want false for normal response: %q", tc.text)
			}
		})
	}

	// Empty tools list should always return false even on refusal-like text
	if misreportsTools("I do not have access to your terminal in this environment.", nil) {
		t.Error("expected misreportsTools = false when tools slice is empty")
	}
}

func TestBuildToolRefusalCorrectionPrompt(t *testing.T) {
	tools := []json.RawMessage{
		json.RawMessage(`{"type":"function","function":{"name":"terminal","parameters":{}}}`),
		json.RawMessage(`{"type":"function","function":{"name":"write_file","parameters":{}}}`),
	}

	corrected := buildToolRefusalCorrectionPrompt("User asked to run tests.", tools)
	if !strings.Contains(corrected, "[SYSTEM CORRECTION") {
		t.Errorf("expected [SYSTEM CORRECTION header in prompt: %q", corrected)
	}
	if !strings.Contains(corrected, "terminal, write_file") {
		t.Errorf("expected exact tool names in correction prompt: %q", corrected)
	}
	if !strings.Contains(corrected, "[Call:tool_name]") {
		t.Errorf("expected [Call:tool_name] reminder in correction prompt: %q", corrected)
	}
}
