import { computed, onScopeDispose, shallowReactive, watch } from 'vue'
import type { BatchAccountUsageResponse } from '@/api/admin/accounts'
import type { Account, AccountUsageInfo } from '@/types'
import { accountUsageIdentity, buildAccountUsageRefreshKey, canLoadAccountUsage, getAccountUsageCacheTTL } from '@/utils/accountUsageRefresh'
import { isOfficialOllamaCloudAccount } from '@/utils/ollamaCloudUsage'

const MAX_BATCH_IDS = 100

type FetchBatch = (ids: number[], force: boolean, signal: AbortSignal) => Promise<BatchAccountUsageResponse>
type UsageState = { data: AccountUsageInfo | null; pending: boolean; failed: boolean }

export interface AccountUsageBatch {
  read(account: Account): UsageState
  // An explicit row action takes precedence over an already-started batch for that row only.
  beginRowUpdate(account: Account): (data?: AccountUsageInfo) => boolean
}

export function useAccountUsageBatch(options: {
  accounts: () => Account[]
  scope: () => string | null
  forceToken: () => number
  fetchBatch: FetchBatch
}): AccountUsageBatch {
  const cache = shallowReactive(new Map<number, { key: string; owner: string; data: AccountUsageInfo; freshUntil: number }>())
  const outcomes = shallowReactive(new Map<number, { run: AbortController; key: string; pending: boolean }>())
  const explicit = new Map<number, { scope: string; key: string }>()
  const targets = computed(() => new Map(options.accounts().filter(canLoadAccountUsage)
    .map(account => [account.id, {
      key: buildAccountUsageRefreshKey(account),
      owner: accountUsageIdentity(account),
      ttl: getAccountUsageCacheTTL(account),
      honorFreshnessOnForce: isOfficialOllamaCloudAccount(account)
    }])))
  // Page order is immaterial. Comparing the signature also fences replies before watcher cleanup runs.
  const signature = computed(() => JSON.stringify([...targets.value].sort(([a], [b]) => a - b)))
  let handledForceToken = 0
  onScopeDispose(() => explicit.clear())

  function store(id: number, key: string, owner: string, ttl: number, data: AccountUsageInfo) {
    cache.set(id, { key, owner, data, freshUntil: data.error ? 0 : Date.now() + ttl })
  }

  watch([options.scope, options.forceToken, signature], ([scope, token, identity], _, onCleanup) => {
    outcomes.clear()
    if (scope === null) return
    const run = new AbortController()
    onCleanup(() => run.abort())
    const force = token !== 0 && token !== handledForceToken
    if (force) handledForceToken = token
    const currentTargets = targets.value
    const now = Date.now()
    for (const [id, entry] of cache) {
      if (entry.freshUntil <= now && !currentTargets.has(id)) cache.delete(id)
    }

    const ids: number[] = []
    for (const [id, { key, honorFreshnessOnForce }] of currentTargets) {
      const previous = cache.get(id)
      const bypassCache = force && !honorFreshnessOnForce
      if (bypassCache && previous) cache.set(id, { ...previous, freshUntil: 0 })
      const action = explicit.get(id)
      if (action?.scope === scope && action.key === key) continue
      if (!bypassCache && previous?.key === key && previous.freshUntil > now) continue
      outcomes.set(id, { run, key, pending: true })
      ids.push(id)
    }

    async function load(ids: number[]) {
      let response: BatchAccountUsageResponse | undefined
      try {
        response = await options.fetchBatch(ids, force, run.signal)
      } catch {
        // A transport failure has the same retry semantics as per-account failure.
      }
      if (run.signal.aborted || scope !== options.scope() || token !== options.forceToken() || identity !== signature.value) return
      for (const id of ids) {
        const outcome = outcomes.get(id)
        if (outcome?.run !== run) continue // Superseded by an explicit row action.
        const data = response?.usage?.[id]
        const target = currentTargets.get(id)
        if (target && data && !data.error && !response?.errors?.[id]) {
          store(id, outcome.key, target.owner, target.ttl, data)
          outcomes.delete(id)
        } else {
          outcomes.set(id, { ...outcome, pending: false })
        }
      }
    }

    for (let start = 0; start < ids.length; start += MAX_BATCH_IDS) {
      void load(ids.slice(start, start + MAX_BATCH_IDS))
    }
  }, { immediate: true })

  return {
    read(account) {
      const key = buildAccountUsageRefreshKey(account)
      const cached = cache.get(account.id)
      // Keep the last good payload on a failed refresh (but never across a platform/type change).
      const data = cached?.owner === accountUsageIdentity(account) ? cached.data : null
      const outcome = outcomes.get(account.id)
      const current = outcome?.key === key && !outcome.run.signal.aborted && options.scope() !== null
      return { data, pending: current && outcome.pending, failed: current && !outcome.pending }
    },
    beginRowUpdate(account) {
      const { id } = account
      const scope = options.scope()
      const key = buildAccountUsageRefreshKey(account)
      const owner = accountUsageIdentity(account)
      if (scope === null || targets.value.get(id)?.key !== key) return () => false
      const action = { scope, key }
      explicit.set(id, action)
      outcomes.delete(id)
      return data => {
        if (explicit.get(id) !== action) return false
        explicit.delete(id)
        if (options.scope() !== scope || targets.value.get(id)?.key !== key) return false
        if (data && (!data.error || cache.get(id)?.owner !== owner)) {
          store(id, key, owner, getAccountUsageCacheTTL(account), data)
        }
        return true
      }
    }
  }
}
