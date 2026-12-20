package llm

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	openai "github.com/sashabaranov/go-openai"
)

// scriptedOpenAI answers each chat request with the next reply in order: a
// tool name asks for that tool with args {}, anything else is plain text.
func scriptedOpenAI(t *testing.T, replies ...string) string {
	t.Helper()
	var mu sync.Mutex
	n := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/models") {
			io.WriteString(w, `{"object":"list","data":[]}`)
			return
		}
		mu.Lock()
		reply := "done"
		if n < len(replies) {
			reply = replies[n]
		}
		n++
		id := fmt.Sprintf("call_%d", n)
		mu.Unlock()

		w.Header().Set("Content-Type", "text/event-stream")
		if tool, ok := strings.CutPrefix(reply, "tool:"); ok {
			fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":%q,\"type\":\"function\",\"function\":{\"name\":%q,\"arguments\":\"{}\"}}]}}]}\n\n", id, tool)
		} else {
			fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"content\":%q}}]}\n\n", reply)
		}
		io.WriteString(w, "data: [DONE]\n\n")
	}))
	t.Cleanup(srv.Close)
	return srv.URL + "/v1"
}

func runTools(t *testing.T, replies ...string) []string {
	t.Helper()
	c := NewOpenAIClient("k", "m", "sys", scriptedOpenAI(t, replies...))
	var ran []string
	c.SetToolHandler(func(ctx context.Context, call ToolCall) (string, error) {
		ran = append(ran, call.Name)
		return `{"ok": false, "error_code": "NO_RECORD_SELECTED"}`, nil
	})
	if _, err := c.Chat(context.Background(), Turn{Text: "hi", Prompt: "hi"}, nil, nil); err != nil {
		t.Fatalf("Chat: %v", err)
	}
	return ran
}

// The tool told the model to look the caller up first; once it has, the same
// verify call is a fresh attempt and has to run.
func TestRetryAfterAnotherToolRuns(t *testing.T) {
	ran := runTools(t, "tool:verify", "tool:lookup", "tool:verify", "verified")
	if got := strings.Join(ran, ","); got != "verify,lookup,verify" {
		t.Errorf("tools run = %s, want verify,lookup,verify", got)
	}
}

func TestBackToBackRepeatIsSkipped(t *testing.T) {
	ran := runTools(t, "tool:verify", "tool:verify", "sorry")
	if got := strings.Join(ran, ","); got != "verify" {
		t.Errorf("tools run = %s, want verify once", got)
	}
}

// What a barge-in during a tool call used to leave behind: the next turn
// patched the call, then the cancelled handler's result landed after the
// caller's new words. OpenAI refused every request after that.
func TestReconcileDropsLateToolResult(t *testing.T) {
	c := &openaiClient{history: []openai.ChatCompletionMessage{
		{Role: openai.ChatMessageRoleSystem},
		{Role: openai.ChatMessageRoleUser, Content: "Rosalyn Baptiste"},
		assistantWithCalls("a"),
		{Role: openai.ChatMessageRoleTool, ToolCallID: "a", Content: "Tool execution was cancelled."},
		{Role: openai.ChatMessageRoleUser, Content: "five four one five"},
		{Role: openai.ChatMessageRoleTool, ToolCallID: "a", Content: "Error: context canceled"},
		{Role: openai.ChatMessageRoleUser, Content: "zero one three three"},
	}}
	c.reconcileHistory()
	if len(c.history) != 6 {
		t.Fatalf("history length = %d, want 6", len(c.history))
	}
	for i, m := range c.history {
		if m.Role == openai.ChatMessageRoleTool && c.history[i-1].Role != openai.ChatMessageRoleAssistant {
			t.Errorf("tool message at %d does not follow its assistant message", i)
		}
	}
	checkWellFormed(t, c.history)
}

func TestCancelledToolResultIsNotAppended(t *testing.T) {
	c := NewOpenAIClient("k", "m", "sys", scriptedOpenAI(t, "tool:lookup", "never")).(*openaiClient)
	ctx, cancel := context.WithCancel(context.Background())
	c.SetToolHandler(func(context.Context, ToolCall) (string, error) {
		cancel() // the caller barges in while the tool runs
		return "", context.Canceled
	})
	c.Chat(ctx, Turn{Text: "hi", Prompt: "hi"}, nil, nil)
	for _, m := range c.history {
		if m.Role == openai.ChatMessageRoleTool {
			t.Fatalf("cancelled turn appended a tool result: %q", m.Content)
		}
	}
}

func TestGreetingIsInHistory(t *testing.T) {
	c := &openaiClient{history: []openai.ChatCompletionMessage{{Role: openai.ChatMessageRoleSystem}}}
	var n AssistantNoter = c
	n.NoteAssistant("Thanks for calling Kestrel Electronics.")
	if len(c.history) != 2 || c.history[1].Role != openai.ChatMessageRoleAssistant {
		t.Fatalf("history = %+v", c.history)
	}
}
