import { beforeEach, describe, expect, it, vi } from 'vitest'
import { mount, flushPromises } from '@vue/test-utils'
import DolaImportModal from '../DolaImportModal.vue'
import { importDolaCookie } from '@/api/admin/dola'

vi.mock('vue-i18n', async () => {
  const actual = await vi.importActual<typeof import('vue-i18n')>('vue-i18n')
  return {
    ...actual,
    useI18n: () => ({
      t: (key: string, params?: Record<string, unknown>) =>
        params ? `${key}:${JSON.stringify(params)}` : key
    })
  }
})

vi.mock('@/api/admin/dola', () => ({
  importDolaCookie: vi.fn()
}))

// BaseDialog 走 Teleport + 定位逻辑，测试里只需要占位。
vi.mock('@/components/common/BaseDialog.vue', () => ({
  default: {
    name: 'BaseDialog',
    props: ['show', 'title', 'width'],
    template: '<div v-if="show"><slot /><slot name="footer" /></div>'
  }
}))

vi.mock('@/components/icons/Icon.vue', () => ({
  default: { name: 'Icon', props: ['name', 'size'], template: '<i />' }
}))

const importCookieMock = vi.mocked(importDolaCookie)

/** 构造一条能通过 dola 判定的 cookie。 */
function cookie(id: string): string {
  return `sessionid=${id}; sid_guard=g${id}; sessionid_ss=${id}_ss; uid_tt_ss=u; odin_tt=o`
}

/** 构造一条成功明细。 */
function okItem(index: number, name: string) {
  return {
    index,
    name,
    account_id: index + 1,
    created: true,
    success: true,
    risk_state: 'clean' as const,
    risk_note: '',
    error: '',
    preview: 'sessionid…'
  }
}

async function mountModal() {
  const wrapper = mount(DolaImportModal, { props: { show: true } })
  await flushPromises()

  return wrapper
}

describe('DolaImportModal', () => {
  // importDolaCookie 是模块级 mock：每条用例前必须清空，否则断言失真。
  beforeEach(() => {
    importCookieMock.mockReset()
  })

  it('exposes exactly one input: the cookie textarea', async () => {
    const wrapper = await mountModal()

    // 形态对齐 image2api：管理员只需要贴 cookie。
    expect(wrapper.find('[data-testid="dola-import-text"]').exists()).toBe(true)
    // 名字、区域、代理、分组都不该再是输入框。
    expect(wrapper.find('[data-testid="dola-import-name"]').exists()).toBe(false)
    expect(wrapper.find('[data-testid="dola-import-region"]').exists()).toBe(false)
    expect(wrapper.find('[data-testid="dola-import-proxy"]').exists()).toBe(false)
    expect(wrapper.find('[data-testid="dola-import-groups"]').exists()).toBe(false)
  })

  it('previews one row per pasted cookie', async () => {
    const wrapper = await mountModal()

    await wrapper
      .find('[data-testid="dola-import-text"]')
      .setValue([cookie('a1'), cookie('a2'), cookie('a3')].join('\n'))

    expect(wrapper.findAll('tbody tr')).toHaveLength(3)
  })

  it('counts only valid cookies as accounts and flags the rest', async () => {
    const wrapper = await mountModal()

    // 第二行带 sessionid 但缺 sid_guard：非法，会被跳过。
    await wrapper
      .find('[data-testid="dola-import-text"]')
      .setValue(`${cookie('a1')}\nsessionid=c1; uid_tt_ss=u`)

    expect(wrapper.findAll('tbody tr')).toHaveLength(2)
    expect(wrapper.text()).toContain('admin.accounts.dola.invalidCount')
  })

  it('sends only the cookies and nothing else', async () => {
    importCookieMock.mockResolvedValue({
      total: 2,
      succeeded: 2,
      failed: 0,
      items: [okItem(0, 'Dola-1'), okItem(1, 'Dola-2')],
      device_generated: true,
      probe_started: true
    })

    const wrapper = await mountModal()
    await wrapper
      .find('[data-testid="dola-import-text"]')
      .setValue([cookie('a1'), cookie('a2')].join('\n'))
    await wrapper.find('form').trigger('submit')
    await flushPromises()

    expect(importCookieMock).toHaveBeenCalledTimes(1)
    // 关键契约：请求体里只有 cookies，没有 name / region / proxy / group。
    expect(importCookieMock.mock.calls[0][0]).toEqual({
      cookies: [cookie('a1'), cookie('a2')]
    })
  })

  it('never sends a cookie that failed the dola check', async () => {
    importCookieMock.mockResolvedValue({
      total: 1,
      succeeded: 1,
      failed: 0,
      items: [okItem(0, 'Dola-1')],
      device_generated: true,
      probe_started: true
    })

    const wrapper = await mountModal()
    await wrapper
      .find('[data-testid="dola-import-text"]')
      .setValue(`${cookie('a1')}\nsessionid=c1; uid_tt_ss=u`)
    await wrapper.find('form').trigger('submit')
    await flushPromises()

    const payload = importCookieMock.mock.calls[0][0]
    expect(payload.cookies).toHaveLength(1)
    expect(payload.cookies?.[0]).toContain('sessionid=a1')
  })

  it('renders the per-item result list after importing', async () => {
    importCookieMock.mockResolvedValue({
      total: 2,
      succeeded: 1,
      failed: 1,
      items: [
        okItem(0, 'Dola-1'),
        {
          index: 1,
          name: '',
          account_id: 0,
          created: false,
          success: false,
          risk_state: '',
          risk_note: '',
          error: 'not a dola cookie',
          preview: 'sessionid…'
        }
      ],
      device_generated: true,
      probe_started: true
    })

    const wrapper = await mountModal()
    await wrapper
      .find('[data-testid="dola-import-text"]')
      .setValue(`${cookie('a1')}\nsessionid=c1; uid_tt_ss=u`)
    await wrapper.find('form').trigger('submit')
    await flushPromises()

    const result = wrapper.find('[data-testid="dola-import-result"]')
    expect(result.exists()).toBe(true)
    expect(result.text()).toContain('Dola-1')
    expect(result.text()).toContain('not a dola cookie')
  })

  it('tells the admin which values the server fills in automatically', async () => {
    const wrapper = await mountModal()
    await wrapper.find('[data-testid="dola-import-text"]').setValue(cookie('a1'))

    const auto = wrapper.find('[data-testid="dola-import-auto"]')
    expect(auto.exists()).toBe(true)
    expect(auto.text()).toContain('admin.accounts.dola.autoNameLabel')
    expect(auto.text()).toContain('admin.accounts.dola.autoGroupLabel')
    expect(auto.text()).toContain('Dola-1')
  })

  it('keeps the submit button disabled until a valid cookie is pasted', async () => {
    const wrapper = await mountModal()
    const submit = () => wrapper.find('[data-testid="dola-import-submit"]')

    expect(submit().attributes('disabled')).toBeDefined()

    await wrapper.find('[data-testid="dola-import-text"]').setValue(cookie('a1'))

    expect(submit().attributes('disabled')).toBeUndefined()
  })

  it('resets the input when the dialog is reopened', async () => {
    const wrapper = await mountModal()
    await wrapper.find('[data-testid="dola-import-text"]').setValue(cookie('a1'))

    await wrapper.setProps({ show: false })
    await wrapper.setProps({ show: true })
    await flushPromises()

    expect(
      (wrapper.find('[data-testid="dola-import-text"]').element as HTMLTextAreaElement).value
    ).toBe('')
  })
})
