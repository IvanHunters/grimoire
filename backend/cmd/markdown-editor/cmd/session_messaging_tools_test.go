package cmd

import (
	"testing"

	"github.com/ivanohotnikov/markdown-editor/internal/claude/discovery"
)

func TestLastAssistantMessage(t *testing.T) {
	t.Run("returns the last assistant message", func(t *testing.T) {
		msgs := []discovery.TranscriptMessage{
			{Role: "user", Text: "do it"},
			{Role: "assistant", Text: "first"},
			{Role: "user", Text: "and again"},
			{Role: "assistant", Text: "final answer"},
		}
		got, ok := lastAssistantMessage(msgs)
		if !ok || got.Text != "final answer" {
			t.Fatalf("got (%q, %v), want (final answer, true)", got.Text, ok)
		}
	})
	t.Run("skips trailing user turn", func(t *testing.T) {
		msgs := []discovery.TranscriptMessage{
			{Role: "assistant", Text: "answer"},
			{Role: "user", Text: "follow-up not yet answered"},
		}
		got, ok := lastAssistantMessage(msgs)
		if !ok || got.Text != "answer" {
			t.Fatalf("got (%q, %v), want (answer, true)", got.Text, ok)
		}
	})
	t.Run("none when no assistant message", func(t *testing.T) {
		msgs := []discovery.TranscriptMessage{{Role: "user", Text: "hi"}}
		if _, ok := lastAssistantMessage(msgs); ok {
			t.Fatal("want ok=false when there is no assistant message")
		}
	})
	t.Run("none on empty", func(t *testing.T) {
		if _, ok := lastAssistantMessage(nil); ok {
			t.Fatal("want ok=false on empty input")
		}
	})
}
