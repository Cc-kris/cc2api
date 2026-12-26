// groups.model_allowlist 的存储形态：{"patterns": [string]}。
// 空列表表示不限制。匹配规则是 glob，`*` 可出现在任意位置（后端
// service/group_model_allowlist.go 是唯一判定方）。
export const GROUP_MODEL_ALLOWLIST_KEY = 'patterns'

export type GroupModelAllowlist = Record<string, string[]> | null | undefined

// 把存储形态转成编辑框里的多行文本。一行一个模式，顺序与持久化一致。
export function allowlistToText(stored: GroupModelAllowlist): string {
  const patterns = stored?.[GROUP_MODEL_ALLOWLIST_KEY]
  if (!patterns || patterns.length === 0) return ''
  return patterns.join('\n')
}

// 深拷贝存储形态，避免编辑表单直接改到列表里的分组对象。
export function cloneGroupModelAllowlist(stored: GroupModelAllowlist): Record<string, string[]> {
  const patterns = stored?.[GROUP_MODEL_ALLOWLIST_KEY]
  if (!patterns || patterns.length === 0) return {}
  return { [GROUP_MODEL_ALLOWLIST_KEY]: [...patterns] }
}

// 把多行文本转成提交形态。空行丢弃、按行去重且保留首次出现顺序。
// 没有有效模式时返回空 map：编辑表单据此清除限制，创建表单等同「不限制」
// （后端 normalizeGroupModelAllowlist 把空列表归一化为 nil）。
export function textToAllowlist(text: string): Record<string, string[]> {
  const seen = new Set<string>()
  const patterns: string[] = []
  for (const line of text.split('\n')) {
    const pattern = line.trim()
    if (pattern === '' || seen.has(pattern)) continue
    seen.add(pattern)
    patterns.push(pattern)
  }
  if (patterns.length === 0) return {}
  return { [GROUP_MODEL_ALLOWLIST_KEY]: patterns }
}