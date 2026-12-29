# Chatbox

The `chatbox.example` microservice demonstrates the LLM integration capabilities of Microbus. It implements a *simulated* LLM provider that pattern-matches math questions and uses the Calculator microservice as a tool - all without requiring a real LLM API key. The demo showcases the full tool-calling flow: the LLM service resolves tool schemas from OpenAPI, the simulated provider requests a tool call, the LLM service executes it against the Calculator, and the result is fed back to produce the final answer.

The demo page's provider dropdown has two options: **Simulated** (the no-key chatbox) and **Real**. The Real option passes `provider="any"` with the `fast` tier alias, and `llm.core` auto-selects whichever real provider (Claude, ChatGPT, Gemini, or a LiteLLM proxy) has its `APIKey` configured - so a **single key of any brand** makes it work, with no code change. This is the provider-portability path: the example asks for a capability tier, not a specific vendor model.

**Offer to set up a real provider (optional).** Ask the user whether they want to try a real LLM, and if so, to paste one API key of Claude, ChatGPT, or Gemini. Detect which provider it belongs to from the key prefix and write it to that provider's block in the git-ignored `config.local.yaml`:

- `sk-ant-...` -> `claude.llm.core`
- `AIza...` (or `AI...`) -> `gemini.llm.core`
- `sk-...` (not `sk-ant-`) -> `chatgpt.llm.core`

```yaml
# example: a Claude key was provided
claude.llm.core:
  APIKey: sk-ant-...
```

A user who runs a LiteLLM proxy can use it instead: write its key to the `APIKey` of `lite.llm.core`, and its URLs to `ResponsesURL` and `ModelsURL` if it is not at `http://localhost:4000`. The Real option finds it only if the proxy has a model named `fast`. A LiteLLM key also starts with `sk-`, so ask if the user did not say which it is.

If the prefix is ambiguous, ask the user which provider the key is for. Only one provider needs a key for the Real option to work.

Skipping this step is fine - the simulated option remains fully functional without any API keys. Mention that real-provider calls are billable.

**Restart the example app after adding the key.** Microbus reads `config.local.yaml` only at startup (the configurator loads it in `OnStartup`; it does not watch the file), so a key added while the app is running does not take effect until restart. Restart the app before choosing the Real option, or the request resolves to no configured provider and errors.

Explain the microservice to the user and present the following link for them to experiment with in their browser:

- http://localhost:8080/chatbox.example/demo - the interactive chat demo page

Suggest the user try questions like "What is 6 times 7?", "How much is 100 divided by 4?", or "Calculate 15 plus 28". Also try "Hello!" to see how it handles unrecognized questions. The dropdown lets them swap between the simulated chatbox and the Real option (which needs a key set above and an app restart).

**Explore more** (offer, optional): prepare and show an overview of the microservice's features; the user may ask to see the full implementation code of any feature (show the full code, not just signatures).

Return to the Example Menu.
