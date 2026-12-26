import { readFileSync } from 'node:fs'
import { dirname, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'
import { describe, expect, it } from 'vitest'

const dir = dirname(fileURLToPath(import.meta.url))
const actions = readFileSync(resolve(dir, '../MonitorActionsCell.vue'), 'utf8')
const form = readFileSync(resolve(dir, '../MonitorFormDialog.vue'), 'utf8')
const view = readFileSync(resolve(dir, '../../../../views/admin/ChannelMonitorView.vue'), 'utf8')

describe('channel monitor duplicate action', () => {
  it('exposes a duplicate button that emits with the row', () => {
    expect(actions).toContain("@click=\"$emit('duplicate', row)\"")
    expect(actions).toContain("(e: 'duplicate', row: ChannelMonitor): void")
    expect(actions).toContain('duplicating')
    expect(actions).toContain("t('admin.channelMonitor.duplicateNow')")
  })

  it('wires the duplicate handler through the api and refreshes the list', () => {
    expect(view).toContain('@duplicate="handleDuplicate"')
    expect(view).toContain('adminAPI.channelMonitor.duplicate(row.id)')
    expect(view).toContain('await reload()')
    expect(view).toContain('duplicateSuccess')
  })
})

describe('channel monitor jitter field', () => {
  it('edits jitter_seconds alongside the interval', () => {
    expect(form).toContain('form.jitter_seconds')
    expect(form).toContain('min="0"')
    expect(form).toContain('jitter_seconds: form.jitter_seconds')
    expect(form).toContain('form.jitter_seconds = m.jitter_seconds ?? 0')
    // 后端 400 之前，前端必须先拦住 jitter > interval。
    expect(form).toContain('form.jitter_seconds > Math.max(0, form.interval_seconds - 15)')
    expect(form).toContain("t('admin.channelMonitor.jitterInvalid')")
  })
})