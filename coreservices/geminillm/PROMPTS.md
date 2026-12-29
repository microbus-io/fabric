## Gemini LLM Provider Microservice

Create a core microservice at hostname `gemini.llm.core` that implements the `Turn` endpoint for the Google Gemini `generateContent` API.

Expose one endpoint, as `llm.core` defines it:

- `Turn(model string, items []llmapi.Item, tools []llmapi.Tool, options *llmapi.TurnOptions) (items []llmapi.Item, stopReason string, usage llmapi.Usage)` on `POST :444/turn`. It returns only the items of the new turn.

Use the HTTP egress proxy for all outbound requests, and the types of `llmapi`, so that all providers share one interface.

### Models

- `RefreshModels`, a ticker every 6 hours, reads the list of models at `ModelsURL` into a table of aliases. Run it at startup too, without waiting for it, and on the first use if it did not succeed yet.
- `OnResolveProvider(model) (ok bool)`, an event of `llm.core`, answers `ok` if there is an API key and the model is recognized.
- `fast`, `default` and `smart` are `gemini-flash-lite-latest`, `gemini-flash-latest` and `gemini-pro-latest`, each only if it is in the list as a text model. A name that starts with `gemini-` passes as it is. `Turn` passes on a name that it does not recognize too.

### Turn Logic

1. Join `system` messages in `systemInstruction`.
2. Turn the assistant messages and the tool calls of a turn into one content of the role `model`, and the tool results into one of the role `user`. Send the `id` of a call in both `functionCall` and `functionResponse`, the arguments as `{}` if they are not a JSON object, and the result as the text `{"result": "..."}`. Leave out empty messages.
3. A reasoning item without a summary holds the thought signature of the item after it: put it on that part, and on no other. The first function call of a turn gets `skip_thought_signature_validator` if it has none.
4. Send an attachment as `inlineData` or `fileData`, after its name. In a tool result, replace one that the API may not take with a note.
5. Send the schema of a tool in `parametersJsonSchema`. Send `Effort` as `thinkingConfig.thinkingLevel`.
6. POST to `ModelsURL + "/" + model + ":generateContent"`, with the name of the model escaped, and the API key in the `X-Goog-Api-Key` header. Never put the key in the URL, which logs and errors can quote.
7. Of the first candidate, return thoughts as reasoning items with a summary, consecutive text as one message, and function calls. Precede a text of one part, or a call, with a reasoning item that holds its signature. Give a call without an ID a random one.
8. Map `finishReason`. `STOP` with tool calls is a tool use, and a blocked prompt, which has no candidates, is a refusal. Output tokens include thoughts, and cached tokens are counted apart from the other input tokens.


### Errors

- Keep the status of the API, but return a refusal of the API key or its account (`401`, `402`, `403` or `407`, or a `400` with the reason `API_KEY_INVALID`) as a `502`. Attach the headers and the body, cut to 16KB, as properties.
- Set `retryAfter` and `retryAfter!`, a duration of at most 24 hours, on an error that waiting can cure, and on no other. That is a `503`, after 5 seconds, and a `429` with a `retryDelay`, a second after it, unless a daily quota was exceeded, or the tokens of the request exceed a quota of tokens. Ask `countTokens` for those only if the bytes of the request reach the quota, or if it has media, and do not retry if that fails.
- After such an error, refuse calls to the same model with a `429` until the wait is over, without calling the API.

### Config Properties

- `ModelsURL` - the base URL of the models, default `https://generativelanguage.googleapis.com/v1beta/models`, validated as URL.
- `APIKey` - the Google API key, secret.
