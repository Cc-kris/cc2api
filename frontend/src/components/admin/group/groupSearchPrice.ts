// Preserve DECIMAL(20,8) without coercing through a JavaScript number.
// undefined means invalid; null means use the group's default search price.
export function parseGroupSearchPrice(raw: string): string | null | undefined {
  const value = raw.trim().replace(',', '.')
  if (!value) return null
  if (!/^(?:\d+(?:\.\d*)?|\.\d+)$/.test(value)) return undefined
  const [integer = '', fraction = ''] = value.split('.')
  const whole = integer.replace(/^0+/, '') || '0'
  const decimals = fraction.replace(/0+$/, '')
  if (whole.length > 12 || decimals.length > 8) return undefined
  return decimals ? `${whole}.${decimals}` : whole
}
