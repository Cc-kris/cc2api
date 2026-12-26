import { readFileSync } from 'node:fs'
import { resolve } from 'node:path'
import { describe, expect, it } from 'vitest'

const source = readFileSync(resolve(process.cwd(), 'src/views/admin/GroupsView.vue'), 'utf8')

describe('GroupsView group model allowlist (V09-R14)', () => {
  it('renders the allowlist control in both the create and edit forms', () => {
    expect(source).toContain('<GroupModelAllowlistField id="create-group" v-model="createModelAllowlist" />')
    expect(source).toContain('<GroupModelAllowlistField id="edit-group" v-model="editModelAllowlist" />')
  })

  it('seeds the edit form from the loaded group and resets the create form', () => {
    expect(source).toContain('editModelAllowlist.value = cloneGroupModelAllowlist(group.model_allowlist)')
    expect(source).toContain('createModelAllowlist.value = {}')
  })

  it('sends model_allowlist in both save payloads', () => {
    expect(source).toContain('model_allowlist: createModelAllowlist.value')
    expect(source).toContain('model_allowlist: editModelAllowlist.value')
    // The i18n field shares the allowlist placement, so both must sit next to each other.
    expect(source.match(/model_allowlist: (create|edit)ModelAllowlist\.value/g)).toHaveLength(2)
  })
})