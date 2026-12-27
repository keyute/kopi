# Providers

## Login

`kopi login` lists the providers that offer a login, their methods and stored credentials; `kopi login <provider>` runs one. A provider offers an account sign-in, an API key or both (Kopi asks which). A key is read hidden on a terminal or as a line from piped stdin; a sign-in prints its URL and opens the browser. `kopi logout <provider>` removes the credential from `runtime/auth.json`.

Credentials from the environment work without a login: environment API keys, Google application-default credentials, and the AWS profile and credential chain. `kopi login` marks only stored ones.

In the fullscreen interface, `/login <provider>` runs the same login in the session (a key goes in a masked field, Esc cancels) and `/logout <provider>` removes a credential. When the configured model's provider has no credential, Kopi opens its login before the session opens. With no `model` and no credential, Kopi lists the providers that offer a login, logs in your choice and opens the session on its default model; cancelling leaves no session until `/login <provider>`. Print mode exits with the `kopi login` hint instead.

## Models

A model is `provider/id`. Ids are built in, so a newer model is unknown until Kopi updates or its list is fetched.

- Kopi fetches a provider's model list from `pi-in-go.dev` without a credential, in the background the first time a run uses a model of that provider, and saves it in `runtime/models-store.json`. Its entries replace older built-in ones, base URL included, so the list decides where your requests and credential go. `openrouter` and `radius` serve their own lists, fetched with their credential at every start that uses them.
- An unknown configured model fetches its provider's list before the session opens. If it is still unknown, the start stops and points to `runtime/models.json`.
- `PIG_OFFLINE` set to `1`, `true` or `yes`, or `PI_OFFLINE` set to any value, stops all fetching; the saved list is still read.

Declare a model Kopi does not know in `runtime/models.json`. It takes the API, base URL and credential of its built-in provider; a provider with no built-in base URL, such as `azure`, also needs `baseUrl`.

```json
{"providers": {"mistral": {"models": [{"id": "brand-new"}]}}}
```

| Field | Default |
| --- | --- |
| `contextWindow` | 128000 |
| `maxTokens` | 16384 |
| `cost` | 0 for each of `input`, `output`, `cacheRead` and `cacheWrite`, per million tokens |
| `reasoning` | false |
| `input` | `["text"]`; add `"image"` |

`modelOverrides` under a provider, keyed by model id, changes a built-in model's fields, also over a refreshed list:

```json
{"providers": {"openai-codex": {"modelOverrides": {"gpt-6-astra": {"contextWindow": 800000}}}}}
```

`runtime/models.json` is trusted configuration: its `apiKey` can run a shell command.

Kopi compacts the conversation on its own once it passes `contextWindow` less 16384 tokens, or after a reply whose input exceeded `contextWindow`; the value is not checked against what the provider accepts. [`/compact`](usage.md#compact) does it on request. Compaction changes only what the model reads (a summary, then the latest messages); the transcript keeps the earlier conversation.

## Identity

Requests to a provider identify as PiG, not Kopi. Kopi's own requests (titles, `WebFetch`, `WebSearch`, the classifier, `/btw`) leave out only PiG's attribution headers.

The `openai` sign-in names the app `Kopi` on the provider's consent screen and sends `installation_id`; the `openai-codex` sign-in sends `kopi` as its `originator`. The `anthropic`, `github-copilot`, `kimi-coding`, `meta`, `xai` and `radius` sign-ins use a client ID PiG ships, so the screen shows the app name the provider holds for that ID (`pi-gateway` for `radius`). After an `anthropic` sign-in Kopi notes that Anthropic bills third-party tools as per-token extra usage, not from Claude plan limits.

## Plan limits

The `limit_<window>` and `reset_<window>` [status line](configuration.md#segments) segments show one usage window of the main session's provider: the share used and when it resets. Only providers whose usage draws from the subscription's windows have plan limits; elsewhere use `cost` and `total`.

| Provider | Windows | Host called | Credential sent |
| --- | --- | --- | --- |
| `openai-codex` | `5h`, `wk`; some plans have one | `chatgpt.com` | the sign-in's access token and ChatGPT account id |
| `github-copilot` | `premium`, `chat`, unless unlimited | `api.github.com`, or `api.` plus the enterprise domain | the GitHub token, not the short-lived Copilot token |
| `kimi-coding` | `5h`, `wk`, `mo`, `mo_code` | `api.kimi.com` | the sign-in's access token |
| `xai` | `wk` or `mo`, by billing period length | `cli-chat-proxy.grok.com` | the sign-in's access token |

The endpoints are undocumented. Kopi reads them only in the fullscreen interface, with an account sign-in (an API key has no plan), and only when a `limit_` or `reset_` segment is in the layout or you open [`/usage`](usage.md#usage-1). Reads follow activity, at most once a minute; after the first, a model or sign-in change also reads again, even with `/usage` closed.
