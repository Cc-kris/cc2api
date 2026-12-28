import { describe, expect, it } from 'vitest'
import {
  isUsageRequestType,
  requestTypeToLegacyStream,
  resolveUsageRequestType
} from '../usageRequestType'

describe('usageRequestType', () => {
  it('recognises the cyber_blocked request type returned by the admin/user DTOs', () => {
    expect(isUsageRequestType('cyber_blocked')).toBe(true)
    expect(resolveUsageRequestType({ request_type: 'cyber_blocked', stream: true })).toBe('cyber_blocked')
    expect(requestTypeToLegacyStream('cyber_blocked')).toBeNull()
  })

  it('recognises the live request type without breaking cyber_blocked', () => {
    expect(isUsageRequestType('live')).toBe(true)
    expect(resolveUsageRequestType({ request_type: 'live', stream: false })).toBe('live')
    expect(requestTypeToLegacyStream('live')).toBeNull()
    expect(isUsageRequestType('cyber_blocked')).toBe(true)
  })

  it('keeps the legacy fallbacks for rows without a request type', () => {
    expect(resolveUsageRequestType({ request_type: null, openai_ws_mode: true })).toBe('ws_v2')
    expect(resolveUsageRequestType({ request_type: null, stream: true })).toBe('stream')
    expect(resolveUsageRequestType({ request_type: null, stream: false })).toBe('sync')
  })

  it('treats unknown or missing values as unknown', () => {
    expect(isUsageRequestType('nope')).toBe(false)
    expect(resolveUsageRequestType({ request_type: 'nope', stream: undefined })).toBe('sync')
    expect(requestTypeToLegacyStream('unknown')).toBeNull()
    expect(requestTypeToLegacyStream(undefined)).toBeNull()
  })
})
