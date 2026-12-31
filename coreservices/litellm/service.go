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

package litellm

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"io"
	"math"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/microbus-io/dwarf/workflow"
	"github.com/microbus-io/errors"

	"github.com/microbus-io/fabric/coreservices/httpegress/httpegressapi"
	"github.com/microbus-io/fabric/coreservices/litellm/litellmapi"
	"github.com/microbus-io/fabric/coreservices/llm/llmapi"
	"github.com/microbus-io/fabric/internal/utils"
)

var (
	_ context.Context
	_ http.Request
	_ errors.TracedError
	_ *workflow.Flow
	_ litellmapi.Client
)

// maxRetryAfter caps the wait that the headers of a 429 can ask for.
const maxRetryAfter = 24 * time.Hour

// overloadWait is the wait after an overload of the API whose response does not give one.
const overloadWait = 5 * time.Second

// litellmRetryAfter derives the wait to observe after a throttle or an overload, at most 24 hours. It prefers an explicit
// retry-after-ms, then Retry-After (seconds, or an HTTP date), then the same two as LiteLLM forwards them from
// the provider, then the OpenAI-style reset durations, and finally the default, so that it is always retryable.
func litellmRetryAfter(h http.Header, defaultWait time.Duration) string {
	for _, prefix := range []string{"", "llm_provider-"} {
		wait, ok := retryAfterMillis(h.Get(prefix + "retry-after-ms"))
		if !ok {
			wait, ok = retryAfterSeconds(h.Get(prefix + "retry-after"))
		}
		if ok {
			return wait.String()
		}
	}
	best := time.Duration(0)
	for _, k := range []string{"X-Ratelimit-Reset-Tokens", "X-Ratelimit-Reset-Requests"} {
		d, err := time.ParseDuration(h.Get(k))
		if err == nil && d > best {
			best = d
		}
	}
	if best > 0 {
		return min(best, maxRetryAfter).String()
	}
	return defaultWait.String()
}

// retryAfterMillis reads a retry-after-ms header, a number of milliseconds rounded up to a whole one, as a wait of at
// most 24 hours.
func retryAfterMillis(v string) (wait time.Duration, ok bool) {
	if v == "" {
		return 0, false
	}
	ms, err := strconv.ParseFloat(v, 64)
	if err != nil || math.IsNaN(ms) || math.IsInf(ms, 0) || ms < 0 {
		return 0, false
	}
	if ms >= float64(maxRetryAfter/time.Millisecond) {
		return maxRetryAfter, true
	}
	return time.Duration(math.Ceil(ms)) * time.Millisecond, true
}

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
Service implements the lite.llm.core microservice.

The LiteLLM provider microservice lets llm.core converse with the models behind a LiteLLM proxy, through its
OpenAI-compatible Responses API.
*/
type Service struct {
	*Intermediate // IMPORTANT: Do not remove

	// HINT: Add member variables here
	rateMu        sync.Mutex
	blockedUntil  map[string]time.Time // model -> when its rate-limit window clears; preempts calls until then
	reasonMu      sync.Mutex
	reasoningSeen map[string]bool // model -> observed to reason (billed reasoning tokens); enables encrypted-reasoning replay
	aliasMu       sync.RWMutex
	fetchMu       sync.Mutex      // serializes the lazy models-list fetch so concurrent resolves make one call
	modelNames    map[string]bool // set of model_name entries the proxy exposes; populated lazily from the models-list API
}

// OnStartup is called when the microservice is started up.
func (svc *Service) OnStartup(ctx context.Context) (err error) {
	// Warm the model_name set in the background so the first resolve rarely pays the fetch; startup never blocks.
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

/*
OnResolveProvider is fired by llm.core to find a provider for a model, if the call does not name one. This provider
answers ok=true if it has an API key and recognizes the model, which is any model_name in the model_list of the LiteLLM
proxy. A tier (fast, default or smart) is recognized only if the operator of the proxy gave a model that name. To use
any other model, name this provider in the call.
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

// resolveModel returns the model as-is when the proxy exposes a model_name matching it, else "". LiteLLM's model_name
// is the alias - the proxy maps it to a real backend model - so there is no vendor prefix or family to interpret;
// membership in the lazily-fetched model_name set is the whole test. Turn does not call this: it passes the model
// straight to the proxy (the proxy is the authority on its model_list), so an explicit-provider call never depends on
// the fetch.
func (svc *Service) resolveModel(ctx context.Context, model string) (string, error) {
	if model == "" {
		return "", nil
	}
	err := svc.ensureAliases(ctx)
	if err != nil {
		return "", errors.Trace(err)
	}
	svc.aliasMu.RLock()
	held := svc.modelNames[model]
	svc.aliasMu.RUnlock()
	if held {
		return model, nil
	}
	return "", nil
}

// ensureAliases lazily populates the model_name set on first use, serialized by fetchMu; a failed fetch retries next call.
func (svc *Service) ensureAliases(ctx context.Context) error {
	svc.aliasMu.RLock()
	populated := svc.modelNames != nil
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
	populated = svc.modelNames != nil
	svc.aliasMu.RUnlock()
	if populated {
		return nil
	}
	return svc.RefreshModels(ctx)
}

/*
RefreshModels periodically updates the models that this provider recognizes from the list of models of the LiteLLM
proxy. If that fails, the earlier ones stay in use.
*/
func (svc *Service) RefreshModels(ctx context.Context) (err error) { // MARKER: RefreshModels
	if svc.APIKey() == "" {
		return nil
	}
	names, err := svc.listModelNames(ctx)
	if err != nil {
		return errors.Trace(err)
	}
	set := make(map[string]bool, len(names))
	for _, n := range names {
		set[n] = true
	}
	svc.aliasMu.Lock()
	svc.modelNames = set
	svc.aliasMu.Unlock()
	return nil
}

// listModelNames fetches the operator's model_name entries from the LiteLLM proxy's OpenAI-compatible models-list API.
func (svc *Service) listModelNames(ctx context.Context) ([]string, error) {
	httpReq, err := http.NewRequest("GET", svc.ModelsURL(), nil)
	if err != nil {
		return nil, errors.Trace(err)
	}
	httpReq.Header.Set("Authorization", "Bearer "+svc.APIKey())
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
		return nil, errors.New("LiteLLM models list returned status %d", httpResp.StatusCode)
	}
	var listResp struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	err = json.Unmarshal(body, &listResp, jsontext.AllowInvalidUTF8(true))
	if err != nil {
		return nil, errors.Trace(err)
	}
	names := make([]string, 0, len(listResp.Data))
	for _, m := range listResp.Data {
		names = append(names, m.ID)
	}
	return names, nil
}

/*
Turn sends a conversation to a model behind the LiteLLM proxy for a single reply, without running the tools that the
model calls. It is meant to be called by llm.core: use its Chat or ChatLoop instead, which run the tools too. The model
is a model_name of the proxy, and is sent to it as is.
*/
func (svc *Service) Turn(ctx context.Context, model string, items []llmapi.Item, tools []llmapi.Tool, options *llmapi.TurnOptions) (outItems []llmapi.Item, stopReason string, usage llmapi.Usage, err error) { // MARKER: Turn
	if model == "" {
		return nil, "", llmapi.Usage{}, errors.New("model is required", http.StatusBadRequest)
	}
	// Preempt while this model's account is in a known rate-limit window, without calling the proxy.
	if wait := svc.rateLimitWait(model); wait > 0 {
		return nil, "", llmapi.Usage{}, errors.New("rate limited (preempted)", http.StatusTooManyRequests, "retryAfter", wait.String(), "retryAfter!", wait.String())
	}

	// Convert the item log to Responses input items. System messages fold into the top-level
	// instructions; every other item maps one-to-one and stays in order, so a reasoning item keeps its
	// position immediately before the function_call it belongs to.
	var instructions string
	oaiInput := make([]openaiItem, 0, len(items))
	for _, it := range items {
		switch it.Type() {
		case llmapi.ItemMessage:
			if it.Message == nil {
				continue
			}
			if it.Message.Role == "system" {
				if len(it.Message.Attachments) > 0 {
					return nil, "", llmapi.Usage{}, errors.New("a system message cannot have attachments", http.StatusBadRequest)
				}
				if instructions != "" {
					instructions += "\n\n"
				}
				instructions += it.Message.Content
				continue
			}
			partType := "input_text"
			if it.Message.Role == "assistant" {
				partType = "output_text"
			}
			var parts []openaiContent
			if it.Message.Content != "" {
				parts = append(parts, openaiContent{Type: partType, Text: it.Message.Content})
			}
			for _, a := range it.Message.Attachments {
				if a.Name != "" {
					parts = append(parts, openaiContent{Type: partType, Text: a.Name + ":"})
				}
				part, err := attachmentPart(a)
				if err != nil {
					return nil, "", llmapi.Usage{}, errors.Trace(err)
				}
				parts = append(parts, part)
			}
			if len(parts) == 0 {
				continue
			}
			oaiInput = append(oaiInput, openaiItem{
				Type:    "message",
				Role:    it.Message.Role,
				Content: parts,
			})
		case llmapi.ItemToolCall:
			if it.ToolCall == nil {
				continue
			}
			args := string(it.ToolCall.Arguments)
			if !utils.IsJSONObject(it.ToolCall.Arguments) {
				args = "{}" // LiteLLM fails to translate anything else for some providers
			}
			oaiInput = append(oaiInput, openaiItem{
				Type:   "function_call",
				CallID: it.ToolCall.ID,
				Name:   it.ToolCall.Name,
				Args:   args,
			})
		case llmapi.ItemToolResult:
			if it.ToolResult == nil {
				continue
			}
			oaiInput = append(oaiInput, openaiItem{
				Type:   "function_call_output",
				CallID: it.ToolResult.CallID,
				Output: toolResultOutput(it.ToolResult),
			})
		case llmapi.ItemReasoning:
			if it.Reasoning == nil || it.Reasoning.EncryptedContent == "" {
				continue // only reasoning items carrying the encrypted payload can be replayed
			}
			// summary must be present on an echoed reasoning item (empty array is accepted; omitting
			// it is a 400), so initialize it non-nil.
			ri := openaiItem{
				Type:             "reasoning",
				ID:               it.Reasoning.ID,
				EncryptedContent: it.Reasoning.EncryptedContent,
				Summary:          []openaiSummary{},
			}
			for _, s := range it.Reasoning.Summary {
				ri.Summary = append(ri.Summary, openaiSummary{Type: "summary_text", Text: s})
			}
			oaiInput = append(oaiInput, ri)
		}
	}

	// Convert tools. Responses uses a flat function shape (no {type,function:{...}} wrapper).
	var oaiTools []openaiTool
	for _, t := range tools {
		oaiTools = append(oaiTools, openaiTool{
			Type:        "function",
			Name:        t.Name,
			Description: t.Description,
			Parameters:  t.InputSchema,
		})
	}

	reqBody := openaiRequest{
		Model:        model,
		Input:        oaiInput,
		Instructions: instructions,
		Tools:        oaiTools,
	}
	// Ask for the encrypted reasoning payload only once this model is observed to reason (a prior turn
	// billed reasoning tokens); a non-reasoning model rejects the request with a 400. This detection is
	// runtime, not a name list - important behind LiteLLM where the model string is operator-defined.
	if svc.knownReasoning(model) {
		reqBody.Include = []string{"reasoning.encrypted_content"}
	}
	if options != nil {
		reqBody.MaxOutputTokens = options.MaxTokens
		reqBody.Temperature = options.Temperature
		// Reasoning effort passes through verbatim, and a model that does not take it fails the request; the summary
		// surfaces reasoning for display.
		if options.Effort != "" {
			reqBody.Reasoning = &openaiReasoning{Effort: options.Effort, Summary: "auto"}
		}
	}

	body, err := json.Marshal(reqBody, json.Deterministic(true))
	if err != nil {
		return nil, "", llmapi.Usage{}, errors.Trace(err)
	}

	apiURL := svc.ResponsesURL()
	httpReq, err := http.NewRequest("POST", apiURL, bytes.NewReader(body))
	if err != nil {
		return nil, "", llmapi.Usage{}, errors.Trace(err)
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Authorization", "Bearer "+svc.APIKey())

	httpResp, err := httpegressapi.NewClient(svc).Do(ctx, httpReq)
	if err != nil {
		return nil, "", llmapi.Usage{}, errors.Trace(err)
	}
	defer httpResp.Body.Close()

	if httpResp.StatusCode != http.StatusOK {
		respBody, _ := io.ReadAll(httpResp.Body)
		svc.LogWarn(ctx, "LiteLLM API error response",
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
			message = "LiteLLM API error"
		}
		args := []any{message, httpResp.StatusCode}
		switch httpResp.StatusCode {
		case http.StatusUnauthorized, http.StatusPaymentRequired, http.StatusForbidden, http.StatusProxyAuthRequired:
			// The provider refuses the API key or its account, not the caller
			args[1] = http.StatusBadGateway
		case http.StatusTooManyRequests:
			// The message of the provider can be about the account of the API key, and a client sees that of a 429
			args[0] = "rate limited by the LLM provider"
		}
		// retryAfter is the retry signal to ChatLoop. LiteLLM's retry decision is status-code-only and cannot detect
		// the poison case, so we treat any 429 as retryable and rely on CallLLM's bounded retry cap plus metrics to
		// contain a permanently-too-large request (the litellm exception - no per-provider poison heuristic here).
		// An overload is retryable too.
		var defaultWait time.Duration // Without a header that gives one
		switch httpResp.StatusCode {
		case http.StatusTooManyRequests:
			defaultWait = time.Minute
		case http.StatusServiceUnavailable, 529:
			if httpResp.Header.Get("X-Should-Retry") != "false" {
				defaultWait = overloadWait
			}
		}
		if defaultWait > 0 {
			ra := litellmRetryAfter(httpResp.Header, defaultWait)
			args = append(args, "retryAfter", ra, "retryAfter!", ra)
			if d, perr := time.ParseDuration(ra); perr == nil {
				svc.blockModel(model, d)
			}
		}
		args = append(args, errorDetailAttrs(httpResp.Header, respBody)...)
		return nil, "", llmapi.Usage{}, errors.New("%s", args...)
	}

	var oaiResp openaiResponse
	err = json.UnmarshalRead(httpResp.Body, &oaiResp, jsontext.AllowInvalidUTF8(true))
	if err != nil {
		return nil, "", llmapi.Usage{}, errors.Trace(err)
	}

	if oaiResp.Error.Message != "" {
		return nil, "", llmapi.Usage{}, errors.New("%s", oaiResp.Error.Message, http.StatusBadGateway, "code", oaiResp.Error.Code)
	}

	// Walk the output items in order, preserving reasoning/message/function_call sequencing so a later
	// turn can echo reasoning items back adjacent to their tool call.
	hasToolCalls := false
	refused := false
	for _, item := range oaiResp.Output {
		switch item.Type {
		case "reasoning":
			r := llmapi.Reasoning{ID: item.ID, EncryptedContent: item.EncryptedContent}
			for _, s := range item.Summary {
				r.Summary = append(r.Summary, s.Text)
			}
			outItems = append(outItems, r.AsItem())
		case "message":
			var text string
			for _, part := range item.Content {
				switch part.Type {
				case "output_text":
					text += part.Text
				case "refusal":
					text += part.Refusal
					refused = true
				}
			}
			outItems = append(outItems, llmapi.NewMessage("assistant", text).AsItem())
		case "function_call":
			outItems = append(outItems, llmapi.ToolCall{
				ID:        item.CallID,
				Name:      item.Name,
				Arguments: llmapi.ToolArguments(item.Args),
			}.AsItem())
			hasToolCalls = true
		}
	}
	stopReason = mapStopReason(oaiResp.Status, oaiResp.IncompleteDetails.Reason, hasToolCalls)
	if refused {
		stopReason = llmapi.StopReasonRefusal // Reported as a completed turn
	}

	cachedTokens := oaiResp.Usage.InputTokensDetails.CachedTokens
	usage = llmapi.Usage{
		InputTokens:     oaiResp.Usage.InputTokens - cachedTokens,
		OutputTokens:    oaiResp.Usage.OutputTokens,
		ReasoningTokens: oaiResp.Usage.OutputTokensDetails.ReasoningTokens,
		CacheReadTokens: cachedTokens,
		Model:           oaiResp.Model,
		Turns:           1,
	}
	if usage.InputTokens < 0 {
		usage.InputTokens = oaiResp.Usage.InputTokens
		usage.CacheReadTokens = 0
	}

	// Billed reasoning tokens prove this model reasons, so future turns request the encrypted reasoning
	// payload for replay. Runtime detection replaces a hardcoded reasoning-model name list.
	if usage.ReasoningTokens > 0 {
		svc.noteReasoning(model)
	}

	return outItems, stopReason, usage, nil
}

// knownReasoning reports whether this model has been observed to reason (a prior turn billed reasoning
// tokens). Only then does Turn request the encrypted reasoning payload, since a non-reasoning model
// rejects it. Per-replica; warms on the first response from a reasoning model. Runtime detection is
// important behind LiteLLM, where the operator-defined model string can't be pattern-matched.
func (svc *Service) knownReasoning(model string) bool {
	svc.reasonMu.Lock()
	defer svc.reasonMu.Unlock()
	return svc.reasoningSeen[model]
}

// noteReasoning records that a model reasons, learned at runtime from billed reasoning tokens.
func (svc *Service) noteReasoning(model string) {
	svc.reasonMu.Lock()
	defer svc.reasonMu.Unlock()
	if svc.reasoningSeen == nil {
		svc.reasoningSeen = map[string]bool{}
	}
	svc.reasoningSeen[model] = true
}

// mapStopReason derives the normalized llmapi stop reason from the Responses API result. The
// Responses API has no single finish_reason: a completed turn that emitted function_call items is a
// tool-use turn, an otherwise-completed turn is an end-turn, and an incomplete turn carries its cause
// in incomplete_details.reason (max_output_tokens, content_filter). Anything else is reported as
// Unknown so callers surface it instead of treating it as a completion.
func mapStopReason(status, incompleteReason string, hasToolCalls bool) string {
	switch status {
	case "completed":
		if hasToolCalls {
			return llmapi.StopReasonToolUse
		}
		return llmapi.StopReasonEndTurn
	case "incomplete":
		switch incompleteReason {
		case "max_output_tokens":
			return llmapi.StopReasonMaxTokens
		case "content_filter":
			return llmapi.StopReasonRefusal
		default:
			return llmapi.StopReasonUnknown
		}
	default:
		return llmapi.StopReasonUnknown
	}
}

// attachmentPart returns the content part of an attachment, or an error with status 400 if LiteLLM has none for it. The
// proxy, or the provider behind it, refuses a type that it does not support.
func attachmentPart(a llmapi.Attachment) (part openaiContent, err error) {
	if len(a.Data) == 0 && a.URI == "" {
		return part, errors.New("attachment has neither data nor a URI", http.StatusBadRequest)
	}
	mediaType, _, err := mime.ParseMediaType(a.MediaType)
	if err != nil {
		return part, errors.New("attachment has an invalid media type '%s'", a.MediaType, http.StatusBadRequest)
	}
	address := a.URI
	if len(a.Data) > 0 {
		address = "data:" + mediaType + ";base64," + base64.StdEncoding.EncodeToString(a.Data)
	}
	switch {
	case strings.HasPrefix(mediaType, "image/"):
		return openaiContent{Type: "input_image", ImageURL: address}, nil
	case strings.HasPrefix(mediaType, "audio/"):
		if len(a.Data) == 0 {
			return part, errors.New("LiteLLM takes audio attachments only as data", http.StatusBadRequest)
		}
		format := strings.TrimPrefix(strings.TrimPrefix(mediaType, "audio/"), "x-")
		switch format {
		case "mpeg":
			format = "mp3"
		case "wave", "vnd.wave":
			format = "wav"
		}
		return openaiContent{
			Type: "input_audio",
			InputAudio: &openaiAudio{
				Data:   base64.StdEncoding.EncodeToString(a.Data),
				Format: format,
			},
		}, nil
	case len(a.Data) > 0:
		return openaiContent{Type: "input_file", FileData: address, Filename: "attachment"}, nil
	}
	return openaiContent{Type: "input_file", FileURL: address}, nil
}

// toolResultOutput returns the output of the function_call_output item of a result: its text, or if it has attachments, a
// list of parts with each after its name.
func toolResultOutput(result *llmapi.ToolResult) any {
	if len(result.Attachments) == 0 {
		return result.Output
	}
	var parts []openaiContent
	if result.Output != "" {
		parts = append(parts, openaiContent{Type: "input_text", Text: result.Output})
	}
	for _, a := range result.Attachments {
		part, err := attachmentPart(a)
		if err != nil {
			parts = append(parts, openaiContent{Type: "input_text", Text: utils.AttachmentNote(a.Name, a.MediaType, a.URI)})
			continue
		}
		if a.Name != "" {
			parts = append(parts, openaiContent{Type: "input_text", Text: a.Name + ":"})
		}
		parts = append(parts, part)
	}
	return parts
}
