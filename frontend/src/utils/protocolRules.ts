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

const isValidProtocolRuleItem = (item: unknown): boolean => {
  if (!item || typeof item !== 'object' || Array.isArray(item)) return false
  const entry = item as Record<string, unknown>
  if (typeof entry.pattern !== 'string' || normalizeProtocolRulePattern(entry.pattern).error) {
    return false
  }
  const hasProtocol = entry.protocol !== undefined
  if (hasProtocol && !isNativeProtocol(entry.protocol)) return false
  const hasProtocols = entry.protocols !== undefined
  if (hasProtocols) {
    if (!Array.isArray(entry.protocols)) return false
    if (!entry.protocols.every(isNativeProtocol)) return false
  }
  return isNativeProtocol(entry.protocol) || (Array.isArray(entry.protocols) && entry.protocols.length > 0)
}

export function readProtocolRulesFromCredentials(credentials?: Record<string, unknown> | null): {
  hasCustom: boolean
  malformed: boolean
  rawMalformedValue: unknown
  rules: ProtocolRuleFormEntry[]
} {
  if (!credentials || !Object.prototype.hasOwnProperty.call(credentials, 'protocol_rules')) {
    return { hasCustom: false, malformed: false, rawMalformedValue: undefined, rules: [] }
  }
  const raw = credentials.protocol_rules
  if (!Array.isArray(raw) || raw.length > MAX_PROTOCOL_RULES || !raw.every(isValidProtocolRuleItem)) {
    return { hasCustom: false, malformed: true, rawMalformedValue: raw, rules: [] }
  }
  const rules: ProtocolRuleFormEntry[] = raw.map((item) => {
    const entry = item as Record<string, unknown>
    const pattern = entry.pattern as string
    const rawProtocols = Array.isArray(entry.protocols)
      ? (entry.protocols as MultiProtocolKey[])
      : []
    const protocol: MultiProtocolKey = isNativeProtocol(entry.protocol)
      ? entry.protocol
      : rawProtocols[0]
    const normalizedSet: MultiProtocolKey[] = [protocol]
    for (const candidate of rawProtocols) {
      if (!normalizedSet.includes(candidate)) normalizedSet.push(candidate)
    }
    return {
      pattern,
      protocol,
      protocols: normalizedSet.slice(1),
    }
  })
  return { hasCustom: true, malformed: false, rawMalformedValue: undefined, rules }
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
