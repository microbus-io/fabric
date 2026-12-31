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
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"io"
	"mime"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/microbus-io/dwarf/workflow"
	"github.com/microbus-io/errors"

	"github.com/microbus-io/fabric/coreservices/claudellm/claudellmapi"
	"github.com/microbus-io/fabric/coreservices/httpegress/httpegressapi"
	"github.com/microbus-io/fabric/coreservices/llm/llmapi"
	"github.com/microbus-io/fabric/internal/utils"
)

var (
	_ context.Context
	_ http.Request
	_ errors.TracedError
	_ *workflow.Flow
	_ claudellmapi.Client
)

// maxRetryAfter caps the wait that a Retry-After header can ask for.
const maxRetryAfter = 24 * time.Hour

// overloadWait is the wait after an overload of the API whose response does not give one.
const overloadWait = 5 * time.Second

// retryAfterSeconds reads a Retry-After header, a whole number of seconds or an HTTP date, as a wait of at most 24
// hours. A date in the past is a wait of 0.
func retryAfterSeconds(v string) (wait time.Duration, ok bool) {
	if v == "" {
		return 0, false
	}
	secs, err := strconv.ParseInt(v, 10, 64)
	if err == nil {
		if secs < 0 {
			return 0, false
		}
		return time.Duration(min(secs, int64(maxRetryAfter/time.Second))) * time.Second, true
	}
	date, err := http.ParseTime(v)
	if err != nil {
		return 0, false
	}
	return min(max(time.Until(date), 0), maxRetryAfter), true
}

// errorDetailAttrs returns the raw response of the API as error attributes for caller introspection: the full headers
// (minus the egress proxy's own Microbus-* additions) and the body truncated to 16KB.
func errorDetailAttrs(h http.Header, body []byte) []any {
	headers := map[string]string{}
	for k, v := range h {
		if !strings.HasPrefix(k, "Microbus-") {
			headers[k] = strings.Join(v, ",")
		}
	}
	if len(body) > 16*1024 {
		body = body[:16*1024]
	}
	return []any{"headers", headers, "body", string(body)}
}

/*
Service implements the claude.llm.core microservice.

The Claude LLM provider microservice lets llm.core converse with the Claude models of Anthropic, through the Claude
Messages API.
*/
type Service struct {
	*Intermediate // IMPORTANT: Do not remove

	// HINT: Add member variables here
	rateMu         sync.Mutex
	blockedUntil   map[string]time.Time // model -> when its rate-limit window clears; preempts calls until then
	aliasMu        sync.RWMutex
	fetchMu        sync.Mutex        // serializes the lazy models-list fetch so concurrent resolves make one call
	modelAliases   map[string]string // tier/family alias -> concrete model; populated lazily from the models-list API (no shipped defaults)
	modelMaxTokens map[string]int    // concrete model -> its max output tokens, from the same fetch; the default max_tokens
}

// OnStartup is called when the microservice is started up.
func (svc *Service) OnStartup(ctx context.Context) (err error) {
	// Warm the alias table in the background so the first alias resolve rarely pays the fetch; startup never blocks.
	svc.Go(ctx, svc.RefreshModels)
	return nil
}

// OnShutdown is called when the microservice is shut down.
func (svc *Service) OnShutdown(ctx context.Context) (err error) {
	return nil
}

// rateLimitWait returns the time remaining until model's rate-limit window clears, or 0 if not currently limited.
func (svc *Service) rateLimitWait(model string) time.Duration {
	svc.rateMu.Lock()
	defer svc.rateMu.Unlock()
	wait := time.Until(svc.blockedUntil[model])
	if wait <= 0 {
		delete(svc.blockedUntil, model)
		return 0
	}
	return wait
}

// blockModel records that model is rate-limited for the next d, so subsequent calls are preempted until it clears.
func (svc *Service) blockModel(model string, d time.Duration) {
	svc.rateMu.Lock()
	defer svc.rateMu.Unlock()
	if svc.blockedUntil == nil {
		svc.blockedUntil = map[string]time.Time{}
	}
	svc.blockedUntil[model] = time.Now().Add(d)
}

// resolveModel resolves a tier or claude-<family>-latest alias to a concrete Claude model, or "" if unknown. A concrete
// claude- id (not ending in -latest) passes through without the table; the synthesized claude-*-latest aliases and the
// tiers consult the lazily-populated table, and a claude- name absent from the table (e.g. a real vendor -latest alias
// we did not synthesize) still passes through so the API can accept it.
func (svc *Service) resolveModel(ctx context.Context, model string) (string, error) {
	if model == "" {
		return "", nil
	}
	if strings.HasPrefix(model, "claude-") && !strings.HasSuffix(model, "-latest") {
		return model, nil
	}
	err := svc.ensureAliases(ctx)
	if err != nil {
		return "", errors.Trace(err)
	}
	svc.aliasMu.RLock()
	concrete, ok := svc.modelAliases[model]
	svc.aliasMu.RUnlock()
	if ok {
		return concrete, nil
	}
	if strings.HasPrefix(model, "claude-") {
		return model, nil
	}
	return "", nil
}

// ensureAliases lazily populates the alias table on first use, serialized by fetchMu; a failed fetch retries next call.
func (svc *Service) ensureAliases(ctx context.Context) error {
	svc.aliasMu.RLock()
	populated := svc.modelAliases != nil
	svc.aliasMu.RUnlock()
	if populated {
		return nil
	}
	if svc.APIKey() == "" {
		return nil
	}
	svc.fetchMu.Lock()
	defer svc.fetchMu.Unlock()
	svc.aliasMu.RLock()
	populated = svc.modelAliases != nil
	svc.aliasMu.RUnlock()
	if populated {
		return nil
	}
	return svc.RefreshModels(ctx)
}

/*
OnResolveProvider is fired by llm.core to find a provider for a model, if the call does not name one. This provider
answers ok=true if it has an API key and recognizes the model, which is a tier (fast, default or smart), an alias
(claude-opus-latest, claude-sonnet-latest, claude-haiku-latest or claude-fable-latest), or any other name that starts
with claude-. A tier is recognized only if Anthropic lists a model for it. To use any other model, name this provider in
the call.
*/
func (svc *Service) OnResolveProvider(ctx context.Context, model string) (ok bool, err error) { // MARKER: OnResolveProvider
	if svc.APIKey() == "" {
		return false, nil
	}
	resolved, err := svc.resolveModel(ctx, model)
	if err != nil {
		return false, errors.Trace(err)
	}
	return resolved != "", nil
}

// claudeFallbackMaxTokens is the max_tokens sent when the resolved model's own output limit is not yet known (the
// models-list fetch is the source of truth). It is high enough not to truncate on the large models; on a smaller
// model it may 400 until the fetch populates the real limit.
const claudeFallbackMaxTokens = 128_000

// listedModel is the subset of a models-list entry the alias refresher needs.
type listedModel struct {
	id        string
	created   int64 // unix seconds; the newest per family wins
	maxTokens int   // max output tokens for this model
}

/*
RefreshModels periodically updates the models that the tiers and the aliases stand for from the list of models of the
Claude API. If that fails, the earlier ones stay in use.
*/
func (svc *Service) RefreshModels(ctx context.Context) (err error) { // MARKER: RefreshModels
	if svc.APIKey() == "" {
		return nil
	}
	models, err := svc.listModels(ctx)
	if err != nil {
		return errors.Trace(err)
	}
	aliases := buildClaudeAliases(models)
	maxTokens := buildClaudeMaxTokens(models)
	svc.aliasMu.Lock()
	svc.modelAliases = aliases
	svc.modelMaxTokens = maxTokens
	svc.aliasMu.Unlock()
	return nil
}

// modelDateRE matches the date at the end of the name of a model, such as claude-haiku-4-5-20251001.
var modelDateRE = regexp.MustCompile(`-\d{8}$`)

// buildClaudeMaxTokens maps each listed model to its max output tokens, used as the default max_tokens for that model. One
// that is listed by a dated name is mapped by its name without the date too, which the API also takes. If several differ
// only in their date, that name has the limit of the newest.
func buildClaudeMaxTokens(models []listedModel) map[string]int {
	m := map[string]int{}
	newest := map[string]int64{}
	for _, lm := range models {
		if lm.maxTokens <= 0 {
			continue
		}
		undated := modelDateRE.ReplaceAllString(lm.id, "")
		created, ok := newest[undated]
		if undated != lm.id && (!ok || lm.created > created) {
			newest[undated] = lm.created
			m[undated] = lm.maxTokens
		}
	}
	for _, lm := range models {
		if lm.maxTokens > 0 {
			m[lm.id] = lm.maxTokens
		}
	}
	return m
}

// modelMax returns the model's max output tokens from the last fetch, or 0 if unknown.
func (svc *Service) modelMax(model string) int {
	svc.aliasMu.RLock()
	defer svc.aliasMu.RUnlock()
	return svc.modelMaxTokens[model]
}

// listModels fetches the current model catalog from the Claude models-list API.
func (svc *Service) listModels(ctx context.Context) ([]listedModel, error) {
	httpReq, err := http.NewRequest("GET", svc.ModelsURL()+"?limit=1000", nil)
	if err != nil {
		return nil, errors.Trace(err)
	}
	httpReq.Header.Set("x-api-key", svc.APIKey())
	httpReq.Header.Set("anthropic-version", "2023-06-01")
	httpResp, err := httpegressapi.NewClient(svc).Do(ctx, httpReq)
	if err != nil {
		return nil, errors.Trace(err)
	}
	defer httpResp.Body.Close()
	body, err := io.ReadAll(httpResp.Body)
	if err != nil {
		return nil, errors.Trace(err)
	}
	if httpResp.StatusCode != http.StatusOK {
		return nil, errors.New("Claude models list returned status %d", httpResp.StatusCode)
	}
	var listResp struct {
		Data []struct {
			ID        string `json:"id"`
			CreatedAt string `json:"created_at"`
			MaxTokens int    `json:"max_tokens"`
		} `json:"data"`
	}
	err = json.Unmarshal(body, &listResp, jsontext.AllowInvalidUTF8(true))
	if err != nil {
		return nil, errors.Trace(err)
	}
	models := make([]listedModel, 0, len(listResp.Data))
	for _, m := range listResp.Data {
		var created int64
		if t, perr := time.Parse(time.RFC3339, m.CreatedAt); perr == nil {
			created = t.Unix()
		}
		models = append(models, listedModel{id: m.ID, created: created, maxTokens: m.MaxTokens})
	}
	return models, nil
}

// buildClaudeAliases builds the alias table from the live list: each family's synthesized claude-<family>-latest alias
// and its tier (haiku->fast, sonnet->default, opus->smart) -> newest claude-<family>-* by created_at. Bare family
// words (opus/sonnet/haiku) are not global aliases - they are namespaced under the claude- prefix to avoid collisions.
func buildClaudeAliases(models []listedModel) map[string]string {
	newest := map[string]listedModel{} // family -> newest listed model
	for _, m := range models {
		if !strings.HasPrefix(m.id, "claude-") {
			continue
		}
		// Family is the segment after "claude-", assuming the current claude-<family>-<version> id shape; an
		// old-style claude-3-5-<family> id would bucket under its leading number, which is harmless as long as the
		// newest model of each family stays new-style (true for the current catalog).
		family := m.id[len("claude-"):]
		if i := strings.IndexByte(family, '-'); i >= 0 {
			family = family[:i]
		}
		if cur, ok := newest[family]; !ok || m.created > cur.created {
			newest[family] = m
		}
	}
	aliases := map[string]string{}
	for _, family := range []string{"haiku", "sonnet", "opus", "fable"} {
		if m, ok := newest[family]; ok {
			aliases["claude-"+family+"-latest"] = m.id
		}
	}
	if m, ok := newest["haiku"]; ok {
		aliases[llmapi.ModelFast] = m.id
	}
	if m, ok := newest["sonnet"]; ok {
		aliases[llmapi.ModelDefault] = m.id
	}
	if m, ok := newest["opus"]; ok {
		aliases[llmapi.ModelSmart] = m.id
	}
	return aliases
}

/*
Turn sends a conversation to a Claude model for a single reply, without running the tools that the model calls. It is
meant to be called by llm.core: use its Chat or ChatLoop instead, which run the tools too. The temperature is ignored.
Without a limit of tokens, the reply can be as long as the model allows, or 128,000 tokens if that is not known.
*/
func (svc *Service) Turn(ctx context.Context, model string, items []llmapi.Item, tools []llmapi.Tool, options *llmapi.TurnOptions) (outItems []llmapi.Item, stopReason string, usage llmapi.Usage, err error) { // MARKER: Turn
	if model == "" {
		return nil, "", llmapi.Usage{}, errors.New("model is required", http.StatusBadRequest)
	}
	// Resolve a tier/family alias to a concrete model; an unrecognized string passes through unchanged so an
	// explicit-provider call to a brand-new model still reaches the API.
	resolved, err := svc.resolveModel(ctx, model)
	if err != nil {
		return nil, "", llmapi.Usage{}, errors.Trace(err)
	}
	if resolved != "" {
		model = resolved
	}
	// Preempt while this model's account is in a known rate-limit window, without calling the provider.
	if wait := svc.rateLimitWait(model); wait > 0 {
		return nil, "", llmapi.Usage{}, errors.New("rate limited (preempted)", http.StatusTooManyRequests, "retryAfter", wait.String(), "retryAfter!", wait.String())
	}
	// Anthropic requires max_tokens, so default it to the model's own output cap (from the models-list fetch) rather
	// than an arbitrary low number; fall back to 128k when the model's limit is not known yet. A caller-supplied value
	// wins.
	maxTokens := svc.modelMax(model)
	if maxTokens == 0 {
		maxTokens = claudeFallbackMaxTokens
	}
	if options != nil && options.MaxTokens > 0 {
		maxTokens = options.MaxTokens
	}

	// Convert the item log to Claude's two-level shape. A system message folds into systemMsg; an
	// assistant text item plus the tool_call items that follow it coalesce into one assistant message
	// (text then tool_use blocks); tool_result items coalesce into a single user message, as Anthropic
	// requires all tool_results for a turn to share one user message. Content is always a block array so
	// cache_control can attach to the last block uniformly. Reasoning items are dropped, as are the
	// thinking blocks of the response.
	var systemMsg string
	claudeMsgs := make([]claudeMessage, 0, len(items))
	for _, it := range items {
		switch it.Type() {
		case llmapi.ItemMessage:
			if it.Message == nil {
				continue
			}
			if len(it.Message.Attachments) > 0 && it.Message.Role != "user" {
				return nil, "", llmapi.Usage{}, errors.New("Claude takes attachments only in user messages", http.StatusBadRequest)
			}
			switch it.Message.Role {
			case "system":
				if systemMsg != "" {
					systemMsg += "\n\n"
				}
				systemMsg += it.Message.Content
			case "assistant":
				if it.Message.Content == "" {
					continue // an empty assistant text; following tool_call items open the message
				}
				claudeMsgs = append(claudeMsgs, claudeMessage{
					Role:    "assistant",
					Content: []claudeContentBlock{{Type: "text", Text: it.Message.Content}},
				})
			default:
				// Claude works best with the attachments before the text
				blocks := make([]claudeContentBlock, 0, 2*len(it.Message.Attachments)+1)
				for _, a := range it.Message.Attachments {
					if a.Name != "" {
						blocks = append(blocks, claudeContentBlock{Type: "text", Text: a.Name + ":"})
					}
					block, err := attachmentBlock(a)
					if err != nil {
						return nil, "", llmapi.Usage{}, errors.Trace(err)
					}
					blocks = append(blocks, block)
				}
				if it.Message.Content != "" {
					blocks = append(blocks, claudeContentBlock{Type: "text", Text: it.Message.Content})
				}
				if len(blocks) == 0 {
					continue // The API refuses an empty message
				}
				claudeMsgs = append(claudeMsgs, claudeMessage{
					Role:    it.Message.Role,
					Content: blocks,
				})
			}
		case llmapi.ItemToolCall:
			if it.ToolCall == nil {
				continue
			}
			block := claudeContentBlock{
				Type:  "tool_use",
				ID:    it.ToolCall.ID,
				Name:  it.ToolCall.Name,
				Input: it.ToolCall.Arguments,
			}
			if !utils.IsJSONObject(block.Input) {
				block.Input = jsontext.Value("{}") // Claude takes nothing else
			}
			if n := len(claudeMsgs); n > 0 && claudeMsgs[n-1].Role == "assistant" {
				claudeMsgs[n-1].Content = append(claudeMsgs[n-1].Content, block)
			} else {
				claudeMsgs = append(claudeMsgs, claudeMessage{Role: "assistant", Content: []claudeContentBlock{block}})
			}
		case llmapi.ItemToolResult:
			if it.ToolResult == nil {
				continue
			}
			block := claudeContentBlock{
				Type:      "tool_result",
				ToolUseID: it.ToolResult.CallID,
				Content:   toolResultContent(it.ToolResult),
			}
			if n := len(claudeMsgs); n > 0 && claudeMsgs[n-1].Role == "user" {
				claudeMsgs[n-1].Content = append(claudeMsgs[n-1].Content, block)
			} else {
				claudeMsgs = append(claudeMsgs, claudeMessage{Role: "user", Content: []claudeContentBlock{block}})
			}
		}
	}

	// Sort tools by name to insulate the cache key from caller-side ordering variance.
	// Anthropic's prompt caching matches on byte-exact prefix, so a non-deterministic
	// tool array order would defeat the cache. Sorting here is local and cheap.
	sortedTools := make([]llmapi.Tool, len(tools))
	copy(sortedTools, tools)
	sort.Slice(sortedTools, func(i, j int) bool { return sortedTools[i].Name < sortedTools[j].Name })

	// Convert tools to Claude format.
	claudeTools := make([]claudeTool, 0, len(sortedTools))
	for _, t := range sortedTools {
		claudeTools = append(claudeTools, claudeTool{
			Name:        t.Name,
			Description: t.Description,
			InputSchema: t.InputSchema,
		})
	}

	// Build the system content block array (when non-empty).
	var systemBlocks []claudeContentBlock
	if systemMsg != "" {
		systemBlocks = []claudeContentBlock{{Type: "text", Text: systemMsg}}
	}

	// Apply prompt-caching breakpoints. Anthropic's cache is prefix-based, in the order of tools, system
	// and messages, and silently declines to cache content below a size threshold that depends on the
	// model, so the markers are set unconditionally.
	//
	// Breakpoint 1: cache the stable preamble.
	//   - Last system block when there is one -> caches "tools + system"
	//   - Else last tool                      -> caches "tools"
	// Breakpoint 2: cache the conversation history.
	//   - Last content block of last message -> caches "tools + system + history"
	//
	// This uses 2 of the 4 breakpoints Anthropic allows per request, leaving headroom
	// for future per-call hints (e.g. an explicit caller-supplied breakpoint).
	ephemeral := &claudeCacheControl{Type: "ephemeral"}
	switch {
	case len(systemBlocks) > 0:
		systemBlocks[len(systemBlocks)-1].CacheControl = ephemeral
	case len(claudeTools) > 0:
		claudeTools[len(claudeTools)-1].CacheControl = ephemeral
	}
	if n := len(claudeMsgs); n > 0 {
		lastMsg := &claudeMsgs[n-1]
		if m := len(lastMsg.Content); m > 0 {
			lastMsg.Content[m-1].CacheControl = ephemeral
		}
	}

	// Build the request
	reqBody := claudeRequest{
		Model:     model,
		MaxTokens: maxTokens,
		Messages:  claudeMsgs,
		Tools:     claudeTools,
		System:    systemBlocks,
	}
	// Reasoning effort passes through verbatim; an unsupported value for the model returns a provider 400.
	if options != nil && options.Effort != "" {
		reqBody.OutputConfig = &claudeOutputConfig{Effort: options.Effort}
	}

	body, err := json.Marshal(reqBody, json.Deterministic(true))
	if err != nil {
		return nil, "", llmapi.Usage{}, errors.Trace(err)
	}

	// Build the HTTP request to the Claude API
	apiURL := svc.MessagesURL()
	httpReq, err := http.NewRequest("POST", apiURL, bytes.NewReader(body))
	if err != nil {
		return nil, "", llmapi.Usage{}, errors.Trace(err)
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("x-api-key", svc.APIKey())
	httpReq.Header.Set("anthropic-version", "2023-06-01")

	// Send via HTTP egress proxy
	httpResp, err := httpegressapi.NewClient(svc).Do(ctx, httpReq)
	if err != nil {
		return nil, "", llmapi.Usage{}, errors.Trace(err)
	}
	defer httpResp.Body.Close()

	if httpResp.StatusCode != http.StatusOK {
		respBody, _ := io.ReadAll(httpResp.Body)
		svc.LogWarn(ctx, "Claude API error response",
			"status", httpResp.StatusCode,
			"headers", httpResp.Header,
			"body", string(respBody),
		)
		var apiErr struct {
			Error struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		json.Unmarshal(respBody, &apiErr, jsontext.AllowInvalidUTF8(true))
		message := apiErr.Error.Message
		if message == "" {
			message = "Claude API error"
		}
		args := []any{message, httpResp.StatusCode}
		switch httpResp.StatusCode {
		case http.StatusUnauthorized, http.StatusPaymentRequired, http.StatusForbidden, http.StatusProxyAuthRequired:
			// The provider refuses the API key or its account, not the caller
			args[1] = http.StatusBadGateway
		}
		// retryAfter is the retry signal to ChatLoop. Anthropic sends Retry-After only on retryable errors, and an overload
		// is retryable without one.
		wait, ok := retryAfterSeconds(httpResp.Header.Get("Retry-After"))
		if !ok && httpResp.Header.Get("X-Should-Retry") != "false" {
			switch httpResp.StatusCode {
			case http.StatusServiceUnavailable, 529:
				wait, ok = overloadWait, true
			}
		}
		if ok {
			args = append(args, "retryAfter", wait.String(), "retryAfter!", wait.String())
			svc.blockModel(model, wait)
		}
		args = append(args, errorDetailAttrs(httpResp.Header, respBody)...)
		return nil, "", llmapi.Usage{}, errors.New("%s", args...)
	}

	// Parse the response
	var claudeResp claudeResponse
	err = json.UnmarshalRead(httpResp.Body, &claudeResp, jsontext.AllowInvalidUTF8(true))
	if err != nil {
		return nil, "", llmapi.Usage{}, errors.Trace(err)
	}

	// Emit the assistant text (if any) as a single message item, then a tool_call item per tool_use
	// block. On replay these coalesce back into one assistant message (text then tool_use blocks).
	var text string
	for _, block := range claudeResp.Content {
		if block.Type == "text" {
			text += block.Text
		}
	}
	if text != "" {
		outItems = append(outItems, llmapi.NewMessage("assistant", text).AsItem())
	}
	for _, block := range claudeResp.Content {
		if block.Type == "tool_use" {
			outItems = append(outItems, llmapi.ToolCall{
				ID:        block.ID,
				Name:      block.Name,
				Arguments: block.Input,
			}.AsItem())
		}
	}

	usage = llmapi.Usage{
		InputTokens:      claudeResp.Usage.InputTokens,
		OutputTokens:     claudeResp.Usage.OutputTokens,
		ReasoningTokens:  claudeResp.Usage.OutputTokensDetails.ThinkingTokens,
		CacheReadTokens:  claudeResp.Usage.CacheReadInputTokens,
		CacheWriteTokens: claudeResp.Usage.CacheCreationInputTokens,
		Model:            claudeResp.Model,
		Turns:            1,
	}

	stopReason = mapStopReason(claudeResp.StopReason)
	return outItems, stopReason, usage, nil
}

// mapStopReason translates Anthropic's stop_reason field to the normalized llmapi value.
// An empty or unrecognized value is reported as Unknown so callers surface it instead of
// treating it as a completion.
func mapStopReason(s string) string {
	switch s {
	case "end_turn":
		return llmapi.StopReasonEndTurn
	case "tool_use":
		return llmapi.StopReasonToolUse
	case "max_tokens", "model_context_window_exceeded": // Both truncate the response
		return llmapi.StopReasonMaxTokens
	case "stop_sequence":
		return llmapi.StopReasonStopSequence
	case "refusal":
		return llmapi.StopReasonRefusal
	case "pause_turn":
		return llmapi.StopReasonPauseTurn
	default:
		return llmapi.StopReasonUnknown
	}
}

// attachmentBlock returns the content block of an attachment, or an error with status 400 if Claude has none for it. The
// API itself refuses an image of a type that it does not support.
func attachmentBlock(a llmapi.Attachment) (block claudeContentBlock, err error) {
	if len(a.Data) == 0 && a.URI == "" {
		return block, errors.New("attachment has neither data nor a URI", http.StatusBadRequest)
	}
	mediaType, _, err := mime.ParseMediaType(a.MediaType)
	if err != nil {
		return block, errors.New("attachment has an invalid media type '%s'", a.MediaType, http.StatusBadRequest)
	}
	source := &claudeSource{Type: "url", URL: a.URI}
	if len(a.Data) > 0 {
		source = &claudeSource{Type: "base64", MediaType: mediaType, Data: base64.StdEncoding.EncodeToString(a.Data)}
	}
	switch {
	case strings.HasPrefix(mediaType, "image/"):
		return claudeContentBlock{Type: "image", Source: source}, nil
	case mediaType == "application/pdf":
		return claudeContentBlock{Type: "document", Source: source}, nil
	case strings.HasPrefix(mediaType, "text/") && len(a.Data) > 0:
		if !utf8.Valid(a.Data) {
			return block, errors.New("text attachment is not in UTF-8", http.StatusBadRequest)
		}
		// The only type that the API takes for text
		source = &claudeSource{Type: "text", MediaType: "text/plain", Data: string(a.Data)}
		return claudeContentBlock{Type: "document", Source: source}, nil
	case strings.HasPrefix(mediaType, "text/"):
		return block, errors.New("Claude takes text attachments only as data", http.StatusBadRequest)
	}
	return block, errors.New("Claude does not take attachments of type '%s'", mediaType, http.StatusBadRequest)
}

// toolResultContent returns the content of the tool_result block of a result: its text, or if it has attachments, a list of
// blocks with each after its name.
func toolResultContent(result *llmapi.ToolResult) any {
	if len(result.Attachments) == 0 {
		if result.Output == "" {
			return nil
		}
		return result.Output
	}
	var blocks []claudeContentBlock
	if result.Output != "" {
		blocks = append(blocks, claudeContentBlock{Type: "text", Text: result.Output})
	}
	for _, a := range result.Attachments {
		block, err := attachmentBlock(a)
		if err != nil || !takesInToolResult(a.MediaType) {
			blocks = append(blocks, claudeContentBlock{Type: "text", Text: utils.AttachmentNote(a.Name, a.MediaType, a.URI)})
			continue
		}
		if a.Name != "" {
			blocks = append(blocks, claudeContentBlock{Type: "text", Text: a.Name + ":"})
		}
		blocks = append(blocks, block)
	}
	return blocks
}

// takesInToolResult reports whether the API is known to take the media type in the result of a tool. One that it refuses
// would fail the conversation, over a tool that the model called.
func takesInToolResult(mediaType string) bool {
	mediaType, _, _ = mime.ParseMediaType(mediaType)
	switch mediaType {
	case "image/png", "image/jpeg", "image/gif", "image/webp", "application/pdf":
		return true
	}
	return strings.HasPrefix(mediaType, "text/")
}
