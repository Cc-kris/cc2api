export const GROK_DEFAULT_MODEL = 'grok-4.5'
export const GROK_DEFAULT_CONTEXT = 500000
export const GROK_EXAMPLE_KEY = 'YOUR_SUB2API_API_KEY'

export function grokV1Endpoint(baseUrl: string): string {
  const url = new URL(baseUrl)
  // Clients append their own resource path, so the endpoint is only an origin + base path.
  url.pathname = `${url.pathname.replace(/(?:\/v1\/*)+$/, '').replace(/\/+$/, '')}/v1`
  url.search = ''
  url.hash = ''
  return url.href
}

export const GROK_OPENCODE_MODELS = {
  [GROK_DEFAULT_MODEL]: { name: 'Grok 4.5', limit: { context: GROK_DEFAULT_CONTEXT, output: 64000 } },
  'grok-4.3': { name: 'Grok 4.3', limit: { context: 1000000, output: 64000 } },
  'grok-build-0.1': { name: 'Grok Build 0.1', limit: { context: 256000, output: 64000 } },
  'grok-composer-2.5-fast': { name: 'Grok Composer 2.5 Fast', limit: { context: 500000, output: 64000 } }
}

export function grokEnvCommands(values: Record<string, string>, windows: boolean): string {
  return Object.entries(values).map(([name, value]) => windows
    ? `$env:${name}='${value.replace(/'/g, "''")}'`
    : `export ${name}='${value.replace(/'/g, "'\\''")}'`).join('\n')
}

export function grokBuildToml(baseUrl: string): string {
  const base = JSON.stringify(baseUrl)
  return `# Grok Build CLI — verify with: grok inspect
# Run the shell commands first. Keep API keys out of config.toml.
# All text models below use POST /v1/responses.

[endpoints]
models_base_url = ${base}
models_list_url = ${JSON.stringify(`${baseUrl}/models`)}
xai_api_base_url = ${base}
cli_chat_proxy_base_url = ${base}

[auth]
preferred_method = "api_key"

${Object.entries(GROK_OPENCODE_MODELS).map(([id, model]) => `[model."${id}"]
model = "${id}"
name = "${model.name}"
env_key = "XAI_API_KEY"
api_backend = "responses"
context_window = ${model.limit.context}
supports_backend_search = true`).join('\n\n')}

[models]
default = "${GROK_DEFAULT_MODEL}"
web_search = "${GROK_DEFAULT_MODEL}"
image_description = "${GROK_DEFAULT_MODEL}"

[session]
auto_compact_threshold_percent = 80

# Imagine models use media endpoints. Enable only if your group allows media generation.
[features]
image_gen = true
video_gen = true
image_gen_model_override = "grok-imagine-image-quality"
image_edit_model_override = "grok-imagine-edit"
# Video model: grok-imagine-video`
}

export function grokCodexToml(baseUrl: string, responsesWebsockets = false): string {
  return `# Set SUB2API_API_KEY in the shell before starting Codex.
model_provider = "sub2api_grok"
model = "${GROK_DEFAULT_MODEL}"
model_context_window = ${GROK_DEFAULT_CONTEXT}

[model_providers.sub2api_grok]
name = "Sub2API Grok"
base_url = ${JSON.stringify(baseUrl)}
env_key = "SUB2API_API_KEY"
# If an environment key is not available, remove env_key and use the bearer option instead.
# experimental_bearer_token = "${GROK_EXAMPLE_KEY}"
wire_api = "responses"
requires_openai_auth = false
supports_websockets = ${responsesWebsockets}${responsesWebsockets ? '\n\n[features]\nresponses_websockets_v2 = true' : ''}`
}
