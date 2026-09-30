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

// 弹窗依赖的通用子组件在测试里只需要占位，避免拉起 Teleport / 定位逻辑。
vi.mock('@/components/common/BaseDialog.vue', () => ({
  default: {
    name: 'BaseDialog',
    props: ['show', 'title', 'width'],
    template: `<div v-if="show"><slot /><slot name="footer" /></div>`
  }
}))

vi.mock('@/components/common/GroupSelector.vue', () => ({
  default: {
    name: 'GroupSelector',
    props: ['modelValue', 'groups', 'platform'],
    template: '<div data-testid="dola-import-groups" />'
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

/**
 * 选一个分组。
 *
 * form 是 script setup 的局部 reactive，setData 改不到，
 * 只能从 GroupSelector 的 update:modelValue 事件灌进去 ——
 * 这也更接近真实用户操作路径。
 */
async function selectGroup(wrapper: ReturnType<typeof mount>): Promise<void> {
  await wrapper.findComponent({ name: 'GroupSelector' }).vm.$emit('update:modelValue', [1])
  await flushPromises()
}

async function mountModal() {
  const wrapper = mount(DolaImportModal, {
    props: { show: true, groups: [] },
    global: { stubs: { Teleport: true } }
  })
  await flushPromises()

  return wrapper
}

describe('DolaImportModal', () => {
  // importDolaCookie 是模块级 mock：每次用例前必须清空调用记录，
  // 否则上一条用例的调用会让断言失真。
  beforeEach(() => {
    importCookieMock.mockReset()
  })

  it('renders the paste area and the submit button', async () => {
    const wrapper = await mountModal()

    expect(wrapper.find('[data-testid="dola-import-text"]').exists()).toBe(true)
    expect(wrapper.find('[data-testid="dola-import-submit"]').exists()).toBe(true)
  })

  it('previews one row per pasted cookie with an auto-numbered name', async () => {
    const wrapper = await mountModal()
    const ta = wrapper.find('[data-testid="dola-import-text"]')

    await ta.setValue([cookie('a1'), cookie('a2'), cookie('a3')].join('\n'))

    const rows = wrapper.findAll('tbody tr')
    expect(rows).toHaveLength(3)
    expect(rows[0].text()).toContain('Dola-1')
    expect(rows[1].text()).toContain('Dola-2')
    expect(rows[2].text()).toContain('Dola-3')
  })

  it('marks a non-dola line as invalid instead of counting it as an account', async () => {
    const wrapper = await mountModal()

    // 第二行带 sessionid 但缺 sid_guard：会被拆成独立一条并标红。
    await wrapper
      .find('[data-testid="dola-import-text"]')
      .setValue(`${cookie('a1')}\nsessionid=c1; uid_tt_ss=u`)

    expect(wrapper.findAll('tbody tr')).toHaveLength(2)
    expect(wrapper.text()).toContain('admin.accounts.dola.invalidCount')
  })

  it('uses the name prefix the admin typed', async () => {
    const wrapper = await mountModal()

    await wrapper.find('[data-testid="dola-import-name"]').setValue('日本号')
    await wrapper.find('[data-testid="dola-import-text"]').setValue(cookie('a1'))

    expect(wrapper.findAll('tbody tr')[0].text()).toContain('日本号-1')
  })

  it('sends every valid cookie in one request instead of one request per account', async () => {
    importCookieMock.mockResolvedValue({
      total: 2,
      succeeded: 2,
      failed: 0,
      items: [
        {
          index: 0,
          name: 'Dola-1',
          account_id: 1,
          created: true,
          success: true,
          risk_state: 'clean',
          risk_note: '',
          error: '',
          preview: 'sessionid…'
        },
        {
          index: 1,
          name: 'Dola-2',
          account_id: 2,
          created: true,
          success: true,
          risk_state: 'clean',
          risk_note: '',
          error: '',
          preview: 'sessionid…'
        }
      ],
      device_generated: true,
      probe_started: true
    })

    const wrapper = await mountModal()
    await wrapper.find('[data-testid="dola-import-text"]').setValue(
      [cookie('a1'), cookie('a2')].join('\n')
    )
    await selectGroup(wrapper)
    await wrapper.find('form').trigger('submit')
    await flushPromises()

    expect(importCookieMock).toHaveBeenCalledTimes(1)
    const payload = importCookieMock.mock.calls[0][0]
    expect(payload.cookies).toHaveLength(2)
    expect(payload.name_prefix).toBe('Dola')
    expect(payload.group_ids).toEqual([1])
  })

  it('never sends a cookie that failed the dola check', async () => {
    importCookieMock.mockResolvedValue({
      total: 1,
      succeeded: 1,
      failed: 0,
      items: [
        {
          index: 0,
          name: 'Dola-1',
          account_id: 1,
          created: true,
          success: true,
          risk_state: 'clean',
          risk_note: '',
          error: '',
          preview: 'sessionid…'
        }
      ],
      device_generated: true,
      probe_started: true
    })

    const wrapper = await mountModal()
    await wrapper.find('[data-testid="dola-import-text"]').setValue(
      `${cookie('a1')}\nsessionid=c1; uid_tt_ss=u`
    )
    await selectGroup(wrapper)
    await wrapper.find('form').trigger('submit')
    await flushPromises()

    const payload = importCookieMock.mock.calls[0][0]
    expect(payload.cookies).toHaveLength(1)
    expect(payload.cookies[0]).toContain('sessionid=a1')
  })

  it('renders the per-item result list after importing', async () => {
    importCookieMock.mockResolvedValue({
      total: 2,
      succeeded: 1,
      failed: 1,
      items: [
        {
          index: 0,
          name: 'Dola-1',
          account_id: 1,
          created: true,
          success: true,
          risk_state: 'clean',
          risk_note: '',
          error: '',
          preview: 'sessionid…'
        },
        {
          index: 1,
          name: '',
          account_id: 0,
          created: false,
          success: false,
          risk_state: '',
          risk_note: '',
          error: 'not a dola cookie',
          preview: 'garbage…'
        }
      ],
      device_generated: true,
      probe_started: true
    })

    const wrapper = await mountModal()
    await wrapper.find('[data-testid="dola-import-text"]').setValue(
      [cookie('a1'), 'sessionid=c1; uid_tt_ss=u'].join('\n')
    )
    await selectGroup(wrapper)
    await wrapper.find('form').trigger('submit')
    await flushPromises()

    const result = wrapper.find('[data-testid="dola-import-result"]')
    expect(result.exists()).toBe(true)
    expect(result.text()).toContain('Dola-1')
    expect(result.text()).toContain('not a dola cookie')
  })

  it('does not call the API when no group is selected', async () => {
    const wrapper = await mountModal()
    await wrapper.find('[data-testid="dola-import-text"]').setValue(cookie('a1'))

    await wrapper.find('form').trigger('submit')
    await flushPromises()

    expect(importCookieMock).not.toHaveBeenCalled()
  })

  it('explains why importing is blocked instead of failing silently', async () => {
    const wrapper = await mountModal()

    // 没粘 cookie、也没选分组：两个阻塞原因都要看得见。
    expect(wrapper.text()).toContain('admin.accounts.dola.groupRequired')
    expect(wrapper.find('[data-testid="dola-import-submit"]').attributes('disabled')).toBeDefined()
  })

  it('resets the input when the dialog is reopened', async () => {
    const wrapper = await mountModal()
    await wrapper.find('[data-testid="dola-import-text"]').setValue(cookie('a1'))

    await wrapper.setProps({ show: false })
    await wrapper.setProps({ show: true })
    await flushPromises()

    expect((wrapper.find('[data-testid="dola-import-text"]').element as HTMLTextAreaElement).value).toBe('')
  })
})
