## ChatGPT LLM Provider Microservice

Create a core microservice at hostname `chatgpt.llm.core` that implements the `Turn` endpoint for the OpenAI Responses API (`/v1/responses`).

Expose one endpoint, as `llm.core` defines it:

- `Turn(model string, items []llmapi.Item, tools []llmapi.Tool, options *llmapi.TurnOptions) (items []llmapi.Item, stopReason string, usage llmapi.Usage)` on `POST :444/turn`. It returns only the items of the new turn.

Use the HTTP egress proxy for all outbound requests, and the types of `llmapi`, so that all providers share one interface.

### Models

- `RefreshModels`, a ticker every 6 hours, reads the list of models at `ModelsURL` into a table of aliases. Run it at startup too, without waiting for it, and on the first use if it did not succeed yet.
- `OnResolveProvider(model) (ok bool)`, an event of `llm.core`, answers `ok` if there is an API key and the model is recognized.
- `smart` and `gpt-astra-latest` are the latest `gpt-<version>-astra`, `default` and `gpt-sol-latest` the latest `-sol`, `fast` and `gpt-terra-latest` the latest `-terra`, and `gpt-luna-latest` the latest `-luna`. Leave out previews and dated names. `gpt-` with a version, and `o` with a digit, pass as they are. `Turn` passes on a name that it does not recognize too.

### Turn Logic

1. Fold `system` messages into `instructions`. Map every other item to one item of `input`, in order: `message` (with `input_text` or `output_text`), `function_call`, `function_call_output`, and `reasoning` if it has encrypted content. A call without arguments has `{}`.
2. Send attachments as `input_image`, `input_audio` or `input_file`, each as a data URL or by its URL. In a tool result, put each after its name, and replace one that the API may not take there with a note.
3. Send each tool as a flat `function`, with `name`, `description` and `parameters`.
4. Send `store: false`. For a model that reasons, which its name tells (the o-series, and GPT 5 and later other than `-chat`), include `reasoning.encrypted_content`, and send `Effort` as `reasoning.effort` with an automatic summary. Send `MaxTokens` as `max_output_tokens`, and every tool with `strict: false`.
5. Return the items of `output` in order: `reasoning`, `message` and `function_call`. A response with an `error` is a `502`.
6. Derive the stop reason from `status`, `incomplete_details.reason` and whether there are tool calls. A `refusal` part is a refusal, and its text is that of the message. Count cached tokens apart from the other input tokens.


### Errors

- Keep the status of the API, but return a refusal of the API key or its account (`401`, `402`, `403`, `407`, or a `429` with the code `insufficient_quota`) as a `502`. Give any other `429` a message of our own. Attach the headers and the body, cut to 16KB, as properties.
- Set `retryAfter` and `retryAfter!`, a duration of at most 24 hours, on an error that waiting can cure, and on no other. That is a `429` with the code `slow_down`, or `rate_limit_exceeded` if the request fits the limit that the message states, and a `503` without `X-Should-Retry: false`. Take the wait from `Retry-After-Ms`, `Retry-After` or the `X-Ratelimit-Reset-*` headers, or else 60 seconds, and 5 for a `503`.
- After such an error, refuse calls to the same model with a `429` until the wait is over, without calling the API.

### Config Properties

- `ResponsesURL` - the Responses API, default `https://api.openai.com/v1/responses`, validated as URL.
- `ModelsURL` - the list of models, default `https://api.openai.com/v1/models`, validated as URL.
- `APIKey` - the OpenAI API key, secret.
