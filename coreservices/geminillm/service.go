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
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"io"
	"mime"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/microbus-io/dwarf/workflow"
	"github.com/microbus-io/errors"

	"github.com/microbus-io/fabric/coreservices/geminillm/geminillmapi"
	"github.com/microbus-io/fabric/coreservices/httpegress/httpegressapi"
	"github.com/microbus-io/fabric/coreservices/llm/llmapi"
	"github.com/microbus-io/fabric/internal/utils"
)

// countInputTokens asks Gemini's countTokens endpoint for the exact input token count of a request, without
// generating. It runs on a separate, free quota, so it works even while generation is rate-limited.
func (svc *Service) countInputTokens(ctx context.Context, model string, reqBody geminiRequest) (int, error) {
	ctReq := geminiCountTokensReq{
		GenerateContentRequest: geminiCountInner{
			Model:             "models/" + model,
			Contents:          reqBody.Contents,
			Tools:             reqBody.Tools,
			SystemInstruction: reqBody.SystemInstruction,
		},
	}
	body, err := json.Marshal(ctReq, json.Deterministic(true))
	if err != nil {
		return 0, errors.Trace(err)
	}
	apiURL := svc.ModelsURL() + "/" + url.PathEscape(model) + ":countTokens"
	httpReq, err := http.NewRequest("POST", apiURL, bytes.NewReader(body))
	if err != nil {
		return 0, errors.Trace(err)
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("X-Goog-Api-Key", svc.APIKey())
	httpResp, err := httpegressapi.NewClient(svc).Do(ctx, httpReq)
	if err != nil {
		return 0, errors.Trace(err)
	}
	defer httpResp.Body.Close()
	respBody, err := io.ReadAll(httpResp.Body)
	if err != nil {
		return 0, errors.Trace(err)
	}
	if httpResp.StatusCode != http.StatusOK {
		return 0, errors.New("countTokens %d: %s", httpResp.StatusCode, string(respBody))
	}
	var ct geminiCountTokensResp
	err = json.Unmarshal(respBody, &ct, jsontext.AllowInvalidUTF8(true))
	if err != nil {
		return 0, errors.Trace(err)
	}
	return ct.TotalTokens, nil
}

var (
	_ context.Context
	_ http.Request
	_ errors.TracedError
	_ *workflow.Flow
	_ geminillmapi.Client
)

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
Service implements the gemini.llm.core microservice.

The Gemini LLM provider microservice lets llm.core converse with the Gemini models of Google, through the Gemini API.
*/
type Service struct {
	*Intermediate // IMPORTANT: Do not remove

	// HINT: Add member variables here
	rateMu       sync.Mutex
	blockedUntil map[string]time.Time // model -> when its rate-limit window clears; preempts calls until then
	aliasMu      sync.RWMutex
	fetchMu      sync.Mutex        // serializes the lazy models-list fetch so concurrent resolves make one call
	modelAliases map[string]string // tier/family alias -> concrete model; populated lazily from the models-list API (no shipped defaults)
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

// maxRetryAfter caps the wait that a rate-limited response can ask for.
const maxRetryAfter = 24 * time.Hour

// geminiRetryWait reads the retryDelay of a RetryInfo as a wait of at most 24 hours, with a second added for its
// truncation to whole seconds.
func geminiRetryWait(retryDelay string) (wait time.Duration, ok bool) {
	d, err := time.ParseDuration(retryDelay)
	if err != nil {
		return 0, false
	}
	return min(max(d, 0), maxRetryAfter-time.Second) + time.Second, true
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

// geminiLatestTargets maps each neutral tier to its floating "-latest" pointer (a stable name, not a rotating concrete
// id). Only the cross-provider tiers are aliased - generic family words like "pro"/"flash" would collide across
// providers under "any" resolution, so a caller wanting a specific Gemini family uses its gemini- prefixed name.
// buildGeminiAliases keeps only the entries whose pointer is a live text model.
var geminiLatestTargets = map[string]string{
	llmapi.ModelFast:    "gemini-flash-lite-latest",
	llmapi.ModelDefault: "gemini-flash-latest",
	llmapi.ModelSmart:   "gemini-pro-latest",
}

// resolveModel resolves a tier/family alias to a Gemini floating pointer, or "" if unknown. A gemini- prefixed concrete
// id or -latest pointer passes through without the table; aliases consult the lazily-populated table.
func (svc *Service) resolveModel(ctx context.Context, model string) (string, error) {
	if model == "" {
		return "", nil
	}
	if strings.HasPrefix(model, "gemini-") {
		return model, nil
	}
	err := svc.ensureAliases(ctx)
	if err != nil {
		return "", errors.Trace(err)
	}
	svc.aliasMu.RLock()
	concrete := svc.modelAliases[model]
	svc.aliasMu.RUnlock()
	return concrete, nil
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
answers ok=true if it has an API key and recognizes the model, which is a tier (fast, default or smart), or any name
that starts with gemini-, e.g. gemini-pro-latest. A tier is recognized only if Google lists a model for it. To use any
other model, name this provider in the call.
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

// listedModel is the subset of a models-list entry the alias refresher needs.
type listedModel struct {
	id      string   // the model id with the "models/" prefix stripped
	methods []string // supportedGenerationMethods
}

// geminiNonTextDeny lists name substrings of non-text families to exclude, since a name like flash also appears on
// non-text variants that still advertise generateContent.
var geminiNonTextDeny = []string{
	"image", "tts", "audio", "embedding", "aqa", "vision", "live",
	"robotics", "lyria", "veo", "imagen", "computer-use", "gemma", "learnlm",
}

/*
RefreshModels periodically updates the models that the tiers stand for from the list of models of the Gemini API. If
that fails, the earlier ones stay in use.
*/
func (svc *Service) RefreshModels(ctx context.Context) (err error) { // MARKER: RefreshModels
	if svc.APIKey() == "" {
		return nil
	}
	models, err := svc.listModels(ctx)
	if err != nil {
		return errors.Trace(err)
	}
	aliases := buildGeminiAliases(models)
	svc.aliasMu.Lock()
	svc.modelAliases = aliases
	svc.aliasMu.Unlock()
	return nil
}

// buildGeminiAliases builds the alias table from the live list: each alias -> its family's floating -latest pointer,
// kept only when that pointer is a live text model.
func buildGeminiAliases(models []listedModel) map[string]string {
	text := map[string]bool{}
	for _, id := range geminiTextModelIDs(models) {
		text[id] = true
	}
	aliases := map[string]string{}
	for alias, target := range geminiLatestTargets {
		if text[target] {
			aliases[alias] = target
		}
	}
	return aliases
}

// listModels fetches the current model catalog from the Gemini models-list API.
func (svc *Service) listModels(ctx context.Context) ([]listedModel, error) {
	apiURL := svc.ModelsURL() + "?pageSize=1000"
	httpReq, err := http.NewRequest("GET", apiURL, nil)
	if err != nil {
		return nil, errors.Trace(err)
	}
	httpReq.Header.Set("X-Goog-Api-Key", svc.APIKey())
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
		return nil, errors.New("Gemini models list returned status %d", httpResp.StatusCode)
	}
	var listResp struct {
		Models []struct {
			Name                       string   `json:"name"`
			SupportedGenerationMethods []string `json:"supportedGenerationMethods"`
		} `json:"models"`
	}
	err = json.Unmarshal(body, &listResp, jsontext.AllowInvalidUTF8(true))
	if err != nil {
		return nil, errors.Trace(err)
	}
	models := make([]listedModel, 0, len(listResp.Models))
	for _, m := range listResp.Models {
		models = append(models, listedModel{
			id:      strings.TrimPrefix(m.Name, "models/"),
			methods: m.SupportedGenerationMethods,
		})
	}
	return models, nil
}

// geminiTextModelIDs filters the catalog to text-generation models: those advertising generateContent and not named
// like a non-text family (image, tts, embedding, ...).
func geminiTextModelIDs(models []listedModel) []string {
	var ids []string
	for _, m := range models {
		if !slices.Contains(m.methods, "generateContent") {
			continue
		}
		denied := false
		for _, d := range geminiNonTextDeny {
			if strings.Contains(m.id, d) {
				denied = true
				break
			}
		}
		if !denied {
			ids = append(ids, m.id)
		}
	}
	return ids
}

/*
Turn sends a conversation to a Gemini model for a single reply, without running the tools that the model calls. It is
meant to be called by llm.core: use its Chat or ChatLoop instead, which run the tools too. Images and other media that
the model produces are left out of the reply.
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

	// Convert the item log to Gemini's two-level shape. System messages hoist into the dedicated
	// systemInstruction field (blank-line joined). A reasoning item without a summary carries the thought
	// signature of the item right after it, which goes back on that exact part. The assistant text and
	// tool_call items of a turn, in any order, coalesce into one model content; tool_result items coalesce
	// into one user content, matching Gemini's call/response pairing.
	var systemInstruction *geminiContent
	var systemParts []string
	contents := make([]geminiContent, 0, len(items))
	functionNames := map[string]string{} // By the ID of the tool call
	for i, it := range items {
		signature := ""
		if i > 0 && items[i-1].Type() == llmapi.ItemReasoning && len(items[i-1].Reasoning.Summary) == 0 {
			signature = items[i-1].Reasoning.Signature
		}
		switch it.Type() {
		case llmapi.ItemMessage:
			if it.Message == nil {
				continue
			}
			switch it.Message.Role {
			case "system":
				if len(it.Message.Attachments) > 0 {
					return nil, "", llmapi.Usage{}, errors.New("a system message cannot have attachments", http.StatusBadRequest)
				}
				if it.Message.Content != "" {
					systemParts = append(systemParts, it.Message.Content)
				}
			case "assistant":
				parts := make([]geminiPart, 0, 1+len(it.Message.Attachments))
				if it.Message.Content != "" {
					parts = append(parts, geminiPart{Text: it.Message.Content, ThoughtSignature: signature})
				}
				attached, err := attachmentsToParts(it.Message.Attachments)
				if err != nil {
					return nil, "", llmapi.Usage{}, errors.Trace(err)
				}
				parts = append(parts, attached...)
				if len(parts) == 0 {
					continue
				}
				if n := len(contents); n > 0 && contents[n-1].Role == "model" {
					contents[n-1].Parts = append(contents[n-1].Parts, parts...)
				} else {
					contents = append(contents, geminiContent{Role: "model", Parts: parts})
				}
			default:
				parts := make([]geminiPart, 0, 1+len(it.Message.Attachments))
				if it.Message.Content != "" {
					parts = append(parts, geminiPart{Text: it.Message.Content})
				}
				attached, err := attachmentsToParts(it.Message.Attachments)
				if err != nil {
					return nil, "", llmapi.Usage{}, errors.Trace(err)
				}
				parts = append(parts, attached...)
				if len(parts) == 0 {
					// Skip silently rather than emit a content with no parts -- Gemini rejects
					// empty-parts contents with an INVALID_ARGUMENT error.
					continue
				}
				contents = append(contents, geminiContent{Role: it.Message.Role, Parts: parts})
			}
		case llmapi.ItemToolCall:
			if it.ToolCall == nil {
				continue
			}
			args := it.ToolCall.Arguments
			if !utils.IsJSONObject(args) {
				args = jsontext.Value("{}") // Gemini takes nothing else
			}
			functionNames[it.ToolCall.ID] = it.ToolCall.Name
			part := geminiPart{
				FunctionCall: &geminiFuncCall{
					ID:   it.ToolCall.ID,
					Name: it.ToolCall.Name,
					Args: args,
				},
				ThoughtSignature: signature,
			}
			if n := len(contents); n == 0 || contents[n-1].Role != "model" {
				contents = append(contents, geminiContent{Role: "model"})
			}
			turn := &contents[len(contents)-1]
			firstCall := !slices.ContainsFunc(turn.Parts, func(p geminiPart) bool { return p.FunctionCall != nil })
			if firstCall && part.ThoughtSignature == "" {
				// Gemini takes this in place of the signature of a function call that it did not make. It refuses a turn
				// whose first function call has none.
				part.ThoughtSignature = "skip_thought_signature_validator"
			}
			turn.Parts = append(turn.Parts, part)
		case llmapi.ItemToolResult:
			if it.ToolResult == nil {
				continue
			}
			part := geminiPart{
				FunctionResponse: &geminiFuncResp{
					ID:       it.ToolResult.CallID,
					Name:     functionNames[it.ToolResult.CallID],
					Response: map[string]string{"result": it.ToolResult.Output},
				},
			}
			// A functionResponse has no place for a label, so the attachments are parts of the content after it
			parts := []geminiPart{part}
			for _, a := range it.ToolResult.Attachments {
				attached, err := attachmentsToParts([]llmapi.Attachment{a})
				if err != nil || !takesInToolResult(a.MediaType) {
					attached = []geminiPart{{Text: utils.AttachmentNote(a.Name, a.MediaType, a.URI)}}
				}
				parts = append(parts, attached...)
			}
			if n := len(contents); n > 0 && contents[n-1].Role == "user" {
				contents[n-1].Parts = append(contents[n-1].Parts, parts...)
			} else {
				contents = append(contents, geminiContent{Role: "user", Parts: parts})
			}
		}
	}
	if len(systemParts) > 0 {
		systemInstruction = &geminiContent{
			Parts: []geminiPart{{Text: strings.Join(systemParts, "\n\n")}},
		}
	}

	// Convert tools
	var gemTools []geminiToolDec
	if len(tools) > 0 {
		funcs := make([]geminiFunc, 0, len(tools))
		for _, t := range tools {
			funcs = append(funcs, geminiFunc{
				Name:                 t.Name,
				Description:          t.Description,
				ParametersJSONSchema: t.InputSchema,
			})
		}
		gemTools = []geminiToolDec{{FunctionDeclarations: funcs}}
	}

	reqBody := geminiRequest{
		Contents:          contents,
		Tools:             gemTools,
		SystemInstruction: systemInstruction,
	}
	if options != nil && (options.MaxTokens > 0 || options.Temperature != nil || options.Effort != "") {
		reqBody.GenerationConfig = &geminiGenConfig{
			MaxOutputTokens: options.MaxTokens,
			Temperature:     options.Temperature,
		}
		// Reasoning effort passes through verbatim as thinkingLevel; an unsupported value returns a provider 400.
		if options.Effort != "" {
			reqBody.GenerationConfig.ThinkingConfig = &geminiThinkingConfig{ThinkingLevel: options.Effort}
		}
	}

	body, err := json.Marshal(reqBody, json.Deterministic(true))
	if err != nil {
		return nil, "", llmapi.Usage{}, errors.Trace(err)
	}

	apiURL := svc.ModelsURL() + "/" + url.PathEscape(model) + ":generateContent"
	httpReq, err := http.NewRequest("POST", apiURL, bytes.NewReader(body))
	if err != nil {
		return nil, "", llmapi.Usage{}, errors.Trace(err)
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("X-Goog-Api-Key", svc.APIKey())

	httpResp, err := httpegressapi.NewClient(svc).Do(ctx, httpReq)
	if err != nil {
		return nil, "", llmapi.Usage{}, errors.Trace(err)
	}
	defer httpResp.Body.Close()

	rawBody, err := io.ReadAll(httpResp.Body)
	if err != nil {
		return nil, "", llmapi.Usage{}, errors.Trace(err)
	}
	if httpResp.StatusCode != http.StatusOK {
		svc.LogWarn(ctx, "Gemini API error response",
			"status", httpResp.StatusCode,
			"headers", httpResp.Header,
			"body", string(rawBody),
		)
		var apiErr struct {
			Error struct {
				Message string `json:"message"`
				Details []struct {
					Type       string `json:"@type"`
					Reason     string `json:"reason"`     // google.rpc.ErrorInfo
					RetryDelay string `json:"retryDelay"` // google.rpc.RetryInfo
					Violations []struct {
						QuotaID    string `json:"quotaId"`
						QuotaValue string `json:"quotaValue"`
					} `json:"violations"` // google.rpc.QuotaFailure
				} `json:"details"`
			} `json:"error"`
		}
		json.Unmarshal(rawBody, &apiErr, jsontext.AllowInvalidUTF8(true))
		message := apiErr.Error.Message
		if message == "" {
			message = "Gemini API error"
		}
		// Parse only what the retry decision needs; the full body and headers are attached raw below.
		var retryDelay string
		var quotaValue int64 // The lowest quota of tokens that was exceeded
		var keyInvalid, perDay bool
		for _, d := range apiErr.Error.Details {
			switch {
			case strings.HasSuffix(d.Type, "ErrorInfo"):
				keyInvalid = d.Reason == "API_KEY_INVALID" // Reported with a 400
			case strings.HasSuffix(d.Type, "RetryInfo"):
				retryDelay = d.RetryDelay
			case strings.HasSuffix(d.Type, "QuotaFailure"):
				for _, v := range d.Violations {
					if strings.Contains(v.QuotaID, "PerDay") {
						perDay = true
					}
					if strings.Contains(v.QuotaID, "Requests") {
						continue // Its value is a number of requests, to which the tokens do not compare
					}
					qv, convErr := strconv.ParseInt(v.QuotaValue, 10, 64)
					if convErr == nil && qv > 0 && (quotaValue == 0 || qv < quotaValue) {
						quotaValue = qv
					}
				}
			}
		}
		args := []any{message, httpResp.StatusCode}
		switch {
		case keyInvalid,
			httpResp.StatusCode == http.StatusUnauthorized,
			httpResp.StatusCode == http.StatusPaymentRequired,
			httpResp.StatusCode == http.StatusForbidden,
			httpResp.StatusCode == http.StatusProxyAuthRequired:
			// The provider refuses the API key or its account, not the caller
			args[1] = http.StatusBadGateway
		}
		// retryAfter is the retry signal to ChatLoop; attached only for a retryable per-minute overflow (the request
		// fits the quota, not a PerDay quota), with a 1s margin for retryDelay's truncation. A token spans at least
		// one byte, so the marshaled request length is a hard ceiling on its token count: when even that ceiling fits
		// the quota the request cannot be poison and we skip the countTokens round-trip. Otherwise ask countTokens for
		// the exact count; if that call fails we cannot prove the request fits, so treat it as poison (fail closed).
		// Media is the exception: it costs tokens regardless of its bytes, and a URI can stand for any amount of it.
		hasMedia := slices.ContainsFunc(contents, func(c geminiContent) bool {
			return slices.ContainsFunc(c.Parts, func(p geminiPart) bool { return p.InlineData != nil || p.FileData != nil })
		})
		poison := false
		if quotaValue > 0 && (hasMedia || int64(len(body)) >= quotaValue) {
			tokens, ctErr := svc.countInputTokens(ctx, model, reqBody)
			if ctErr != nil {
				svc.LogWarn(ctx, "Gemini countTokens failed; treating as non-retryable", "error", ctErr)
				poison = true
			} else {
				poison = int64(tokens) > quotaValue
			}
		}
		if httpResp.StatusCode == http.StatusTooManyRequests && retryDelay != "" && !poison && !perDay {
			retryAfter := retryDelay
			wait, ok := geminiRetryWait(retryDelay)
			if ok {
				retryAfter = wait.String()
				svc.blockModel(model, wait)
			}
			args = append(args, "retryAfter", retryAfter, "retryAfter!", retryAfter)
		}
		// 503 UNAVAILABLE is a transient overload (the model is momentarily swamped), not a permanent
		// failure. Gemini attaches no retryDelay to it, so we retry with a modest default wait, keeping
		// the provider symmetric with Anthropic's retryable 529 overload.
		if httpResp.StatusCode == http.StatusServiceUnavailable {
			wait := 5 * time.Second
			args = append(args, "retryAfter", wait.String(), "retryAfter!", wait.String())
			svc.blockModel(model, wait)
		}
		args = append(args, errorDetailAttrs(httpResp.Header, rawBody)...)
		return nil, "", llmapi.Usage{}, errors.New("%s", args...)
	}

	var gemResp geminiResponse
	err = json.Unmarshal(rawBody, &gemResp, jsontext.AllowInvalidUTF8(true))
	if err != nil {
		return nil, "", llmapi.Usage{}, errors.Trace(err)
	}

	var mediaPartCount int
	hasContent := false
	hasToolCalls := false
	if len(gemResp.Candidates) > 0 {
		// Gemini can split a single assistant answer across several text parts. Accumulate consecutive
		// text into one assistant message (matching the other providers) so LastAssistantMessage sees
		// the whole answer and the replayed conversation stays role-alternating. The buffer is flushed
		// before any non-text item (tool call, thought) and at the end. A message of several parts loses
		// their signatures, which may go back only on the part that each came on, and are optional on text.
		var text, signature string
		flushText := func() {
			if text == "" {
				return
			}
			if signature != "" {
				outItems = append(outItems, llmapi.Reasoning{Signature: signature}.AsItem())
			}
			outItems = append(outItems, llmapi.NewMessage("assistant", text).AsItem())
			hasContent = true
			text, signature = "", ""
		}
		for _, part := range gemResp.Candidates[0].Content.Parts {
			// Thought parts are the model's internal reasoning (Gemini 2.5 thinking models). Emit them
			// as reasoning items carrying the thinking text, and keep them out of the visible assistant
			// content. They are not sent back, and so neither is a signature of theirs.
			if part.Thought {
				flushText()
				if part.Text != "" {
					outItems = append(outItems, llmapi.Reasoning{Summary: []string{part.Text}}.AsItem())
				}
				continue
			}
			// A signature binds to its part; emit it as a reasoning item immediately before the item of
			// that part, so that a later turn can re-glue it by position.
			if part.FunctionCall != nil {
				flushText()
				if part.ThoughtSignature != "" {
					outItems = append(outItems, llmapi.Reasoning{Signature: part.ThoughtSignature}.AsItem())
				}
				id := part.FunctionCall.ID
				if id == "" {
					id = rand.Text()
				}
				args := part.FunctionCall.Args
				if len(args) == 0 {
					args = jsontext.Value("{}") // Gemini leaves out the arguments of a call that has none
				}
				outItems = append(outItems, llmapi.ToolCall{
					ID:        id,
					Name:      part.FunctionCall.Name,
					Arguments: args,
				}.AsItem())
				hasToolCalls = true
			} else if part.Text != "" {
				if text == "" {
					signature = part.ThoughtSignature
				} else {
					signature = ""
				}
				text += part.Text
			}
			if part.InlineData != nil || part.FileData != nil {
				mediaPartCount++
			}
		}
		flushText()
		stopReason = mapFinishReason(gemResp.Candidates[0].FinishReason, hasToolCalls)
	} else if gemResp.PromptFeedback.BlockReason != "" {
		stopReason = llmapi.StopReasonRefusal
	}
	// Image-generation models (e.g. gemini-2.5-flash-image-preview) return inlineData/fileData
	// parts carrying produced media. Surfacing them through Turn would require widening the
	// cross-provider Turn signature, which is out of scope here. Log so the gap is visible
	// rather than swallow the bytes silently.
	if mediaPartCount > 0 {
		svc.LogDebug(ctx, "Gemini response contains multimodal parts not surfaced by Turn",
			"model", model,
			"mediaPartCount", mediaPartCount,
		)
	}

	// Diagnostic for "LLM returned no final assistant content" downstream errors: the loop
	// terminates at end_turn with empty content because the model genuinely produced no parts
	// (often a 2.5-Flash multi-turn quirk, or a safety/policy clip that doesn't surface as a
	// refusal finishReason). Logged at debug so it's available with MICROBUS_LOG_DEBUG=1 when
	// you need it, without pestering the normal log stream.
	if !hasContent && !hasToolCalls {
		finishReason := ""
		if len(gemResp.Candidates) > 0 {
			finishReason = gemResp.Candidates[0].FinishReason
		}
		svc.LogDebug(ctx, "Gemini returned no content and no tool calls",
			"model", model,
			"finishReason", finishReason,
			"blockReason", gemResp.PromptFeedback.BlockReason,
			"stopReason", stopReason,
			"rawBody", string(rawBody),
		)
	}

	cachedTokens := gemResp.UsageMetadata.CachedContentTokenCount
	thoughtsTokens := gemResp.UsageMetadata.ThoughtsTokenCount
	usage = llmapi.Usage{
		InputTokens:     gemResp.UsageMetadata.PromptTokenCount - cachedTokens,
		OutputTokens:    gemResp.UsageMetadata.CandidatesTokenCount + thoughtsTokens,
		ReasoningTokens: thoughtsTokens,
		CacheReadTokens: cachedTokens,
		Model:           gemResp.ModelVersion,
		Turns:           1,
	}
	if usage.InputTokens < 0 {
		usage.InputTokens = gemResp.UsageMetadata.PromptTokenCount
		usage.CacheReadTokens = 0
	}
	if usage.Model == "" {
		usage.Model = model
	}

	return outItems, stopReason, usage, nil
}

// attachmentsToParts converts llmapi.Attachment values into Gemini parts, each after its name. An attachment
// with Data set produces an inlineData part (raw bytes; encoding/json handles base64);
// an attachment with URI set produces a fileData part (Gemini File API URI or public HTTPS).
// One with neither is an error with status 400. The API itself refuses a media type that it does not support.
func attachmentsToParts(atts []llmapi.Attachment) (parts []geminiPart, err error) {
	for _, a := range atts {
		if a.Name != "" {
			parts = append(parts, geminiPart{Text: a.Name + ":"})
		}
		mediaType := a.MediaType
		if strings.HasPrefix(strings.ToLower(mediaType), "text/") {
			mediaType = "text/plain" // The API refuses text of a type that it does not know
		}
		switch {
		case len(a.Data) > 0:
			parts = append(parts, geminiPart{
				InlineData: &geminiInlineData{MimeType: mediaType, Data: a.Data},
			})
		case a.URI != "":
			parts = append(parts, geminiPart{
				FileData: &geminiFileData{MimeType: mediaType, FileURI: a.URI},
			})
		default:
			return nil, errors.New("attachment has neither data nor a URI", http.StatusBadRequest)
		}
	}
	return parts, nil
}

// takesInToolResult reports whether the API is known to take the media type. One that it refuses would fail the
// conversation, over a tool that the model called.
func takesInToolResult(mediaType string) bool {
	mediaType, _, err := mime.ParseMediaType(mediaType)
	if err != nil {
		return false // It can be returned along with an error over its parameters
	}
	switch mediaType {
	case "image/png", "image/jpeg", "image/webp", "image/heic", "image/heif", "image/gif", "image/bmp", "image/tiff",
		"image/avif", "image/svg+xml", "application/pdf":
		return true
	}
	kind, _, _ := strings.Cut(mediaType, "/")
	return kind == "audio" || kind == "video" || kind == "text"
}

// mapFinishReason translates Gemini's finishReason field to the normalized llmapi value.
// Gemini's API documents STOP, MAX_TOKENS, SAFETY, RECITATION, BLOCKLIST, PROHIBITED_CONTENT,
// SPII, LANGUAGE, MALFORMED_FUNCTION_CALL, FINISH_REASON_UNSPECIFIED, and OTHER. STOP can
// represent either a natural end or a tool_call turn (Gemini doesn't carry a separate
// tool_use finish_reason); the hasToolCalls hint lets us disambiguate. SAFETY, RECITATION,
// BLOCKLIST, PROHIBITED_CONTENT, and SPII all map to refusal. Anything unrecognized maps to
// Unknown so callers surface it.
func mapFinishReason(s string, hasToolCalls bool) string {
	switch s {
	case "STOP":
		if hasToolCalls {
			return llmapi.StopReasonToolUse
		}
		return llmapi.StopReasonEndTurn
	case "MAX_TOKENS":
		return llmapi.StopReasonMaxTokens
	case "SAFETY", "RECITATION", "BLOCKLIST", "PROHIBITED_CONTENT", "SPII":
		return llmapi.StopReasonRefusal
	default:
		return llmapi.StopReasonUnknown
	}
}
