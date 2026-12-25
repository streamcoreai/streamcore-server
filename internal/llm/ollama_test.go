package llm

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"
)

func TestOllamaChatStreamsResponses(t *testing.T) {
	var requests []ollamaChatRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/chat" {
			t.Errorf("path = %q, want /api/chat", r.URL.Path)
		}
		var req ollamaChatRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Errorf("decode request: %v", err)
		}
		requests = append(requests, req)

		w.Header().Set("Content-Type", "application/x-ndjson")
		fmt.Fprintln(w, `{"message":{"role":"assistant","content":"Hello "},"done":false}`)
		fmt.Fprintln(w, `{"message":{"role":"assistant","content":"there."},"done":true}`)
	}))
	defer srv.Close()

	client, err := NewOllamaClient(srv.URL, "test-model", "system")
	if err != nil {
		t.Fatalf("NewOllamaClient: %v", err)
	}
	var chunks []string
	got, err := client.Chat(context.Background(), Turn{Text: "hi", Prompt: "hi"}, func(chunk string) {
		chunks = append(chunks, chunk)
	}, nil)
	if err != nil {
		t.Fatalf("Chat: %v", err)
	}
	if got != "Hello there." {
		t.Errorf("response = %q, want %q", got, "Hello there.")
	}
	if strings.Join(chunks, "") != "Hello there." {
		t.Errorf("chunks = %q", chunks)
	}
	if len(requests) != 1 {
		t.Fatalf("requests = %d, want 1", len(requests))
	}
	req := requests[0]
	if req.Model != "test-model" {
		t.Errorf("model = %q", req.Model)
	}
	if req.Stream == nil || !*req.Stream {
		t.Errorf("stream = %v, want true", req.Stream)
	}
	if len(req.Messages) != 2 || req.Messages[0].Role != "system" || req.Messages[1].Content != "hi" {
		t.Errorf("messages = %+v", req.Messages)
	}
}

func TestOllamaToolCallRoundTrip(t *testing.T) {
	var requests []ollamaChatRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req ollamaChatRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Errorf("decode request: %v", err)
		}
		requests = append(requests, req)

		w.Header().Set("Content-Type", "application/x-ndjson")
		if len(requests) == 1 {
			fmt.Fprintln(w, `{"message":{"role":"assistant","tool_calls":[{"function":{"name":"weather_get","arguments":{"city":"Paris"}}}]},"done":true}`)
			return
		}
		fmt.Fprintln(w, `{"message":{"role":"assistant","content":"It is sunny."},"done":true}`)
	}))
	defer srv.Close()

	client, err := NewOllamaClient(srv.URL, "test-model", "system")
	if err != nil {
		t.Fatalf("NewOllamaClient: %v", err)
	}
	client.SetTools([]ToolDefinition{{
		Name:        "weather.get",
		Description: "Get weather",
		Parameters:  json.RawMessage(`{"type":"object","properties":{"city":{"type":"string"}},"required":["city"]}`),
	}})
	var handled []string
	client.SetToolHandler(func(ctx context.Context, call ToolCall) (string, error) {
		handled = append(handled, call.Name)
		return "sunny", nil
	})

	got, err := client.Chat(context.Background(), Turn{Text: "weather?", Prompt: "weather?"}, nil, nil)
	if err != nil {
		t.Fatalf("Chat: %v", err)
	}
	if got != "It is sunny." {
		t.Errorf("response = %q", got)
	}
	if len(handled) != 1 || handled[0] != "weather.get" {
		t.Errorf("handled tools = %v, want weather.get", handled)
	}
	if len(requests) != 2 {
		t.Fatalf("requests = %d, want 2", len(requests))
	}

	first := requests[0]
	if first.Stream == nil || *first.Stream {
		t.Errorf("tool request stream = %v, want false", first.Stream)
	}
	if len(first.Tools) != 1 || first.Tools[0].Function.Name != "weather_get" {
		t.Fatalf("tools = %+v", first.Tools)
	}
	params := first.Tools[0].Function.Parameters
	if params["type"] != "object" || params["required"] == nil {
		t.Errorf("parameters = %+v", params)
	}

	second := requests[1]
	if len(second.Messages) != 4 {
		t.Fatalf("second request messages = %+v", second.Messages)
	}
	assistant := second.Messages[2]
	if assistant.Role != "assistant" || len(assistant.ToolCalls) != 1 {
		t.Errorf("assistant tool message = %+v", assistant)
	}
	tool := second.Messages[3]
	if tool.Role != "tool" || tool.Content != "sunny" {
		t.Errorf("tool result message = %+v", tool)
	}
}

func TestOllamaHTTPErrorIncludesServerMessage(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		fmt.Fprint(w, `{"error":"model not found"}`)
	}))
	defer srv.Close()

	client, err := NewOllamaClient(srv.URL, "missing", "system")
	if err != nil {
		t.Fatalf("NewOllamaClient: %v", err)
	}
	_, err = client.OneShot(context.Background(), "system", "hi")
	if err == nil || !strings.Contains(err.Error(), "model not found") {
		t.Fatalf("OneShot error = %v, want server message", err)
	}
}

func TestOllamaAuthSignatureMatchesWireProtocol(t *testing.T) {
	_, privateKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	keyBlock, err := ssh.MarshalPrivateKey(privateKey, "")
	if err != nil {
		t.Fatalf("MarshalPrivateKey: %v", err)
	}
	home := t.TempDir()
	if err := os.MkdirAll(filepath.Join(home, ".ollama"), 0o700); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	if err := os.WriteFile(filepath.Join(home, ".ollama", "id_ed25519"), pem.EncodeToMemory(keyBlock), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	t.Setenv("HOME", home)
	t.Setenv("OLLAMA_AUTH", "true")

	authSeen := make(chan string, 1)
	tsSeen := make(chan string, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		authSeen <- r.Header.Get("Authorization")
		tsSeen <- r.URL.Query().Get("ts")
		fmt.Fprintln(w, `{"message":{"role":"assistant","content":"ok"},"done":true}`)
	}))
	defer srv.Close()

	client, err := NewOllamaClient(srv.URL, "test-model", "system")
	if err != nil {
		t.Fatalf("NewOllamaClient: %v", err)
	}
	if _, err := client.OneShot(context.Background(), "system", "hi"); err != nil {
		t.Fatalf("OneShot: %v", err)
	}

	authorization := <-authSeen
	timestamp := <-tsSeen
	if timestamp == "" {
		t.Fatal("ts query parameter missing")
	}
	parts := strings.Split(authorization, ":")
	if len(parts) != 2 {
		t.Fatalf("authorization = %q, want public-key:signature", authorization)
	}
	publicKey, _, _, _, err := ssh.ParseAuthorizedKey([]byte("ssh-ed25519 " + parts[0]))
	if err != nil {
		t.Fatalf("ParseAuthorizedKey: %v", err)
	}
	signatureBlob, err := base64.StdEncoding.DecodeString(parts[1])
	if err != nil {
		t.Fatalf("decode signature: %v", err)
	}
	signature := &ssh.Signature{Format: publicKey.Type(), Blob: signatureBlob}
	challenge := "POST,/api/chat?ts=" + timestamp
	if err := publicKey.Verify([]byte(challenge), signature); err != nil {
		t.Fatalf("signature does not verify for %q: %v", challenge, err)
	}
}

func TestOllamaBareCloudHostDefaultsToHTTPS(t *testing.T) {
	client, err := newOllamaAPIClient("ollama.com")
	if err != nil {
		t.Fatalf("newOllamaAPIClient: %v", err)
	}
	if client.base.Scheme != "https" {
		t.Errorf("scheme = %q, want https", client.base.Scheme)
	}
}
