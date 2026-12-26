import { effectScope, nextTick, ref } from 'vue'
import { flushPromises } from '@vue/test-utils'
import { expect, it, vi } from 'vitest'
import type { Account, AccountUsageInfo } from '@/types'
import { useAccountUsageBatch } from '../useAccountUsageBatch'

it('reuses the official Ollama read for 15 minutes even when the account list refreshes', async () => {
  const cloud = {
    id: 1, platform: 'kimi', type: 'apikey',
    ollama_cloud_usage_eligible: true, ollama_cloud_session_configured: true
  } as Account
  const domestic = { ...cloud, id: 2, credentials: { base_url: 'https://api.moonshot.cn' } }
  const accounts = ref([cloud, domestic])
  const force = ref(0)
  const page = ref('first')
  const data: AccountUsageInfo = {
    source: 'official', updated_at: '2026-12-11T00:00:00Z', five_hour: null, seven_day_sonnet: null,
    seven_day: { utilization: 22, resets_at: null, remaining_seconds: 0 }
  }
  const fetchBatch = vi.fn().mockResolvedValue({ usage: { 1: data }, errors: {} })
  const now = vi.spyOn(Date, 'now').mockReturnValue(1000)
  const scope = effectScope()
  try {
    const batch = scope.run(() => useAccountUsageBatch({
      accounts: () => accounts.value, scope: () => page.value, forceToken: () => force.value, fetchBatch
    }))!
    await flushPromises()
    expect(fetchBatch.mock.calls.map(([ids]) => ids)).toEqual([[1]])
    expect(batch.read(cloud).data).toEqual(data)

    now.mockReturnValue(1000 + 15 * 60_000 - 1)
    page.value = 'second'
    force.value = 1
    accounts.value = [{ ...cloud, last_used_at: '2026-12-11T00:15:00Z' }, domestic]
    await nextTick()
    expect(fetchBatch).toHaveBeenCalledTimes(1)

    now.mockReturnValue(1000 + 15 * 60_000)
    page.value = 'third'
    await flushPromises()
    expect(fetchBatch.mock.calls.map(([ids]) => ids)).toEqual([[1], [1]])

    accounts.value = [{ ...cloud, credentials: domestic.credentials }]
    await nextTick()
    expect(batch.read(accounts.value[0]).data).toBeNull()
  } finally {
    scope.stop()
    now.mockRestore()
  }
})
