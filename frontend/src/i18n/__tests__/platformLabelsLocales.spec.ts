import { describe, expect, it } from 'vitest'

import { CONCRETE_PLATFORM_OPTIONS } from '@/constants/platforms'

import en from '../locales/en/admin/accounts'
import zh from '../locales/zh/admin/accounts'

/**
 * 平台下拉的展示名必须在 zh / en 两份语言包里都有 key。
 *
 * 背景：dola 上线时只往 constants/platforms.ts 加了枚举，两份语言包都没补
 * `platforms.dola`。vue-i18n 找不到 key 就静默回退，结果账号列表里 Dola 账号的
 * 「平台」列渲染成了邻近平台名（观察到 Gemini），控制台刷
 * `[intlify] Not found 'admin.groups.platforms.dola'`。功能不报错、页面不白屏，
 * 只有肉眼能看出来 —— 所以用测试钉死。
 *
 * 这里刻意从 CONCRETE_PLATFORM_OPTIONS 推导期望集合：从平台目录出发，
 * 新增平台漏翻语言包时立即失败。反向写法（手写平台清单再逐一断言 key 存在）
 * 会在下次新增平台时静默放过新平台。
 */
describe('platform display labels', () => {
  const platforms = CONCRETE_PLATFORM_OPTIONS.map((option) => option.value)

  it('covers every concrete platform in zh', () => {
    for (const platform of platforms) {
      expect(zh.accounts.platforms, `zh 缺少平台 ${platform} 的翻译`).toHaveProperty(platform)
    }
  })

  it('covers every concrete platform in en', () => {
    for (const platform of platforms) {
      expect(en.accounts.platforms, `en 缺少平台 ${platform} 的翻译`).toHaveProperty(platform)
    }
  })

  it('keeps zh and en platform keys in sync', () => {
    expect(Object.keys(zh.accounts.platforms).sort()).toEqual(Object.keys(en.accounts.platforms).sort())
  })

  it('labels every platform with a non-empty string', () => {
    for (const platform of platforms) {
      expect(zh.accounts.platforms[platform as keyof typeof zh.accounts.platforms], `zh 的 ${platform} 标签为空`)
        .toBeTypeOf('string')
      expect(zh.accounts.platforms[platform as keyof typeof zh.accounts.platforms], `zh 的 ${platform} 标签为空`)
        .not.toBe('')
      expect(en.accounts.platforms[platform as keyof typeof en.accounts.platforms], `en 的 ${platform} 标签为空`)
        .not.toBe('')
    }
  })

  it('keeps dola labelled as Dola in both locales', () => {
    // dola 单独钉一条：它是唯一一个上游不是 OpenAI/Anthropic 血统的平台，
    // 品牌名不能被翻译成「豆包」之类，否则账号列表里出现两种叫法。
    expect(zh.accounts.platforms.dola).toBe('Dola')
    expect(en.accounts.platforms.dola).toBe('Dola')
  })
})
