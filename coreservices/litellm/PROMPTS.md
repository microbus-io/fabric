## LiteLLM Provider Microservice

Create a core microservice at hostname `lite.llm.core` that implements the `Turn` endpoint for a LiteLLM proxy. LiteLLM speaks the OpenAI Responses wire format (`/v1/responses`), so model it on `chatgptllm`.

Expose one endpoint, as `llm.core` defines it:

- `Turn(model string, items []llmapi.Item, tools []llmapi.Tool, options *llmapi.TurnOptions) (items []llmapi.Item, stopReason string, usage llmapi.Usage)` on `POST :444/turn`. It returns only the items of the new turn.

Use the HTTP egress proxy for all outbound requests, and the types of `llmapi`, so that all providers share one interface.

### Models

- `RefreshModels`, a ticker every 6 hours, reads the list of models at `ModelsURL` into a set of names. Run it at startup too, without waiting for it, and on the first use if it did not succeed yet.
- `OnResolveProvider(model) (ok bool)`, an event of `llm.core`, answers `ok` if there is an API key and the model is recognized.
- A model is recognized if the proxy lists it by that name. `Turn` passes any name on, without looking it up.

### Turn Logic

1. Fold `system` messages into `instructions`. Map every other item to one item of `input`, in order: `message` (with `input_text` or `output_text`), `function_call`, `function_call_output`, and `reasoning` if it has encrypted content. Send the arguments of a call as `{}` if they are not a JSON object.
2. Send attachments as `input_image`, `input_audio` or `input_file`, each as a data URL or by its URL, except audio, which is `input_audio` with the data and the format, and is refused by its URL. In a tool result, put each after its name.
3. Send each tool as a flat `function`, with `name`, `description` and `parameters`.
4. Send `store: false`. For a model that reasons, which is known once it has billed reasoning tokens, include `reasoning.encrypted_content`. Send `Effort`, if it is set, as `reasoning.effort` with an automatic summary, whatever the model. Send `MaxTokens` as `max_output_tokens`, and every tool with `strict: false`. Send `num_retries: 0`.
5. Return the items of `output` in order: `reasoning`, `message` and `function_call`. A response with an `error` is a `502`.
6. Derive the stop reason from `status`, `incomplete_details.reason` and whether there are tool calls. A `refusal` part is a refusal, and its text is that of the message. Count cached tokens apart from the other input tokens.


### Errors

- Keep the status of the API, but return a refusal of the API key or its account (`401`, `402`, `403` or `407`) as a `502`. Give a `429` a message of our own. Attach the headers and the body, cut to 16KB, as properties.
- Set `retryAfter` and `retryAfter!`, a duration of at most 24 hours, on an error that waiting can cure, and on no other. That is any `429`, and a `503` or a `529` without `X-Should-Retry: false`. Take the wait from `Retry-After-Ms` or `Retry-After`, the same with the prefix `llm_provider-`, or the `X-Ratelimit-Reset-*` headers, or else 60 seconds, and 5 for an overload.
- After such an error, refuse calls to the same model with a `429` until the wait is over, without calling the API.

### Config Properties

- `ResponsesURL` - the responses endpoint of the proxy, default `http://localhost:4000/v1/responses`, validated as URL.
- `ModelsURL` - its list of models, default `http://localhost:4000/v1/models`, validated as URL.
- `APIKey` - the virtual key of the proxy, secret.
