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
	"bytes"
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"io"
	"math"
	"mime"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/microbus-io/dwarf/workflow"
	"github.com/microbus-io/errors"

	"github.com/microbus-io/fabric/coreservices/chatgptllm/chatgptllmapi"
	"github.com/microbus-io/fabric/coreservices/httpegress/httpegressapi"
	"github.com/microbus-io/fabric/coreservices/llm/llmapi"
	"github.com/microbus-io/fabric/internal/utils"
)

// openaiTPMRE extracts the "Limit N, Requested M" pair OpenAI reports on a token-rate error.
var openaiTPMRE = regexp.MustCompile(`Limit (\d+), Requested (\d+)`)

// maxRetryAfter caps the wait that the headers of a 429 can ask for.
const maxRetryAfter = 24 * time.Hour

// overloadWait is the wait after an overload of the API whose response does not give one.
const overloadWait = 5 * time.Second

// openaiRetryAfter returns the wait a genuine throttle should observe, at most 24 hours, as a duration string, or ""
// when no header gives one. It prefers an explicit retry-after-ms, then Retry-After (seconds, or an HTTP date), then
// the longest positive X-Ratelimit-Reset-* duration (tokens or requests).
func openaiRetryAfter(h http.Header) string {
	wait, ok := retryAfterMillis(h.Get("retry-after-ms"))
	if !ok {
		wait, ok = retryAfterSeconds(h.Get("retry-after"))
	}
	if ok {
		return wait.String()
	}
	best := time.Duration(0)
	for _, k := range []string{"X-Ratelimit-Reset-Tokens", "X-Ratelimit-Reset-Requests"} {
		d, err := time.ParseDuration(h.Get(k))
		if err == nil && d > best {
			best = d
		}
	}
	if best <= 0 {
		return ""
	}
	return min(best, maxRetryAfter).String()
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

var (
	_ context.Context
	_ http.Request
	_ errors.TracedError
	_ *workflow.Flow
	_ chatgptllmapi.Client
)

/*
Service implements the chatgpt.llm.core microservice.

The ChatGPT LLM provider microservice lets llm.core converse with the models of OpenAI, through the OpenAI Responses
API.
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

// blockModel records that model is rate-limited for the next d, so subsequent calls are preempted until it clears.
func (svc *Service) blockModel(model string, d time.Duration) {
	svc.rateMu.Lock()
	defer svc.rateMu.Unlock()
	if svc.blockedUntil == nil {
		svc.blockedUntil = map[string]time.Time{}
	}
	svc.blockedUntil[model] = time.Now().Add(d)
}

// resolveModel resolves a tier/family/gpt-*-latest alias to a concrete OpenAI model, or "" if unknown. Concrete names
// pass through without the table; aliases consult the lazily-populated table.
func (svc *Service) resolveModel(ctx context.Context, model string) (string, error) {
	if model == "" {
		return "", nil
	}
	if isConcreteOpenAIModel(model) {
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

// isConcreteOpenAIModel reports whether model is a concrete id (gpt- + a version digit, or an o-series o + a digit)
// rather than an alias; the digit distinguishes gpt-6.2-sol from the synthesized gpt-sol-latest alias, and matches the o-series
// the same way isReasoningModel does so a bare o3/o1 is recognized.
func isConcreteOpenAIModel(model string) bool {
	if strings.HasPrefix(model, "gpt-") && len(model) > 4 && model[4] >= '0' && model[4] <= '9' {
		return true
	}
	return len(model) >= 2 && model[0] == 'o' && model[1] >= '1' && model[1] <= '9'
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
(gpt-astra-latest, gpt-sol-latest, gpt-terra-latest or gpt-luna-latest), or a name that starts with gpt- or o and a
digit, e.g. gpt-5.5 or o3. A tier or an alias is recognized only if OpenAI lists a model for it. To use any other model,
name this provider in the call.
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

/*
Turn sends a conversation to a model of OpenAI for a single reply, without running the tools that the model calls. It is
meant to be called by llm.core: use its Chat or ChatLoop instead, which run the tools too. The effort is left out for a
model whose name tells that it does not reason, such as gpt-4o.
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
			oaiInput = append(oaiInput, openaiItem{
				Type:   "function_call",
				CallID: it.ToolCall.ID,
				Name:   it.ToolCall.Name,
				Args:   cmp.Or(string(it.ToolCall.Arguments), "{}"), // Required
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
	// Request the encrypted reasoning payload only for reasoning models; a non-reasoning model rejects it with a 400.
	if isReasoningModel(model) {
		reqBody.Include = []string{"reasoning.encrypted_content"}
	}
	if options != nil {
		reqBody.MaxOutputTokens = options.MaxTokens
		reqBody.Temperature = options.Temperature
		// Reasoning effort passes through verbatim; the summary surfaces reasoning for display. Only a
		// reasoning model accepts the field, so a non-reasoning model never receives it.
		if options.Effort != "" && isReasoningModel(model) {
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
		svc.LogWarn(ctx, "OpenAI API error response",
			"status", httpResp.StatusCode,
			"headers", httpResp.Header,
			"body", string(respBody),
		)
		var apiErr struct {
			Error struct {
				Message string `json:"message"`
				Code    string `json:"code"`
			} `json:"error"`
		}
		json.Unmarshal(respBody, &apiErr, jsontext.AllowInvalidUTF8(true))
		message := apiErr.Error.Message
		if message == "" {
			message = "OpenAI API error"
		}
		args := []any{message, httpResp.StatusCode}
		switch httpResp.StatusCode {
		case http.StatusUnauthorized, http.StatusPaymentRequired, http.StatusForbidden, http.StatusProxyAuthRequired:
			// The provider refuses the API key or its account, not the caller
			args[1] = http.StatusBadGateway
		case http.StatusTooManyRequests:
			// The message of OpenAI is about the account of the API key, and a client sees that of a 429
			if apiErr.Error.Code == "insufficient_quota" {
				args[1] = http.StatusBadGateway
			} else {
				args[0] = "rate limited by OpenAI"
			}
		}
		// retryAfter is the retry signal to ChatLoop; only a genuine throttle (429 rate_limit_exceeded whose request
		// fits the limit, or slow_down) and an overload get one. Poison (Requested > Limit) and insufficient_quota get none.
		var defaultWait time.Duration // Without a header that gives one
		switch {
		case httpResp.StatusCode == http.StatusTooManyRequests && apiErr.Error.Code == "rate_limit_exceeded":
			defaultWait = time.Minute
			if m := openaiTPMRE.FindStringSubmatch(apiErr.Error.Message); m != nil {
				limit, _ := strconv.Atoi(m[1])
				requested, _ := strconv.Atoi(m[2])
				if requested > limit {
					defaultWait = 0
					args[0] = "request too large for the rate limit of OpenAI"
				}
			}
		case httpResp.StatusCode == http.StatusTooManyRequests && apiErr.Error.Code == "slow_down":
			defaultWait = time.Minute
		case httpResp.StatusCode == http.StatusServiceUnavailable && httpResp.Header.Get("X-Should-Retry") != "false":
			defaultWait = overloadWait
		}
		if defaultWait > 0 {
			ra := openaiRetryAfter(httpResp.Header)
			if ra == "" {
				ra = defaultWait.String()
			}
			args = append(args, "retryAfter", ra, "retryAfter!", ra)
			if d, perr := time.ParseDuration(ra); perr == nil {
				svc.blockModel(model, d)
			}
		}
		args = append(args, errorDetailAttrs(httpResp.Header, respBody)...)
		return nil, "", llmapi.Usage{}, errors.New("%s", args...)
	}

	rawBody, err := io.ReadAll(httpResp.Body)
	if err != nil {
		return nil, "", llmapi.Usage{}, errors.Trace(err)
	}
	var oaiResp openaiResponse
	err = json.Unmarshal(rawBody, &oaiResp, jsontext.AllowInvalidUTF8(true))
	if err != nil {
		return nil, "", llmapi.Usage{}, errors.Trace(err)
	}

	if oaiResp.Error.Message != "" {
		return nil, "", llmapi.Usage{}, errors.New("%s", oaiResp.Error.Message, http.StatusBadGateway, "code", oaiResp.Error.Code)
	}

	// Walk the output items in order, preserving reasoning/message/function_call sequencing so a later
	// turn can echo reasoning items back adjacent to their tool call. Reasoning items carry the
	// encrypted payload (and any summary) needed for replay.
	hasContent := false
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
			if text != "" {
				hasContent = true
			}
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

	// No content and no tool calls is the smoking-gun shape behind downstream "LLM returned no
	// final assistant content" errors - typically an incomplete response from a content-filter
	// block, which otherwise surfaces only as an opaque unknown-stop-reason 502. Logged at
	// debug with the raw body so the cause is visible under MICROBUS_LOG_DEBUG=1.
	if !hasContent && !hasToolCalls {
		svc.LogDebug(ctx, "OpenAI returned no content and no tool calls",
			"model", model,
			"status", oaiResp.Status,
			"incompleteReason", oaiResp.IncompleteDetails.Reason,
			"stopReason", stopReason,
			"rawBody", string(rawBody),
		)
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

	return outItems, stopReason, usage, nil
}

// openaiReasoningRE matches the gpt-<version> prefix, capturing the numeric version for the reasoning cutoff.
var openaiReasoningRE = regexp.MustCompile(`^gpt-([0-9]+(?:\.[0-9]+)?)`)

// isReasoningModel infers reasoning from the model name (the models-list API has no reasoning flag): the o-series
// reasons, and a gpt reasons unless its version is below 5, so a future/unversioned gpt defaults to reasoning. The
// gpt-*-chat variants are the exception - non-reasoning chat models even at version >= 5.
func isReasoningModel(model string) bool {
	if len(model) >= 2 && model[0] == 'o' && model[1] >= '1' && model[1] <= '9' {
		return true
	}
	if !strings.HasPrefix(model, "gpt-") {
		return false
	}
	if strings.Contains(model, "-chat") {
		return false
	}
	if m := openaiReasoningRE.FindStringSubmatch(model); m != nil {
		if v, err := strconv.ParseFloat(m[1], 64); err == nil && v < 5 {
			return false
		}
	}
	return true
}

// listedModel is the subset of a models-list entry the alias refresher needs.
type listedModel struct {
	id      string
	created int64 // unix seconds; the newest per variant wins
}

/*
RefreshModels periodically updates the models that the tiers and the aliases stand for from the list of models of the
OpenAI API. If that fails, the earlier ones stay in use.
*/
func (svc *Service) RefreshModels(ctx context.Context) (err error) { // MARKER: RefreshModels
	if svc.APIKey() == "" {
		return nil
	}
	models, err := svc.listModels(ctx)
	if err != nil {
		return errors.Trace(err)
	}
	aliases := buildChatgptAliases(models)
	svc.aliasMu.Lock()
	svc.modelAliases = aliases
	svc.aliasMu.Unlock()
	return nil
}

// listModels fetches the current model catalog from the OpenAI models-list API.
func (svc *Service) listModels(ctx context.Context) ([]listedModel, error) {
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
		return nil, errors.New("OpenAI models list returned status %d", httpResp.StatusCode)
	}
	var listResp struct {
		Data []struct {
			ID      string `json:"id"`
			Created int64  `json:"created"`
		} `json:"data"`
	}
	err = json.Unmarshal(body, &listResp, jsontext.AllowInvalidUTF8(true))
	if err != nil {
		return nil, errors.Trace(err)
	}
	models := make([]listedModel, 0, len(listResp.Data))
	for _, m := range listResp.Data {
		models = append(models, listedModel{id: m.ID, created: m.Created})
	}
	return models, nil
}

// openaiFamilyRE parses a gpt-<version>-<family> id. A name that goes on after the family, such as a preview or a dated one, does
// not match, so that a "latest" alias tracks stable, dateless models only.
var openaiFamilyRE = regexp.MustCompile(`^gpt-([0-9]+)(?:\.([0-9]+))?-(astra|sol|terra|luna)$`)

// familyTiers are the tiers of the families of models. The family luna has none.
var familyTiers = map[string]string{
	"astra": llmapi.ModelSmart,
	"sol":   llmapi.ModelDefault,
	"terra": llmapi.ModelFast,
}

// gptModel is the running best model of a family, ranked by version then recency.
type gptModel struct {
	id      string
	version [2]int // major, minor
	created int64
}

// buildChatgptAliases builds the alias table from the live list: the tier and the synthesized gpt-<family>-latest alias of
// each family -> its latest model (highest version, tie-broken by created).
func buildChatgptAliases(models []listedModel) map[string]string {
	best := map[string]gptModel{} // By family
	for _, m := range models {
		match := openaiFamilyRE.FindStringSubmatch(m.id)
		if match == nil {
			continue
		}
		major, _ := strconv.Atoi(match[1])
		minor, _ := strconv.Atoi(match[2]) // 0 if there is none
		version := [2]int{major, minor}
		family := match[3]
		cur, ok := best[family]
		if !ok || cmp.Or(slices.Compare(version[:], cur.version[:]), cmp.Compare(m.created, cur.created)) > 0 {
			best[family] = gptModel{id: m.id, version: version, created: m.created}
		}
	}
	aliases := map[string]string{}
	for family, m := range best {
		aliases["gpt-"+family+"-latest"] = m.id
		if tier := familyTiers[family]; tier != "" {
			aliases[tier] = m.id
		}
	}
	return aliases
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

// attachmentPart returns the content part of an attachment. The API itself refuses a type that it, or the model, does not
// support.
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
		if strings.HasPrefix(mediaType, "text/") {
			mediaType = "text/plain" // The API refuses text of a type that it does not know
		}
		address = "data:" + mediaType + ";base64," + base64.StdEncoding.EncodeToString(a.Data)
	}
	switch {
	case strings.HasPrefix(mediaType, "image/"):
		return openaiContent{Type: "input_image", ImageURL: address}, nil
	case strings.HasPrefix(mediaType, "audio/"):
		return openaiContent{Type: "input_audio", AudioURL: address}, nil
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
		if err != nil || !takesInToolResult(a.MediaType) {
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

// takesInToolResult reports whether the API is known to take the media type in the result of a tool, whatever the model.
// One that it refuses would fail the conversation, over a tool that the model called.
func takesInToolResult(mediaType string) bool {
	mediaType, _, _ = mime.ParseMediaType(mediaType)
	switch mediaType {
	case "image/png", "image/jpeg", "image/gif", "image/webp", "application/pdf":
		return true
	}
	return strings.HasPrefix(mediaType, "text/")
}
