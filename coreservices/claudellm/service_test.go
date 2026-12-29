/*
Copyright (c) 2023-2026 Microbus LLC and various contributors

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

	http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package claudellm

import (
	"bufio"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"

	"github.com/microbus-io/dwarf/workflow"
	"github.com/microbus-io/errors"
	"github.com/microbus-io/fabric/application"
	"github.com/microbus-io/fabric/connector"
	"github.com/microbus-io/fabric/frame"
	"github.com/microbus-io/fabric/pub"
	"github.com/microbus-io/fabric/sub"
	"github.com/microbus-io/testarossa"

	"github.com/microbus-io/fabric/coreservices/claudellm/claudellmapi"
	"github.com/microbus-io/fabric/coreservices/httpegress"
	"github.com/microbus-io/fabric/coreservices/llm/llmapi"
)

var (
	_ context.Context
	_ io.Reader
	_ *http.Request
	_ *testing.T
	_ jwt.MapClaims
	_ application.Application
	_ connector.Connector
	_ frame.Frame
	_ pub.Option
	_ sub.Option
	_ *workflow.Flow
	_ testarossa.Asserter
	_ claudellmapi.Client
	_ llmapi.Message
	_ strings.Builder
	_ bufio.Reader
	_ httpegress.Mock
)

// MARKER: Turn

func TestClaudeLLM_Turn(t *testing.T) { // MARKER: Turn
	t.Parallel()
	ctx := t.Context()

	svc := NewService()
	httpEgressMock := httpegress.NewMock()

	tester := connector.New("tester.client")
	client := claudellmapi.NewClient(tester)

	app := application.New()
	app.Add(svc, httpEgressMock, tester)
	app.RunInTest(t)

	svc.SetAPIKey("test-key")

	t.Run("text_response", func(t *testing.T) {
		assert := testarossa.For(t)

		httpEgressMock.MockMakeRequest(func(w http.ResponseWriter, r *http.Request) (err error) {
			req, _ := http.ReadRequest(bufio.NewReader(r.Body))
			if strings.Contains(req.URL.String(), "/v1/messages") {
				w.Header().Set("Content-Type", "application/json")
				w.Write([]byte(`{"content":[{"type":"text","text":"Hello from Claude!"}],"stop_reason":"end_turn","model":"claude-haiku-4-5","usage":{"input_tokens":10,"output_tokens":5}}`))
			} else {
				w.WriteHeader(http.StatusNotFound)
			}
			return nil
		})
		defer httpEgressMock.MockMakeRequest(nil)

		items := []llmapi.Item{llmapi.NewMessage("user", "Hello").AsItem()}
		out, stopReason, usage, err := client.Turn(ctx, "claude-haiku-4-5", items, nil, nil)
		if assert.NoError(err) {
			assert.Expect(llmapi.LastAssistantMessage(out), "Hello from Claude!")
			assert.Expect(len(toolCalls(out)), 0)
			assert.Expect(stopReason, llmapi.StopReasonEndTurn)
			assert.Expect(usage.InputTokens, 10)
			assert.Expect(usage.OutputTokens, 5)
			assert.Expect(usage.Turns, 1)
		}
	})

	// Half of a surrogate pair, as a model can write when its output splits an emoji, is replaced rather than refused
	t.Run("invalid_utf8", func(t *testing.T) {
		assert := testarossa.For(t)

		httpEgressMock.MockMakeRequest(func(w http.ResponseWriter, r *http.Request) (err error) {
			req, _ := http.ReadRequest(bufio.NewReader(r.Body))
			if strings.Contains(req.URL.String(), "/v1/messages") {
				w.Header().Set("Content-Type", "application/json")
				w.Write([]byte(`{"content":[{"type":"text","text":"Hello \ud83d"}],"stop_reason":"end_turn","model":"claude-haiku-4-5","usage":{"input_tokens":10,"output_tokens":5}}`))
			} else {
				w.WriteHeader(http.StatusNotFound)
			}
			return nil
		})
		defer httpEgressMock.MockMakeRequest(nil)

		items := []llmapi.Item{llmapi.NewMessage("user", "Hello").AsItem()}
		out, stopReason, usage, err := client.Turn(ctx, "claude-haiku-4-5", items, nil, nil)
		if assert.NoError(err) {
			assert.Expect(llmapi.LastAssistantMessage(out), "Hello \uFFFD")
			assert.Expect(len(toolCalls(out)), 0)
			assert.Expect(stopReason, llmapi.StopReasonEndTurn)
			assert.Expect(usage.InputTokens, 10)
			assert.Expect(usage.OutputTokens, 5)
			assert.Expect(usage.Turns, 1)
		}
	})

	t.Run("tool_calling", func(t *testing.T) {
		assert := testarossa.For(t)

		httpEgressMock.MockMakeRequest(func(w http.ResponseWriter, r *http.Request) (err error) {
			req, _ := http.ReadRequest(bufio.NewReader(r.Body))
			if strings.Contains(req.URL.String(), "/v1/messages") {
				w.Header().Set("Content-Type", "application/json")
				w.Write([]byte(`{"content":[{"type":"tool_use","id":"toolu_1","name":"Arithmetic","input":{"x":3,"op":"+","y":5}}],"stop_reason":"tool_use","model":"claude-haiku-4-5","usage":{"input_tokens":15,"output_tokens":8}}`))
			} else {
				w.WriteHeader(http.StatusNotFound)
			}
			return nil
		})
		defer httpEgressMock.MockMakeRequest(nil)

		items := []llmapi.Item{llmapi.NewMessage("user", "What is 3 + 5?").AsItem()}
		out, stopReason, _, err := client.Turn(ctx, "claude-haiku-4-5", items, nil, nil)
		if assert.NoError(err) {
			calls := toolCalls(out)
			assert.Expect(len(calls), 1)
			assert.Expect(calls[0].Name, "Arithmetic")
			assert.Expect(stopReason, llmapi.StopReasonToolUse)
		}
	})
}

// TestClaudeLLM_RealTurn exercises the real Anthropic Messages API end-to-end through the live HTTP
// egress proxy. It is skipped by default; drop an API key into realAPIKey and remove the skip to run
// it against production.
func TestClaudeLLM_RealTurn(t *testing.T) {
	const realAPIKey = ""
	if realAPIKey == "" {
		t.Skip("set realAPIKey to run against the live Anthropic Messages API")
	}
	const realModel = "claude-haiku-4-5"

	t.Parallel()
	ctx := t.Context()

	svc := NewService()
	tester := connector.New("tester.client")
	client := claudellmapi.NewClient(tester)

	app := application.New()
	app.Add(svc, httpegress.NewService(), tester)
	app.RunInTest(t)

	svc.SetAPIKey(realAPIKey)

	t.Run("text_response", func(t *testing.T) {
		assert := testarossa.For(t)

		items := []llmapi.Item{
			llmapi.NewMessage("system", "You are a terse assistant. Answer in one word.").AsItem(),
			llmapi.NewMessage("user", "What is the capital of France?").AsItem(),
		}
		out, stopReason, usage, err := client.Turn(ctx, realModel, items, nil, nil)
		if assert.NoError(err) {
			assert.True(strings.Contains(strings.ToLower(llmapi.LastAssistantMessage(out)), "paris"))
			assert.Expect(len(toolCalls(out)), 0)
			assert.Expect(stopReason, llmapi.StopReasonEndTurn)
			assert.True(usage.InputTokens > 0)
			assert.True(usage.OutputTokens > 0)
			assert.Expect(usage.Turns, 1)
		}
	})

	t.Run("tool_calling", func(t *testing.T) {
		assert := testarossa.For(t)

		tools := []llmapi.Tool{{
			Name:        "Arithmetic",
			Description: "Computes the result of an arithmetic operation.",
			InputSchema: jsontext.Value(`{"type":"object","properties":{"x":{"type":"number"},"op":{"type":"string"},"y":{"type":"number"}},"required":["x","op","y"]}`),
		}}
		items := []llmapi.Item{llmapi.NewMessage("user", "Use the Arithmetic tool to compute 10 - 3.").AsItem()}
		out, stopReason, _, err := client.Turn(ctx, realModel, items, tools, nil)
		if assert.NoError(err) {
			assert.Expect(stopReason, llmapi.StopReasonToolUse)
			calls := toolCalls(out)
			if assert.True(len(calls) > 0) {
				assert.Expect(calls[0].Name, "Arithmetic")

				// Round-trip: append the assistant turn items verbatim, then the tool result, and
				// confirm the tool_use / tool_result blocks thread through correctly.
				items = append(items, out...)
				items = append(items, llmapi.NewToolResult(calls[0].ID, `{"result":7}`).AsItem())
				out, stopReason, _, err = client.Turn(ctx, realModel, items, tools, nil)
				if assert.NoError(err) {
					assert.Expect(stopReason, llmapi.StopReasonEndTurn)
					assert.True(strings.Contains(llmapi.LastAssistantMessage(out), "7"))
				}
			}
		}
	})
}

func TestClaudeLLM_RefreshModels(t *testing.T) { // MARKER: RefreshModels
	t.Parallel()
	ctx := t.Context()
	_ = ctx

	// Initialize the microservice under test
	svc := NewService()

	// Run the testing app
	app := application.New()
	app.Add(
		// HINT: Add microservices or mocks required for this test
		svc,
	)
	app.RunInTest(t)

	/*
		HINT: Fill in test cases using the following pattern

		t.Run("test_case_name", func(t *testing.T) {
			assert := testarossa.For(t)

			err := svc.RefreshModels(ctx)
			assert.NoError(err)
		})
	*/
}

func TestClaudeLLM_OnResolveProvider(t *testing.T) { // MARKER: OnResolveProvider
	t.Parallel()
	ctx := t.Context()
	_ = ctx

	// Initialize the microservice under test
	svc := NewService()

	// Initialize the testers
	tester := connector.New("tester.client")
	trigger := llmapi.NewMulticastTrigger(tester)
	_ = trigger

	// Run the testing app
	app := application.New()
	app.Add(
		// HINT: Add microservices or mocks required for this test
		svc,
		tester,
	)
	app.RunInTest(t)

	/*
		HINT: Fill in test cases using the following pattern

		t.Run("test_case_name", func(t *testing.T) {
			assert := testarossa.For(t)

			for e := range trigger.OnResolveProvider(ctx, model) {
				ok, err := e.Get()
				if frame.Of(e.HTTPResponse).FromHost() == svc.Hostname() {
					assert.Expect(
						ok, expectedOk,
						err, nil,
					)
				}
			}
		})
	*/
}

// TestClaudeLLM_RefusedKey checks that a refusal of the API key is not reported as the fault of the caller, and that the
// message of the API is kept as it is, a % sign included.
func TestClaudeLLM_RefusedKey(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	svc := NewService()
	httpEgressMock := httpegress.NewMock()
	tester := connector.New("tester.client")
	client := claudellmapi.NewClient(tester)
	app := application.New()
	app.Add(svc, httpEgressMock, tester)
	app.RunInTest(t)
	svc.SetAPIKey("test-key")

	const message = "message of the API, 100% %s"
	const body = `{"error":{"message":"` + message + `"}}`
	for _, tc := range []struct {
		status   int
		body     string
		expected int
	}{
		{http.StatusUnauthorized, body, http.StatusBadGateway},
		{http.StatusPaymentRequired, body, http.StatusBadGateway},
		{http.StatusForbidden, body, http.StatusBadGateway},
		{http.StatusProxyAuthRequired, body, http.StatusBadGateway},
		{http.StatusBadRequest, body, http.StatusBadRequest},
		{http.StatusNotFound, body, http.StatusNotFound},
	} {
		httpEgressMock.MockMakeRequest(func(w http.ResponseWriter, r *http.Request) (err error) {
			w.WriteHeader(tc.status)
			w.Write([]byte(tc.body))
			return nil
		})
		items := []llmapi.Item{llmapi.NewMessage("user", "Hi").AsItem()}
		_, _, _, err := client.Turn(t.Context(), "claude-haiku-4-5", items, nil, nil)
		if assert.Error(err) {
			assert.Equal(tc.expected, errors.StatusCode(err), "status %d", tc.status)
			if tc.body == body {
				assert.Equal(message, err.Error())
			}
			_, retryable := errors.Convert(err).Properties["retryAfter"]
			assert.False(retryable)
		}
	}
}

// TestClaudeLLM_Attachments checks the form in which the attachments of a message are sent, and those that are refused.
func TestClaudeLLM_Attachments(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	svc := NewService()
	httpEgressMock := httpegress.NewMock()
	tester := connector.New("tester.client")
	client := claudellmapi.NewClient(tester)
	app := application.New()
	app.Add(svc, httpEgressMock, tester)
	app.RunInTest(t)
	svc.SetAPIKey("test-key")

	var sent string
	httpEgressMock.MockMakeRequest(func(w http.ResponseWriter, r *http.Request) (err error) {
		req, _ := http.ReadRequest(bufio.NewReader(r.Body))
		var body struct {
			Messages []struct {
				Content jsontext.Value `json:"content"`
			} `json:"messages"`
		}
		json.UnmarshalRead(req.Body, &body)
		sent = string(body.Messages[0].Content)
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn","model":"claude-haiku-4-5"}`))
		return nil
	})
	turn := func(role string, text string, attachments ...llmapi.Attachment) error {
		sent = ""
		items := []llmapi.Item{{
			Message: &llmapi.Message{
				Role:        role,
				Content:     text,
				Attachments: attachments,
			},
		}}
		_, _, _, err := client.Turn(t.Context(), "claude-haiku-4-5", items, nil, nil)
		return err
	}
	for _, tc := range []struct {
		attachment llmapi.Attachment
		expected   string
	}{
		{llmapi.Attachment{MediaType: "image/png", Data: []byte("\x89PNG")},
			`[{"type":"image","source":{"type":"base64","media_type":"image/png","data":"iVBORw=="},"cache_control":{"type":"ephemeral"}}]`},
		{llmapi.Attachment{MediaType: "image/png", URI: "https://x/y.png"},
			`[{"type":"image","source":{"type":"url","url":"https://x/y.png"},"cache_control":{"type":"ephemeral"}}]`},
		{llmapi.Attachment{MediaType: "application/pdf", Data: []byte("\x89PNG")},
			`[{"type":"document","source":{"type":"base64","media_type":"application/pdf","data":"iVBORw=="},"cache_control":{"type":"ephemeral"}}]`},
		{llmapi.Attachment{MediaType: "application/pdf", URI: "https://x/y.pdf"},
			`[{"type":"document","source":{"type":"url","url":"https://x/y.pdf"},"cache_control":{"type":"ephemeral"}}]`},
		{llmapi.Attachment{MediaType: "text/csv; charset=utf-8", Data: []byte("a,b")},
			`[{"type":"document","source":{"type":"text","media_type":"text/plain","data":"a,b"},"cache_control":{"type":"ephemeral"}}]`},
	} {
		err := turn("user", "", tc.attachment)
		assert.NoError(err, tc.attachment.MediaType)
		assert.Equal(tc.expected, sent)
	}
	// The text comes last
	err := turn("user", "Look", llmapi.Attachment{MediaType: "image/png", URI: "https://x/1"}, llmapi.Attachment{MediaType: "image/png", URI: "https://x/2"})
	assert.NoError(err)
	assert.Equal(`[{"type":"image","source":{"type":"url","url":"https://x/1"}},{"type":"image","source":{"type":"url","url":"https://x/2"}},`+
		`{"type":"text","text":"Look","cache_control":{"type":"ephemeral"}}]`, sent)

	for _, attachment := range []llmapi.Attachment{
		{MediaType: "audio/mpeg", Data: []byte("ID3")},
		{MediaType: "text/csv; charset=iso-8859-1", Data: []byte("caf\xe9")},
		{MediaType: "application/zip", Data: []byte("PK")},
		{MediaType: "text/plain", URI: "https://x/y.txt"},
		{MediaType: "image/png"},
		{Data: []byte("x")},
	} {
		err := turn("user", "Look", attachment)
		assert.Equal(http.StatusBadRequest, errors.StatusCode(err), attachment.MediaType)
		assert.Equal("", sent)
	}
	for _, role := range []string{"system", "assistant"} {
		err := turn(role, "Look", llmapi.Attachment{MediaType: "image/png", Data: []byte("\x89PNG")})
		assert.Equal(http.StatusBadRequest, errors.StatusCode(err), role)
	}
}

// TestClaudeLLM_ToolResultAttachments checks the form in which the attachments of a tool's result are sent, and that the model is
// told of those that are not.
func TestClaudeLLM_ToolResultAttachments(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	svc := NewService()
	httpEgressMock := httpegress.NewMock()
	tester := connector.New("tester.client")
	client := claudellmapi.NewClient(tester)
	app := application.New()
	app.Add(svc, httpEgressMock, tester)
	app.RunInTest(t)
	svc.SetAPIKey("test-key")

	var sent string
	httpEgressMock.MockMakeRequest(func(w http.ResponseWriter, r *http.Request) (err error) {
		req, _ := http.ReadRequest(bufio.NewReader(r.Body))
		body, _ := io.ReadAll(req.Body)
		sent = string(body)
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn","model":"claude-haiku-4-5"}`))
		return nil
	})
	items := []llmapi.Item{
		llmapi.NewMessage("user", "Look").AsItem(),
		llmapi.ToolCall{ID: "1", Name: "look", Arguments: jsontext.Value("{}")}.AsItem(),
		llmapi.ToolResult{
			CallID: "1",
			Output: "T",
			Attachments: []llmapi.Attachment{
				{Name: "cover", MediaType: "image/png", Data: []byte("\x89PNG")},
				{MediaType: "application/pdf", Data: []byte("PDF")},
				{Name: "voice", MediaType: "audio/wav", Data: []byte("WAV")},
				{Name: "zip", MediaType: "application/zip", Data: []byte("PK")},
				{Name: "unknown", Data: []byte("?")},
				{Name: "photo", MediaType: "image/png", URI: "https://x/y.png"},
				{Name: "page", MediaType: "text/html", URI: "https://x"},
			},
		}.AsItem(),
	}
	_, _, _, err := client.Turn(t.Context(), "claude-haiku-4-5", items, nil, nil)
	assert.NoError(err)
	assert.Contains(sent, `"content":[{"type":"text","text":"T"},{"type":"text","text":"cover:"},{"type":"image","source":{"type":"base64","media_type":"image/png","data":"iVBORw=="}},{"type":"document","source":{"type":"base64","media_type":"application/pdf","data":"UERG"}},{"type":"text","text":"voice: audio/wav, not shown"},{"type":"text","text":"zip: application/zip, not shown"},{"type":"text","text":"unknown: attachment, not shown"},{"type":"text","text":"photo:"},{"type":"image","source":{"type":"url","url":"https://x/y.png"}},{"type":"text","text":"page: text/html at https://x"}]`)
}

// TestClaudeLLM_RetryAfter checks that the wait that a rate limit asks for is there for the code that retries, and for a client.
func TestClaudeLLM_RetryAfter(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	svc := NewService()
	httpEgressMock := httpegress.NewMock()
	tester := connector.New("tester.client")
	client := claudellmapi.NewClient(tester)
	app := application.New()
	app.Add(svc, httpEgressMock, tester)
	app.RunInTest(t)
	svc.SetAPIKey("test-key")

	calls := 0
	httpEgressMock.MockMakeRequest(func(w http.ResponseWriter, r *http.Request) (err error) {
		calls++
		w.Header().Set("Retry-After", "30")
		w.WriteHeader(http.StatusTooManyRequests)
		w.Write([]byte(`{"error":{"type":"rate_limit_error","message":"slow down"}}`))
		return nil
	})
	items := []llmapi.Item{llmapi.NewMessage("user", "Hi").AsItem()}
	for range 2 { // The second is refused without a call
		_, _, _, err := client.Turn(t.Context(), "claude-haiku-4-5", items, nil, nil)
		if assert.Error(err) {
			_, retryable := llmapi.RetryAfter(err)
			assert.True(retryable)
			properties := errors.Convert(err).Properties
			assert.NotNil(properties["retryAfter"])
			assert.Equal(properties["retryAfter"], properties["retryAfter!"])
		}
	}
	assert.Equal(1, calls)
}

// TestClaudeLLM_CacheBreakpoints checks that the first breakpoint covers both the tools and the system prompt, which comes
// after them in the prefix that the API caches.
func TestClaudeLLM_CacheBreakpoints(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	svc := NewService()
	httpEgressMock := httpegress.NewMock()
	tester := connector.New("tester.client")
	client := claudellmapi.NewClient(tester)
	app := application.New()
	app.Add(svc, httpEgressMock, tester)
	app.RunInTest(t)
	svc.SetAPIKey("test-key")

	var sent claudeRequest
	httpEgressMock.MockMakeRequest(func(w http.ResponseWriter, r *http.Request) (err error) {
		req, _ := http.ReadRequest(bufio.NewReader(r.Body))
		sent = claudeRequest{}
		err = json.UnmarshalRead(req.Body, &sent)
		assert.NoError(err)
		w.Write([]byte(`{"content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn"}`))
		return nil
	})
	system := llmapi.NewMessage("system", "Be brief").AsItem()
	user := llmapi.NewMessage("user", "Hi").AsItem()
	tools := []llmapi.Tool{
		{Name: "b", InputSchema: jsontext.Value("{}")},
		{Name: "a", InputSchema: jsontext.Value("{}")},
	}

	_, _, _, err := client.Turn(t.Context(), "claude-haiku-4-5", []llmapi.Item{system, user}, tools, nil)
	assert.NoError(err)
	if assert.Len(sent.System, 1) && assert.Len(sent.Tools, 2) {
		assert.NotNil(sent.System[0].CacheControl)
		assert.Nil(sent.Tools[1].CacheControl)
		assert.NotNil(sent.Messages[0].Content[0].CacheControl)
	}

	_, _, _, err = client.Turn(t.Context(), "claude-haiku-4-5", []llmapi.Item{user}, tools, nil)
	assert.NoError(err)
	if assert.Len(sent.Tools, 2) {
		assert.Nil(sent.Tools[0].CacheControl)
		assert.NotNil(sent.Tools[1].CacheControl)
	}
}

// TestClaudeLLM_Stop checks the reason that a turn stopped, and how many of its tokens went to thinking.
func TestClaudeLLM_Stop(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	svc := NewService()
	httpEgressMock := httpegress.NewMock()
	tester := connector.New("tester.client")
	client := claudellmapi.NewClient(tester)
	app := application.New()
	app.Add(svc, httpEgressMock, tester)
	app.RunInTest(t)
	svc.SetAPIKey("test-key")

	items := []llmapi.Item{llmapi.NewMessage("user", "Hi").AsItem()}
	for native, normalized := range map[string]string{
		"max_tokens":                    llmapi.StopReasonMaxTokens,
		"model_context_window_exceeded": llmapi.StopReasonMaxTokens,
		"refusal":                       llmapi.StopReasonRefusal,
		"pause_turn":                    llmapi.StopReasonPauseTurn,
		"something_new":                 llmapi.StopReasonUnknown,
	} {
		httpEgressMock.MockMakeRequest(func(w http.ResponseWriter, r *http.Request) (err error) {
			w.Write([]byte(`{"content":[],"stop_reason":"` + native + `","usage":{"output_tokens":505,"output_tokens_details":{"thinking_tokens":163}}}`))
			return nil
		})
		_, stopReason, usage, err := client.Turn(t.Context(), "claude-haiku-4-5", items, nil, nil)
		if assert.NoError(err) {
			assert.Equal(normalized, stopReason, native)
			assert.Equal(505, usage.OutputTokens)
			assert.Equal(163, usage.ReasoningTokens)
		}
	}
}

// TestClaudeLLM_UnsendableItems checks that what the API would refuse in the history does not fail the conversation.
func TestClaudeLLM_UnsendableItems(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	svc := NewService()
	httpEgressMock := httpegress.NewMock()
	tester := connector.New("tester.client")
	client := claudellmapi.NewClient(tester)
	app := application.New()
	app.Add(svc, httpEgressMock, tester)
	app.RunInTest(t)
	svc.SetAPIKey("test-key")

	var sent claudeRequest
	httpEgressMock.MockMakeRequest(func(w http.ResponseWriter, r *http.Request) (err error) {
		req, _ := http.ReadRequest(bufio.NewReader(r.Body))
		err = json.UnmarshalRead(req.Body, &sent)
		assert.NoError(err)
		w.Write([]byte(`{"content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn"}`))
		return nil
	})
	items := []llmapi.Item{
		llmapi.NewMessage("user", "").AsItem(),
		llmapi.NewMessage("user", "Go").AsItem(),
		llmapi.ToolCall{ID: "1", Name: "a"}.AsItem(),
		llmapi.ToolCall{ID: "2", Name: "b", Arguments: llmapi.ToolArguments(`{"x":`)}.AsItem(),
		llmapi.ToolCall{ID: "3", Name: "c", Arguments: jsontext.Value(`{"x":1}`)}.AsItem(),
		llmapi.NewToolResult("1", "").AsItem(),
		llmapi.NewToolResult("2", "invalid").AsItem(),
		llmapi.NewToolResult("3", "ok").AsItem(),
	}
	_, _, _, err := client.Turn(t.Context(), "claude-haiku-4-5", items, nil, nil)
	assert.NoError(err)
	if assert.Len(sent.Messages, 3) && assert.Len(sent.Messages[1].Content, 3) {
		assert.Equal("Go", sent.Messages[0].Content[0].Text)
		assert.Equal("{}", string(sent.Messages[1].Content[0].Input))
		assert.Equal("{}", string(sent.Messages[1].Content[1].Input))
		assert.Equal(`{"x":1}`, string(sent.Messages[1].Content[2].Input))
	}
}

// TestClaudeLLM_Overload checks that an overload of the API is retried, unless the API says not to.
func TestClaudeLLM_Overload(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	svc := NewService()
	httpEgressMock := httpegress.NewMock()
	tester := connector.New("tester.client")
	client := claudellmapi.NewClient(tester)
	app := application.New()
	app.Add(svc, httpEgressMock, tester)
	app.RunInTest(t)
	svc.SetAPIKey("test-key")

	items := []llmapi.Item{llmapi.NewMessage("user", "Hi").AsItem()}
	for i, tc := range []struct {
		status    int
		header    string
		value     string
		body      string
		wait      time.Duration
		retryable bool
	}{
		{529, "", "", `{"error":{"type":"overloaded_error","message":"Overloaded"}}`, 5 * time.Second, true},
		{503, "", "", `{"error":{"type":"overloaded_error","message":"Overloaded"}}`, 5 * time.Second, true},
		{529, "Retry-After", "30", `{"error":{"type":"overloaded_error","message":"Overloaded"}}`, 30 * time.Second, true},
		{529, "X-Should-Retry", "false", `{"error":{"type":"overloaded_error","message":"Overloaded"}}`, 0, false},
		{429, "", "", `{"error":{"type":"rate_limit_error","message":"You have reached your API usage limits"}}`, 0, false},
		{500, "", "", `{"error":{"type":"api_error","message":"Internal"}}`, 0, false},
	} {
		httpEgressMock.MockMakeRequest(func(w http.ResponseWriter, r *http.Request) (err error) {
			if tc.header != "" {
				w.Header().Set(tc.header, tc.value)
			}
			w.WriteHeader(tc.status)
			w.Write([]byte(tc.body))
			return nil
		})
		// A retryable error blocks its model, so each case has one of its own
		_, _, _, err := client.Turn(t.Context(), "claude-x"+strconv.Itoa(i), items, nil, nil)
		if assert.Error(err) {
			wait, retryable := llmapi.RetryAfter(err)
			assert.Equal(tc.retryable, retryable, i)
			assert.Equal(tc.wait, wait, i)
			assert.Equal(tc.status, errors.StatusCode(err))
		}
	}
}

// TestClaudeLLM_Options checks that the options of a turn are sent, that the limit of the model is the default one, and that
// the tokens that were cached are reported.
func TestClaudeLLM_Options(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	svc := NewService()
	httpEgressMock := httpegress.NewMock()
	tester := connector.New("tester.client")
	client := claudellmapi.NewClient(tester)
	app := application.New()
	app.Add(svc, httpEgressMock, tester)
	app.RunInTest(t)
	svc.SetAPIKey("test-key")

	reply := ""
	var sent string
	httpEgressMock.MockMakeRequest(func(w http.ResponseWriter, r *http.Request) (err error) {
		req, _ := http.ReadRequest(bufio.NewReader(r.Body))
		body, _ := io.ReadAll(req.Body)
		sent = string(body)
		w.Write([]byte(reply))
		return nil
	})
	items := []llmapi.Item{llmapi.NewMessage("user", "Hi").AsItem()}
	reply = `{"data":[{"id":"claude-haiku-4-5","created_at":"2025-10-01T00:00:00Z","max_tokens":64000}]}`
	err := svc.RefreshModels(t.Context())
	assert.NoError(err)

	reply = `{"content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn","usage":{"input_tokens":1,"output_tokens":2,"cache_read_input_tokens":3,"cache_creation_input_tokens":4}}`
	_, _, usage, err := client.Turn(t.Context(), "claude-haiku-4-5", items, nil, nil)
	assert.NoError(err)
	assert.Contains(sent, `"max_tokens":64000`)
	assert.NotContains(sent, `"output_config"`)
	assert.Equal(1, usage.InputTokens)
	assert.Equal(3, usage.CacheReadTokens)
	assert.Equal(4, usage.CacheWriteTokens)

	_, _, _, err = client.Turn(t.Context(), "claude-haiku-4-5", items, nil, &llmapi.TurnOptions{MaxTokens: 100, Effort: "low"})
	assert.NoError(err)
	assert.Contains(sent, `"max_tokens":100`)
	assert.Contains(sent, `"output_config":{"effort":"low"}`)
}

// toolCalls returns the tool calls among the items of a turn.
func toolCalls(items []llmapi.Item) (calls []llmapi.ToolCall) {
	for _, item := range items {
		if item.ToolCall != nil {
			calls = append(calls, *item.ToolCall)
		}
	}
	return calls
}
