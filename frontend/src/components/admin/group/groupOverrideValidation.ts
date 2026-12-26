// 分组倍率 / RPM 覆盖值的本地校验（V09-T60，V09-AC161 / AC162）。
// 这些函数只决定前端是否接受输入，不改变服务端的有效倍率或利润准入。

/** 倍率必须是有限正数；0、负数、NaN、Infinity 和非数字输入都返回 false。 */
export function isValidRateMultiplier(value: unknown): value is number {
  return typeof value === 'number' && Number.isFinite(value) && value > 0
}

/** RPM 覆盖必须是完整的非负整数；0 合法，小数、负数、NaN 和 Infinity 都返回 false。 */
export function isValidRpmOverride(value: unknown): value is number {
  return typeof value === 'number' && Number.isInteger(value) && value >= 0
}

/**
 * 把输入框的原始字符串解析为倍率。
 * 空字符串返回 null，表示清空 override，不等同于 0。
 * 非法文本返回 undefined，调用方应拒绝该修改。
 */
export function parseRateInput(raw: string): number | null | undefined {
  const text = raw.trim()
  if (text === '') return null
  const num = Number(text)
  return isValidRateMultiplier(num) ? num : undefined
}

/**
 * 把输入框的原始字符串解析为 RPM 覆盖值。
 * 只接受完整的十进制非负整数（例如 "0"、"60"）；空字符串、"12.5"、"1e3" 等都返回 undefined。
 */
export function parseRpmInput(raw: string): number | undefined {
  const text = raw.trim()
  if (!/^\d+$/.test(text)) return undefined
  const num = Number(text)
  return isValidRpmOverride(num) ? num : undefined
}
