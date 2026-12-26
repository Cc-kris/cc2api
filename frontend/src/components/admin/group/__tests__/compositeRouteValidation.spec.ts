import { describe, expect, it } from 'vitest'
import type { CompositeModelRouteInput } from '@/types'
import { validateCompositeRouteInput } from '../compositeRouteValidation'

const validRoute: CompositeModelRouteInput = {
  public_model: 'alias',
  match_type: 'exact',
  target_platform: 'openai',
  upstream_model: '',
  endpoint: 'any',
  priority: 100,
  enabled: true,
  notes: ''
}

describe('composite route form validation', () => {
  it('accepts valid create and partial-update fields, preserving explicit zero and false', () => {
    expect(validateCompositeRouteInput(validRoute)).toEqual({})
    expect(validateCompositeRouteInput({ ...validRoute, priority: 0, enabled: false })).toEqual({})
    expect(validateCompositeRouteInput({ priority: -2147483648 })).toEqual({
      public_model: 'required',
      target_platform: 'required'
    })
  })

  it('requires a trimmed public model and limits it to 200 Unicode code points', () => {
    expect(validateCompositeRouteInput({ ...validRoute, public_model: '  ' }).public_model).toBe('required')
    expect(validateCompositeRouteInput({ ...validRoute, public_model: '界'.repeat(201) }).public_model).toBe('tooLong')
    expect(validateCompositeRouteInput({ ...validRoute, public_model: '界'.repeat(200) }).public_model).toBeUndefined()
  })

  it('rejects unsupported enum values and out-of-range or fractional priorities', () => {
    const invalid = {
      ...validRoute,
      match_type: 'glob',
      target_platform: 'seedace',
      endpoint: 'typo',
      priority: 1.5
    } as unknown as CompositeModelRouteInput
    expect(validateCompositeRouteInput(invalid)).toMatchObject({
      match_type: 'invalid',
      target_platform: 'invalid',
      endpoint: 'invalid',
      priority: 'invalid'
    })
    expect(validateCompositeRouteInput({ ...validRoute, priority: 2147483648 }).priority).toBe('invalid')
    expect(validateCompositeRouteInput({ ...validRoute, priority: -2147483649 }).priority).toBe('invalid')
  })

  it('enforces upstream model and notes length limits after trimming', () => {
    expect(validateCompositeRouteInput({ ...validRoute, upstream_model: 'm'.repeat(201) }).upstream_model).toBe('tooLong')
    expect(validateCompositeRouteInput({ ...validRoute, notes: 'n'.repeat(2001) }).notes).toBe('tooLong')
    expect(validateCompositeRouteInput({ ...validRoute, upstream_model: ' m '.repeat(66), notes: 'n'.repeat(2000) })).toEqual({})
  })
})
