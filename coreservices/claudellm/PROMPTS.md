## Claude LLM Provider Microservice

Create a core microservice at hostname `claude.llm.core` that implements the `Turn` endpoint for the Anthropic Claude Messages API.

Expose one endpoint, as `llm.core` defines it:

- `Turn(model string, items []llmapi.Item, tools []llmapi.Tool, options *llmapi.TurnOptions) (items []llmapi.Item, stopReason string, usage llmapi.Usage)` on `POST :444/turn`. It returns only the items of the new turn.

Use the HTTP egress proxy for all outbound requests, and the types of `llmapi`, so that all providers share one interface.

### Models

- `RefreshModels`, a ticker every 6 hours, reads the list of models at `ModelsURL` into a table of aliases, and the most output tokens of each model. Run it at startup too, without waiting for it, and on the first use if it did not succeed yet.
- `OnResolveProvider(model) (ok bool)`, an event of `llm.core`, answers `ok` if there is an API key and the model is recognized.
- `fast`, `default` and `smart` are the newest Haiku, Sonnet and Opus, and `claude-<family>-latest` is the newest of its family. A name that starts with `claude-` passes as it is. `Turn` passes on a name that it does not recognize too.

### Turn Logic

1. Fold `system` messages into the top-level `system`, a list of blocks.
2. Turn an assistant message and the tool calls after it into one assistant message with a `text` and `tool_use` blocks, and tool results into one user message of `tool_result` blocks. Send the arguments of a call as `{}` if they are not a JSON object. Leave out empty messages and reasoning items.
3. Put the attachments of a user message before its text: an image as an `image` block, a PDF or text as a `document` block. Refuse any other with a `400`, and any of another role. In a tool result, put each after its name, and replace one that the API does not take there with a note.
4. Sort the tools by name. Mark the last system block, or else the last tool, and the last block of the last message with `cache_control`.
5. Send `max_tokens`, which is required: that of the options, or that of the model, or 128,000. Send `Effort` as `output_config.effort`.
6. Return the text as one message, followed by the tool calls. Map `stop_reason` and `usage`, whose `output_tokens_details.thinking_tokens` are the reasoning tokens.


### Errors

- Keep the status of the API, but return a refusal of the API key or its account (`401`, `402`, `403` or `407`) as a `502`. Attach the headers and the body, cut to 16KB, as properties.
- Set `retryAfter` and `retryAfter!`, a duration of at most 24 hours, on an error that waiting can cure, and on no other. That is one with a `Retry-After`, or an overload (`529` or `503`) without `X-Should-Retry: false`, whose default is 5 seconds.
- After such an error, refuse calls to the same model with a `429` until the wait is over, without calling the API.

### Config Properties

- `MessagesURL` - the Messages API, default `https://api.anthropic.com/v1/messages`, validated as URL.
- `ModelsURL` - the list of models, default `https://api.anthropic.com/v1/models`, validated as URL.
- `APIKey` - the Anthropic API key, secret.
