# Termvim — AI providers

How the assistant connects to model providers, what each option costs and needs, and
what could not be built. The agent itself is described in [`ai-agent.md`](ai-agent.md).

All provider traffic goes from the core (`termvimd`) on your Mac. Paired browsers
never see a key or token and cannot change providers. Keys and sign-ins are kept in
the login Keychain (service `dev.termvim.credentials`), handed to the core in memory
when it starts, and never written to the database, preferences, logs, audit events or
conversations.

## Setting up

Open **Settings ▸ AI** on the Mac.

| Provider | How to connect | Billing |
|---|---|---|
| **Anthropic (Claude API)** | **Add API Key…**, paste a key from the Claude Console (console.anthropic.com → Settings → API keys). | Your Claude Console account (API usage). |
| **OpenAI API** | **Add API Key…**, paste a key from platform.openai.com → API keys. | Your OpenAI Platform account (API usage). |
| **ChatGPT plan** | **Continue with ChatGPT**: your browser opens OpenAI's sign-in, you approve Termvim, and the browser returns to Termvim on `127.0.0.1`. | Your ChatGPT plan's limits. Not API billing. |

Then:

- **Test** lists the provider's models; it makes no paid request.
- **Model** sets the default per provider. The assistant's **⋯** menu overrides the
  provider, model and approval mode for one tab.
- **Remove Key** / **Sign Out** deletes the Keychain item. For ChatGPT the refresh
  token is also revoked with OpenAI.
- **Default provider**: "First connected" uses Anthropic, then OpenAI, then ChatGPT.

Defaults: Claude model `claude-opus-5-5` with adaptive thinking and effort **high**
(Settings ▸ AI ▸ Reasoning effort). For OpenAI and ChatGPT, choose a model after
connecting (Settings ▸ AI ▸ Model): their model lists mix chat, audio and image models,
so Termvim does not guess one.

### Behaviour worth knowing

- **Claude refusal fallback.** Requests to Claude set the server-side refusal fallback
  (`fallbacks: "default"`, beta `server-side-fallback-2026-07-01`). If the model's
  safety classifiers decline a request, Anthropic retries it on a fallback model and
  bills that model. Remove `Fallbacks`/`Betas` in `core/internal/agent/llm/anthropic.go`
  to turn it off.
- **OpenAI** requests use the Responses API with `store: false`. Reasoning is carried
  between turns as encrypted items, so nothing is kept on OpenAI's side for the
  conversation.
- **Errors.** An invalid or revoked key shows as "Not connected" with the provider's
  message; a run that hits it ends with a clear error. Rate limits and overloads are
  retried twice with backoff, then reported. An expired ChatGPT sign-in is refreshed
  automatically; if the refresh is refused, Termvim signs out and asks you to sign in
  again.

## What is shared

With the active provider: your messages, the commands the assistant runs and their
output (ANSI removed, secrets masked, at most 12 KB per command), the working
directory, shell name, macOS version and terminal status. Not sent: environment
variables, scrollback, other tabs, files, SSH keys, unless a command the assistant runs
prints them (and commands that read secrets need your approval on the Mac). The panel
footer says which provider receives this.

## Remote devices

Pairing gives no AI access. Choose it per device when approving the pairing or later
under Remote Access ▸ Edit: **No access** (default), **See conversations**, **Ask**,
**Ask and approve**. View-only devices are capped at "See conversations". Even with
"Ask and approve", high-risk commands, commands touching secrets, and "allow for this
conversation" need the Mac.

## Limitations and what was not built

| Item | Status | Why |
|---|---|---|
| Sign in with a Claude.ai subscription (Pro/Max) | **Not offered** | Anthropic does not permit third-party apps to use Claude.ai consumer credentials or subscriptions. Termvim uses only the documented Claude API with a Console key. |
| Claude Platform OAuth / linked billing for third-party apps | **Not implemented** | No public OAuth client registration is available to a third-party desktop app. This needs Anthropic's approval; until then the API key is the supported path. |
| Using Claude Code's credentials | **Not done, by design** | Extracting another app's tokens is not permitted. Claude Code can still be run, unmodified, in any Termvim terminal with your own sign-in; that is a separate program, not the Termvim assistant. |
| Amazon Bedrock, Google Vertex, Microsoft Foundry | Not yet | The provider interface allows them. Each needs its own authentication (AWS/Google/Azure credentials) and settings UI. |
| ChatGPT sign-in | Implemented, **not yet tried against OpenAI's live service** | Built to OpenAI's published "Sign in with ChatGPT" token sharing for open-source apps: PKCE, dynamic client registration (`dynamic_agent_client`, `agent_name_hint`), ID-token signature, issuer, audience and nonce checks, the `chatgpt.tokens.use.direct` scope, serialized refresh rotation, and revocation on sign-out. Tested end to end against a local fake issuer with real RSA keys. Availability depends on OpenAI enabling it for your account and plan. |
| ChatGPT plan inference with tools | Unverified | Uses the Responses API with the plan token. Plan-specific errors (no access, usage limit) are mapped to messages. Tool calling has not been checked against the live plan endpoint. |
| Codex CLI / app-server | Not used | Termvim runs its own loop so every command goes through its approval policy and the visible terminal. |
| Local models (Ollama, LM Studio), Gemini | Not yet | Would be further `llm.Provider` implementations. |

## Tests

No test makes a paid or network request. Provider code is tested against local HTTP
servers that speak each provider's streaming format (`core/internal/agent/llm`), the
ChatGPT flow against a fake issuer (`core/internal/agent/chatgpt_test.go`), and
everything else with the scripted mock provider (`TERMVIM_AI_MOCK_SCRIPT`, a JSON file
of turns; test builds only). When that variable is set, the app also never reads,
writes or deletes the saved keys in the Keychain, so a test run cannot bill your
account or remove a key.
