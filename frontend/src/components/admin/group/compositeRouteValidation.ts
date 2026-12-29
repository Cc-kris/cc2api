import { listPlatforms } from '@/constants/platformCatalog'
import type { CompositeModelRouteInput, CompositeRouteEndpoint, CompositeRouteTargetPlatform } from '@/types'

export const COMPOSITE_ROUTE_TARGET_PLATFORMS: CompositeRouteTargetPlatform[] = listPlatforms()
  .filter((spec) => spec.group_platform && spec.gateway !== 'none')
  .map((spec) => spec.id as CompositeRouteTargetPlatform)

export const COMPOSITE_ROUTE_ENDPOINTS: CompositeRouteEndpoint[] = [
  'any',
  'messages',
  'count_tokens',
  'responses',
  'chat_completions',
  'embeddings',
  'images',
  'gemini'
]

export type CompositeRouteValidationField =
  | 'public_model'
  | 'match_type'
  | 'target_platform'
  | 'upstream_model'
  | 'endpoint'
  | 'priority'
  | 'notes'

export type CompositeRouteValidationErrors = Partial<Record<CompositeRouteValidationField, string>>

/** Client-side checks mirror the T03 admin contract; the server remains authoritative. */
export function validateCompositeRouteInput(input: CompositeModelRouteInput): CompositeRouteValidationErrors {
  const errors: CompositeRouteValidationErrors = {}
  const publicModel = input.public_model?.trim() ?? ''
  const upstreamModel = input.upstream_model?.trim() ?? ''
  const notes = input.notes?.trim() ?? ''

  if (!publicModel) errors.public_model = 'required'
  else if (Array.from(publicModel).length > 200) errors.public_model = 'tooLong'

  if (input.match_type !== undefined && input.match_type !== 'exact' && input.match_type !== 'prefix') {
    errors.match_type = 'invalid'
  }

  if (input.target_platform !== undefined && !COMPOSITE_ROUTE_TARGET_PLATFORMS.includes(input.target_platform)) {
    errors.target_platform = 'invalid'
  } else if (!input.target_platform) {
    errors.target_platform = 'required'
  }

  if (Array.from(upstreamModel).length > 200) errors.upstream_model = 'tooLong'
  if (input.endpoint !== undefined && !COMPOSITE_ROUTE_ENDPOINTS.includes(input.endpoint)) {
    errors.endpoint = 'invalid'
  }
  if (input.priority !== undefined && (!Number.isInteger(input.priority) || input.priority < -2147483648 || input.priority > 2147483647)) {
    errors.priority = 'invalid'
  }
  if (Array.from(notes).length > 2000) errors.notes = 'tooLong'

  return errors
}
