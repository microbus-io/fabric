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

package geminillm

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

	"github.com/golang-jwt/jwt/v5"

	"github.com/microbus-io/dwarf/workflow"
	"github.com/microbus-io/errors"
	"github.com/microbus-io/fabric/application"
	"github.com/microbus-io/fabric/connector"
	"github.com/microbus-io/fabric/frame"
	"github.com/microbus-io/fabric/pub"
	"github.com/microbus-io/fabric/sub"
	"github.com/microbus-io/testarossa"

	"github.com/microbus-io/fabric/coreservices/geminillm/geminillmapi"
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
	_ geminillmapi.Client
	_ llmapi.Message
	_ bufio.Reader
	_ strings.Builder
	_ httpegress.Mock
)

// MARKER: Turn

func TestGeminiLLM_Turn(t *testing.T) { // MARKER: Turn
	t.Parallel()
	ctx := t.Context()

	svc := NewService()
	httpEgressMock := httpegress.NewMock()

	tester := connector.New("tester.client")
	client := geminillmapi.NewClient(tester)

	app := application.New()
	app.Add(svc, httpEgressMock, tester)
	app.RunInTest(t)

	svc.SetAPIKey("test-key")

	t.Run("text_response", func(t *testing.T) {
		assert := testarossa.For(t)

		httpEgressMock.MockMakeRequest(func(w http.ResponseWriter, r *http.Request) (err error) {
			req, _ := http.ReadRequest(bufio.NewReader(r.Body))
			assert.Expect(
				req.Header.Get("X-Goog-Api-Key"), "test-key",
				req.URL.RawQuery, "",
			)
			if strings.Contains(req.URL.String(), "generateContent") {
				w.Header().Set("Content-Type", "application/json")
				w.Write([]byte(`{"candidates":[{"content":{"role":"model","parts":[{"text":"Hello from Gemini!"}]},"finishReason":"STOP"}],"modelVersion":"gemini-2.0-flash","usageMetadata":{"promptTokenCount":10,"candidatesTokenCount":5}}`))
			} else {
				w.WriteHeader(http.StatusNotFound)
			}
			return nil
		})
		defer httpEgressMock.MockMakeRequest(nil)

		items := []llmapi.Item{llmapi.NewMessage("user", "Hello").AsItem()}
		out, stopReason, usage, err := client.Turn(ctx, "gemini-3.5-flash", items, nil, nil)
		if assert.NoError(err) {
			assert.Expect(llmapi.LastAssistantMessage(out), "Hello from Gemini!")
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
			assert.Expect(
				req.Header.Get("X-Goog-Api-Key"), "test-key",
				req.URL.RawQuery, "",
			)
			if strings.Contains(req.URL.String(), "generateContent") {
				w.Header().Set("Content-Type", "application/json")
				w.Write([]byte(`{"candidates":[{"content":{"role":"model","parts":[{"text":"Hello \ud83d"}]},"finishReason":"STOP"}],"modelVersion":"gemini-2.0-flash","usageMetadata":{"promptTokenCount":10,"candidatesTokenCount":5}}`))
			} else {
				w.WriteHeader(http.StatusNotFound)
			}
			return nil
		})
		defer httpEgressMock.MockMakeRequest(nil)

		items := []llmapi.Item{llmapi.NewMessage("user", "Hello").AsItem()}
		out, stopReason, usage, err := client.Turn(ctx, "gemini-3.5-flash", items, nil, nil)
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
			if strings.Contains(req.URL.String(), "generateContent") {
				w.Header().Set("Content-Type", "application/json")
				w.Write([]byte(`{"candidates":[{"content":{"role":"model","parts":[{"functionCall":{"name":"Arithmetic","args":{"x":7,"op":"*","y":6}}}]},"finishReason":"STOP"}],"modelVersion":"gemini-2.0-flash","usageMetadata":{"promptTokenCount":15,"candidatesTokenCount":8}}`))
			} else {
				w.WriteHeader(http.StatusNotFound)
			}
			return nil
		})
		defer httpEgressMock.MockMakeRequest(nil)

		items := []llmapi.Item{llmapi.NewMessage("user", "What is 7 * 6?").AsItem()}
		out, stopReason, _, err := client.Turn(ctx, "gemini-3.5-flash", items, nil, nil)
		if assert.NoError(err) {
			calls := toolCalls(out)
			assert.Expect(len(calls), 1)
			assert.Expect(calls[0].Name, "Arithmetic")
			assert.Expect(stopReason, llmapi.StopReasonToolUse)
		}
	})

	t.Run("system_instruction_routing", func(t *testing.T) {
		assert := testarossa.For(t)

		var capturedBody []byte
		httpEgressMock.MockMakeRequest(func(w http.ResponseWriter, r *http.Request) (err error) {
			req, _ := http.ReadRequest(bufio.NewReader(r.Body))
			if strings.Contains(req.URL.String(), "generateContent") {
				capturedBody, _ = io.ReadAll(req.Body)
				w.Header().Set("Content-Type", "application/json")
				w.Write([]byte(`{"candidates":[{"content":{"role":"model","parts":[{"text":"ok"}]},"finishReason":"STOP"}],"modelVersion":"gemini-2.0-flash","usageMetadata":{"promptTokenCount":3,"candidatesTokenCount":1}}`))
			} else {
				w.WriteHeader(http.StatusNotFound)
			}
			return nil
		})
		defer httpEgressMock.MockMakeRequest(nil)

		items := []llmapi.Item{
			llmapi.NewMessage("system", "You are terse.").AsItem(),
			llmapi.NewMessage("system", "Reply in one word.").AsItem(),
			llmapi.NewMessage("user", "Hello").AsItem(),
		}
		_, _, _, err := client.Turn(ctx, "gemini-3.5-flash", items, nil, nil)
		if !assert.NoError(err) {
			return
		}
		var sent map[string]any
		assert.NoError(json.Unmarshal(capturedBody, &sent))
		// System messages hoisted into systemInstruction (concatenated with blank lines).
		si, ok := sent["systemInstruction"].(map[string]any)
		assert.Expect(ok, true)
		siParts, _ := si["parts"].([]any)
		if assert.Expect(len(siParts), 1) {
			text, _ := siParts[0].(map[string]any)["text"].(string)
			assert.Expect(text, "You are terse.\n\nReply in one word.")
		}
		// contents must NOT carry a system-as-user duplicate.
		contents, _ := sent["contents"].([]any)
		assert.Expect(len(contents), 1)
		first, _ := contents[0].(map[string]any)
		assert.Expect(first["role"], "user")
	})

	t.Run("thought_signature_round_trip", func(t *testing.T) {
		assert := testarossa.For(t)

		// Turn 1: the model returns a function call carrying a thoughtSignature, and a
		// preceding thought part that must be ignored from the visible content.
		var firstCall = true
		var secondCallBody []byte
		httpEgressMock.MockMakeRequest(func(w http.ResponseWriter, r *http.Request) (err error) {
			req, _ := http.ReadRequest(bufio.NewReader(r.Body))
			if !strings.Contains(req.URL.String(), "generateContent") {
				w.WriteHeader(http.StatusNotFound)
				return nil
			}
			w.Header().Set("Content-Type", "application/json")
			if firstCall {
				firstCall = false
				w.Write([]byte(`{"candidates":[{"content":{"role":"model","parts":[` +
					`{"text":"deliberating...","thought":true},` +
					`{"functionCall":{"name":"Lookup","args":{"q":"foo"}},"thoughtSignature":"SIG-ABC"}` +
					`]},"finishReason":"STOP"}],"modelVersion":"gemini-2.5-flash","usageMetadata":{"promptTokenCount":12,"candidatesTokenCount":7}}`))
			} else {
				secondCallBody, _ = io.ReadAll(req.Body)
				w.Write([]byte(`{"candidates":[{"content":{"role":"model","parts":[{"text":"Final answer"}]},"finishReason":"STOP"}],"modelVersion":"gemini-2.5-flash","usageMetadata":{"promptTokenCount":20,"candidatesTokenCount":3}}`))
			}
			return nil
		})
		defer httpEgressMock.MockMakeRequest(nil)

		items := []llmapi.Item{llmapi.NewMessage("user", "Look it up").AsItem()}
		out, stopReason, _, err := client.Turn(ctx, "gemini-2.5-flash", items, nil, nil)
		if !assert.NoError(err) {
			return
		}
		// Thought text suppressed from the visible content; function call extracted, and the signature
		// split out into a reasoning item positioned immediately before the tool call.
		assert.Expect(llmapi.LastAssistantMessage(out), "")
		assert.Expect(stopReason, llmapi.StopReasonToolUse)
		calls := toolCalls(out)
		if assert.Expect(len(calls), 1) {
			assert.Expect(calls[0].Name, "Lookup")
		}
		var foundReasoningSig string
		for _, it := range out {
			if it.Type() == llmapi.ItemReasoning && it.Reasoning != nil && it.Reasoning.Signature != "" {
				foundReasoningSig = it.Reasoning.Signature
			}
		}
		assert.Expect(foundReasoningSig, "SIG-ABC")

		// Round 2: hand the assistant turn (reasoning items included) back plus a tool result. The
		// provider must re-glue the thoughtSignature onto the functionCall part it re-emits, otherwise
		// Gemini 2.5 loses thinking continuity.
		round2 := []llmapi.Item{llmapi.NewMessage("user", "Look it up").AsItem()}
		round2 = append(round2, out...)
		round2 = append(round2, llmapi.NewToolResult(calls[0].ID, `{"result":"42"}`).AsItem())
		_, _, _, err = client.Turn(ctx, "gemini-2.5-flash", round2, nil, nil)
		if !assert.NoError(err) {
			return
		}
		var sent map[string]any
		assert.NoError(json.Unmarshal(secondCallBody, &sent))
		contents, _ := sent["contents"].([]any)
		// Find the model-role content and verify its functionCall part carries the signature.
		var foundSig string
		for _, c := range contents {
			m, _ := c.(map[string]any)
			if m["role"] != "model" {
				continue
			}
			parts, _ := m["parts"].([]any)
			for _, p := range parts {
				pm, _ := p.(map[string]any)
				if _, isFunc := pm["functionCall"]; !isFunc {
					continue
				}
				if sig, ok := pm["thoughtSignature"].(string); ok {
					foundSig = sig
				}
			}
		}
		assert.Expect(foundSig, "SIG-ABC")
	})

	t.Run("tool_schema_is_json_schema", func(t *testing.T) {
		assert := testarossa.For(t)

		var sent struct {
			Tools []struct {
				FunctionDeclarations []map[string]any `json:"functionDeclarations"`
			} `json:"tools"`
		}
		httpEgressMock.MockMakeRequest(func(w http.ResponseWriter, r *http.Request) (err error) {
			req, _ := http.ReadRequest(bufio.NewReader(r.Body))
			err = json.UnmarshalRead(req.Body, &sent)
			assert.NoError(err)
			w.Header().Set("Content-Type", "application/json")
			w.Write([]byte(`{"candidates":[{"content":{"role":"model","parts":[{"text":"OK"}]},"finishReason":"STOP"}],"modelVersion":"gemini-2.5-flash"}`))
			return nil
		})
		defer httpEgressMock.MockMakeRequest(nil)

		const schema = `{"type":"object","properties":{"stock":{"type":"object","additionalProperties":{"type":"integer"}}}}`
		items := []llmapi.Item{llmapi.NewMessage("user", "Hi").AsItem()}
		tools := []llmapi.Tool{{Name: "Save", InputSchema: jsontext.Value(schema)}}
		_, _, _, err := client.Turn(ctx, "gemini-2.5-flash", items, tools, nil)
		assert.NoError(err)
		if assert.Len(sent.Tools, 1) && assert.Len(sent.Tools[0].FunctionDeclarations, 1) {
			var expected any
			assert.NoError(json.Unmarshal([]byte(schema), &expected))
			assert.Equal(expected, sent.Tools[0].FunctionDeclarations[0]["parametersJsonSchema"])
			assert.Nil(sent.Tools[0].FunctionDeclarations[0]["parameters"])
		}
	})

	t.Run("large_integers", func(t *testing.T) {
		assert := testarossa.For(t)

		// A float64 holds integers exactly only up to 2^53
		const id = "856049323422744577"
		var sent string
		httpEgressMock.MockMakeRequest(func(w http.ResponseWriter, r *http.Request) (err error) {
			req, _ := http.ReadRequest(bufio.NewReader(r.Body))
			body, _ := io.ReadAll(req.Body)
			sent = string(body)
			w.Header().Set("Content-Type", "application/json")
			w.Write([]byte(`{"candidates":[{"content":{"role":"model","parts":[{"functionCall":{"name":"Load","args":{"id":` + id + `}}},{"functionCall":{"name":"List"}}]},"finishReason":"STOP"}],"modelVersion":"gemini-2.5-flash"}`))
			return nil
		})
		defer httpEgressMock.MockMakeRequest(nil)

		items := []llmapi.Item{llmapi.NewMessage("user", "Go").AsItem()}
		out, _, _, err := client.Turn(ctx, "gemini-2.5-flash", items, nil, nil)
		assert.NoError(err)
		calls := toolCalls(out)
		if assert.Len(calls, 2) {
			assert.Equal(`{"id":`+id+`}`, string(calls[0].Arguments))
			assert.Equal(`{}`, string(calls[1].Arguments)) // Gemini left them out
		}
		items = append(items, out...)
		items = append(items,
			llmapi.NewToolResult("Load", `{"parent":`+id+`}`).AsItem(),
			llmapi.NewToolResult("List", `[`+id+`]`).AsItem(),
		)
		_, _, _, err = client.Turn(ctx, "gemini-2.5-flash", items, nil, nil)
		assert.NoError(err)
		assert.Contains(sent, `"args":{"id":`+id+`}`)
		assert.Contains(sent, `"response":{"result":"{\"parent\":`+id+`}"}`) // As text, since Gemini rounds numbers
		assert.Contains(sent, `"response":{"result":"[`+id+`]"}`)
	})

	t.Run("tool_calls_of_another_provider", func(t *testing.T) {
		assert := testarossa.For(t)

		var sent struct {
			Contents []struct {
				Parts []struct {
					ThoughtSignature string `json:"thoughtSignature"`
					FunctionResponse struct {
						Name string `json:"name"`
					} `json:"functionResponse"`
				} `json:"parts"`
			} `json:"contents"`
		}
		httpEgressMock.MockMakeRequest(func(w http.ResponseWriter, r *http.Request) (err error) {
			req, _ := http.ReadRequest(bufio.NewReader(r.Body))
			err = json.UnmarshalRead(req.Body, &sent)
			assert.NoError(err)
			w.Header().Set("Content-Type", "application/json")
			w.Write([]byte(`{"candidates":[{"content":{"role":"model","parts":[{"text":"OK"}]},"finishReason":"STOP"}],"modelVersion":"gemini-2.5-flash"}`))
			return nil
		})
		defer httpEgressMock.MockMakeRequest(nil)

		call := func(id string) llmapi.Item {
			return llmapi.ToolCall{ID: id, Name: "Load", Arguments: jsontext.Value("{}")}.AsItem()
		}
		items := []llmapi.Item{
			llmapi.NewMessage("user", "Go").AsItem(),
			llmapi.NewMessage("assistant", "Loading").AsItem(), call("a"), call("b"),
			llmapi.NewToolResult("a", "1").AsItem(), llmapi.NewToolResult("b", "2").AsItem(),
			llmapi.Reasoning{Signature: "SIG"}.AsItem(), call("c"), call("d"),
			llmapi.NewToolResult("c", "3").AsItem(), llmapi.NewToolResult("d", "4").AsItem(),
		}
		_, _, _, err := client.Turn(ctx, "gemini-2.5-flash", items, nil, nil)
		assert.NoError(err)
		if assert.Len(sent.Contents, 5) && assert.Len(sent.Contents[1].Parts, 3) && assert.Len(sent.Contents[3].Parts, 2) {
			// Only the first call of a turn needs a signature
			assert.Equal("", sent.Contents[1].Parts[0].ThoughtSignature)
			assert.Equal("skip_thought_signature_validator", sent.Contents[1].Parts[1].ThoughtSignature)
			assert.Equal("", sent.Contents[1].Parts[2].ThoughtSignature)
			// A result goes by the name of the function, not by the ID of the call
			assert.Equal("Load", sent.Contents[2].Parts[0].FunctionResponse.Name)
			assert.Equal("SIG", sent.Contents[3].Parts[0].ThoughtSignature)
			assert.Equal("", sent.Contents[3].Parts[1].ThoughtSignature)
		}
	})

	t.Run("interleaved_turn_is_one_content", func(t *testing.T) {
		assert := testarossa.For(t)

		// Gemini pairs the function responses with the calls of the one model content before them
		const modelParts = `[{"text":"First"},{"functionCall":{"id":"a","name":"A","args":{"x":1}},"thoughtSignature":"SIG-A"},` +
			`{"text":"Then"},{"functionCall":{"id":"b","name":"B","args":{"x":2}},"thoughtSignature":"SIG-B"}]`
		var sent struct {
			Contents []struct {
				Role  string         `json:"role"`
				Parts jsontext.Value `json:"parts"`
			} `json:"contents"`
		}
		httpEgressMock.MockMakeRequest(func(w http.ResponseWriter, r *http.Request) (err error) {
			req, _ := http.ReadRequest(bufio.NewReader(r.Body))
			err = json.UnmarshalRead(req.Body, &sent)
			assert.NoError(err)
			w.Header().Set("Content-Type", "application/json")
			w.Write([]byte(`{"candidates":[{"content":{"role":"model","parts":` + modelParts + `},"finishReason":"STOP"}],"modelVersion":"gemini-2.5-flash"}`))
			return nil
		})
		defer httpEgressMock.MockMakeRequest(nil)

		items := []llmapi.Item{llmapi.NewMessage("user", "Go").AsItem()}
		out, _, _, err := client.Turn(ctx, "gemini-2.5-flash", items, nil, nil)
		assert.NoError(err)
		items = append(items, out...)
		items = append(items, llmapi.NewToolResult("a", `{"y":1}`).AsItem(), llmapi.NewToolResult("b", `{"y":2}`).AsItem())
		sent.Contents = nil
		_, _, _, err = client.Turn(ctx, "gemini-2.5-flash", items, nil, nil)
		assert.NoError(err)
		if assert.Len(sent.Contents, 3) {
			assert.Equal("model", sent.Contents[1].Role)
			var expected, actual any
			assert.NoError(json.Unmarshal([]byte(modelParts), &expected))
			assert.NoError(json.Unmarshal(sent.Contents[1].Parts, &actual))
			assert.Equal(expected, actual)
			assert.Equal("user", sent.Contents[2].Role)
		}
	})

	t.Run("thinking_tokens_in_usage", func(t *testing.T) {
		assert := testarossa.For(t)

		httpEgressMock.MockMakeRequest(func(w http.ResponseWriter, r *http.Request) (err error) {
			req, _ := http.ReadRequest(bufio.NewReader(r.Body))
			if strings.Contains(req.URL.String(), "generateContent") {
				w.Header().Set("Content-Type", "application/json")
				// 2.5 model returns thoughtsTokenCount separately from candidatesTokenCount.
				// OutputTokens must equal the sum (60+250); ReasoningTokens carries the breakdown.
				w.Write([]byte(`{"candidates":[{"content":{"role":"model","parts":[{"text":"answer"}]},"finishReason":"STOP"}],"modelVersion":"gemini-2.5-flash","usageMetadata":{"promptTokenCount":100,"candidatesTokenCount":60,"thoughtsTokenCount":250}}`))
			} else {
				w.WriteHeader(http.StatusNotFound)
			}
			return nil
		})
		defer httpEgressMock.MockMakeRequest(nil)

		items := []llmapi.Item{llmapi.NewMessage("user", "hi").AsItem()}
		_, _, usage, err := client.Turn(ctx, "gemini-2.5-flash", items, nil, nil)
		if assert.NoError(err) {
			assert.Expect(usage.InputTokens, 100)
			assert.Expect(usage.OutputTokens, 310) // candidates + thoughts
			assert.Expect(usage.ReasoningTokens, 250)
		}
	})

	t.Run("attachments_outbound", func(t *testing.T) {
		assert := testarossa.For(t)

		var capturedBody []byte
		httpEgressMock.MockMakeRequest(func(w http.ResponseWriter, r *http.Request) (err error) {
			req, _ := http.ReadRequest(bufio.NewReader(r.Body))
			if strings.Contains(req.URL.String(), "generateContent") {
				capturedBody, _ = io.ReadAll(req.Body)
				w.Header().Set("Content-Type", "application/json")
				w.Write([]byte(`{"candidates":[{"content":{"role":"model","parts":[{"text":"saw it"}]},"finishReason":"STOP"}],"modelVersion":"gemini-2.5-flash","usageMetadata":{"promptTokenCount":50,"candidatesTokenCount":2}}`))
			} else {
				w.WriteHeader(http.StatusNotFound)
			}
			return nil
		})
		defer httpEgressMock.MockMakeRequest(nil)

		imageBytes := []byte{0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a} // PNG magic
		items := []llmapi.Item{{
			Message: &llmapi.Message{
				Role:    "user",
				Content: "What do you see?",
				Attachments: []llmapi.Attachment{
					{MediaType: "image/png", Data: imageBytes},
					{MediaType: "application/pdf", URI: "https://generativelanguage.googleapis.com/v1beta/files/abc-123"},
				},
			},
		}}
		out, _, _, err := client.Turn(ctx, "gemini-2.5-flash", items, nil, nil)
		if !assert.NoError(err) {
			return
		}
		assert.Expect(llmapi.LastAssistantMessage(out), "saw it")

		var sent map[string]any
		assert.NoError(json.Unmarshal(capturedBody, &sent))
		contents, _ := sent["contents"].([]any)
		if !assert.Expect(len(contents), 1) {
			return
		}
		parts, _ := contents[0].(map[string]any)["parts"].([]any)
		// text + inlineData + fileData
		if !assert.Expect(len(parts), 3) {
			return
		}
		// inlineData: base64 of the PNG bytes
		inline, _ := parts[1].(map[string]any)["inlineData"].(map[string]any)
		assert.Expect(inline["mimeType"], "image/png")
		// fileData
		file, _ := parts[2].(map[string]any)["fileData"].(map[string]any)
		assert.Expect(file["mimeType"], "application/pdf")
		assert.Expect(file["fileUri"], "https://generativelanguage.googleapis.com/v1beta/files/abc-123")

		// Not ignored
		items[0].Message.Attachments = []llmapi.Attachment{{MediaType: "image/png"}}
		_, _, _, err = client.Turn(ctx, "gemini-2.5-flash", items, nil, nil)
		assert.Equal(http.StatusBadRequest, errors.StatusCode(err))
		items[0].Message.Attachments = []llmapi.Attachment{{MediaType: "image/png", Data: imageBytes}}
		items[0].Message.Role = "system"
		_, _, _, err = client.Turn(ctx, "gemini-2.5-flash", items, nil, nil)
		assert.Equal(http.StatusBadRequest, errors.StatusCode(err))
	})

	t.Run("empty_response_warn_no_error", func(t *testing.T) {
		assert := testarossa.For(t)

		httpEgressMock.MockMakeRequest(func(w http.ResponseWriter, r *http.Request) (err error) {
			req, _ := http.ReadRequest(bufio.NewReader(r.Body))
			if strings.Contains(req.URL.String(), "generateContent") {
				w.Header().Set("Content-Type", "application/json")
				// Empty parts array with finishReason STOP - the smoking-gun case.
				w.Write([]byte(`{"candidates":[{"content":{"role":"model","parts":[]},"finishReason":"STOP"}],"modelVersion":"gemini-2.5-flash","usageMetadata":{"promptTokenCount":50,"candidatesTokenCount":0}}`))
			} else {
				w.WriteHeader(http.StatusNotFound)
			}
			return nil
		})
		defer httpEgressMock.MockMakeRequest(nil)

		items := []llmapi.Item{llmapi.NewMessage("user", "Hello").AsItem()}
		out, stopReason, _, err := client.Turn(ctx, "gemini-2.5-flash", items, nil, nil)
		if assert.NoError(err) {
			// Empty response surfaces as end_turn with empty content; caller decides what to do.
			// The warn log is the diagnostic; we just verify the function completes cleanly.
			assert.Expect(llmapi.LastAssistantMessage(out), "")
			assert.Expect(len(toolCalls(out)), 0)
			assert.Expect(stopReason, llmapi.StopReasonEndTurn)
		}
	})
}

// TestGeminiLLM_RealTurn exercises the real Gemini generateContent API end-to-end through the live HTTP
// egress proxy. It is skipped by default; drop an API key into realAPIKey and remove the skip to run
// it against production.
func TestGeminiLLM_RealTurn(t *testing.T) {
	const realAPIKey = ""
	if realAPIKey == "" {
		t.Skip("set realAPIKey to run against the live Gemini generateContent API")
	}
	const realModel = "gemini-2.5-flash"

	t.Parallel()
	ctx := t.Context()

	svc := NewService()
	tester := connector.New("tester.client")
	client := geminillmapi.NewClient(tester)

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

				// Round-trip: append the assistant turn items verbatim (thought-signature reasoning
				// items included), then the tool result, and confirm the functionCall /
				// functionResponse parts thread through and the thinking model accepts the replay.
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

func TestGeminiLLM_RefreshModels(t *testing.T) { // MARKER: RefreshModels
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

func TestGeminiLLM_OnResolveProvider(t *testing.T) { // MARKER: OnResolveProvider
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

// TestGeminiLLM_RefusedKey checks that a refusal of the API key is not reported as the fault of the caller, and that the
// message of the API is kept as it is, a % sign included.
func TestGeminiLLM_RefusedKey(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	svc := NewService()
	httpEgressMock := httpegress.NewMock()
	tester := connector.New("tester.client")
	client := geminillmapi.NewClient(tester)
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
		{http.StatusBadRequest, `{"error":{"message":"bad key","details":[{"@type":"type.googleapis.com/google.rpc.ErrorInfo","reason":"API_KEY_INVALID"}]}}`, http.StatusBadGateway},
		{http.StatusBadRequest, body, http.StatusBadRequest},
		{http.StatusNotFound, body, http.StatusNotFound},
	} {
		httpEgressMock.MockMakeRequest(func(w http.ResponseWriter, r *http.Request) (err error) {
			w.WriteHeader(tc.status)
			w.Write([]byte(tc.body))
			return nil
		})
		items := []llmapi.Item{llmapi.NewMessage("user", "Hi").AsItem()}
		_, _, _, err := client.Turn(t.Context(), "gemini-3.5-flash", items, nil, nil)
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

// TestGeminiLLM_ToolResultAttachments checks the form in which the attachments of a tool's result are sent, and that the model is
// told of those that are not.
func TestGeminiLLM_ToolResultAttachments(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	svc := NewService()
	httpEgressMock := httpegress.NewMock()
	tester := connector.New("tester.client")
	client := geminillmapi.NewClient(tester)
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
		w.Write([]byte(`{"candidates":[{"content":{"role":"model","parts":[{"text":"ok"}]},"finishReason":"STOP"}]}`))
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
				{Name: "icon", MediaType: "image/x-icon", Data: []byte("ICO")},
				{Name: "malformed", MediaType: "image/png; charset", Data: []byte("?")},
				{Name: "unknown", Data: []byte("?")},
				{Name: "photo", MediaType: "image/png", URI: "https://x/y.png"},
				{Name: "page", MediaType: "text/html", URI: "https://x"},
			},
		}.AsItem(),
	}
	_, _, _, err := client.Turn(t.Context(), "gemini-3.5-flash", items, nil, nil)
	assert.NoError(err)
	assert.Contains(sent, `{"functionResponse":{"id":"1","name":"look","response":{"result":"T"}}},{"text":"cover:"},{"inlineData":{"mimeType":"image/png","data":"iVBORw=="}},{"inlineData":{"mimeType":"application/pdf","data":"UERG"}},{"text":"voice:"},{"inlineData":{"mimeType":"audio/wav","data":"V0FW"}},{"text":"zip: application/zip, not shown"},{"text":"icon: image/x-icon, not shown"},{"text":"malformed: image/png; charset, not shown"},{"text":"unknown: attachment, not shown"},{"text":"photo:"},{"fileData":{"mimeType":"image/png","fileUri":"https://x/y.png"}},{"text":"page:"},{"fileData":{"mimeType":"text/plain","fileUri":"https://x"}}]`)
}

// TestGeminiLLM_QuotaOfMedia checks that a request with an attachment, whose tokens its bytes do not bound, is retried only
// if its count of tokens fits the quota.
func TestGeminiLLM_QuotaOfMedia(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	svc := NewService()
	httpEgressMock := httpegress.NewMock()
	tester := connector.New("tester.client")
	client := geminillmapi.NewClient(tester)
	app := application.New()
	app.Add(svc, httpEgressMock, tester)
	app.RunInTest(t)
	svc.SetAPIKey("test-key")

	tokens := ""
	httpEgressMock.MockMakeRequest(func(w http.ResponseWriter, r *http.Request) (err error) {
		req, _ := http.ReadRequest(bufio.NewReader(r.Body))
		w.Header().Set("Content-Type", "application/json")
		if strings.Contains(req.URL.String(), "countTokens") {
			w.Write([]byte(`{"totalTokens":` + tokens + `}`))
			return nil
		}
		w.WriteHeader(http.StatusTooManyRequests)
		w.Write([]byte(`{"error":{"message":"quota","details":[
			{"@type":"type.googleapis.com/google.rpc.QuotaFailure","violations":[{"quotaId":"PerMinute","quotaValue":"250000"}]},
			{"@type":"type.googleapis.com/google.rpc.RetryInfo","retryDelay":"20s"}]}}`))
		return nil
	})
	items := []llmapi.Item{{
		Message: &llmapi.Message{
			Role: "user",
			Attachments: []llmapi.Attachment{
				{MediaType: "application/pdf", URI: "https://x/y.pdf"},
			},
		},
	}}
	// A retryable error blocks the model, so it comes last
	for _, tc := range []struct {
		tokens    string
		retryable bool
	}{
		{"900000", false},
		{"1000", true},
	} {
		tokens = tc.tokens
		_, _, _, err := client.Turn(t.Context(), "gemini-3.5-flash", items, nil, nil)
		if assert.Error(err) {
			_, retryable := errors.Convert(err).Properties["retryAfter"]
			assert.Equal(tc.retryable, retryable, tc.tokens)
		}
	}
}

// TestGeminiLLM_RetryAfter checks that the wait that a rate limit asks for is there for the code that retries, and for a client.
func TestGeminiLLM_RetryAfter(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	svc := NewService()
	httpEgressMock := httpegress.NewMock()
	tester := connector.New("tester.client")
	client := geminillmapi.NewClient(tester)
	app := application.New()
	app.Add(svc, httpEgressMock, tester)
	app.RunInTest(t)
	svc.SetAPIKey("test-key")

	calls := 0
	httpEgressMock.MockMakeRequest(func(w http.ResponseWriter, r *http.Request) (err error) {
		calls++
		w.WriteHeader(http.StatusTooManyRequests)
		w.Write([]byte(`{"error":{"message":"slow down","details":[{"@type":"type.googleapis.com/google.rpc.RetryInfo","retryDelay":"30s"}]}}`))
		return nil
	})
	items := []llmapi.Item{llmapi.NewMessage("user", "Hi").AsItem()}
	for range 2 { // The second is refused without a call
		_, _, _, err := client.Turn(t.Context(), "gemini-3.5-flash", items, nil, nil)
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

// TestGeminiLLM_SignatureStaysOnItsPart checks that a thought signature goes back on the part that it came on, or not at all.
func TestGeminiLLM_SignatureStaysOnItsPart(t *testing.T) {
	t.Parallel()

	svc := NewService()
	httpEgressMock := httpegress.NewMock()
	tester := connector.New("tester.client")
	client := geminillmapi.NewClient(tester)
	app := application.New()
	app.Add(svc, httpEgressMock, tester)
	app.RunInTest(t)
	svc.SetAPIKey("test-key")

	for _, tc := range []struct {
		name   string
		parts  string // Of the reply
		answer string
		resent string // The parts of the reply as they are sent back
	}{
		{
			name:   "text",
			parts:  `[{"text":"A","thoughtSignature":"S"}]`,
			answer: "A",
			resent: `[{"text":"A","thoughtSignature":"S"}]`,
		},
		{
			name:   "last_part_without_text",
			parts:  `[{"text":"A"},{"text":"","thoughtSignature":"S"}]`,
			answer: "A",
			resent: `[{"text":"A"}]`,
		},
		{
			name:   "signed_thought",
			parts:  `[{"text":"Hm","thought":true,"thoughtSignature":"S"},{"text":"A"}]`,
			answer: "A",
			resent: `[{"text":"A"}]`,
		},
		{
			name:   "signed_thought_without_text",
			parts:  `[{"text":"","thought":true,"thoughtSignature":"S"},{"text":"A"}]`,
			answer: "A",
			resent: `[{"text":"A"}]`,
		},
		{
			// An answer in several parts is one message, which has no place for the signature of one of them
			name:   "answer_in_two_parts",
			parts:  `[{"text":"A1 "},{"text":"A2","thoughtSignature":"S"}]`,
			answer: "A1 A2",
			resent: `[{"text":"A1 A2"}]`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert := testarossa.For(t)
			reply := tc.parts
			var sent struct {
				Contents []struct {
					Parts jsontext.Value `json:"parts"`
				} `json:"contents"`
			}
			httpEgressMock.MockMakeRequest(func(w http.ResponseWriter, r *http.Request) (err error) {
				req, _ := http.ReadRequest(bufio.NewReader(r.Body))
				sent.Contents = nil
				err = json.UnmarshalRead(req.Body, &sent)
				assert.NoError(err)
				w.Write([]byte(`{"candidates":[{"content":{"role":"model","parts":` + reply + `},"finishReason":"STOP"}]}`))
				return nil
			})
			items := []llmapi.Item{llmapi.NewMessage("user", "1").AsItem()}
			out, _, _, err := client.Turn(t.Context(), "gemini-3.5-flash", items, nil, nil)
			assert.NoError(err)
			assert.Equal(tc.answer, llmapi.LastAssistantMessage(out))
			items = append(items, out...)
			items = append(items, llmapi.NewMessage("user", "2").AsItem())
			reply = `[{"text":"B"}]`
			out, _, _, err = client.Turn(t.Context(), "gemini-3.5-flash", items, nil, nil)
			assert.NoError(err)
			items = append(items, out...)
			items = append(items, llmapi.NewMessage("user", "3").AsItem())
			_, _, _, err = client.Turn(t.Context(), "gemini-3.5-flash", items, nil, nil)
			assert.NoError(err)
			if assert.Len(sent.Contents, 5) {
				assert.Equal(tc.resent, string(sent.Contents[1].Parts))
				assert.Equal(`[{"text":"B"}]`, string(sent.Contents[3].Parts))
			}
		})
	}
}

// TestGeminiLLM_ToolCallIDs checks that calls of the same function in one turn can be told apart, and that a result goes back
// under the ID of its call.
func TestGeminiLLM_ToolCallIDs(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	svc := NewService()
	httpEgressMock := httpegress.NewMock()
	tester := connector.New("tester.client")
	client := geminillmapi.NewClient(tester)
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
		w.Write([]byte(`{"candidates":[{"content":{"role":"model","parts":` + reply + `},"finishReason":"STOP"}]}`))
		return nil
	})
	user := llmapi.NewMessage("user", "Weather in Paris and London?").AsItem()

	reply = `[{"functionCall":{"id":"f1","name":"Weather","args":{"city":"Paris"}},"thoughtSignature":"S"},{"functionCall":{"id":"f2","name":"Weather","args":{"city":"London"}}}]`
	out, _, _, err := client.Turn(t.Context(), "gemini-3.5-flash", []llmapi.Item{user}, nil, nil)
	assert.NoError(err)
	calls := toolCalls(out)
	if assert.Len(calls, 2) {
		assert.Equal("f1", calls[0].ID)
		assert.Equal("f2", calls[1].ID)
	}
	items := append([]llmapi.Item{user}, out...)
	items = append(items, llmapi.NewToolResult("f1", "20C").AsItem(), llmapi.NewToolResult("f2", "12C").AsItem())
	_, _, _, err = client.Turn(t.Context(), "gemini-3.5-flash", items, nil, nil)
	assert.NoError(err)
	assert.Contains(sent, `"functionCall":{"id":"f1","name":"Weather","args":{"city":"Paris"}}`)
	assert.Contains(sent, `"functionCall":{"id":"f2","name":"Weather","args":{"city":"London"}}`)
	assert.Contains(sent, `"functionResponse":{"id":"f1","name":"Weather","response":{"result":"20C"}}`)
	assert.Contains(sent, `"functionResponse":{"id":"f2","name":"Weather","response":{"result":"12C"}}`)

	// Not every model gives its calls an ID
	reply = `[{"functionCall":{"name":"Weather","args":{"city":"Paris"}}},{"functionCall":{"name":"Weather","args":{"city":"London"}}}]`
	out, _, _, err = client.Turn(t.Context(), "gemini-3.5-flash", []llmapi.Item{user}, nil, nil)
	assert.NoError(err)
	calls = toolCalls(out)
	if assert.Len(calls, 2) {
		assert.NotEqual("", calls[0].ID)
		assert.NotEqual(calls[0].ID, calls[1].ID)
	}
}

// TestGeminiLLM_Quotas checks which quotas are worth waiting for. Only a quota of tokens can be too small for a request.
func TestGeminiLLM_Quotas(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	svc := NewService()
	httpEgressMock := httpegress.NewMock()
	tester := connector.New("tester.client")
	client := geminillmapi.NewClient(tester)
	app := application.New()
	app.Add(svc, httpEgressMock, tester)
	app.RunInTest(t)
	svc.SetAPIKey("test-key")

	const (
		requestsPerMinute  = `{"quotaId":"GenerateRequestsPerMinutePerProjectPerModel-FreeTier","quotaValue":"15"}`
		requestsPerDay     = `{"quotaId":"GenerateRequestsPerDayPerProjectPerModel-FreeTier","quotaValue":"1500"}`
		tokensPerMinute    = `{"quotaId":"GenerateContentInputTokensPerModelPerMinute-FreeTier","quotaValue":"250000"}`
		fewTokensPerMinute = `{"quotaId":"GenerateContentInputTokensPerModelPerMinute-FreeTier","quotaValue":"40"}`
	)
	items := []llmapi.Item{llmapi.NewMessage("user", "Hi").AsItem()}
	for i, tc := range []struct {
		violations string
		retryable  bool
	}{
		{requestsPerMinute, true},
		{tokensPerMinute, true},
		{requestsPerMinute + "," + tokensPerMinute, true},
		{requestsPerDay, false},
		{requestsPerDay + "," + requestsPerMinute, false},
		{fewTokensPerMinute, false},
		{fewTokensPerMinute + "," + requestsPerMinute, false},
	} {
		httpEgressMock.MockMakeRequest(func(w http.ResponseWriter, r *http.Request) (err error) {
			req, _ := http.ReadRequest(bufio.NewReader(r.Body))
			if strings.Contains(req.URL.String(), "countTokens") {
				w.Write([]byte(`{"totalTokens":100}`))
				return nil
			}
			w.WriteHeader(http.StatusTooManyRequests)
			w.Write([]byte(`{"error":{"message":"quota","details":[
				{"@type":"type.googleapis.com/google.rpc.QuotaFailure","violations":[` + tc.violations + `]},
				{"@type":"type.googleapis.com/google.rpc.RetryInfo","retryDelay":"20s"}]}}`))
			return nil
		})
		// A retryable error blocks its model, so each case has one of its own
		_, _, _, err := client.Turn(t.Context(), "gemini-"+strconv.Itoa(i), items, nil, nil)
		if assert.Error(err) {
			_, retryable := llmapi.RetryAfter(err)
			assert.Equal(tc.retryable, retryable, tc.violations)
		}
	}
}

// TestGeminiLLM_BlockedPrompt checks that a blocked prompt, to which there are no candidates, is a refusal.
func TestGeminiLLM_BlockedPrompt(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	svc := NewService()
	httpEgressMock := httpegress.NewMock()
	tester := connector.New("tester.client")
	client := geminillmapi.NewClient(tester)
	app := application.New()
	app.Add(svc, httpEgressMock, tester)
	app.RunInTest(t)
	svc.SetAPIKey("test-key")

	httpEgressMock.MockMakeRequest(func(w http.ResponseWriter, r *http.Request) (err error) {
		w.Write([]byte(`{"promptFeedback":{"blockReason":"PROHIBITED_CONTENT"},"usageMetadata":{"promptTokenCount":7}}`))
		return nil
	})
	items := []llmapi.Item{llmapi.NewMessage("user", "Hi").AsItem()}
	_, stopReason, usage, err := client.Turn(t.Context(), "gemini-3.5-flash", items, nil, nil)
	if assert.NoError(err) {
		assert.Equal(llmapi.StopReasonRefusal, stopReason)
		assert.Equal(7, usage.InputTokens)
	}
}

// TestGeminiLLM_ModelInURL checks that the name of a model is one segment of the path of the API.
func TestGeminiLLM_ModelInURL(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	svc := NewService()
	httpEgressMock := httpegress.NewMock()
	tester := connector.New("tester.client")
	client := geminillmapi.NewClient(tester)
	app := application.New()
	app.Add(svc, httpEgressMock, tester)
	app.RunInTest(t)
	svc.SetAPIKey("test-key")

	var sentURI string
	httpEgressMock.MockMakeRequest(func(w http.ResponseWriter, r *http.Request) (err error) {
		req, _ := http.ReadRequest(bufio.NewReader(r.Body))
		sentURI = req.RequestURI
		w.Write([]byte(`{"candidates":[{"content":{"parts":[{"text":"ok"}]},"finishReason":"STOP"}]}`))
		return nil
	})
	items := []llmapi.Item{llmapi.NewMessage("user", "Hi").AsItem()}
	_, _, _, err := client.Turn(t.Context(), "gemini-3.5-flash", items, nil, nil)
	assert.NoError(err)
	assert.True(strings.HasSuffix(sentURI, "/v1beta/models/gemini-3.5-flash:generateContent"), sentURI)
	_, _, _, err = client.Turn(t.Context(), "gemini-x/y?z", items, nil, nil)
	assert.NoError(err)
	assert.True(strings.HasSuffix(sentURI, "/v1beta/models/gemini-x%2Fy%3Fz:generateContent"), sentURI)
}

// TestGeminiLLM_Options checks that the options of a turn are sent, and that the tokens that were cached are not counted twice.
func TestGeminiLLM_Options(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	svc := NewService()
	httpEgressMock := httpegress.NewMock()
	tester := connector.New("tester.client")
	client := geminillmapi.NewClient(tester)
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
	reply = `{"candidates":[{"content":{"parts":[{"text":"ok"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":10,"cachedContentTokenCount":4,"candidatesTokenCount":2}}`
	options := &llmapi.TurnOptions{MaxTokens: 100, Temperature: new(0.5), Effort: "low"}
	_, _, usage, err := client.Turn(t.Context(), "gemini-3.5-flash", items, nil, options)
	assert.NoError(err)
	assert.Contains(sent, `"generationConfig":{"maxOutputTokens":100,"temperature":0.5,"thinkingConfig":{"thinkingLevel":"low"}}`)
	assert.Equal(6, usage.InputTokens)
	assert.Equal(4, usage.CacheReadTokens)

	_, _, _, err = client.Turn(t.Context(), "gemini-3.5-flash", items, nil, &llmapi.TurnOptions{Temperature: new(0.0)})
	assert.NoError(err)
	assert.Contains(sent, `"generationConfig":{"temperature":0}`)

	_, _, _, err = client.Turn(t.Context(), "gemini-3.5-flash", items, nil, &llmapi.TurnOptions{MaxTokens: 100})
	assert.NoError(err)
	assert.Contains(sent, `"generationConfig":{"maxOutputTokens":100}`)
}

// TestGeminiLLM_FinishReason checks the normalized reason for which a turn stopped.
func TestGeminiLLM_FinishReason(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	assert.Equal(llmapi.StopReasonEndTurn, mapFinishReason("STOP", false))
	assert.Equal(llmapi.StopReasonToolUse, mapFinishReason("STOP", true))
	assert.Equal(llmapi.StopReasonMaxTokens, mapFinishReason("MAX_TOKENS", true))
	for _, s := range []string{"SAFETY", "RECITATION", "BLOCKLIST", "PROHIBITED_CONTENT", "SPII"} {
		assert.Equal(llmapi.StopReasonRefusal, mapFinishReason(s, false), s)
	}
	assert.Equal(llmapi.StopReasonUnknown, mapFinishReason("MALFORMED_FUNCTION_CALL", true))
	assert.Equal(llmapi.StopReasonUnknown, mapFinishReason("", false))
}

// TestGeminiLLM_Overload checks that an overload of the API is retried, although it gives no wait.
func TestGeminiLLM_Overload(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	svc := NewService()
	httpEgressMock := httpegress.NewMock()
	tester := connector.New("tester.client")
	client := geminillmapi.NewClient(tester)
	app := application.New()
	app.Add(svc, httpEgressMock, tester)
	app.RunInTest(t)
	svc.SetAPIKey("test-key")

	httpEgressMock.MockMakeRequest(func(w http.ResponseWriter, r *http.Request) (err error) {
		w.WriteHeader(http.StatusServiceUnavailable)
		w.Write([]byte(`{"error":{"status":"UNAVAILABLE","message":"The model is overloaded"}}`))
		return nil
	})
	items := []llmapi.Item{llmapi.NewMessage("user", "Hi").AsItem()}
	_, _, _, err := client.Turn(t.Context(), "gemini-3.5-flash", items, nil, nil)
	if assert.Error(err) {
		wait, retryable := llmapi.RetryAfter(err)
		assert.True(retryable)
		assert.True(wait > 0)
		assert.Equal(http.StatusServiceUnavailable, errors.StatusCode(err))
	}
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
