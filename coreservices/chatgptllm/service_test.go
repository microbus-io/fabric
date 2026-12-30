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

package chatgptllm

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

	"github.com/microbus-io/fabric/coreservices/chatgptllm/chatgptllmapi"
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
	_ chatgptllmapi.Client
	_ llmapi.Message
	_ bufio.Reader
	_ strings.Builder
	_ httpegress.Mock
)

// MARKER: Turn

func TestChatGPTLLM_Turn(t *testing.T) { // MARKER: Turn
	t.Parallel()
	ctx := t.Context()

	svc := NewService()
	httpEgressMock := httpegress.NewMock()

	tester := connector.New("tester.client")
	client := chatgptllmapi.NewClient(tester)

	app := application.New()
	app.Add(svc, httpEgressMock, tester)
	app.RunInTest(t)

	svc.SetAPIKey("test-key")

	t.Run("text_response", func(t *testing.T) {
		assert := testarossa.For(t)

		httpEgressMock.MockMakeRequest(func(w http.ResponseWriter, r *http.Request) (err error) {
			req, _ := http.ReadRequest(bufio.NewReader(r.Body))
			if strings.Contains(req.URL.String(), "/v1/responses") {
				w.Header().Set("Content-Type", "application/json")
				w.Write([]byte(`{"output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"Hello from OpenAI!"}]}],"status":"completed","model":"gpt-4o","usage":{"input_tokens":10,"output_tokens":5}}`))
			} else {
				w.WriteHeader(http.StatusNotFound)
			}
			return nil
		})
		defer httpEgressMock.MockMakeRequest(nil)

		items := []llmapi.Item{llmapi.NewMessage("user", "Hello").AsItem()}
		out, stopReason, usage, err := client.Turn(ctx, "gpt-5.4-mini", items, nil, nil)
		if assert.NoError(err) {
			assert.Expect(llmapi.LastAssistantMessage(out), "Hello from OpenAI!")
			assert.Expect(len(toolCalls(out)), 0)
			assert.Expect(stopReason, llmapi.StopReasonEndTurn)
			assert.Expect(usage.OutputTokens, 5)
			assert.Expect(usage.Turns, 1)
		}
	})

	// Half of a surrogate pair, as a model can write when its output splits an emoji, is replaced rather than refused
	t.Run("invalid_utf8", func(t *testing.T) {
		assert := testarossa.For(t)

		httpEgressMock.MockMakeRequest(func(w http.ResponseWriter, r *http.Request) (err error) {
			req, _ := http.ReadRequest(bufio.NewReader(r.Body))
			if strings.Contains(req.URL.String(), "/v1/responses") {
				w.Header().Set("Content-Type", "application/json")
				w.Write([]byte(`{"output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"Hello \ud83d"}]}],"status":"completed","model":"gpt-4o","usage":{"input_tokens":10,"output_tokens":5}}`))
			} else {
				w.WriteHeader(http.StatusNotFound)
			}
			return nil
		})
		defer httpEgressMock.MockMakeRequest(nil)

		items := []llmapi.Item{llmapi.NewMessage("user", "Hello").AsItem()}
		out, stopReason, usage, err := client.Turn(ctx, "gpt-5.4-mini", items, nil, nil)
		if assert.NoError(err) {
			assert.Expect(llmapi.LastAssistantMessage(out), "Hello \uFFFD")
			assert.Expect(len(toolCalls(out)), 0)
			assert.Expect(stopReason, llmapi.StopReasonEndTurn)
			assert.Expect(usage.OutputTokens, 5)
			assert.Expect(usage.Turns, 1)
		}
	})

	t.Run("tool_calling", func(t *testing.T) {
		assert := testarossa.For(t)

		httpEgressMock.MockMakeRequest(func(w http.ResponseWriter, r *http.Request) (err error) {
			req, _ := http.ReadRequest(bufio.NewReader(r.Body))
			if strings.Contains(req.URL.String(), "/v1/responses") {
				w.Header().Set("Content-Type", "application/json")
				w.Write([]byte(`{"output":[{"type":"function_call","call_id":"call_1","name":"Arithmetic","arguments":"{\"x\":10,\"op\":\"-\",\"y\":3}"}],"status":"completed","model":"gpt-4o","usage":{"input_tokens":15,"output_tokens":8}}`))
			} else {
				w.WriteHeader(http.StatusNotFound)
			}
			return nil
		})
		defer httpEgressMock.MockMakeRequest(nil)

		items := []llmapi.Item{llmapi.NewMessage("user", "What is 10 - 3?").AsItem()}
		out, stopReason, _, err := client.Turn(ctx, "gpt-5.4-mini", items, nil, nil)
		if assert.NoError(err) {
			calls := toolCalls(out)
			assert.Expect(len(calls), 1)
			assert.Expect(calls[0].Name, "Arithmetic")
			assert.Expect(stopReason, llmapi.StopReasonToolUse)
		}
	})
}

// TestChatGPTLLM_RealTurn exercises the real OpenAI Responses API end-to-end through the live HTTP
// egress proxy. It is skipped by default; drop an API key into realAPIKey and remove the skip to run
// it against production.
func TestChatGPTLLM_RealTurn(t *testing.T) {
	const realAPIKey = ""
	if realAPIKey == "" {
		t.Skip("set realAPIKey to run against the live OpenAI Responses API")
	}
	const realModel = "gpt-4o-mini"
	const realReasoningModel = "o4-mini"

	t.Parallel()
	ctx := t.Context()

	svc := NewService()
	tester := connector.New("tester.client")
	client := chatgptllmapi.NewClient(tester)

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
			}

			// Round-trip: append the assistant turn items verbatim, then the tool result, and confirm
			// the function_call / function_call_output items thread through correctly.
			items = append(items, out...)
			items = append(items, llmapi.NewToolResult(calls[0].ID, `{"result":7}`).AsItem())
			out, stopReason, _, err = client.Turn(ctx, realModel, items, tools, nil)
			if assert.NoError(err) {
				assert.Expect(stopReason, llmapi.StopReasonEndTurn)
				assert.True(strings.Contains(llmapi.LastAssistantMessage(out), "7"))
			}
		}
	})

	t.Run("reasoning_replay", func(t *testing.T) {
		assert := testarossa.For(t)

		tools := []llmapi.Tool{{
			Name:        "Arithmetic",
			Description: "Computes the result of an arithmetic operation.",
			InputSchema: jsontext.Value(`{"type":"object","properties":{"x":{"type":"number"},"op":{"type":"string"},"y":{"type":"number"}},"required":["x","op","y"]}`),
		}}
		items := []llmapi.Item{llmapi.NewMessage("user", "Use the Arithmetic tool to compute 12 * 9, then state the result.").AsItem()}
		out, _, usage, err := client.Turn(ctx, realReasoningModel, items, tools, nil)
		if assert.NoError(err) {
			// A reasoning model should have emitted at least one reasoning item carrying an id/encrypted
			// payload, and billed thinking tokens.
			var reasoningItems int
			for _, it := range out {
				if it.Type() == llmapi.ItemReasoning {
					reasoningItems++
				}
			}
			assert.True(reasoningItems > 0)
			assert.True(usage.ReasoningTokens > 0)

			// Echo the assistant turn (reasoning items included) back with the tool result. If the
			// reasoning items are replayed correctly the model accepts them and continues.
			calls := toolCalls(out)
			if assert.True(len(calls) > 0) {
				items = append(items, out...)
				items = append(items, llmapi.NewToolResult(calls[0].ID, `{"result":108}`).AsItem())
				out, _, _, err = client.Turn(ctx, realReasoningModel, items, tools, nil)
				if assert.NoError(err) {
					assert.True(strings.Contains(llmapi.LastAssistantMessage(out), "108"))
				}
			}
		}
	})
}

func TestChatGPTLLM_RefreshModels(t *testing.T) { // MARKER: RefreshModels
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

func TestChatGPTLLM_OnResolveProvider(t *testing.T) { // MARKER: OnResolveProvider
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

// TestChatGPTLLM_RefusedKey checks that a refusal of the API key is not reported as the fault of the caller, and that the
// message of the API is kept as it is, a % sign included.
func TestChatGPTLLM_RefusedKey(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	svc := NewService()
	httpEgressMock := httpegress.NewMock()
	tester := connector.New("tester.client")
	client := chatgptllmapi.NewClient(tester)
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
		{http.StatusTooManyRequests, `{"error":{"code":"insufficient_quota","message":"Quota"}}`, http.StatusBadGateway},
	} {
		httpEgressMock.MockMakeRequest(func(w http.ResponseWriter, r *http.Request) (err error) {
			w.WriteHeader(tc.status)
			w.Write([]byte(tc.body))
			return nil
		})
		items := []llmapi.Item{llmapi.NewMessage("user", "Hi").AsItem()}
		_, _, _, err := client.Turn(t.Context(), "gpt-5.4-mini", items, nil, nil)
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

// TestChatGPTLLM_Attachments checks the form in which the attachments of a message are sent, and those that are refused.
func TestChatGPTLLM_Attachments(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	svc := NewService()
	httpEgressMock := httpegress.NewMock()
	tester := connector.New("tester.client")
	client := chatgptllmapi.NewClient(tester)
	app := application.New()
	app.Add(svc, httpEgressMock, tester)
	app.RunInTest(t)
	svc.SetAPIKey("test-key")

	var sent string
	httpEgressMock.MockMakeRequest(func(w http.ResponseWriter, r *http.Request) (err error) {
		req, _ := http.ReadRequest(bufio.NewReader(r.Body))
		var body struct {
			Input []struct {
				Content jsontext.Value `json:"content"`
			} `json:"input"`
		}
		json.UnmarshalRead(req.Body, &body)
		sent = string(body.Input[0].Content)
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ok"}]}],"status":"completed","model":"m"}`))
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
		_, _, _, err := client.Turn(t.Context(), "gpt-5.4-mini", items, nil, nil)
		return err
	}
	for _, tc := range []struct {
		attachment llmapi.Attachment
		expected   string
	}{
		{llmapi.Attachment{MediaType: "image/png", Data: []byte("\x89PNG")},
			`[{"type":"input_image","image_url":"data:image/png;base64,iVBORw=="}]`},
		{llmapi.Attachment{MediaType: "image/png", URI: "https://x/y.png"},
			`[{"type":"input_image","image_url":"https://x/y.png"}]`},
		{llmapi.Attachment{MediaType: "audio/wav", Data: []byte("\x89PNG")},
			`[{"type":"input_audio","audio_url":"data:audio/wav;base64,iVBORw=="}]`},
		{llmapi.Attachment{MediaType: "application/pdf", Data: []byte("\x89PNG")},
			`[{"type":"input_file","file_data":"data:application/pdf;base64,iVBORw==","filename":"attachment"}]`},
		{llmapi.Attachment{MediaType: "application/pdf", URI: "https://x/y.pdf"},
			`[{"type":"input_file","file_url":"https://x/y.pdf"}]`},
		{llmapi.Attachment{MediaType: "text/csv; charset=utf-8", Data: []byte("a,b")},
			`[{"type":"input_file","file_data":"data:text/plain;base64,YSxi","filename":"attachment"}]`},
	} {
		err := turn("user", "", tc.attachment)
		assert.NoError(err, tc.attachment.MediaType)
		assert.Equal(tc.expected, sent)
	}
	err := turn("user", "Look", llmapi.Attachment{MediaType: "image/png", URI: "https://x/1"})
	assert.NoError(err)
	assert.Equal(`[{"type":"input_text","text":"Look"},{"type":"input_image","image_url":"https://x/1"}]`, sent)

	for _, attachment := range []llmapi.Attachment{
		{MediaType: "image/png"},
		{Data: []byte("x")},
	} {
		err := turn("user", "Look", attachment)
		assert.Equal(http.StatusBadRequest, errors.StatusCode(err), attachment.MediaType)
		assert.Equal("", sent)
	}
	for _, role := range []string{"system"} {
		err := turn(role, "Look", llmapi.Attachment{MediaType: "image/png", Data: []byte("\x89PNG")})
		assert.Equal(http.StatusBadRequest, errors.StatusCode(err), role)
	}
}

// TestChatGPTLLM_ToolResultAttachments checks the form in which the attachments of a tool's result are sent, and that the model is
// told of those that are not.
func TestChatGPTLLM_ToolResultAttachments(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	svc := NewService()
	httpEgressMock := httpegress.NewMock()
	tester := connector.New("tester.client")
	client := chatgptllmapi.NewClient(tester)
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
		w.Write([]byte(`{"output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ok"}]}],"status":"completed","model":"m"}`))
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
	_, _, _, err := client.Turn(t.Context(), "gpt-5.4-mini", items, nil, nil)
	assert.NoError(err)
	assert.Contains(sent, `"output":[{"type":"input_text","text":"T"},{"type":"input_text","text":"cover:"},{"type":"input_image","image_url":"data:image/png;base64,iVBORw=="},{"type":"input_file","file_data":"data:application/pdf;base64,UERG","filename":"attachment"},{"type":"input_text","text":"voice: audio/wav, not shown"},{"type":"input_text","text":"zip: application/zip, not shown"},{"type":"input_text","text":"unknown: attachment, not shown"},{"type":"input_text","text":"photo:"},{"type":"input_image","image_url":"https://x/y.png"},{"type":"input_text","text":"page:"},{"type":"input_file","file_url":"https://x"}]`)
}

// TestChatGPTLLM_RetryAfter checks that the wait that a rate limit asks for is there for the code that retries, and for a client.
func TestChatGPTLLM_RetryAfter(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	svc := NewService()
	httpEgressMock := httpegress.NewMock()
	tester := connector.New("tester.client")
	client := chatgptllmapi.NewClient(tester)
	app := application.New()
	app.Add(svc, httpEgressMock, tester)
	app.RunInTest(t)
	svc.SetAPIKey("test-key")

	calls := 0
	httpEgressMock.MockMakeRequest(func(w http.ResponseWriter, r *http.Request) (err error) {
		calls++
		w.Header().Set("Retry-After", "30")
		w.WriteHeader(http.StatusTooManyRequests)
		w.Write([]byte(`{"error":{"code":"rate_limit_exceeded","message":"slow down"}}`))
		return nil
	})
	items := []llmapi.Item{llmapi.NewMessage("user", "Hi").AsItem()}
	for range 2 { // The second is refused without a call
		_, _, _, err := client.Turn(t.Context(), "gpt-5.4-mini", items, nil, nil)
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

// TestChatGPTLLM_Refusal checks that a refusal is told apart from an answer, and that its text is not lost.
func TestChatGPTLLM_Refusal(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	svc := NewService()
	httpEgressMock := httpegress.NewMock()
	tester := connector.New("tester.client")
	client := chatgptllmapi.NewClient(tester)
	app := application.New()
	app.Add(svc, httpEgressMock, tester)
	app.RunInTest(t)
	svc.SetAPIKey("test-key")

	httpEgressMock.MockMakeRequest(func(w http.ResponseWriter, r *http.Request) (err error) {
		w.Write([]byte(`{"output":[{"type":"message","role":"assistant","content":[{"type":"refusal","refusal":"I can't help with that"}]}],"status":"completed","model":"m"}`))
		return nil
	})
	items := []llmapi.Item{llmapi.NewMessage("user", "Hi").AsItem()}
	out, stopReason, _, err := client.Turn(t.Context(), "gpt-5.4-mini", items, nil, nil)
	if assert.NoError(err) {
		assert.Equal(llmapi.StopReasonRefusal, stopReason)
		assert.Equal("I can't help with that", llmapi.LastAssistantMessage(out))
	}
}

// TestChatGPTLLM_FailedResponse checks that the error of a response that failed under a status of 200 reaches the caller.
func TestChatGPTLLM_FailedResponse(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	svc := NewService()
	httpEgressMock := httpegress.NewMock()
	tester := connector.New("tester.client")
	client := chatgptllmapi.NewClient(tester)
	app := application.New()
	app.Add(svc, httpEgressMock, tester)
	app.RunInTest(t)
	svc.SetAPIKey("test-key")

	httpEgressMock.MockMakeRequest(func(w http.ResponseWriter, r *http.Request) (err error) {
		w.Write([]byte(`{"output":[],"status":"failed","error":{"code":"image_too_small","message":"The image is too small"},"model":"m"}`))
		return nil
	})
	items := []llmapi.Item{llmapi.NewMessage("user", "Hi").AsItem()}
	_, _, _, err := client.Turn(t.Context(), "gpt-5.4-mini", items, nil, nil)
	if assert.Error(err) {
		assert.Equal(http.StatusBadGateway, errors.StatusCode(err))
		assert.Contains(err.Error(), "The image is too small")
	}
}

// TestChatGPTLLM_ToolCallWithoutArguments checks that a call without arguments is sent with some, which the API requires.
func TestChatGPTLLM_ToolCallWithoutArguments(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	svc := NewService()
	httpEgressMock := httpegress.NewMock()
	tester := connector.New("tester.client")
	client := chatgptllmapi.NewClient(tester)
	app := application.New()
	app.Add(svc, httpEgressMock, tester)
	app.RunInTest(t)
	svc.SetAPIKey("test-key")

	var sent openaiRequest
	httpEgressMock.MockMakeRequest(func(w http.ResponseWriter, r *http.Request) (err error) {
		req, _ := http.ReadRequest(bufio.NewReader(r.Body))
		err = json.UnmarshalRead(req.Body, &sent)
		assert.NoError(err)
		w.Write([]byte(`{"output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ok"}]}],"status":"completed","model":"m"}`))
		return nil
	})
	items := []llmapi.Item{
		llmapi.NewMessage("user", "Go").AsItem(),
		llmapi.ToolCall{ID: "1", Name: "a"}.AsItem(),
		llmapi.NewToolResult("1", "ok").AsItem(),
	}
	_, _, _, err := client.Turn(t.Context(), "gpt-5.4-mini", items, nil, nil)
	assert.NoError(err)
	if assert.Len(sent.Input, 3) {
		assert.Equal("{}", sent.Input[1].Args)
	}
}

// TestChatGPTLLM_Overload checks that an overload and a throttle of the API are retried, unless waiting cannot help.
func TestChatGPTLLM_Overload(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	svc := NewService()
	httpEgressMock := httpegress.NewMock()
	tester := connector.New("tester.client")
	client := chatgptllmapi.NewClient(tester)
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
		{503, "", "", `{"error":{"code":"server_is_overloaded","message":"Overloaded"}}`, 5 * time.Second, true},
		{503, "Retry-After-Ms", "1500", `{"error":{"code":"server_is_overloaded","message":"Overloaded"}}`, 1500 * time.Millisecond, true},
		{503, "X-Should-Retry", "false", `{"error":{"code":"server_is_overloaded","message":"Overloaded"}}`, 0, false},
		{429, "Retry-After", "7", `{"error":{"code":"slow_down","message":"Slow down"}}`, 7 * time.Second, true},
		{429, "", "", `{"error":{"code":"slow_down","message":"Slow down"}}`, time.Minute, true},
		{429, "", "", `{"error":{"code":"rate_limit_exceeded","message":"Organization org-1 on TPM: Limit 30000, Requested 2000"}}`, time.Minute, true},
		{429, "", "", `{"error":{"code":"rate_limit_exceeded","message":"Organization org-1 on TPM: Limit 30000, Requested 250011"}}`, 0, false},
		{500, "", "", `{"error":{"code":"server_error","message":"Internal"}}`, 0, false},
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
		_, _, _, err := client.Turn(t.Context(), "gpt-5.4-mini"+strconv.Itoa(i), items, nil, nil)
		if assert.Error(err) {
			wait, retryable := llmapi.RetryAfter(err)
			assert.Equal(tc.retryable, retryable, i)
			assert.Equal(tc.wait, wait, i)
			assert.Equal(tc.status, errors.StatusCode(err))
			assert.NotContains(err.Error(), "org-1")
		}
	}
}

// TestChatGPTLLM_Options checks that the options of a turn are sent, other than an effort to a model that does not reason,
// which refuses it, and that the tokens that were cached are not counted twice.
func TestChatGPTLLM_Options(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	svc := NewService()
	httpEgressMock := httpegress.NewMock()
	tester := connector.New("tester.client")
	client := chatgptllmapi.NewClient(tester)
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
	reply = `{"output":[{"type":"message","content":[{"type":"output_text","text":"ok"}]}],"status":"completed","usage":{"input_tokens":10,"output_tokens":7,"input_tokens_details":{"cached_tokens":4},"output_tokens_details":{"reasoning_tokens":5}}}`
	options := &llmapi.TurnOptions{MaxTokens: 100, Temperature: new(0.5), Effort: "low"}
	_, _, usage, err := client.Turn(t.Context(), "gpt-5.4-mini", items, []llmapi.Tool{{Name: "Load", InputSchema: jsontext.Value(`{"type":"object"}`)}}, options)
	assert.NoError(err)
	assert.Contains(sent, `"max_output_tokens":100`)
	assert.Contains(sent, `"temperature":0.5`)
	assert.Contains(sent, `"reasoning":{"effort":"low","summary":"auto"}`)
	assert.Contains(sent, `"strict":false`)
	assert.Equal(6, usage.InputTokens)
	assert.Equal(4, usage.CacheReadTokens)
	assert.Equal(7, usage.OutputTokens)
	assert.Equal(5, usage.ReasoningTokens)

	_, _, _, err = client.Turn(t.Context(), "gpt-4o", items, nil, options)
	assert.NoError(err)
	assert.NotContains(sent, `"reasoning"`)
	assert.NotContains(sent, `"include"`)

	_, _, _, err = client.Turn(t.Context(), "gpt-4o", items, nil, &llmapi.TurnOptions{Temperature: new(0.0)})
	assert.NoError(err)
	assert.Contains(sent, `"temperature":0`)

	_, _, _, err = client.Turn(t.Context(), "gpt-4o", items, nil, &llmapi.TurnOptions{MaxTokens: 100})
	assert.NoError(err)
	assert.NotContains(sent, `"temperature"`)
}

// TestChatGPTLLM_ReasoningReplay checks that a reasoning item goes back in its place, before the call that it led to, and that one
// that cannot be replayed is left out.
func TestChatGPTLLM_ReasoningReplay(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	svc := NewService()
	httpEgressMock := httpegress.NewMock()
	tester := connector.New("tester.client")
	client := chatgptllmapi.NewClient(tester)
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
	reply = `{"output":[{"type":"reasoning","id":"rs_1","summary":[{"type":"summary_text","text":"Hm"}],"encrypted_content":"ENC"},{"type":"function_call","call_id":"c1","name":"Load","arguments":"{}"}],"status":"completed","usage":{"output_tokens_details":{"reasoning_tokens":5}}}`
	out, stopReason, _, err := client.Turn(t.Context(), "gpt-5.4-mini", items, nil, nil)
	assert.NoError(err)
	assert.Equal(llmapi.StopReasonToolUse, stopReason)
	items = append(items, llmapi.Reasoning{Signature: "S"}.AsItem())
	items = append(items, out...)
	items = append(items, llmapi.NewToolResult("c1", "ok").AsItem())
	_, _, _, err = client.Turn(t.Context(), "gpt-5.4-mini", items, nil, nil)
	assert.NoError(err)
	assert.Contains(sent, `"include":["reasoning.encrypted_content"]`)
	assert.Contains(sent, `{"type":"message","role":"user","content":[{"type":"input_text","text":"Hi"}]},{"type":"reasoning","id":"rs_1","summary":[{"type":"summary_text","text":"Hm"}],"encrypted_content":"ENC"},{"type":"function_call","call_id":"c1","name":"Load","arguments":"{}"}`)
}

// TestChatGPTLLM_StopReason checks the normalized reason for which a turn stopped.
func TestChatGPTLLM_StopReason(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	assert.Equal(llmapi.StopReasonEndTurn, mapStopReason("completed", "", false))
	assert.Equal(llmapi.StopReasonToolUse, mapStopReason("completed", "", true))
	assert.Equal(llmapi.StopReasonMaxTokens, mapStopReason("incomplete", "max_output_tokens", true))
	assert.Equal(llmapi.StopReasonRefusal, mapStopReason("incomplete", "content_filter", false))
	assert.Equal(llmapi.StopReasonUnknown, mapStopReason("incomplete", "something_new", false))
	assert.Equal(llmapi.StopReasonUnknown, mapStopReason("", "", false))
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
