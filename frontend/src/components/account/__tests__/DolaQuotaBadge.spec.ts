import { describe, expect, it, vi } from 'vitest'
import { mount } from '@vue/test-utils'
import DolaQuotaBadge from '../DolaQuotaBadge.vue'
import type { Account } from '@/types'

vi.mock('vue-i18n', async () => {
  const actual = await vi.importActual<typeof import('vue-i18n')>('vue-i18n')
  return {
    ...actual,
    useI18n: () => ({ t: (key: string) => key })
  }
})

vi.mock('@/components/icons/Icon.vue', () => ({
  default: { name: 'Icon', props: ['name', 'size'], template: '<i />' }
}))

/** 构造一个带 extra 的账号。 */
function account(platform: Account['platform'], extra?: Record<string, unknown>): Account {
  return { id: 1, name: 'a', platform, type: 'api_key', extra } as Account
}

describe('DolaQuotaBadge', () => {
  it('renders nothing for non-dola platforms', () => {
    const wrapper = mount(DolaQuotaBadge, {
      props: {
        account: account('openai', {
          dola_quota_used: { 'seedance_v2.0': 1 },
          dola_quota_limits: { 'seedance_v2.0': 4 }
        })
      }
    })

    expect(wrapper.find('[data-testid="dola-quota-badge"]').exists()).toBe(false)
  })

  it('renders nothing when the backend has not written quota data yet', () => {
    const wrapper = mount(DolaQuotaBadge, { props: { account: account('dola', {}) } })

    expect(wrapper.find('[data-testid="dola-quota-badge"]').exists()).toBe(false)
  })

  it('shows used/total for a single model', () => {
    const wrapper = mount(DolaQuotaBadge, {
      props: {
        account: account('dola', {
          dola_quota_used: { 'seedance_v2.0': 2 },
          dola_quota_limits: { 'seedance_v2.0': 4 }
        })
      }
    })

    expect(wrapper.find('[data-testid="dola-quota-badge"]').text()).toContain('2/4')
  })

  it('shows a prominent exhausted marker when the daily quota is used up', () => {
    const wrapper = mount(DolaQuotaBadge, {
      props: {
        account: account('dola', {
          dola_quota_used: { 'seedance_v2.0': 4 },
          dola_quota_limits: { 'seedance_v2.0': 4 },
          dola_quota_exhausted: true
        })
      }
    })

    expect(wrapper.find('[data-testid="dola-quota-exhausted"]').exists()).toBe(true)
    expect(wrapper.text()).toContain('admin.accounts.dola.quotaExhausted')
  })

  it('does not show the exhausted marker while quota remains', () => {
    const wrapper = mount(DolaQuotaBadge, {
      props: {
        account: account('dola', {
          dola_quota_used: { 'seedance_v2.0': 3 },
          dola_quota_limits: { 'seedance_v2.0': 4 },
          dola_quota_exhausted: false
        })
      }
    })

    expect(wrapper.find('[data-testid="dola-quota-exhausted"]').exists()).toBe(false)
  })

  it('sums across models but lists each model in the tooltip', () => {
    const wrapper = mount(DolaQuotaBadge, {
      props: {
        account: account('dola', {
          dola_quota_used: { 'seedance_v2.0': 4, 'seedance_v2.5': 1 },
          dola_quota_limits: { 'seedance_v2.0': 4, 'seedance_v2.5': 2 },
          dola_quota_day: '2026-10-01'
        })
      }
    })

    const badge = wrapper.find('[data-testid="dola-quota-badge"]')
    expect(badge.text()).toContain('5/6')

    // 两个模型额度独立，tooltip 必须逐项列明，不能只给合计。
    const title = badge.attributes('title') || ''
    expect(title).toContain('seedance_v2.0: 4/4')
    expect(title).toContain('seedance_v2.5: 1/2')
    expect(title).toContain('2026-10-01')
  })

  it('treats a missing used count as zero', () => {
    const wrapper = mount(DolaQuotaBadge, {
      props: {
        account: account('dola', {
          dola_quota_used: {},
          dola_quota_limits: { 'seedance_v2.0': 4 }
        })
      }
    })

    expect(wrapper.find('[data-testid="dola-quota-badge"]').text()).toContain('0/4')
  })
})
