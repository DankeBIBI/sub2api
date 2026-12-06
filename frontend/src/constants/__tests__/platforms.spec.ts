import { describe, expect, it } from 'vitest'
import { CONCRETE_PLATFORM_OPTIONS, GROUP_PLATFORM_OPTIONS } from '@/constants/platforms'

/**
 * 具体的账号平台全集，故意独立于 @/constants/platforms 手写。
 *
 * 写成常量而不是从源推导，是为了让它仍然是一条**漂移守卫**：源里新增平台却忘了
 * 同步这里时，toEqual 会以「源比期望多一项」的形式失败。改成从源推导就退化成
 * 恒真断言，平台漏进某个选择器也再没人拦得住。
 *
 * 顺序同样是断言的一部分：下拉框的展示顺序跟着这里走。
 */
const concretePlatforms = [
  'anthropic',
  'openai',
  'gemini',
  'antigravity',
  'grok',
  'kimi',
  'zhipu',
  'deepseek',
  'dola'
]

describe('platform option catalogs', () => {
  it('exposes every concrete account platform', () => {
    expect(CONCRETE_PLATFORM_OPTIONS.map((option) => option.value)).toEqual(concretePlatforms)
  })

  it('adds composite for group-backed filters', () => {
    expect(GROUP_PLATFORM_OPTIONS.map((option) => option.value)).toEqual([
      ...concretePlatforms,
      'composite'
    ])
  })

  it('keeps every option labelled and free of duplicates', () => {
    const values = CONCRETE_PLATFORM_OPTIONS.map((option) => option.value)
    expect(new Set(values).size).toBe(values.length)

    for (const option of CONCRETE_PLATFORM_OPTIONS) {
      expect(option.label.trim(), `platform ${option.value} 缺少标签`).not.toBe('')
    }
  })
})
