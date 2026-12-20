package llm

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"
)

const defaultOllamaBaseURL = "http://localhost:11434"

// ollamaAPIClient implements the small slice of Ollama's chat API StreamCore
// uses. Importing the official client pulls in github.com/ollama/ollama, whose
// module-wide server CVEs have no fixed version in the Go vulnerability
// database and therefore make govulncheck fail even though this server never
// runs Ollama's server code.
type ollamaAPIClient struct {
	base *url.URL
	http *http.Client
}

type ollamaMessage struct {
	Role      string           `json:"role"`
	Content   string           `json:"content"`
	ToolCalls []ollamaToolCall `json:"tool_calls,omitempty"`
	ToolName  string           `json:"tool_name,omitempty"`
}

type ollamaTool struct {
	Type     string             `json:"type"`
	Function ollamaToolFunction `json:"function"`
}

type ollamaToolFunction struct {
	Name        string         `json:"name"`
	Description string         `json:"description,omitempty"`
	Parameters  map[string]any `json:"parameters"`
}

type ollamaToolCall struct {
	Function ollamaToolCallFunction `json:"function"`
}

type ollamaToolCallFunction struct {
	Name      string                          `json:"name"`
	Arguments ollamaToolCallFunctionArguments `json:"arguments"`
}

type ollamaToolCallFunctionArguments map[string]any

func (a ollamaToolCallFunctionArguments) MarshalJSON() ([]byte, error) {
	if a == nil {
		return []byte("{}"), nil
	}
	return json.Marshal(map[string]any(a))
}

type ollamaChatRequest struct {
	Model    string          `json:"model"`
	Messages []ollamaMessage `json:"messages"`
	Stream   *bool           `json:"stream,omitempty"`
	Tools    []ollamaTool    `json:"tools,omitempty"`
	Think    any             `json:"think,omitempty"`
}

type ollamaChatResponse struct {
	Message ollamaMessage `json:"message"`
	Done    bool          `json:"done"`
	Error   string        `json:"error,omitempty"`
}

func newOllamaAPIClient(baseURL string) (*ollamaAPIClient, error) {
	if baseURL == defaultOllamaBaseURL {
		if host := strings.TrimSpace(os.Getenv("OLLAMA_HOST")); host != "" {
			baseURL = host
		}
	}
	if !strings.Contains(baseURL, "://") {
		scheme := "http"
		if baseURL == "ollama.com" {
			scheme = "https"
		}
		baseURL = scheme + "://" + baseURL
	}
	parsed, err := url.Parse(baseURL)
	if err != nil {
		return nil, fmt.Errorf("parse ollama base URL: %w", err)
	}
	if parsed.Host == "" || (parsed.Scheme != "http" && parsed.Scheme != "https") {
		return nil, fmt.Errorf("parse ollama base URL: missing http(s) host in %q", baseURL)
	}
	return &ollamaAPIClient{base: parsed, http: http.DefaultClient}, nil
}

func ollamaUseAuth() bool {
	value := os.Getenv("OLLAMA_AUTH")
	if value == "" {
		return false
	}
	enabled, err := strconv.ParseBool(value)
	return err != nil || enabled
}

func signOllamaChallenge(challenge string) (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	privateKeyFile, err := os.ReadFile(filepath.Join(home, ".ollama", "id_ed25519"))
	if err != nil {
		return "", err
	}
	privateKey, err := ssh.ParsePrivateKey(privateKeyFile)
	if err != nil {
		return "", err
	}

	publicKey := ssh.MarshalAuthorizedKey(privateKey.PublicKey())
	parts := bytes.Split(publicKey, []byte(" "))
	if len(parts) < 2 {
		return "", errors.New("malformed Ollama public key")
	}
	signature, err := privateKey.Sign(rand.Reader, []byte(challenge))
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%s:%s", bytes.TrimSpace(parts[1]), base64.StdEncoding.EncodeToString(signature.Blob)), nil
}

func (c *ollamaAPIClient) chat(ctx context.Context, req *ollamaChatRequest, fn func(ollamaChatResponse) error) error {
	body, err := json.Marshal(req)
	if err != nil {
		return fmt.Errorf("encode ollama chat request: %w", err)
	}

	requestPath := "/api/chat"
	requestURL := c.base.JoinPath(requestPath)
	var token string
	if ollamaUseAuth() || c.base.Hostname() == "ollama.com" {
		now := strconv.FormatInt(time.Now().Unix(), 10)
		token, err = signOllamaChallenge(fmt.Sprintf("%s,%s?ts=%s", http.MethodPost, requestPath, now))
		if err != nil {
			return fmt.Errorf("sign ollama chat request: %w", err)
		}
		query := requestURL.Query()
		query.Set("ts", now)
		requestURL.RawQuery = query.Encode()
	}

	request, err := http.NewRequestWithContext(ctx, http.MethodPost, requestURL.String(), bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("create ollama chat request: %w", err)
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Accept", "application/x-ndjson")
	if token != "" {
		request.Header.Set("Authorization", token)
	}

	response, err := c.http.Do(request)
	if err != nil {
		return fmt.Errorf("send ollama chat request: %w", err)
	}
	defer func() { _ = response.Body.Close() }()

	if response.StatusCode >= http.StatusBadRequest {
		body, readErr := io.ReadAll(io.LimitReader(response.Body, 1<<20))
		if readErr != nil {
			return fmt.Errorf("ollama chat status %s; read error response: %w", response.Status, readErr)
		}
		var apiError struct {
			Error string `json:"error"`
		}
		if err := json.Unmarshal(body, &apiError); err == nil && apiError.Error != "" {
			return fmt.Errorf("ollama chat status %s: %s", response.Status, apiError.Error)
		}
		return fmt.Errorf("ollama chat status %s: %s", response.Status, strings.TrimSpace(string(body)))
	}

	scanner := bufio.NewScanner(response.Body)
	scanner.Buffer(make([]byte, 64*1024), 8*1024*1024)
	for scanner.Scan() {
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 {
			continue
		}
		var chunk ollamaChatResponse
		if err := json.Unmarshal(line, &chunk); err != nil {
			return fmt.Errorf("decode ollama chat response: %w", err)
		}
		if chunk.Error != "" {
			return errors.New(chunk.Error)
		}
		if err := fn(chunk); err != nil {
			return err
		}
		if chunk.Done {
			return nil
		}
	}
	if err := scanner.Err(); err != nil {
		return fmt.Errorf("read ollama chat response: %w", err)
	}
	return nil
}
