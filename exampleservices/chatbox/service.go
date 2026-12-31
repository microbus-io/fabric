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

package chatbox

import (
	"context"
	"encoding/json/v2"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"

	"github.com/microbus-io/dwarf/workflow"
	"github.com/microbus-io/errors"
	"github.com/microbus-io/fabric/connector"

	"github.com/microbus-io/fabric/coreservices/llm/llmapi"
	"github.com/microbus-io/fabric/exampleservices/calculator/calculatorapi"
	"github.com/microbus-io/fabric/exampleservices/chatbox/chatboxapi"
	"github.com/microbus-io/fabric/httpx"
)

var (
	_ context.Context
	_ http.Request
	_ errors.TracedError
	_ *workflow.Flow
	_ chatboxapi.Client
)

/*
Service implements the chatbox.example microservice.

Chatbox is a simulated LLM provider that needs no API key. It answers simple math questions, to demonstrate how an LLM
calls tools.
*/
type Service struct {
	*Intermediate // IMPORTANT: Do not remove

	// HINT: Add member variables here
}

// OnStartup is called when the microservice is started up.
func (svc *Service) OnStartup(ctx context.Context) (err error) {
	if svc.Deployment() != connector.LOCAL && svc.Deployment() != connector.TESTING {
		return errors.New("this example runs only in LOCAL deployment", "deployment", svc.Deployment())
	}
	return nil
}

// OnShutdown is called when the microservice is shut down.
func (svc *Service) OnShutdown(ctx context.Context) (err error) {
	return nil
}

// mathPattern matches questions like "what is 6 * 7", "how much is 10 + 3", "calculate 100 / 4"
var mathPattern = regexp.MustCompile(`(?i)(?:what is|how much is|calculate|compute|what's|whats)\s+(\d+)\s*([\+\-\*\/x]|plus|minus|times|multiplied by|divided by|over)\s*(\d+)`)

// opMap normalizes English operator names to symbols.
var opMap = map[string]string{
	"+": "+", "-": "-", "*": "*", "/": "/", "x": "*",
	"plus": "+", "minus": "-", "times": "*", "multiplied by": "*", "divided by": "/", "over": "/",
}

/*
Turn sends a conversation to the simulated model for a single reply, without running the tools that the model calls. It is
meant to be called by llm.core: use its Chat or ChatLoop instead, which run the tools too, and name chatbox.example as
the provider, since llm.core does not choose it by itself.

The model replies to a math question, such as "what is 6 * 7", with a call to the calculator if it is one of the tools,
and with the answer if not.
*/
func (svc *Service) Turn(ctx context.Context, model string, items []llmapi.Item, tools []llmapi.Tool, options *llmapi.TurnOptions) (outItems []llmapi.Item, stopReason string, usage llmapi.Usage, err error) { // MARKER: Turn
	usage = llmapi.Usage{Model: model, Turns: 1}

	reply := func(text, stop string) ([]llmapi.Item, string, llmapi.Usage, error) {
		return []llmapi.Item{llmapi.NewMessage("assistant", text).AsItem()}, stop, usage, nil
	}

	if len(items) == 0 {
		return reply("I'm the Chatbox demo. Ask me a math question!", llmapi.StopReasonEndTurn)
	}

	last := items[len(items)-1]

	// If the last item is a tool result, format it as a response
	if last.ToolResult != nil {
		// The echo of the operator tells the calculator's answer from that of another tool
		var out calculatorapi.ArithmeticOut
		err = json.Unmarshal([]byte(last.ToolResult.Output), &out)
		if err == nil && out.OpEcho != "" {
			return reply(fmt.Sprintf("The answer is %d.", out.Result), llmapi.StopReasonEndTurn)
		}
		return reply(fmt.Sprintf("The result is: %s", last.ToolResult.Output), llmapi.StopReasonEndTurn)
	}

	// Try to match a math question
	if last.Message != nil && last.Message.Role == "user" {
		matches := mathPattern.FindStringSubmatch(last.Message.Content)
		if matches != nil {
			x, errX := strconv.Atoi(matches[1])
			y, errY := strconv.Atoi(matches[3])
			if errX != nil || errY != nil {
				return reply("That number is too large for me.", llmapi.StopReasonEndTurn)
			}
			op := opMap[strings.ToLower(matches[2])]

			// Check if we have a calculator tool available
			var calcTool *llmapi.Tool
			for i := range tools {
				if strings.Contains(strings.ToLower(tools[i].Name), "arithmetic") ||
					strings.Contains(strings.ToLower(tools[i].Name), "calculator") {
					calcTool = &tools[i]
					break
				}
			}

			if calcTool != nil {
				args, err := json.Marshal(calculatorapi.ArithmeticIn{
					X:  x,
					Op: op,
					Y:  y,
				})
				if err != nil {
					return nil, "", usage, errors.Trace(err)
				}
				return []llmapi.Item{
					llmapi.NewMessage("assistant", fmt.Sprintf("I'll use the calculator to compute %d %s %d.", x, op, y)).AsItem(),
					llmapi.ToolCall{ID: "chatbox_1", Name: calcTool.Name, Arguments: args}.AsItem(),
				}, llmapi.StopReasonToolUse, usage, nil
			}

			// No calculator tool - do the math ourselves
			var answer int
			switch op {
			case "+":
				answer = x + y
			case "-":
				answer = x - y
			case "*":
				answer = x * y
			case "/":
				if y != 0 {
					answer = x / y
				} else {
					return reply("Cannot divide by zero.", llmapi.StopReasonEndTurn)
				}
			}
			return reply(fmt.Sprintf("%d %s %d = %d", x, op, y, answer), llmapi.StopReasonEndTurn)
		}

		// No pattern matched
		return reply("I don't understand. I'm the Chatbox demo and I can only answer math questions like \"What is 6 times 7?\"", llmapi.StopReasonEndTurn)
	}

	return reply("I don't understand that message.", llmapi.StopReasonEndTurn)
}

/*
Demo serves a page on which to chat with the simulated model or with a real one. The page posts each message to the same
URL, and gets the conversation back as JSON.
*/
func (svc *Service) Demo(w http.ResponseWriter, r *http.Request) (err error) { // MARKER: Demo
	if r.Method == "GET" {
		err = svc.WriteResTemplate(w, "demo.html", nil)
		return errors.Trace(err)
	}

	// The page posted a message
	err = r.ParseForm()
	if err != nil {
		return errors.Trace(err, http.StatusBadRequest)
	}
	userMessage := r.FormValue("message")
	if userMessage == "" {
		return errors.New("missing message", http.StatusBadRequest)
	}
	provider := r.FormValue("provider")
	if provider == "" {
		provider = Hostname
	}
	model := r.FormValue("model")
	if model == "" {
		model = "chatbox-default"
	}

	// Let the model use the calculator as a tool. The Chat endpoint of llm.core runs the tools that the model calls
	items := []llmapi.Item{llmapi.NewMessage("user", userMessage).AsItem()}
	tools := []string{calculatorapi.Arithmetic.MethodURL()}
	result, _, _, err := llmapi.NewClient(svc).Chat(r.Context(), provider, model, items, tools, nil)
	if err != nil {
		return errors.Trace(err) // The HTTP ingress decides how much of it to show
	}

	// Return the conversation as JSON
	w.Header().Set("Content-Type", "application/json")
	err = httpx.MarshalPayload(w, result)
	return errors.Trace(err)
}
