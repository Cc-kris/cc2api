/**
 * OpenAI Fast service tier helpers for group management
 * V07-T34: Force and Free fast flags for OpenAI platform
 */

import { Group } from '@/types'

/**
 * Check if a group platform supports OpenAI Fast service tier flags
 * @param platform - Group platform
 * @returns true if platform supports force/free OpenAI Fast flags
 */
export function supportsGroupOpenAIFast(platform?: string): boolean {
  // Only OpenAI platform supports Fast service tier flags
  return platform === 'openai'
  // TODO: V09 - Composite platform will also support OpenAI Fast flags
}

/**
 * Normalize OpenAI Fast flags for a group
 * - If platform does not support OpenAI Fast, clear both flags
 * - Both flags are independent and can be set together
 * @param group - Group to normalize
 * @returns Normalized group with cleared flags if not supported
 */
export function normalizeGroupOpenAIFast(group: Partial<Group>): Partial<Group> {
  if (!supportsGroupOpenAIFast(group.platform)) {
    return {
      ...group,
      force_openai_fast: false,
      free_openai_fast: false
    }
  }
  return {
    ...group,
    force_openai_fast: !!group.force_openai_fast,
    free_openai_fast: !!group.free_openai_fast
  }
}
