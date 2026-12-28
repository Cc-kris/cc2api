import type { MultiProtocolKey, MultiProtocolRule } from '@/constants/platformCatalog'

export const NATIVE_UPSTREAM_PROTOCOLS: readonly MultiProtocolKey[] = [
  'chat_completions',
  'anthropic',
  'responses',
]

export const MAX_PROTOCOL_RULES = 64
export const MAX_PROTOCOL_RULE_PATTERN_LENGTH = 128

export interface ProtocolRuleFormEntry {
  pattern: string
  protocol: MultiProtocolKey
  protocols: MultiProtocolKey[]
}

export type ProtocolRuleValidationErrorCode =
  | 'tooManyRules'
  | 'patternRequired'
  | 'patternTooLong'
  | 'patternWhitespace'
  | 'patternInvalidWildcard'
  | 'protocolInvalid'

export interface ProtocolRuleValidationError {
  index?: number
  code: ProtocolRuleValidationErrorCode
}

const isNativeProtocol = (value: unknown): value is MultiProtocolKey =>
  value === 'chat_completions' || value === 'anthropic' || value === 'responses'

export function normalizeProtocolRulePattern(raw: string): {
  pattern: string
  error?: ProtocolRuleValidationErrorCode
} {
  const pattern = raw.trim().toLowerCase()
  if (!pattern) return { pattern, error: 'patternRequired' }
  if (pattern.length > MAX_PROTOCOL_RULE_PATTERN_LENGTH) return { pattern, error: 'patternTooLong' }
  if (/[ \t]/.test(pattern)) return { pattern, error: 'patternWhitespace' }
  const starCount = (pattern.match(/\*/g) || []).length
  if (starCount > 1 || (starCount === 1 && !pattern.endsWith('*'))) {
    return { pattern, error: 'patternInvalidWildcard' }
  }
  return { pattern }
}

export function readProtocolRulesFromCredentials(credentials?: Record<string, unknown> | null): {
  hasCustom: boolean
  rules: ProtocolRuleFormEntry[]
} {
  const raw = credentials?.protocol_rules
  if (!Array.isArray(raw)) {
    return { hasCustom: false, rules: [] }
  }
  const rules: ProtocolRuleFormEntry[] = []
  for (const item of raw) {
    if (!item || typeof item !== 'object') continue
    const entry = item as Record<string, unknown>
    const pattern = typeof entry.pattern === 'string' ? entry.pattern : ''
    const rawProtocols = Array.isArray(entry.protocols)
      ? entry.protocols.filter(isNativeProtocol)
      : []
    const protocol: MultiProtocolKey = isNativeProtocol(entry.protocol)
      ? entry.protocol
      : rawProtocols[0] ?? 'chat_completions'
    const normalizedSet: MultiProtocolKey[] = [protocol]
    for (const candidate of rawProtocols) {
      if (!normalizedSet.includes(candidate)) normalizedSet.push(candidate)
    }
    rules.push({
      pattern,
      protocol,
      protocols: normalizedSet.slice(1),
    })
  }
  return { hasCustom: true, rules }
}

export function validateProtocolRules(rules: readonly ProtocolRuleFormEntry[]): ProtocolRuleValidationError | null {
  if (rules.length > MAX_PROTOCOL_RULES) {
    return { code: 'tooManyRules' }
  }
  for (let i = 0; i < rules.length; i += 1) {
    const rule = rules[i]
    const patternResult = normalizeProtocolRulePattern(rule.pattern)
    if (patternResult.error) {
      return { index: i, code: patternResult.error }
    }
    if (!isNativeProtocol(rule.protocol)) {
      return { index: i, code: 'protocolInvalid' }
    }
    for (const extra of rule.protocols) {
      if (!isNativeProtocol(extra)) {
        return { index: i, code: 'protocolInvalid' }
      }
    }
  }
  return null
}

export function buildProtocolRulesPayload(rules: readonly ProtocolRuleFormEntry[]): MultiProtocolRule[] {
  return rules.map((rule) => {
    const pattern = normalizeProtocolRulePattern(rule.pattern).pattern
    const preferred = rule.protocol
    const set: MultiProtocolKey[] = [preferred]
    for (const candidate of rule.protocols) {
      if (isNativeProtocol(candidate) && !set.includes(candidate)) {
        set.push(candidate)
      }
    }
    return set.length > 1
      ? { pattern, protocol: preferred, protocols: set }
      : { pattern, protocol: preferred }
  })
}
