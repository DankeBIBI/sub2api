import { baseCompile } from '@intlify/message-compiler'
import { describe, expect, it } from 'vitest'

import en from '../locales/en'
import zh from '../locales/zh'

/**
 * 编译通过不等于渲染正确。
 *
 * localesMessageCompile.spec.ts 只用 baseCompile 断言「不报错」；它管不到
 * 转义写完之后用户实际看到什么。本测试进一步把 AST 还原成可见文本，验证
 * 内嵌的 JSON 示例原样显示，既没被占位符吞掉，也没把转义定界符泄漏出去。
 *
 * 这里不用 createI18n().t()：测试环境解析到的是 vue-i18n 的 runtime-only 构建
 * （不含 message compiler），t() 会原样返回 key，什么也测不到。
 */

// 实测自 @intlify/message-compiler 9.x 的输出：baseCompile 返回 {ast, code, map}，
// 真正的树在 ast 上，ast.body 是容器节点，文本在 ast.body.items 里。
// 节点类型取值也是实测得来（见本文件末尾的 AST 形状说明）。
const TEXT = 3
const LITERAL = 9

type AnyNode = { type: number; value?: unknown; items?: AnyNode[]; body?: AnyNode }

/** 取子节点：根节点上挂在 body 下，body 才是装 items 的容器。 */
function itemsOf(node: AnyNode): AnyNode[] {
  return node.items ?? node.body?.items ?? []
}

/** 把消息 AST 还原成用户可见文本。 */
function renderNode(node: AnyNode): string {
  if (node.type === TEXT || node.type === LITERAL) return String(node.value ?? '')
  const children = itemsOf(node)
  return children.length ? children.map(renderNode).join('') : ''
}

function compile(source: string) {
  return baseCompile(source, { onError: (e) => { throw e } }).ast as unknown as AnyNode
}

function lookup(locale: 'zh' | 'en', key: string): string {
  let node: unknown = locale === 'zh' ? zh : en
  for (const segment of key.split('.')) {
    node = (node as Record<string, unknown>)?.[segment]
  }
  if (typeof node !== 'string') throw new Error(`文案不存在: ${locale}.${key}`)
  return node
}

const KEY = 'admin.settings.payment.field_productsHint'

describe('field_productsHint 内嵌 JSON 示例按字面量渲染', () => {
  it.each(['zh', 'en'] as const)('%s 花括号原样可见，且无转义定界符残留', (locale) => {
    const out = renderNode(compile(lookup(locale, KEY)))

    // 关键：JSON 示例原样出现在用户可见文案里。
    expect(out).toContain('{"500":"')
    expect(out).toContain('"}')
    // vue-i18n 的字面量定界符不能泄漏到界面。
    expect(out).not.toContain("{'")
    expect(out).not.toContain("'}")
  })

  it.each(['zh', 'en'] as const)('%s 的 JSON 示例落在 LITERAL 节点而非插值', (locale) => {
    const ast = compile(lookup(locale, KEY))
    const literals = itemsOf(ast).filter((n) => n.type === LITERAL).map((n) => String(n.value))

    expect(literals.some((v) => v.includes('"500"')), 'JSON 示例未按字面量编译').toBe(true)
  })

  it('对照：未转义的裸花括号会被编译器拒绝（原始 bug 的成因）', () => {
    // 这条断言是为了证明上面的转义是必要的，而不是多此一举。
    expect(() => baseCompile('示例 {"500":"x"} 结束', { onError: (e) => { throw e } })).toThrow(
      /Invalid token in placeholder/,
    )
    expect(() => baseCompile('示例 {\'{"500":"x"}\'} 结束', { onError: (e) => { throw e } })).not.toThrow()
  })

  it('中英文都保留完整上下文，没有被占位符截断', () => {
    const zhOut = renderNode(compile(lookup('zh', KEY)))
    expect(zhOut.startsWith('JSON 映射')).toBe(true)
    expect(zhOut).toContain('道具管理')
    expect(zhOut).toContain('道具单价由微信后台固定')
    expect(zhOut.trimEnd().endsWith('道具价格。')).toBe(true)

    const enOut = renderNode(compile(lookup('en', KEY)))
    expect(enOut.startsWith('JSON map')).toBe(true)
    expect(enOut).toContain('product ID')
    expect(enOut.trimEnd().endsWith('must be 0.')).toBe(true)
  })
})
