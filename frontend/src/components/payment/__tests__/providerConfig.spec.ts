import { describe, expect, it } from 'vitest'
import {
  EASYPAY_REFUND_SUCCESS_CODE_OPTIONS,
  PAYMENT_CURRENCY_OPTIONS,
  PROVIDER_CONFIG_FIELDS,
  validateEasyPayCustomMethods,
} from '@/components/payment/providerConfig'

function findField(providerKey: string, key: string) {
  const fields = PROVIDER_CONFIG_FIELDS[providerKey] || []
  return fields.find(field => field.key === key)
}

describe('PROVIDER_CONFIG_FIELDS.wxpay', () => {
  it('keeps admin form validation aligned with backend-required credentials', () => {
    expect(findField('wxpay', 'publicKeyId')?.optional).toBeFalsy()
    expect(findField('wxpay', 'certSerial')?.optional).toBeFalsy()
  })

  it('only keeps the simplified visible credential set in the admin form', () => {
    expect(findField('wxpay', 'mpAppId')).toBeUndefined()
    expect(findField('wxpay', 'h5AppName')).toBeUndefined()
    expect(findField('wxpay', 'h5AppUrl')).toBeUndefined()
  })
})

describe('PROVIDER_CONFIG_FIELDS.airwallex', () => {
  it('adds currency config with CNY as the default', () => {
    const currency = findField('airwallex', 'currency')

    expect(currency?.defaultValue).toBe('CNY')
    expect(currency?.hintKey).toBe('admin.settings.payment.field_paymentCurrencyHint')
    expect(currency?.options).toBe(PAYMENT_CURRENCY_OPTIONS)
  })

  it('marks accountId as optional and explains when it can be left blank', () => {
    const accountId = findField('airwallex', 'accountId')

    expect(accountId?.optional).toBe(true)
    expect(accountId?.clearable).toBe(true)
    expect(accountId?.hintKey).toBe('admin.settings.payment.field_accountIdHint')
  })

  it('explains that apiBase must match the Airwallex key environment', () => {
    expect(findField('airwallex', 'apiBase')?.hintKey).toBe('admin.settings.payment.field_airwallexApiBaseHint')
  })
})

describe('PROVIDER_CONFIG_FIELDS.stripe', () => {
  it('adds currency config with CNY as the default', () => {
    const currency = findField('stripe', 'currency')

    expect(currency?.defaultValue).toBe('CNY')
    expect(currency?.hintKey).toBe('admin.settings.payment.field_paymentCurrencyHint')
    expect(currency?.options).toBe(PAYMENT_CURRENCY_OPTIONS)
  })
})

describe('EasyPay refundSuccessCode and customMethods validation', () => {
  it('defines optional clearable refundSuccessCode with "", "1", "0" options', () => {
    const field = findField('easypay', 'refundSuccessCode')
    expect(field?.optional).toBe(true)
    expect(field?.clearable).toBe(true)
    expect(field?.options).toBe(EASYPAY_REFUND_SUCCESS_CODE_OPTIONS)
    expect(EASYPAY_REFUND_SUCCESS_CODE_OPTIONS.map(o => o.value)).toEqual(['', '1', '0'])
  })

  it('validates customMethods matching backend regex and prefix rules', () => {
    expect(validateEasyPayCustomMethods([
      { type: 'usdt_trc20', upstreamType: 'usdt.trc20', displayName: 'USDT TRC20' },
    ])).toBeNull()

    expect(validateEasyPayCustomMethods([
      { type: 'usdt.trc20', upstreamType: 'usdt.trc20', displayName: 'USDT' },
    ])).toBe('customMethodTypeInvalid')

    expect(validateEasyPayCustomMethods([
      { type: 'usdt_trc20', upstreamType: 'usdt/trc20', displayName: 'USDT' },
    ])).toBe('customMethodUpstreamInvalid')

    expect(validateEasyPayCustomMethods([
      { type: 'alipay2', upstreamType: 'alipay2', displayName: 'Alipay 2' },
    ])).toBe('customMethodBuiltinConflict')

    expect(validateEasyPayCustomMethods([
      { type: 'usdt', upstreamType: 'usdt', displayName: 'USDT' },
      { type: 'usdt', upstreamType: 'usdt2', displayName: 'USDT 2' },
    ])).toBe('customMethodDuplicate')
  })
})
