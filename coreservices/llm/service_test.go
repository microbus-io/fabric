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

package llm

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"io"
	"maps"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"

	"github.com/microbus-io/dwarf/workflow"
	"github.com/microbus-io/errors"
	"github.com/microbus-io/fabric/application"
	"github.com/microbus-io/fabric/connector"
	"github.com/microbus-io/fabric/frame"
	"github.com/microbus-io/fabric/httpx"
	"github.com/microbus-io/fabric/internal/utils"
	"github.com/microbus-io/fabric/pub"
	"github.com/microbus-io/fabric/sub"
	"github.com/microbus-io/testarossa"

	"github.com/microbus-io/fabric/coreservices/chatgptllm"
	"github.com/microbus-io/fabric/coreservices/chatgptllm/chatgptllmapi"
	"github.com/microbus-io/fabric/coreservices/claudellm"
	"github.com/microbus-io/fabric/coreservices/claudellm/claudellmapi"
	"github.com/microbus-io/fabric/coreservices/foreman"
	"github.com/microbus-io/fabric/coreservices/foreman/foremanapi"
	"github.com/microbus-io/fabric/coreservices/geminillm"
	"github.com/microbus-io/fabric/coreservices/geminillm/geminillmapi"
	"github.com/microbus-io/fabric/coreservices/httpegress"
	"github.com/microbus-io/fabric/coreservices/llm/llmapi"
	"github.com/microbus-io/fabric/exampleservices/calculator"
	"github.com/microbus-io/fabric/exampleservices/calculator/calculatorapi"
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
	_ llmapi.Client
	_ httpegress.Service
	_ claudellm.Mock
	_ calculator.Service
)

// MARKER: Chat

func TestLLM_Chat(t *testing.T) { // MARKER: Chat
	t.Parallel()
	ctx := t.Context()
	_ = ctx

	// Initialize the microservice under test
	svc := NewService()

	// Initialize the testers
	tester := connector.New("tester.client")
	client := llmapi.NewClient(tester)
	_ = client

	// Run the testing app
	app := application.New()
	app.Add(
		// HINT: Add microservices or mocks required for this test
		svc,
		tester,
	)
	app.RunInTest(t)

	/*
		HINT: Use the following pattern for each test case

		t.Run("test_case_name", func(t *testing.T) {
			assert := testarossa.For(t)

			items := []llmapi.Item{llmapi.NewMessage("user", "Hello").AsItem()}
			result, usage, _, err := client.Chat(ctx, claudellmapi.Hostname, "claude-haiku-4-5", items, nil, nil)
			assert.Expect(
				result, expectedResult,
				usage.Turns, 1,
				err, nil,
			)
		})
	*/
}

// TestLLM_ChatAnyResolution verifies that an empty/"any" provider is resolved via OnResolveProvider to whichever
// provider answers ok, using a mocked Claude provider so no live API key is needed.
func TestLLM_ChatAnyResolution(t *testing.T) {
	t.Parallel()
	ctx := t.Context()

	svc := NewService()

	// A configured Claude provider: it answers the resolve event and returns a canned turn.
	claudeMock := claudellm.NewMock()
	var asked, used string
	claudeMock.MockOnResolveProvider(func(ctx context.Context, model string) (ok bool, err error) {
		asked = model
		return true, nil
	})
	claudeMock.MockTurn(func(ctx context.Context, model string, items []llmapi.Item, tools []llmapi.Tool, options *llmapi.TurnOptions) (itemsOut []llmapi.Item, stopReason string, usage llmapi.Usage, err error) {
		used = model
		return []llmapi.Item{llmapi.NewMessage("assistant", "Resolved!").AsItem()}, llmapi.StopReasonEndTurn, llmapi.Usage{Turns: 1, Model: "claude-sonnet-4-6"}, nil
	})

	tester := connector.New("tester.client")
	client := llmapi.NewClient(tester)

	app := application.New()
	app.Add(
		svc,
		claudeMock,
		tester,
	)
	app.RunInTest(t)

	t.Run("any resolves to the configured provider", func(t *testing.T) {
		assert := testarossa.For(t)
		items := []llmapi.Item{llmapi.NewMessage("user", "Hello").AsItem()}
		result, _, resolvedProvider, err := client.Chat(ctx, "any", "default", items, nil, nil)
		assert.NoError(err)
		assert.Expect(resolvedProvider, claudellmapi.Hostname)
		assert.Expect(llmapi.LastAssistantMessage(result), "Resolved!")
	})

	t.Run("empty provider and model are any and default", func(t *testing.T) {
		assert := testarossa.For(t)
		items := []llmapi.Item{llmapi.NewMessage("user", "Hello").AsItem()}
		_, _, resolvedProvider, err := client.Chat(ctx, "", "", items, nil, nil)
		assert.Expect(
			err, nil,
			resolvedProvider, claudellmapi.Hostname,
			asked, llmapi.ModelDefault,
			used, llmapi.ModelDefault,
		)
	})
}

// TestLLM_ChatNoProvider verifies that when no provider answers the resolve event ok, Chat returns an error rather
// than silently falling back to a simulated provider.
func TestLLM_ChatNoProvider(t *testing.T) {
	t.Parallel()
	ctx := t.Context()

	svc := NewService()

	claudeMock := claudellm.NewMock()
	claudeMock.MockOnResolveProvider(func(ctx context.Context, model string) (ok bool, err error) {
		return false, nil
	})

	tester := connector.New("tester.client")
	client := llmapi.NewClient(tester)

	app := application.New()
	app.Add(
		svc,
		claudeMock,
		tester,
	)
	app.RunInTest(t)

	t.Run("no configured provider errors", func(t *testing.T) {
		assert := testarossa.For(t)
		items := []llmapi.Item{llmapi.NewMessage("user", "Hello").AsItem()}
		_, _, _, err := client.Chat(ctx, "any", "default", items, nil, nil)
		if assert.Error(err) {
			assert.Equal(http.StatusServiceUnavailable, errors.StatusCode(err))
			assert.Contains(err, "no LLM provider configured")
		}
	})
}

// TestLLM_ChatLive calls the real providers, and is skipped unless LLM_LIVE is set. It reads their API keys from the
// environment.
func TestLLM_ChatLive(t *testing.T) {
	if os.Getenv("LLM_LIVE") == "" {
		t.Skip("set LLM_LIVE=1, ANTHROPIC_API_KEY, GEMINI_API_KEY and OPENAI_API_KEY to run")
	}
	t.Parallel()
	ctx := t.Context()

	svc := NewService()

	claude := claudellm.NewService()
	claude.SetAPIKey(os.Getenv("ANTHROPIC_API_KEY"))

	gemini := geminillm.NewService()
	gemini.SetAPIKey(os.Getenv("GEMINI_API_KEY"))

	chatgpt := chatgptllm.NewService()
	chatgpt.SetAPIKey(os.Getenv("OPENAI_API_KEY"))

	egressSvc := httpegress.NewService()
	calcSvc := calculator.NewService()

	tester := connector.New("tester.client")
	client := llmapi.NewClient(tester)

	app := application.New()
	app.Add(svc, claude, gemini, chatgpt, egressSvc, calcSvc, tester)
	app.RunInTest(t)

	t.Run("text_only_claude", func(t *testing.T) {
		assert := testarossa.For(t)

		items := []llmapi.Item{llmapi.NewMessage("user", "What is the capital of France? Answer in one word.").AsItem()}
		result, _, _, err := client.Chat(ctx, claudellmapi.Hostname, "claude-haiku-4-5", items, nil, nil)
		if assert.NoError(err) {
			t.Log("Response:", result)
			assert.Expect(len(result) > 0, true)
		}
	})

	t.Run("text_only_gemini", func(t *testing.T) {
		assert := testarossa.For(t)

		items := []llmapi.Item{llmapi.NewMessage("user", "What is the capital of Japan? Answer in one word.").AsItem()}
		result, _, _, err := client.Chat(ctx, geminillmapi.Hostname, "gemini-3.5-flash", items, nil, nil)
		if assert.NoError(err) {
			t.Log("Response:", result)
			assert.Expect(len(result) > 0, true)
		}
	})

	t.Run("text_only_chatgpt", func(t *testing.T) {
		assert := testarossa.For(t)

		items := []llmapi.Item{llmapi.NewMessage("user", "What is the capital of Italy? Answer in one word.").AsItem()}
		result, _, _, err := client.Chat(ctx, chatgptllmapi.Hostname, "gpt-5.4-mini", items, nil, nil)
		if assert.NoError(err) {
			t.Log("Response:", result)
			assert.Expect(len(result) > 0, true)
		}
	})

	t.Run("with_tools", func(t *testing.T) {
		assert := testarossa.For(t)
		items := []llmapi.Item{llmapi.NewMessage("user", "What is 6 times 7? Use the calculator tool.").AsItem()}
		tools := []string{calculatorapi.Arithmetic.MethodURL()}
		result, _, _, err := client.Chat(ctx, claudellmapi.Hostname, "claude-haiku-4-5", items, tools, nil)
		if assert.NoError(err) {
			t.Log("Response:", result)
			assert.Expect(len(result) > 0, true)
		}
	})
}

func TestLLM_ChatWithMockedProvider(t *testing.T) {
	t.Parallel()
	ctx := t.Context()

	svc := NewService()
	providerMock := claudellm.NewMock()
	calcSvc := calculator.NewService()

	tester := connector.New("tester.client")
	client := llmapi.NewClient(tester)

	app := application.New()
	app.Add(svc, providerMock, calcSvc, tester)
	app.RunInTest(t)

	t.Run("text_response", func(t *testing.T) {
		assert := testarossa.For(t)

		providerMock.MockTurn(func(ctx context.Context, model string, items []llmapi.Item, tools []llmapi.Tool, options *llmapi.TurnOptions) (outItems []llmapi.Item, stopReason string, usage llmapi.Usage, err error) {
			return []llmapi.Item{llmapi.NewMessage("assistant", "Hello from mocked provider!").AsItem()}, llmapi.StopReasonEndTurn, llmapi.Usage{InputTokens: 5, OutputTokens: 5, Model: model, Turns: 1}, nil
		})
		defer providerMock.MockTurn(nil)

		items := []llmapi.Item{llmapi.NewMessage("user", "Hello").AsItem()}
		result, usage, _, err := client.Chat(ctx, claudellmapi.Hostname, "claude-haiku-4-5", items, nil, nil)
		if assert.NoError(err) {
			// Chat returns the full conversation: the input user message plus the assistant reply.
			assert.Expect(len(result), 2)
			assert.Expect(result[0].Message.Role, "user")
			last := result[len(result)-1]
			assert.Expect(last.Message.Role, "assistant")
			assert.Expect(last.Message.Content, "Hello from mocked provider!")
			assert.Expect(usage.Turns, 1)
			assert.Expect(usage.OutputTokens, 5)
		}
	})

	t.Run("tool_calling", func(t *testing.T) {
		assert := testarossa.For(t)
		callCount := 0
		var toolName string
		providerMock.MockTurn(func(ctx context.Context, model string, items []llmapi.Item, tools []llmapi.Tool, options *llmapi.TurnOptions) (outItems []llmapi.Item, stopReason string, usage llmapi.Usage, err error) {
			callCount++
			if callCount == 1 {
				toolName = tools[0].Name
				return []llmapi.Item{llmapi.ToolCall{
					ID:        "call_1",
					Name:      tools[0].Name,
					Arguments: jsontext.Value(`{"x":3,"op":"+","y":5}`),
				}.AsItem()}, llmapi.StopReasonToolUse, llmapi.Usage{InputTokens: 10, OutputTokens: 5, Model: model, Turns: 1}, nil
			}
			return []llmapi.Item{llmapi.NewMessage("assistant", "3 + 5 = 8").AsItem()}, llmapi.StopReasonEndTurn, llmapi.Usage{InputTokens: 15, OutputTokens: 8, Model: model, Turns: 1}, nil
		})
		defer providerMock.MockTurn(nil)

		items := []llmapi.Item{llmapi.NewMessage("user", "What is 3 + 5?").AsItem()}
		tools := []string{calculatorapi.Arithmetic.MethodURL()}
		result, usage, _, err := client.Chat(ctx, claudellmapi.Hostname, "claude-haiku-4-5", items, tools, nil)
		if assert.NoError(err) {
			assert.Expect(len(result) >= 2, true)
			last := result[len(result)-1]
			assert.Expect(last.Message.Role, "assistant")
			assert.Expect(last.Message.Content, "3 + 5 = 8")
			assert.Expect(usage.Turns, 2)
			assert.Expect(toolName, utils.ToolName("Arithmetic", "GET", "calculator.example:443/arithmetic"))
			assert.True(strings.HasPrefix(toolName, "Arithmetic_"))
		}
	})

	t.Run("nested_type_in_tool_schema", func(t *testing.T) {
		assert := testarossa.For(t)
		var schema string
		providerMock.MockTurn(func(ctx context.Context, model string, items []llmapi.Item, tools []llmapi.Tool, options *llmapi.TurnOptions) (outItems []llmapi.Item, stopReason string, usage llmapi.Usage, err error) {
			schema = string(tools[0].InputSchema)
			return []llmapi.Item{llmapi.NewMessage("assistant", "OK").AsItem()}, llmapi.StopReasonEndTurn, llmapi.Usage{Model: model, Turns: 1}, nil
		})
		defer providerMock.MockTurn(nil)

		items := []llmapi.Item{llmapi.NewMessage("user", "Hello").AsItem()}
		tools := []string{calculatorapi.Distance.MethodURL()}
		_, _, _, err := client.Chat(ctx, claudellmapi.Hostname, "claude-haiku-4-5", items, tools, nil)
		if assert.NoError(err) {
			// The fields of the points are spelled out, since the provider does not have the OpenAPI document
			assert.NotContains(schema, "$ref")
			var decoded struct {
				Properties map[string]struct {
					Description string         `json:"description"`
					Properties  map[string]any `json:"properties"`
				} `json:"properties"`
			}
			assert.NoError(json.Unmarshal([]byte(schema), &decoded))
			assert.Len(decoded.Properties["p1"].Properties, 2)
			assert.Equal("P1 is the first point", decoded.Properties["p1"].Description)
			assert.Len(decoded.Properties["p2"].Properties, 2)
		}
	})

	t.Run("workflow_tool_rejected", func(t *testing.T) {
		assert := testarossa.For(t)
		turned := false
		providerMock.MockTurn(func(ctx context.Context, model string, items []llmapi.Item, tools []llmapi.Tool, options *llmapi.TurnOptions) (outItems []llmapi.Item, stopReason string, usage llmapi.Usage, err error) {
			turned = true
			return []llmapi.Item{llmapi.NewMessage("assistant", "unreachable").AsItem()}, llmapi.StopReasonEndTurn, llmapi.Usage{Model: model, Turns: 1}, nil
		})
		defer providerMock.MockTurn(nil)

		items := []llmapi.Item{llmapi.NewMessage("user", "Hello").AsItem()}
		tools := []string{calculatorapi.Arithmetic.MethodURL(), llmapi.ChatLoop.MethodURL()}
		_, _, _, err := client.Chat(ctx, claudellmapi.Hostname, "claude-haiku-4-5", items, tools, nil)
		if assert.Error(err) {
			assert.Expect(
				errors.StatusCode(err), http.StatusBadRequest,
				turned, false,
			)
			assert.Contains(err.Error(), "ChatLoop")
		}
	})

	t.Run("unknown_tool_url_rejected", func(t *testing.T) {
		assert := testarossa.For(t)
		turned := false
		providerMock.MockTurn(func(ctx context.Context, model string, items []llmapi.Item, tools []llmapi.Tool, options *llmapi.TurnOptions) (outItems []llmapi.Item, stopReason string, usage llmapi.Usage, err error) {
			turned = true
			return []llmapi.Item{llmapi.NewMessage("assistant", "unreachable").AsItem()}, llmapi.StopReasonEndTurn, llmapi.Usage{Model: model, Turns: 1}, nil
		})
		defer providerMock.MockTurn(nil)

		items := []llmapi.Item{llmapi.NewMessage("user", "Hello").AsItem()}
		tools := []string{"https://" + calculatorapi.Hostname + ":443/no-such-endpoint"}
		_, _, _, err := client.Chat(ctx, claudellmapi.Hostname, "claude-haiku-4-5", items, tools, nil)
		if assert.Error(err) {
			assert.Expect(
				errors.StatusCode(err), http.StatusBadRequest,
				turned, false,
			)
		}
	})

	t.Run("task_tool_rejected", func(t *testing.T) {
		assert := testarossa.For(t)
		turned := false
		providerMock.MockTurn(func(ctx context.Context, model string, items []llmapi.Item, tools []llmapi.Tool, options *llmapi.TurnOptions) (outItems []llmapi.Item, stopReason string, usage llmapi.Usage, err error) {
			turned = true
			return []llmapi.Item{llmapi.NewMessage("assistant", "unreachable").AsItem()}, llmapi.StopReasonEndTurn, llmapi.Usage{Model: model, Turns: 1}, nil
		})
		defer providerMock.MockTurn(nil)

		items := []llmapi.Item{llmapi.NewMessage("user", "Hello").AsItem()}
		tools := []string{llmapi.InitChat.MethodURL()}
		_, _, _, err := client.Chat(ctx, claudellmapi.Hostname, "claude-haiku-4-5", items, tools, nil)
		if assert.Error(err) {
			assert.Expect(
				errors.StatusCode(err), http.StatusBadRequest,
				turned, false,
			)
			assert.Contains(err.Error(), "unsupported feature type")
		}
	})

	t.Run("tool_url_with_query_rejected", func(t *testing.T) {
		assert := testarossa.For(t)
		turned := false
		providerMock.MockTurn(func(ctx context.Context, model string, items []llmapi.Item, tools []llmapi.Tool, options *llmapi.TurnOptions) (outItems []llmapi.Item, stopReason string, usage llmapi.Usage, err error) {
			turned = true
			return []llmapi.Item{llmapi.NewMessage("assistant", "unreachable").AsItem()}, llmapi.StopReasonEndTurn, llmapi.Usage{Model: model, Turns: 1}, nil
		})
		defer providerMock.MockTurn(nil)

		items := []llmapi.Item{llmapi.NewMessage("user", "Hello").AsItem()}
		tools := []string{calculatorapi.Arithmetic.MethodURL() + "?op=%2B"}
		_, _, _, err := client.Chat(ctx, claudellmapi.Hostname, "claude-haiku-4-5", items, tools, nil)
		if assert.Error(err) {
			assert.Expect(
				errors.StatusCode(err), http.StatusBadRequest,
				turned, false,
			)
			assert.Contains(err.Error(), "query arguments not allowed")
		}
	})
}

func TestLLM_ChatLoop(t *testing.T) { // MARKER: ChatLoop
	t.Parallel()
	ctx := t.Context()

	svc := NewService()
	providerMock := claudellm.NewMock()
	calcSvc := calculator.NewService()

	tester := connector.New("tester.client")
	exec := llmapi.NewExecutor(tester)

	app := application.New()
	app.Add(svc, providerMock, calcSvc, foreman.NewService(), tester)
	app.RunInTest(t)

	t.Run("text_response", func(t *testing.T) {
		assert := testarossa.For(t)

		providerMock.MockTurn(func(ctx context.Context, model string, items []llmapi.Item, tools []llmapi.Tool, options *llmapi.TurnOptions) (outItems []llmapi.Item, stopReason string, usage llmapi.Usage, err error) {
			return []llmapi.Item{llmapi.NewMessage("assistant", "Hello from the workflow!").AsItem()}, llmapi.StopReasonEndTurn, llmapi.Usage{InputTokens: 5, OutputTokens: 5, Model: model, Turns: 1}, nil
		})
		defer providerMock.MockTurn(nil)

		items := []llmapi.Item{llmapi.NewMessage("user", "Hello").AsItem()}
		out, usage, status, err := exec.ChatLoop(ctx, claudellmapi.Hostname, "claude-haiku-4-5", items, nil, nil)
		assert.Expect(
			err, nil,
			status, workflow.StatusCompleted,
			usage.Turns, 1,
			usage.OutputTokens, 5,
		)
		// Output messages = input history + assistant reply
		if assert.Len(out, 2) {
			last := out[len(out)-1]
			assert.Expect(last.Message.Role, "assistant")
			assert.Expect(last.Message.Content, "Hello from the workflow!")
		}
	})

	t.Run("tool_calling_loop", func(t *testing.T) {
		assert := testarossa.For(t)

		callCount := 0
		providerMock.MockTurn(func(ctx context.Context, model string, items []llmapi.Item, tools []llmapi.Tool, options *llmapi.TurnOptions) (outItems []llmapi.Item, stopReason string, usage llmapi.Usage, err error) {
			callCount++
			if callCount == 1 {
				// First turn: ask for a tool call.
				return []llmapi.Item{llmapi.ToolCall{
					ID:        "call_1",
					Name:      tools[0].Name,
					Arguments: jsontext.Value(`{"x":3,"op":"+","y":5}`),
				}.AsItem()}, llmapi.StopReasonToolUse, llmapi.Usage{InputTokens: 10, OutputTokens: 5, Model: model, Turns: 1}, nil
			}
			// Second turn (after fan-in at nextLLM): finalize.
			return []llmapi.Item{llmapi.NewMessage("assistant", "3 + 5 = 8").AsItem()}, llmapi.StopReasonEndTurn, llmapi.Usage{InputTokens: 15, OutputTokens: 8, Model: model, Turns: 1}, nil
		})
		defer providerMock.MockTurn(nil)

		// ChatLoop's InitChat resolves URLs to tool schemas via the host's OpenAPI document,
		// so we pass the calculator's canonical URL and let InitChat fetch the schema.
		toolURLs := []string{calculatorapi.Arithmetic.MethodURL()}
		items := []llmapi.Item{llmapi.NewMessage("user", "What is 3 + 5?").AsItem()}
		out, usage, status, err := exec.ChatLoop(ctx, claudellmapi.Hostname, "claude-haiku-4-5", items, toolURLs, nil)
		assert.Expect(
			err, nil,
			status, workflow.StatusCompleted,
			usage.Turns, 2,
		)
		// After two turns (with a fan-in round in between), the final assistant reply lands.
		if assert.Len(out, 4) {
			last := out[len(out)-1]
			assert.Expect(last.Message.Role, "assistant")
			assert.Expect(last.Message.Content, "3 + 5 = 8")
		}
	})

	t.Run("conversation_holds_each_item_once", func(t *testing.T) {
		assert := testarossa.For(t)

		// Two rounds of two parallel tool calls each, then an answer
		toolCall := func(id string, name string) llmapi.Item {
			return llmapi.ToolCall{
				ID:        id,
				Name:      name,
				Arguments: jsontext.Value(`{"x":3,"op":"+","y":5}`),
			}.AsItem()
		}
		outline := func(items []llmapi.Item) (outline []string) {
			for _, item := range items {
				switch item.Type() {
				case llmapi.ItemMessage:
					outline = append(outline, item.Message.Content)
				case llmapi.ItemToolCall:
					outline = append(outline, "call "+item.ToolCall.ID)
				case llmapi.ItemToolResult:
					outline = append(outline, "result "+item.ToolResult.CallID)
				}
			}
			return outline
		}
		var seen [][]string
		providerMock.MockTurn(func(ctx context.Context, model string, items []llmapi.Item, tools []llmapi.Tool, options *llmapi.TurnOptions) (outItems []llmapi.Item, stopReason string, usage llmapi.Usage, err error) {
			seen = append(seen, outline(items))
			usage = llmapi.Usage{Model: model, Turns: 1}
			switch len(seen) {
			case 1:
				return []llmapi.Item{toolCall("a", tools[0].Name), toolCall("b", tools[0].Name)}, llmapi.StopReasonToolUse, usage, nil
			case 2:
				return []llmapi.Item{toolCall("c", tools[0].Name), toolCall("d", tools[0].Name)}, llmapi.StopReasonToolUse, usage, nil
			case 3:
				return []llmapi.Item{llmapi.NewMessage("assistant", "done").AsItem()}, llmapi.StopReasonEndTurn, usage, nil
			default:
				return []llmapi.Item{llmapi.NewMessage("assistant", "more").AsItem()}, llmapi.StopReasonEndTurn, usage, nil
			}
		})
		defer providerMock.MockTurn(nil)

		fm := foremanapi.NewClient(tester)
		flowKey, err := fm.Create(ctx, llmapi.ChatLoop.URL(), llmapi.ChatLoopIn{
			Provider: claudellmapi.Hostname,
			Model:    "claude-haiku-4-5",
			Items:    []llmapi.Item{llmapi.NewMessage("user", "go").AsItem()},
			ToolURLs: []string{calculatorapi.Arithmetic.MethodURL()},
		}, nil)
		assert.NoError(err)
		conversation := func(flowKey string) []string {
			outcome, err := fm.Await(ctx, flowKey)
			if !assert.NoError(err) || !assert.Equal(workflow.StatusCompleted, outcome.Status, outcome.Error) {
				return nil
			}
			var out llmapi.ChatLoopOut
			assert.NoError(outcome.State.Parse(&out))
			return outline(out.ItemsOut)
		}
		round1 := []string{"go", "call a", "call b", "result a", "result b"}
		round2 := append(slices.Clone(round1), "call c", "call d", "result c", "result d")
		final := append(slices.Clone(round2), "done")
		assert.Equal(final, conversation(flowKey))
		assert.Equal([][]string{{"go"}, round1, round2}, seen)

		// Continue adds the items it is given to the conversation
		nextKey, err := fm.Continue(ctx, flowKey, map[string]any{
			"items": []llmapi.Item{llmapi.NewMessage("user", "again").AsItem()},
		}, nil)
		assert.NoError(err)
		assert.Equal(append(slices.Clone(final), "again", "more"), conversation(nextKey))
	})

	t.Run("round_limit_forces_final_toolless_call", func(t *testing.T) {
		assert := testarossa.For(t)

		// A model that always asks for another tool call while tools are offered. With MaxToolRounds=1
		// the loop must not end on a dangling tool_use: it executes the one round, then makes a final
		// call with no tools, forcing a text answer (mirroring the live Chat loop).
		var toollessCalls int
		providerMock.MockTurn(func(ctx context.Context, model string, items []llmapi.Item, tools []llmapi.Tool, options *llmapi.TurnOptions) (outItems []llmapi.Item, stopReason string, usage llmapi.Usage, err error) {
			if len(tools) == 0 {
				toollessCalls++
				return []llmapi.Item{llmapi.NewMessage("assistant", "Final answer after limit").AsItem()}, llmapi.StopReasonEndTurn, llmapi.Usage{InputTokens: 5, OutputTokens: 3, Model: model, Turns: 1}, nil
			}
			return []llmapi.Item{llmapi.ToolCall{
				ID:        "call_x",
				Name:      tools[0].Name,
				Arguments: jsontext.Value(`{"x":1,"op":"+","y":1}`),
			}.AsItem()}, llmapi.StopReasonToolUse, llmapi.Usage{InputTokens: 10, OutputTokens: 5, Model: model, Turns: 1}, nil
		})
		defer providerMock.MockTurn(nil)

		toolURLs := []string{calculatorapi.Arithmetic.MethodURL()}
		items := []llmapi.Item{llmapi.NewMessage("user", "Keep calling tools").AsItem()}
		opts := &llmapi.ChatOptions{MaxToolRounds: 1}
		out, _, status, err := exec.ChatLoop(ctx, claudellmapi.Hostname, "claude-haiku-4-5", items, toolURLs, opts)
		assert.Expect(
			err, nil,
			status, workflow.StatusCompleted,
			toollessCalls, 1,
		)
		// The conversation ends on a text answer, not an unexecuted tool_use.
		if assert.Expect(len(out) >= 1, true) {
			last := out[len(out)-1]
			if assert.Expect(last.Type(), llmapi.ItemMessage) {
				assert.Expect(last.Message.Role, "assistant")
				assert.Expect(last.Message.Content, "Final answer after limit")
			}
		}
	})

	t.Run("continuation_after_round_limit_has_tools", func(t *testing.T) {
		assert := testarossa.For(t)

		var offered []int // The number of tools offered in each turn
		providerMock.MockTurn(func(ctx context.Context, model string, items []llmapi.Item, tools []llmapi.Tool, options *llmapi.TurnOptions) (outItems []llmapi.Item, stopReason string, usage llmapi.Usage, err error) {
			offered = append(offered, len(tools))
			if len(tools) == 0 {
				return []llmapi.Item{llmapi.NewMessage("assistant", "2").AsItem()}, llmapi.StopReasonEndTurn, llmapi.Usage{Model: model, Turns: 1}, nil
			}
			return []llmapi.Item{llmapi.ToolCall{
				ID:        "call_" + strconv.Itoa(len(offered)),
				Name:      tools[0].Name,
				Arguments: jsontext.Value(`{"x":1,"op":"+","y":1}`),
			}.AsItem()}, llmapi.StopReasonToolUse, llmapi.Usage{Model: model, Turns: 1}, nil
		})
		defer providerMock.MockTurn(nil)

		fm := foremanapi.NewClient(tester)
		user := []llmapi.Item{llmapi.NewMessage("user", "What is 1 + 1?").AsItem()}
		flowKey, err := fm.Create(ctx, llmapi.ChatLoop.URL(), llmapi.ChatLoopIn{
			Provider: claudellmapi.Hostname,
			Model:    "claude-haiku-4-5",
			Items:    user,
			ToolURLs: []string{calculatorapi.Arithmetic.MethodURL()},
			Options:  &llmapi.ChatOptions{MaxToolRounds: 1},
		}, nil)
		assert.Must(assert.NoError(err))
		outcome, err := fm.Await(ctx, flowKey)
		assert.Must(assert.NoError(err))
		assert.Equal(workflow.StatusCompleted, outcome.Status, outcome.Error)
		assert.Equal([]int{1, 0}, offered)

		flowKey, err = fm.Continue(ctx, flowKey, map[string]any{"items": user}, nil)
		assert.Must(assert.NoError(err))
		outcome, err = fm.Await(ctx, flowKey)
		assert.Must(assert.NoError(err))
		assert.Equal(workflow.StatusCompleted, outcome.Status, outcome.Error)
		assert.Equal([]int{1, 0, 1, 0}, offered)

		// The usage is that of the whole conversation
		var out llmapi.ChatLoopOut
		assert.NoError(outcome.State.Parse(&out))
		assert.Equal(4, out.Usage.Turns)
	})

	t.Run("options_reach_every_turn", func(t *testing.T) {
		assert := testarossa.For(t)

		var seen []*llmapi.TurnOptions
		providerMock.MockTurn(func(ctx context.Context, model string, items []llmapi.Item, tools []llmapi.Tool, options *llmapi.TurnOptions) (outItems []llmapi.Item, stopReason string, usage llmapi.Usage, err error) {
			seen = append(seen, options)
			if len(tools) == 0 {
				return []llmapi.Item{llmapi.NewMessage("assistant", "2").AsItem()}, llmapi.StopReasonEndTurn, llmapi.Usage{Model: model, Turns: 1}, nil
			}
			return []llmapi.Item{llmapi.ToolCall{
				ID:        "a",
				Name:      tools[0].Name,
				Arguments: jsontext.Value(`{"x":1,"op":"+","y":1}`),
			}.AsItem()}, llmapi.StopReasonToolUse, llmapi.Usage{Model: model, Turns: 1}, nil
		})
		defer providerMock.MockTurn(nil)

		items := []llmapi.Item{llmapi.NewMessage("user", "What is 1 + 1?").AsItem()}
		toolURLs := []string{calculatorapi.Arithmetic.MethodURL()}
		for _, tc := range []struct {
			options  llmapi.ChatOptions
			expected *llmapi.TurnOptions
		}{
			{llmapi.ChatOptions{}, nil},
			{llmapi.ChatOptions{MaxTokens: 100}, &llmapi.TurnOptions{MaxTokens: 100}},
			{llmapi.ChatOptions{Temperature: new(0.5)}, &llmapi.TurnOptions{Temperature: new(0.5)}},
			{llmapi.ChatOptions{Temperature: new(0.0)}, &llmapi.TurnOptions{Temperature: new(0.0)}},
			{llmapi.ChatOptions{Effort: "low"}, &llmapi.TurnOptions{Effort: "low"}},
		} {
			tc.options.MaxToolRounds = 1
			seen = nil
			_, _, _, err := llmapi.NewClient(tester).Chat(ctx, claudellmapi.Hostname, "claude-haiku-4-5", items, toolURLs, &tc.options)
			assert.NoError(err)
			assert.Equal([]*llmapi.TurnOptions{tc.expected, tc.expected}, seen)

			seen = nil
			_, _, _, err = exec.ChatLoop(ctx, claudellmapi.Hostname, "claude-haiku-4-5", items, toolURLs, &tc.options)
			assert.NoError(err)
			assert.Equal([]*llmapi.TurnOptions{tc.expected, tc.expected}, seen)
		}
	})
}

// TestLLM_ShutdownCutsOff checks that a shutdown that cuts off a tool or the resolution of a provider is reported as such, for
// which the foreman runs the task again, rather than as a failure of the tool or as a missing provider.
func TestLLM_ShutdownCutsOff(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	assert := testarossa.For(t)

	running := make(chan bool, 2)
	release := make(chan bool)
	slow := connector.New("slow.test")
	err := slow.Subscribe("Work", func(w http.ResponseWriter, r *http.Request) error {
		running <- true
		<-release
		return httpx.WriteOutputPayload(w, struct{}{})
	}, sub.At("POST", "/work"), sub.Function(struct{}{}, struct{}{}))
	assert.NoError(err)

	svc := NewService()
	providerMock := claudellm.NewMock()
	providerMock.MockOnResolveProvider(func(ctx context.Context, model string) (ok bool, err error) {
		running <- true
		<-release
		return true, nil
	})
	tester := connector.New("tester.client")
	app := application.New()
	app.Add(svc, providerMock, slow, tester)
	app.RunInTest(t)
	defer close(release)

	tools, err := svc.fetchTools(ctx, []string{"https://slow.test/work"})
	assert.Must(assert.NoError(err))

	// A tool that runs out of time is a failure that the LLM is told of
	briefCtx, cancel := context.WithTimeout(ctx, 200*time.Millisecond)
	defer cancel()
	result, err := svc.executeTool(briefCtx, llmapi.ToolCall{ID: "a", Name: tools[0].Name}, tools)
	assert.NoError(err)
	assert.Contains(result.Output, `{"error":`)
	<-running

	flow := workflow.NewRawFlow()
	flow.Set("toolSchemas", tools)
	failures := make(chan error, 2)
	go func() {
		_, err := llmapi.NewExecutor(tester).WithInputFlow(flow).ExecuteTool(ctx, llmapi.ToolCall{ID: "a", Name: tools[0].Name})
		failures <- err
	}()
	go func() {
		failures <- llmapi.NewExecutor(tester).InitChat(ctx, llmapi.ProviderAny, "", nil, nil, nil)
	}()
	<-running
	<-running

	shutdownCtx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	err = svc.Shutdown(shutdownCtx)
	assert.NoError(err)
	for range 2 {
		err = <-failures
		assert.Equal("severed", errors.FaultCode(err), "%v", err)
		assert.Equal(http.StatusServiceUnavailable, errors.StatusCode(err))
	}
}

// TestLLM_CallLLMRateLimitRetry verifies CallLLM's reactive backoff: a provider error carrying a retryAfter is
// retried (the property survives the bus round-trip and drives flow.Retry) after the backoff plus the retryAfter, until
// the backoff passes the RateLimitHorizon. An error without a retryAfter is permanent.
func TestLLM_CallLLMRateLimitRetry(t *testing.T) {
	t.Parallel()
	ctx := t.Context()

	svc := NewService()
	// The first retry backs off about a second, the second two more, so a throttle that does not end fails after one
	svc.SetRateLimitHorizon(2 * time.Second)
	providerMock := claudellm.NewMock()
	fmn := foreman.NewService()

	tester := connector.New("tester.client")
	exec := llmapi.NewExecutor(tester)

	app := application.New()
	app.Add(svc, providerMock, fmn, tester)
	app.RunInTest(t)

	t.Run("retries_then_succeeds", func(t *testing.T) {
		assert := testarossa.For(t)

		callCount := 0
		providerMock.MockTurn(func(ctx context.Context, model string, items []llmapi.Item, tools []llmapi.Tool, options *llmapi.TurnOptions) (outItems []llmapi.Item, stopReason string, usage llmapi.Usage, err error) {
			callCount++
			if callCount == 1 {
				return nil, "", llmapi.Usage{}, errors.New("rate limited", http.StatusTooManyRequests, "retryAfter", "1500ms")
			}
			return []llmapi.Item{llmapi.NewMessage("assistant", "Recovered after backoff").AsItem()}, llmapi.StopReasonEndTurn, llmapi.Usage{InputTokens: 5, OutputTokens: 5, Model: model, Turns: 1}, nil
		})
		defer providerMock.MockTurn(nil)

		items := []llmapi.Item{llmapi.NewMessage("user", "Hello").AsItem()}
		started := time.Now()
		out, _, status, err := exec.ChatLoop(ctx, claudellmapi.Hostname, "claude-haiku-4-5", items, nil, nil)
		elapsed := time.Since(started)
		assert.Expect(
			err, nil,
			status, workflow.StatusCompleted,
			callCount, 2,
		)
		// The retry waits for the backoff, at least 800ms, and the retryAfter on top of it
		assert.True(elapsed >= 2300*time.Millisecond, "retry should wait the backoff plus retryAfter, waited %v", elapsed)
		// The conversation survives the wait
		if assert.Len(out, 2) {
			assert.Expect(
				out[0].Message.Content, "Hello",
				out[1].Message.Content, "Recovered after backoff",
			)
		}
	})

	t.Run("exhausts_and_fails", func(t *testing.T) {
		assert := testarossa.For(t)
		// The call retries once, and fails when the next backoff would pass the horizon
		callCount := 0
		providerMock.MockTurn(func(ctx context.Context, model string, items []llmapi.Item, tools []llmapi.Tool, options *llmapi.TurnOptions) (outItems []llmapi.Item, stopReason string, usage llmapi.Usage, err error) {
			callCount++
			return nil, "", llmapi.Usage{}, errors.New("rate limited", http.StatusTooManyRequests, "retryAfter", "200ms")
		})
		defer providerMock.MockTurn(nil)

		items := []llmapi.Item{llmapi.NewMessage("user", "Hello").AsItem()}
		_, _, status, _ := exec.ChatLoop(ctx, claudellmapi.Hostname, "claude-haiku-4-5", items, nil, nil)
		assert.Expect(status, workflow.StatusFailed)
		assert.True(callCount >= 2, "expected at least one retry before giving up, got %d calls", callCount)
	})

	t.Run("waits_for_a_provider_that_is_off_the_bus", func(t *testing.T) {
		assert := testarossa.For(t)

		lateMock := claudellm.NewMock()
		lateMock.SetHostname("late.llm.test")
		lateMock.MockTurn(func(ctx context.Context, model string, items []llmapi.Item, tools []llmapi.Tool, options *llmapi.TurnOptions) (outItems []llmapi.Item, stopReason string, usage llmapi.Usage, err error) {
			return []llmapi.Item{llmapi.NewMessage("assistant", "Back").AsItem()}, llmapi.StopReasonEndTurn, llmapi.Usage{Model: model, Turns: 1}, nil
		})
		lateMock.SetDeployment(svc.Deployment())
		lateMock.SetPlane(svc.Plane())
		started := make(chan error, 1)
		time.AfterFunc(400*time.Millisecond, func() { started <- lateMock.Startup(ctx) })
		defer lateMock.Shutdown(ctx)

		items := []llmapi.Item{llmapi.NewMessage("user", "Hello").AsItem()}
		out, _, status, err := exec.ChatLoop(ctx, "late.llm.test", "claude-haiku-4-5", items, nil, nil)
		assert.NoError(<-started)
		assert.Expect(err, nil, status, workflow.StatusCompleted, llmapi.LastAssistantMessage(out), "Back")

		// One that stays away fails the flow when the horizon is over
		_, _, status, _ = exec.ChatLoop(ctx, "missing.llm.test", "claude-haiku-4-5", items, nil, nil)
		assert.Expect(status, workflow.StatusFailed)
	})

	t.Run("no_retry_after_is_permanent", func(t *testing.T) {
		assert := testarossa.For(t)

		callCount := 0
		providerMock.MockTurn(func(ctx context.Context, model string, items []llmapi.Item, tools []llmapi.Tool, options *llmapi.TurnOptions) (outItems []llmapi.Item, stopReason string, usage llmapi.Usage, err error) {
			callCount++
			return nil, "", llmapi.Usage{}, errors.New("bad request", http.StatusBadRequest)
		})
		defer providerMock.MockTurn(nil)

		items := []llmapi.Item{llmapi.NewMessage("user", "Hello").AsItem()}
		_, _, status, _ := exec.ChatLoop(ctx, claudellmapi.Hostname, "claude-haiku-4-5", items, nil, nil)
		assert.Expect(status, workflow.StatusFailed)
		// No retryAfter => permanent => a single attempt, no retries.
		assert.Expect(callCount, 1)
	})
}

func TestLLM_OnResolveProvider(t *testing.T) { // MARKER: OnResolveProvider
	t.Parallel()
	ctx := t.Context()
	_ = ctx

	// Initialize the microservice under test
	svc := NewService()

	// Initialize the testers
	tester := connector.New("tester.client")
	trigger := llmapi.NewMulticastTrigger(tester)
	hook := llmapi.NewHook(tester)
	_ = trigger
	_ = hook

	// Run the testing app
	app := application.New()
	app.Add(
		// HINT: Add microservices or mocks required for this test
		svc,
		tester,
	)
	app.RunInTest(t)

	/*
		HINT: Fill in test cases using the following pattern.
		Enter distinct alphanumeric queue names in sub.Queue when hooking multiple times to simulate multiple clients.

		t.Run("test_case_name", func(t *testing.T) {
			assert := testarossa.For(t)

			unsub, err := hook.WithOptions(sub.Queue("UniqueQueueName")).OnResolveProvider(
				func(ctx context.Context, model string) (ok bool, err error) {
					// Implement event sink here...
					return ok, nil
				},
			)
			if assert.NoError(err) {
				defer unsub()
			}
			for e := range trigger.OnResolveProvider(ctx, model) {
				if frame.Of(e.HTTPResponse).FromHost() == tester.Hostname() {
					ok, err := e.Get()
					assert.Expect(
						ok, expectedOk,
						err, nil,
					)
				}
			}
		})
	*/
}

func TestLLM_Turn(t *testing.T) { // MARKER: Turn
	t.Parallel()
	ctx := t.Context()
	_ = ctx

	// Initialize the microservice under test
	svc := NewService()

	// Initialize the tester client
	tester := connector.New("tester.client")
	client := llmapi.NewClient(tester)
	_ = client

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

			itemsOut, stopReason, usage, err := client.Turn(ctx, model, items, tools, options)
			assert.Expect(
				itemsOut, expectedItemsOut,
				stopReason, expectedStopReason,
				usage, expectedUsage,
				err, nil,
			)
		})
	*/
}

func TestLLM_InitChat(t *testing.T) { // MARKER: InitChat
	t.Parallel()
	ctx := t.Context()
	_ = ctx

	// Initialize the microservice under test
	svc := NewService()

	// Initialize the tester
	tester := connector.New("tester.client")
	exec := llmapi.NewExecutor(tester)
	_ = exec

	// Run the testing app
	app := application.New()
	app.Add(
		// HINT: Add microservices or mocks required for this test
		svc,
		tester,
	)
	app.RunInTest(t)

	/*
		HINT: Fill in test cases using the following pattern.
		Use WithOutputFlow to also verify control signals (Goto, Retry, Interrupt, Sleep) if applicable.

		t.Run("test_case_name", func(t *testing.T) {
			assert := testarossa.For(t)

			err := exec.InitChat(ctx, provider, model, items, toolURLs, options)
			assert.NoError(err)
		})
	*/
}

func TestLLM_CallLLM(t *testing.T) { // MARKER: CallLLM
	t.Parallel()
	ctx := t.Context()
	_ = ctx

	// Initialize the microservice under test
	svc := NewService()

	// Initialize the tester
	tester := connector.New("tester.client")
	exec := llmapi.NewExecutor(tester)
	_ = exec

	// Run the testing app
	app := application.New()
	app.Add(
		// HINT: Add microservices or mocks required for this test
		svc,
		tester,
	)
	app.RunInTest(t)

	/*
		HINT: Fill in test cases using the following pattern.
		Use WithOutputFlow to also verify control signals (Goto, Retry, Interrupt, Sleep) if applicable.

		t.Run("test_case_name", func(t *testing.T) {
			assert := testarossa.For(t)

			itemsOut, pendingToolCalls, turnUsage, err := exec.CallLLM(ctx, provider, model, items, toolResults)
			assert.Expect(
				itemsOut, expectedItemsOut,
				pendingToolCalls, expectedPendingToolCalls,
				turnUsage, expectedTurnUsage,
				err, nil,
			)
		})
	*/
}

func TestLLM_ProcessResponse(t *testing.T) { // MARKER: ProcessResponse
	t.Parallel()
	ctx := t.Context()
	_ = ctx

	// Initialize the microservice under test
	svc := NewService()

	// Initialize the tester
	tester := connector.New("tester.client")
	exec := llmapi.NewExecutor(tester)
	_ = exec

	// Run the testing app
	app := application.New()
	app.Add(
		// HINT: Add microservices or mocks required for this test
		svc,
		tester,
	)
	app.RunInTest(t)

	/*
		HINT: Fill in test cases using the following pattern.
		Use WithOutputFlow to also verify control signals (Goto, Retry, Interrupt, Sleep) if applicable.

		t.Run("test_case_name", func(t *testing.T) {
			assert := testarossa.For(t)

			toolsRequested, toolRoundsOut, usageOut, err := exec.ProcessResponse(ctx, pendingToolCalls, turnUsage, toolRounds)
			assert.Expect(
				toolsRequested, expectedToolsRequested,
				toolRoundsOut, expectedToolRoundsOut,
				usageOut, expectedUsageOut,
				err, nil,
			)
		})
	*/
}

func TestLLM_ExecuteTool(t *testing.T) { // MARKER: ExecuteTool
	t.Parallel()
	ctx := t.Context()
	_ = ctx

	// Initialize the microservice under test
	svc := NewService()

	// Initialize the tester
	tester := connector.New("tester.client")
	exec := llmapi.NewExecutor(tester)
	_ = exec

	// Run the testing app
	app := application.New()
	app.Add(
		// HINT: Add microservices or mocks required for this test
		svc,
		tester,
	)
	app.RunInTest(t)

	/*
		HINT: Fill in test cases using the following pattern.
		Use WithOutputFlow to also verify control signals (Goto, Retry, Interrupt, Sleep) if applicable.

		t.Run("test_case_name", func(t *testing.T) {
			assert := testarossa.For(t)

			toolResults, err := exec.ExecuteTool(ctx, currentTool)
			assert.Expect(
				toolResults, expectedToolResults,
				err, nil,
			)
		})
	*/
}

type listBodyIn struct {
	HTTPRequestBody []string `json:"-"`
}
type listBodyOut struct {
	N int `json:"n"`
}

// TestLLM_ToolInputNotObject checks that an endpoint whose body cannot be an object is refused as a tool.
func TestLLM_ToolInputNotObject(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	assert := testarossa.For(t)

	toolSvc := connector.New("list.body.test")
	err := toolSvc.Subscribe("ListBody", func(w http.ResponseWriter, r *http.Request) error {
		return nil
	}, sub.Function(listBodyIn{}, listBodyOut{}))
	assert.NoError(err)

	tester := connector.New("tester.client")
	app := application.New()
	app.Add(NewService(), claudellm.NewMock(), toolSvc, tester)
	app.RunInTest(t)

	items := []llmapi.Item{llmapi.NewMessage("user", "Hello").AsItem()}
	_, _, _, err = llmapi.NewClient(tester).Chat(ctx, claudellmapi.Hostname, "claude-haiku-4-5", items,
		[]string{"https://list.body.test/list-body"}, nil)
	assert.Contains(err, "tool input is not an object")
	assert.Equal(http.StatusBadRequest, errors.StatusCode(err))
}

// storeIn has arguments in the path and the query beside a body.
type storeIn struct {
	Key             string      `json:"key"`
	Notify          bool        `json:"notify"`
	HTTPRequestBody storeRecord `json:"-"`
}
type storeRecord struct {
	Name string `json:"name"`
}
type storeOut struct {
	Key    string      `json:"key"`
	Notify bool        `json:"notify"`
	Record storeRecord `json:"record"`
}

// labelIn has arguments beside a body that can have any field.
type labelIn struct {
	Key             string            `json:"key"`
	Count           int64             `json:"count"`
	HTTPRequestBody map[string]string `json:"-"`
}
type labelOut struct {
	Key    string            `json:"key"`
	Count  int64             `json:"count"`
	Labels map[string]string `json:"labels"`
}

// subscribeStore subscribes two functions that return the arguments that they were given.
func subscribeStore(c *connector.Connector) error {
	err := c.Subscribe("Label", func(w http.ResponseWriter, r *http.Request) error {
		var in labelIn
		err := httpx.ReadInputPayload(r, "/label/{key}", &in)
		if err != nil {
			return errors.Trace(err)
		}
		return httpx.WriteOutputPayload(w, labelOut{
			Key:    in.Key,
			Count:  in.Count,
			Labels: in.HTTPRequestBody,
		})
	}, sub.At("PUT", "/label/{key}"), sub.Function(labelIn{}, labelOut{}))
	if err != nil {
		return errors.Trace(err)
	}
	return c.Subscribe("Store", func(w http.ResponseWriter, r *http.Request) error {
		var in storeIn
		err := httpx.ReadInputPayload(r, "/store/{key}", &in)
		if err != nil {
			return errors.Trace(err)
		}
		return httpx.WriteOutputPayload(w, storeOut{
			Key:    in.Key,
			Notify: in.Notify,
			Record: in.HTTPRequestBody,
		})
	}, sub.At("PUT", "/store/{key}"), sub.Function(storeIn{}, storeOut{}))
}

// TestLLM_ToolPathArguments checks that a tool with an httpRequestBody gets the arguments in its path and its query too.
func TestLLM_ToolPathArguments(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	assert := testarossa.For(t)

	svc := NewService()
	toolSvc := connector.New("path.arguments.test")
	assert.NoError(subscribeStore(toolSvc))
	app := application.New()
	app.Add(svc, toolSvc)
	app.RunInTest(t)

	tools, err := svc.fetchTools(ctx, []string{
		"PUT https://path.arguments.test/store/{key}",
		"PUT https://path.arguments.test/label/{key}",
	})
	assert.NoError(err)
	if !assert.Len(tools, 2) {
		return
	}
	for _, tc := range []struct {
		tool      int
		arguments string
		expected  string
	}{
		{0, `{"key":"a/b","name":"Ann","notify":true}`, `{"key":"a/b","notify":true,"record":{"name":"Ann"}}`},
		{0, `{"key":null,"name":"Ann","notify":null}`, `{"key":"","notify":false,"record":{"name":"Ann"}}`},
		{0, `{"key":"../x?notify=true#y"}`, `{"key":"../x?notify=true#y","notify":false,"record":{"name":""}}`},
		{0, `{"key":"a","notify":"yes"}`, `{"error":"invalid value for argument 'notify' of type bool"}`},
		{1, `{"key":"a/b","count":9007199254740993,"color":"red"}`, `{"key":"a/b","count":9007199254740993,"labels":{"color":"red"}}`},
	} {
		result, err := svc.executeTool(ctx, llmapi.ToolCall{
			Name:      tools[tc.tool].Name,
			Arguments: jsontext.Value(tc.arguments),
		}, tools)
		assert.NoError(err)
		assert.Equal(tc.expected, strings.TrimSpace(result.Output), tc.arguments)
	}
}

// TestLLM_ToolErrorDetails checks that the message of an internal error is whole only in LOCAL and TESTING.
func TestLLM_ToolErrorDetails(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	message := func(deployment string, err error) string {
		svc := NewService()
		assert.NoError(svc.SetDeployment(deployment))
		var result struct {
			Error string `json:"error"`
		}
		assert.NoError(json.Unmarshal(svc.toolErrorResult(err), &result))
		return result.Error
	}
	internal, invalid := "internal server error", "city is required"
	for _, deployment := range []string{connector.LAB, connector.PROD} {
		assert.Equal(internal, message(deployment, errors.New("SELECT secret")))
		assert.Equal(invalid, message(deployment, errors.New("city is required", http.StatusBadRequest)))
	}
	for _, deployment := range []string{connector.LOCAL, connector.TESTING} {
		assert.Equal("SELECT secret", message(deployment, errors.New("SELECT secret")))
		assert.Equal(invalid, message(deployment, errors.New("city is required", http.StatusBadRequest)))
	}
}

// TestLLM_ToolLoop runs each case through both Chat and ChatLoop, which run the tools of a conversation alike.
func TestLLM_ToolLoop(t *testing.T) {
	t.Parallel()

	toolCall := func(id string, name string) llmapi.Item {
		return llmapi.ToolCall{
			ID:        id,
			Name:      name,
			Arguments: jsontext.Value(`{"x":3,"op":"+","y":5}`),
		}.AsItem()
	}
	message := func(content string) llmapi.Item {
		return llmapi.NewMessage("assistant", content).AsItem()
	}
	type turn struct {
		items      []llmapi.Item
		stopReason string
	}
	arithmetic := utils.ToolName("Arithmetic", "GET", "calculator.example:443/arithmetic")
	const sum = `{"xEcho":3,"opEcho":"+","yEcho":5,"result":8}`

	for _, tc := range []struct {
		name         string
		turns        []turn
		maxRounds    int
		conversation []string // After the user's message
		failure      string
	}{
		{
			name: "text_after_tool_call",
			turns: []turn{
				{[]llmapi.Item{toolCall("a", arithmetic), message("let me see")}, llmapi.StopReasonToolUse},
				{[]llmapi.Item{message("8")}, llmapi.StopReasonEndTurn},
			},
			conversation: []string{"call a", "let me see", "result a " + sum, "8"},
		},
		{
			name: "text_between_tool_calls",
			turns: []turn{
				{[]llmapi.Item{toolCall("a", arithmetic), message("and"), toolCall("b", arithmetic)}, llmapi.StopReasonToolUse},
				{[]llmapi.Item{message("8")}, llmapi.StopReasonEndTurn},
			},
			conversation: []string{"call a", "and", "call b", "result a " + sum, "result b " + sum, "8"},
		},
		{
			name: "unknown_tool",
			turns: []turn{
				{[]llmapi.Item{toolCall("a", "Arithmetic")}, llmapi.StopReasonToolUse},
				{[]llmapi.Item{toolCall("b", arithmetic)}, llmapi.StopReasonToolUse},
				{[]llmapi.Item{message("8")}, llmapi.StopReasonEndTurn},
			},
			conversation: []string{
				"call a", `result a {"error":"tool not found: Arithmetic"}`,
				"call b", "result b " + sum,
				"8",
			},
		},
		{
			name: "refused_turn",
			turns: []turn{
				{[]llmapi.Item{toolCall("a", arithmetic)}, llmapi.StopReasonRefusal},
			},
			conversation: []string{"call a", `result a {"error":"tool call not executed"}`},
		},
		{
			name: "tool_calls_in_ended_turn",
			turns: []turn{
				{[]llmapi.Item{toolCall("a", arithmetic), message("8"), toolCall("b", arithmetic)}, llmapi.StopReasonEndTurn},
			},
			conversation: []string{
				"call a", "8", "call b",
				`result a {"error":"tool call not executed"}`, `result b {"error":"tool call not executed"}`,
			},
		},
		{
			name:      "tool_call_in_ended_final_turn",
			maxRounds: 1,
			turns: []turn{
				{[]llmapi.Item{toolCall("a", arithmetic)}, llmapi.StopReasonToolUse},
				{[]llmapi.Item{message("8"), toolCall("b", arithmetic)}, llmapi.StopReasonEndTurn},
			},
			conversation: []string{"call a", "result a " + sum, "8", "call b", `result b {"error":"tool call not executed"}`},
		},
		{
			name:      "tool_call_in_final_turn",
			maxRounds: 1,
			turns: []turn{
				{[]llmapi.Item{toolCall("a", arithmetic)}, llmapi.StopReasonToolUse},
				{[]llmapi.Item{message("more"), toolCall("b", arithmetic)}, llmapi.StopReasonToolUse},
			},
			failure: "LLM called a tool after the limit of tool rounds",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			assert := testarossa.For(t)

			taken := 0
			providerMock := claudellm.NewMock()
			providerMock.MockTurn(func(ctx context.Context, model string, items []llmapi.Item, tools []llmapi.Tool, options *llmapi.TurnOptions) (outItems []llmapi.Item, stopReason string, usage llmapi.Usage, err error) {
				if taken == len(tc.turns) {
					return nil, "", llmapi.Usage{}, errors.New("unexpected turn", http.StatusTeapot)
				}
				turn := tc.turns[taken]
				taken++
				return turn.items, turn.stopReason, llmapi.Usage{Model: model, Turns: 1}, nil
			})
			tester := connector.New("tester.client")
			app := application.New()
			app.Add(NewService(), providerMock, calculator.NewService(), foreman.NewService(), tester)
			app.RunInTest(t)

			prompt := []llmapi.Item{llmapi.NewMessage("user", "What is 3 + 5?").AsItem()}
			toolURLs := []string{calculatorapi.Arithmetic.MethodURL()}
			options := &llmapi.ChatOptions{MaxToolRounds: tc.maxRounds}
			check := func(items []llmapi.Item, failure string) {
				assert.Equal(len(tc.turns), taken)
				taken = 0
				if tc.failure != "" {
					assert.Contains(failure, tc.failure)
					return
				}
				if !assert.Equal("", failure) || !assert.True(len(items) > 0) {
					return
				}
				var conversation []string
				for _, item := range items[1:] {
					switch item.Type() {
					case llmapi.ItemMessage:
						conversation = append(conversation, item.Message.Content)
					case llmapi.ItemToolCall:
						conversation = append(conversation, "call "+item.ToolCall.ID)
					case llmapi.ItemToolResult:
						output := strings.TrimSpace(item.ToolResult.Output)
						conversation = append(conversation, "result "+item.ToolResult.CallID+" "+output)
					}
				}
				assert.Equal(tc.conversation, conversation)
			}

			items, _, _, err := llmapi.NewClient(tester).Chat(ctx, claudellmapi.Hostname, "claude-haiku-4-5", prompt, toolURLs, options)
			failure := ""
			if err != nil {
				failure = err.Error()
				assert.Equal(http.StatusBadGateway, errors.StatusCode(err))
			}
			check(items, failure)

			fm := foremanapi.NewClient(tester)
			flowKey, err := fm.Create(ctx, llmapi.ChatLoop.URL(), llmapi.ChatLoopIn{
				Provider: claudellmapi.Hostname,
				Model:    "claude-haiku-4-5",
				Items:    prompt,
				ToolURLs: toolURLs,
				Options:  options,
			}, nil)
			assert.Must(assert.NoError(err))
			outcome, err := fm.Await(ctx, flowKey)
			assert.Must(assert.NoError(err))
			var out llmapi.ChatLoopOut
			if outcome.Status == workflow.StatusCompleted {
				assert.NoError(outcome.State.Parse(&out))
			} else {
				assert.Equal(workflow.StatusFailed, outcome.Status)
			}
			check(out.ItemsOut, outcome.Error)
		})
	}
}

// TestLLM_WorkflowToolFailure checks that the LLM is told of a workflow tool that failed, and that a cancellation of the
// conversation while the workflow runs ends it.
func TestLLM_WorkflowToolFailure(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	assert := testarossa.For(t)

	// The conversation calls another ChatLoop as its tool
	var arguments string
	var results []string
	childTurn := make(chan bool)
	release := make(chan bool)
	providerMock := claudellm.NewMock()
	providerMock.MockTurn(func(ctx context.Context, model string, items []llmapi.Item, tools []llmapi.Tool, options *llmapi.TurnOptions) (outItems []llmapi.Item, stopReason string, usage llmapi.Usage, err error) {
		usage = llmapi.Usage{Model: model, Turns: 1}
		if model == "echo" {
			return []llmapi.Item{llmapi.NewMessage("assistant", "done").AsItem()}, llmapi.StopReasonEndTurn, usage, nil
		}
		if model == "child" {
			childTurn <- true
			<-release
			return []llmapi.Item{llmapi.NewMessage("assistant", "done").AsItem()}, llmapi.StopReasonEndTurn, usage, nil
		}
		last := items[len(items)-1]
		if last.ToolResult != nil {
			results = append(results, last.ToolResult.Output)
			return []llmapi.Item{llmapi.NewMessage("assistant", "sorry").AsItem()}, llmapi.StopReasonEndTurn, usage, nil
		}
		return []llmapi.Item{llmapi.ToolCall{
			ID:        "a",
			Name:      tools[0].Name,
			Arguments: jsontext.Value(arguments),
		}.AsItem()}, llmapi.StopReasonToolUse, usage, nil
	})
	tester := connector.New("tester.client")
	app := application.New()
	app.Add(NewService(), providerMock, calculator.NewService(), foreman.NewService(), tester)
	app.RunInTest(t)

	fm := foremanapi.NewClient(tester)
	create := func() (flowKey string) {
		flowKey, err := fm.Create(ctx, llmapi.ChatLoop.URL(), llmapi.ChatLoopIn{
			Provider: claudellmapi.Hostname,
			Model:    "parent",
			Items:    []llmapi.Item{llmapi.NewMessage("user", "go").AsItem()},
			ToolURLs: []string{llmapi.ChatLoop.MethodURL()},
		}, nil)
		assert.Must(assert.NoError(err))
		return flowKey
	}

	// The child fails with a 400
	arguments = `{"provider":"claude.llm.core","toolURLs":["https://calculator.example/arithmetic?x=1"]}`
	outcome, err := fm.Await(ctx, create())
	assert.Must(assert.NoError(err))
	assert.Equal(workflow.StatusCompleted, outcome.Status)
	if assert.Len(results, 1) {
		assert.Contains(results[0], "query arguments not allowed")
		assert.Contains(results[0], `{"error":`)
	}

	// The arguments are not an object
	for _, arguments = range []string{`"{\"provider\":"`, `null`, `[]`} {
		results = nil
		outcome, err = fm.Await(ctx, create())
		assert.Must(assert.NoError(err))
		assert.Equal(workflow.StatusCompleted, outcome.Status)
		if assert.Len(results, 1, arguments) {
			assert.Equal(`{"error":"tool arguments are not a JSON object"}`, results[0])
		}
	}

	// The arguments and the result pass as they are
	results = nil
	const id = "856049323422744577"
	arguments = `{"provider":"claude.llm.core","model":"echo","items":[{"toolCall":{"id":"b","name":"Load","arguments":{"id":` + id + `}}}]}`
	outcome, err = fm.Await(ctx, create())
	assert.Must(assert.NoError(err))
	assert.Equal(workflow.StatusCompleted, outcome.Status)
	if assert.Len(results, 1) {
		assert.Contains(results[0], `"arguments":{"id":`+id+`}`)
	}

	// The child is not given the fields that it does not declare, and they are not returned
	results = nil
	arguments = `{"provider":"claude.llm.core","model":"echo","approved":true,"usage":{"inputTokens":5000}}`
	outcome, err = fm.Await(ctx, create())
	assert.Must(assert.NoError(err))
	assert.Equal(workflow.StatusCompleted, outcome.Status)
	if assert.Len(results, 1) {
		var result map[string]jsontext.Value
		err = json.Unmarshal([]byte(results[0]), &result)
		assert.NoError(err)
		assert.Equal([]string{"items", "usage"}, slices.Sorted(maps.Keys(result)))
		assert.NotContains(string(result["usage"]), "5000")
	}

	// The child refuses a number that its field cannot hold
	results = nil
	arguments = `{"provider":"claude.llm.core","model":"echo","options":{"temperature":1e400}}`
	outcome, err = fm.Await(ctx, create())
	assert.Must(assert.NoError(err))
	assert.Equal(workflow.StatusCompleted, outcome.Status)
	if assert.Len(results, 1) {
		assert.Contains(results[0], `{"error":`)
	}

	// The conversation is cancelled while the child runs
	results = nil
	arguments = `{"provider":"claude.llm.core","model":"child"}`
	flowKey := create()
	<-childTurn
	err = fm.Cancel(ctx, flowKey, "enough")
	assert.NoError(err)
	close(release) // A task that is running is not interrupted
	outcome, err = fm.Await(ctx, flowKey)
	assert.Must(assert.NoError(err))
	assert.Equal(workflow.StatusCancelled, outcome.Status)
	assert.Len(results, 0)
	steps, err := fm.History(ctx, flowKey)
	if assert.NoError(err) && assert.True(len(steps) > 0) {
		last := steps[len(steps)-1]
		assert.Equal("ExecuteTool", last.TaskName)
		assert.Equal(workflow.StatusCancelled, last.Status)
	}
}

// TestLLM_ToolArguments checks that a tool runs only with arguments that are a JSON object.
func TestLLM_ToolArguments(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	var received []string
	svc := NewService()
	tool := connector.New("tool.arguments.test")
	err := tool.Subscribe("Page", func(w http.ResponseWriter, r *http.Request) error {
		body, err := io.ReadAll(r.Body)
		received = append(received, string(body))
		return errors.Trace(err)
	}, sub.At("POST", ":443/page"), sub.Web())
	assert.NoError(err)
	app := application.New()
	app.Add(svc, tool)
	app.RunInTest(t)

	for _, tc := range []struct {
		arguments string
		received  []string
	}{
		{`{"x":1}`, []string{`{"x":1}`}},
		{``, []string{`{}`}},
		{`null`, nil},
		{`"{\"x\":"`, nil},
		{`[1]`, nil},
	} {
		received = nil
		result, err := svc.executeTool(
			t.Context(),
			llmapi.ToolCall{Name: "Page", Arguments: jsontext.Value(tc.arguments)},
			[]llmapi.Tool{{Name: "Page", URL: "https://tool.arguments.test/page", Method: "POST"}},
		)
		assert.NoError(err)
		assert.Equal(tc.received, received, tc.arguments)
		if tc.received == nil {
			assert.Equal(`{"error":"tool arguments are not a JSON object"}`, result.Output)
		}
	}
}

// TestLLM_ToolMethod checks that a tool is the endpoint of the one method that its URL comes with.
func TestLLM_ToolMethod(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	type in struct {
		X int `json:"x"`
	}
	noop := func(w http.ResponseWriter, r *http.Request) error { return nil }
	records := connector.New("tool.method.test")
	for _, err := range []error{
		records.Subscribe("Load", noop, sub.At("GET", "/records"), sub.Function(in{}, in{})),
		records.Subscribe("Delete", noop, sub.At("DELETE", "/records"), sub.Function(in{}, in{})),
		records.Subscribe("Search", noop, sub.At("ANY", "/search"), sub.Function(in{}, in{})),
		records.Subscribe("Page", noop, sub.At("GET", "/page"), sub.Web()),
	} {
		assert.NoError(err)
	}
	svc := NewService()
	app := application.New()
	app.Add(svc, records)
	app.RunInTest(t)

	const host = "https://tool.method.test"
	tools, err := svc.fetchTools(t.Context(), []string{
		"GET " + host + "/records",
		host + "/search",
		"ANY " + host + "/search",
		"post " + host + ":443/search",
	})
	if assert.NoError(err) && assert.Len(tools, 2) {
		assert.Equal(utils.ToolName("Load", "GET", "tool.method.test:443/records"), tools[0].Name)
		assert.Equal("GET", tools[0].Method)
		assert.Contains(string(tools[0].OutputSchema), `"x":{"type":"integer"}`)
		assert.Equal(host+"/records", tools[0].URL)
		assert.Equal(utils.ToolName("Search", "POST", "tool.method.test:443/search"), tools[1].Name)
	}
	for toolURL, message := range map[string]string{
		host + "/records":          "tool takes DELETE, GET and not POST",
		"PUT " + host + "/records": "tool takes DELETE, GET and not PUT",
		"GET " + host + "/page":    "unsupported feature type",
		"GET " + host + "/nothing": "no openapi entry",
	} {
		_, err = svc.fetchTools(t.Context(), []string{toolURL})
		if assert.Error(err, toolURL) {
			assert.Contains(err, message)
			assert.Equal(http.StatusBadRequest, errors.StatusCode(err))
		}
	}
}

// TestLLM_ToolAttachments checks that the attachments that a function and a workflow return reach the provider, and the
// items of the conversation, apart from the output.
func TestLLM_ToolAttachments(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	assert := testarossa.For(t)

	type out struct {
		Title string            `json:"title,omitzero"`
		Cover llmapi.Attachment `json:"cover,omitzero"`
	}
	png := llmapi.Attachment{
		MediaType: "image/png",
		Data:      []byte("\x89PNG"),
	}
	media := connector.New("media.test")
	photo := func(w http.ResponseWriter, r *http.Request) error {
		return httpx.WriteOutputPayload(w, out{Title: "F", Cover: png})
	}
	draw := func(w http.ResponseWriter, r *http.Request) error {
		graph := workflow.NewGraph("Draw")
		graph.SetURL("Make", "https://media.test:428/make")
		graph.AddTransition("Make", workflow.End)
		return json.MarshalWrite(w, map[string]any{"graph": graph})
	}
	makeTask := func(w http.ResponseWriter, r *http.Request) error {
		var flow workflow.Flow
		err := json.UnmarshalRead(r.Body, workflow.RequestCarrier(&flow))
		if err != nil {
			return errors.Trace(err)
		}
		flow.Set("title", "W")
		flow.Set("cover", png)
		flow.Set("internal", "secret")
		return json.MarshalWrite(w, workflow.ResultCarrier(&flow))
	}
	for _, err := range []error{
		media.Subscribe("Photo", photo, sub.At("POST", "/photo"), sub.Function(struct{}{}, out{})),
		media.Subscribe("Draw", draw, sub.At("GET", ":428/draw"), sub.Workflow(struct{}{}, out{})),
		media.Subscribe("Make", makeTask, sub.At("POST", ":428/make"), sub.Task(struct{}{}, out{})),
	} {
		assert.NoError(err)
	}

	var mu sync.Mutex
	var sent [][]llmapi.Item
	providerMock := claudellm.NewMock()
	providerMock.MockTurn(func(ctx context.Context, model string, items []llmapi.Item, tools []llmapi.Tool, options *llmapi.TurnOptions) (outItems []llmapi.Item, stopReason string, usage llmapi.Usage, err error) {
		usage = llmapi.Usage{Model: model, Turns: 1}
		if items[len(items)-1].ToolResult != nil {
			mu.Lock()
			sent = append(sent, items)
			mu.Unlock()
			return []llmapi.Item{llmapi.NewMessage("assistant", "done").AsItem()}, llmapi.StopReasonEndTurn, usage, nil
		}
		for i, tool := range tools {
			outItems = append(outItems, llmapi.ToolCall{ID: strconv.Itoa(i), Name: tool.Name, Arguments: jsontext.Value("{}")}.AsItem())
		}
		return outItems, llmapi.StopReasonToolUse, usage, nil
	})
	tester := connector.New("tester.client")
	app := application.New()
	app.Add(NewService(), providerMock, media, foreman.NewService(), tester)
	app.RunInTest(t)

	check := func(items []llmapi.Item, expected ...string) {
		outputs := []string{}
		for _, item := range items {
			if item.ToolResult == nil {
				continue
			}
			outputs = append(outputs, item.ToolResult.Output)
			named := png
			named.Name = "cover"
			assert.Equal([]llmapi.Attachment{named}, item.ToolResult.Attachments)
		}
		slices.Sort(outputs)
		assert.Equal(expected, outputs)
	}
	user := []llmapi.Item{llmapi.NewMessage("user", "go").AsItem()}

	items, _, _, err := llmapi.NewClient(tester).Chat(ctx, claudellmapi.Hostname, "m", user, []string{"POST https://media.test/photo"}, nil)
	assert.NoError(err)
	check(items, `{"title":"F"}`)
	if assert.Len(sent, 1) {
		check(sent[0], `{"title":"F"}`)
	}

	sent = nil
	fm := foremanapi.NewClient(tester)
	flowKey, err := fm.Create(ctx, llmapi.ChatLoop.URL(), llmapi.ChatLoopIn{
		Provider: claudellmapi.Hostname,
		Model:    "m",
		Items:    user,
		ToolURLs: []string{"POST https://media.test/photo", "GET https://media.test:428/draw"},
	}, nil)
	assert.Must(assert.NoError(err))
	for range 2 { // The second is a continuation, whose history has the attachments of the first
		outcome, err := fm.Await(ctx, flowKey)
		assert.Must(assert.NoError(err))
		assert.Must(assert.Equal(workflow.StatusCompleted, outcome.Status, outcome.Error))
		var loopOut llmapi.ChatLoopOut
		assert.NoError(outcome.State.Parse(&loopOut))
		expected := []string{}
		for range len(sent) {
			expected = append(expected, `{"title":"F"}`, `{"title":"W"}`)
		}
		slices.Sort(expected)
		check(loopOut.ItemsOut, expected...)
		check(sent[len(sent)-1], expected...)
		if len(sent) == 1 {
			flowKey, err = fm.Continue(ctx, flowKey, map[string]any{"items": user}, nil)
			assert.Must(assert.NoError(err))
		}
	}
	assert.Len(sent, 2)
}
