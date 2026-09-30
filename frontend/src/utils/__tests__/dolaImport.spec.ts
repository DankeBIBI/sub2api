import { describe, expect, it } from 'vitest'
import {
  dolaCookiePreview,
  isDolaCookieText,
  parseDolaCookieText
} from '@/utils/dolaImport'

/** 构造一条合法的 dola cookie（只保证能过 sessionid + sid_guard 判定）。 */
function cookie(sessionid: string, sidGuard: string): string {
  return `sessionid=${sessionid}; sid_guard=${sidGuard}; sessionid_ss=${sessionid}_ss; passport_auth_status_ss=f588abc%2C; uid_tt_ss=u1; odin_tt=o1`
}

describe('parseDolaCookieText', () => {
  it('splits one cookie per line into multiple accounts', () => {
    const text = [cookie('a1', 'b1'), cookie('a2', 'b2'), cookie('a3', 'b3')].join('\n')
    const items = parseDolaCookieText(text)

    expect(items).toHaveLength(3)
    expect(items[0]).toContain('sessionid=a1')
    expect(items[2]).toContain('sessionid=a3')
  })

  it('returns a single item for a single line', () => {
    expect(parseDolaCookieText(cookie('a1', 'b1'))).toHaveLength(1)
  })

  it('returns an empty list for blank input', () => {
    expect(parseDolaCookieText('')).toEqual([])
    expect(parseDolaCookieText('   \n  ')).toEqual([])
  })

  it('skips blank lines between cookies', () => {
    const text = `\n${cookie('a1', 'b1')}\n\n${cookie('a2', 'b2')}\n`
    expect(parseDolaCookieText(text)).toHaveLength(2)
  })

  it('strips a leading "Cookie:" prefix (case-insensitive)', () => {
    const text = `Cookie: ${cookie('a1', 'b1')}\ncookie: ${cookie('a2', 'b2')}`
    const items = parseDolaCookieText(text)

    expect(items).toHaveLength(2)
    expect(items[0].startsWith('sessionid=')).toBe(true)
    expect(items[1].startsWith('sessionid=')).toBe(true)
  })

  it('collapses a cookie wrapped across multiple lines into one account', () => {
    // 浏览器复制整条请求头时，cookie 字段常被换行拆开。
    const text = 'sessionid=a1;\nsid_guard=b1;\nuid_tt_ss=u1'
    const items = parseDolaCookieText(text)

    expect(items).toHaveLength(1)
    expect(items[0]).toBe('sessionid=a1; sid_guard=b1; uid_tt_ss=u1')
  })

  it('joins a Chrome-exported cookie object array into one account', () => {
    const text = JSON.stringify([
      { name: 'sessionid', value: 'a1' },
      { name: 'sid_guard', value: 'b1' }
    ])

    expect(parseDolaCookieText(text)).toEqual(['sessionid=a1; sid_guard=b1'])
  })

  it('treats a JSON array of cookie wrappers as multiple accounts', () => {
    const text = JSON.stringify([
      { cookie: cookie('a1', 'b1') },
      { cookie: cookie('a2', 'b2') }
    ])
    const items = parseDolaCookieText(text)

    expect(items).toHaveLength(2)
    expect(items[1]).toContain('sessionid=a2')
  })

  it('unwraps a single JSON object with a cookie field', () => {
    const text = JSON.stringify({ cookie: cookie('a1', 'b1') })

    expect(parseDolaCookieText(text)).toHaveLength(1)
    expect(parseDolaCookieText(text)[0]).toContain('sid_guard=b1')
  })

  it('unwraps a JSON object with a cookies array', () => {
    const text = JSON.stringify({
      cookies: [
        { name: 'sessionid', value: 'a1' },
        { name: 'sid_guard', value: 'b1' }
      ]
    })

    expect(parseDolaCookieText(text)).toEqual(['sessionid=a1; sid_guard=b1'])
  })

  it('falls back to a single item when the text is neither JSON nor multiline', () => {
    const text = cookie('a1', 'b1')
    expect(parseDolaCookieText(text)).toEqual([text])
  })

  it('handles two accounts each wrapped across lines', () => {
    // 真实场景：管理员一次粘两个号，浏览器把每个号的 cookie 都折了行。
    const text = ['sessionid=a1;', 'sid_guard=b1;', 'sessionid=a2;', 'sid_guard=b2;'].join('\n')
    const items = parseDolaCookieText(text)

    expect(items).toHaveLength(2)
    expect(items[0]).toBe('sessionid=a1; sid_guard=b1')
    expect(items[1]).toBe('sessionid=a2; sid_guard=b2')
  })

  it('keeps every parsed item valid so nothing is silently half-split', () => {
    const text = [
      'sessionid=a1;',
      'sid_guard=b1;',
      'uid_tt_ss=u1',
      'sessionid=a2;',
      'sid_guard=b2;'
    ].join('\n')
    const items = parseDolaCookieText(text)

    expect(items).toHaveLength(2)
    expect(items.every((item) => isDolaCookieText(item))).toBe(true)
  })

  it('does not split a non-dola blob into fragments', () => {
    // 整段没有 sessionid 时不该按行切：否则一段无关文本会变成一堆废号。
    const text = ['__Secure-better-auth.session_token=abc', 'other=1'].join('\n')
    expect(parseDolaCookieText(text)).toHaveLength(1)
  })
  it('keeps the account order the same as the paste order', () => {
    const text = [cookie('a3', 'b3'), cookie('a1', 'b1'), cookie('a2', 'b2')].join('\n')
    const items = parseDolaCookieText(text)

    expect(items.map((item) => item.match(/sessionid=([^;]+)/)?.[1])).toEqual(['a3', 'a1', 'a2'])
  })

  it('treats a line without sessionid as a continuation of the previous account', () => {
    // 回归：一条合法 cookie 后面跟的杂项行没有 sessionid，
    // 只能算它的尾巴 —— 粘上去只多一个无害字段（dola 判定会照常通过），
    // 若让它独立成条，预览里会凭空多一行「不是 Dola Cookie」。
    const text = [cookie('a1', 'b1'), 'garbage=1'].join('\n')
    const items = parseDolaCookieText(text)

    expect(items).toHaveLength(1)
    expect(items[0]).toBe(`${cookie('a1', 'b1')}; garbage=1`)
    expect(isDolaCookieText(items[0])).toBe(true)
  })

  it('never drops a continuation field when merging lines', () => {
    // 粘续行不能丢字段：上游鉴权依赖 passport_auth_status_ss 等。
    const text = ['sessionid=a1;', 'sid_guard=b1;', 'passport_auth_status_ss=x%2Cy;'].join('\n')
    const items = parseDolaCookieText(text)

    expect(items).toHaveLength(1)
    expect(items[0]).toContain('passport_auth_status_ss')
  })

  it('still merges a real continuation line that only carries sid_guard', () => {
    const text = ['sessionid=a1;', 'sid_guard=b1;'].join('\n')
    const items = parseDolaCookieText(text)

    expect(items).toHaveLength(1)
    expect(isDolaCookieText(items[0])).toBe(true)
  })

  it('keeps a second account separate when both lines carry sessionid', () => {
    const text = ['sessionid=a1; sid_guard=b1;', 'sessionid=a2; sid_guard=b2;'].join('\n')
    expect(parseDolaCookieText(text)).toHaveLength(2)
  })
})

describe('isDolaCookieText', () => {
  it('accepts a cookie carrying both sessionid and sid_guard', () => {
    expect(isDolaCookieText(cookie('a1', 'b1'))).toBe(true)
  })

  it('rejects a cookie missing sid_guard', () => {
    expect(isDolaCookieText('sessionid=a1; uid_tt_ss=u1')).toBe(false)
  })

  it('rejects a non-dola credential (e.g. a better-auth session token)', () => {
    expect(isDolaCookieText('__Secure-better-auth.session_token=abc')).toBe(false)
  })

  it('accepts the keys regardless of field order and case', () => {
    expect(isDolaCookieText('sid_guard=b1; SESSIONID=a1')).toBe(true)
  })

  it('rejects blank input', () => {
    expect(isDolaCookieText('')).toBe(false)
  })

  it('does not match a key that only appears as a value suffix', () => {
    // `xsessionid=` 不是 `sessionid=`：避免把别的字段误判成 dola cookie。
    expect(isDolaCookieText('xsessionid=a1; sid_guard=b1')).toBe(false)
  })
})

describe('dolaCookiePreview', () => {
  it('shows the first field name and the cookie tail, hiding the middle', () => {
    const preview = dolaCookiePreview(cookie('a1', 'b1'))
    const value = cookie('a1', 'b1')

    expect(preview).toContain('sessionid')
    expect(preview).toContain(value.slice(-8))
    // 脱敏：不应把整条 cookie 原样透出。
    expect(preview).not.toContain('passport_auth_status_ss')
  })

  it('returns an empty string for blank input', () => {
    expect(dolaCookiePreview('')).toBe('')
    expect(dolaCookiePreview('   ')).toBe('')
  })
})
