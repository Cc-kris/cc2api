/**
 * Isolated acceptance-stack coordinates.
 *
 * The harness must be able to run several independent stacks at once (the
 * V09 verification loop runs three parallel workers, each against its own
 * PostgreSQL/Redis/mock/backend tuple). Every port, container name and data
 * directory therefore comes from the environment, with the historical
 * single-stack values as defaults.
 *
 * The shell runner (`run.sh`) exports exactly these variables; the Playwright
 * config and the global setup read them too, so one stack description is the
 * single source of truth.
 */

const env = process.env

function port(name: string, fallback: number): number {
  const raw = env[name]
  if (!raw) return fallback
  const parsed = Number(raw)
  if (!Number.isInteger(parsed) || parsed <= 0 || parsed > 65535) {
    throw new Error(`Invalid ${name}=${raw}; expected a TCP port`)
  }
  return parsed
}

function text(name: string, fallback: string): string {
  const raw = env[name]
  return raw && raw.trim() ? raw.trim() : fallback
}

/** Backend HTTP port (the stack also serves the built frontend). */
export const SERVER_PORT = port('V042_SERVER_PORT', 8280)
/** Loopback mock upstream + payment gateway port. */
export const MOCK_PORT = port('V042_MOCK_PORT', 18921)

export const SERVER_ORIGIN = `http://127.0.0.1:${SERVER_PORT}`
export const MOCK_ORIGIN = `http://127.0.0.1:${MOCK_PORT}`

/** Postgres container that holds the isolated database. */
export const PG_CONTAINER = text('V042_PG_CONTAINER', 'v042-e2e-pg')
/** Redis container that holds the isolated cache. */
export const REDIS_CONTAINER = text('V042_REDIS_CONTAINER', 'v042-e2e-redis')

/** Directory holding runtime state (config, logs, pid files, mock state). */
export const RUNTIME_DIR = text('V042_RUNTIME_DIR', '.e2e-runtime')
/** Mock state snapshot path, unique per stack so parallel runs never collide. */
export const MOCK_STATE_FILE = text('V042_MOCK_STATE_FILE', '/tmp/v042-e2e-mock-state.json')
