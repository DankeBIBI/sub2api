/**
 * Dola 账号批量导入的解析工具。
 *
 * 语义对齐 image2api 的「导入账号」：管理员把 N 个号的 cookie 一次粘进来，
 * 服务端逐条独立成号 —— 一条坏的不影响其他条。
 *
 * 需要覆盖的粘贴形态（管理员真实会这么粘）：
 *   1. 一行一条 `k=v; k=v; ...`（最常见）
 *   2. 多行一条 cookie（浏览器复制整条请求头时字段会被换行拆开）
 *   3. JSON 数组 `[{name,value}, ...]`（Chrome 扩展导出）
 *   4. JSON 对象 `{ "cookie": "..." }` / `{ "cookies": [...] }`
 *   5. 每条前面带 `Cookie: ` 前缀
 */

/** 一条 cookie 里必须出现的判定键：sessionid + sid_guard。 */
const DOLA_REQUIRED_KEYS = ['sessionid', 'sid_guard'] as const

/**
 * 解析粘贴文本，返回逐条 cookie 串。
 *
 * 顺序：JSON → 按行拆 → 多行合并兜底。
 * 返回的每一项都应是「一条账号的完整 cookie」，顺序与粘贴顺序一致。
 */
export function parseDolaCookieText(text: string): string[] {
  const raw = (text || '').trim()
  if (!raw) {
    return []
  }

  const fromJson = parseJsonCookies(raw)
  if (fromJson.length > 0) {
    return fromJson
  }

  // 先剥 `Cookie: ` 前缀再切行：否则首行是 `Cookie: sessionid=...`，
  // 判「是不是新账号起点」时会认不出 sessionid 而把两条并成一条。
  const lines = splitCookieLines(raw)
  if (lines.length > 0) {
    return lines
  }

  return [normalizeSingleCookie(raw)].filter(Boolean)
}

/**
 * 生成 cookie 的脱敏预览：首字段名 + 尾若干字符。
 *
 * 用途：批量导入后核对「哪一行成了哪个号」，避免把号配错。
 */
export function dolaCookiePreview(cookie: string): string {
  const value = (cookie || '').trim()
  if (!value) {
    return ''
  }

  const first = value.includes(';') ? value.slice(0, value.indexOf(';')) : value
  const name = first.includes('=') ? first.slice(0, first.indexOf('=')).trim() : ''
  if (!name) {
    return '…'
  }

  return `${name}…${tailOf(value, 8)}`
}

/** 判断一条 cookie 是否含 dola 登录态的判定键。 */
export function isDolaCookieText(cookie: string): boolean {
  const value = (cookie || '').trim()
  if (!value) {
    return false
  }

  return DOLA_REQUIRED_KEYS.every((key) => hasCookieKey(value, key))
}

/** 判断 cookie 串里是否存在某个键（不依赖字段顺序，忽略大小写）。 */
function hasCookieKey(cookie: string, key: string): boolean {
  const pattern = new RegExp(`(^|;\\s*)${key}\\s*=`, 'i')
  return pattern.test(cookie)
}

/** 取字符串尾部若干字符。 */
function tailOf(value: string, size: number): string {
  const runes = Array.from(value)
  if (runes.length <= size) {
    return value
  }

  return runes.slice(runes.length - size).join('')
}

/** 解析 JSON 形态的粘贴内容；不是 JSON 或解析不出 cookie 时返回空数组。 */
function parseJsonCookies(raw: string): string[] {
  if (!raw.startsWith('[') && !raw.startsWith('{')) {
    return []
  }

  let parsed: unknown
  try {
    parsed = JSON.parse(raw)
  } catch {
    return []
  }

  if (Array.isArray(parsed)) {
    // 两种数组形态要分开：
    //   a) [{name,value}, ...]  →  一整条 cookie（一个浏览器导出的 cookie 集合）
    //   b) [{cookie}, {cookie}] →  多条账号，每项一条
    const isCookieObjectArray = parsed.every(
      (item) => isRecord(item) && 'name' in item && 'value' in item
    )
    if (isCookieObjectArray) {
      const joined = joinCookieObjects(parsed)
      return joined ? [joined] : []
    }

    return parsed.map((item) => normalizeSingleCookie(cookieFromValue(item))).filter(Boolean)
  }

  if (isRecord(parsed)) {
    const single = cookieFromValue(parsed)
    return single ? [normalizeSingleCookie(single)] : []
  }

  return []
}

/** 从任意 JSON 值里取出 cookie 串（支持 string / {name,value}[] / {cookie} / {cookies}）。 */
function cookieFromValue(value: unknown): string {
  if (typeof value === 'string') {
    return value
  }

  if (Array.isArray(value)) {
    return joinCookieObjects(value)
  }

  if (isRecord(value)) {
    if (Array.isArray(value.cookies)) {
      return joinCookieObjects(value.cookies)
    }
    if (typeof value.cookie === 'string') {
      return value.cookie
    }
    if (typeof value.value === 'string') {
      return value.value
    }
  }

  return ''
}

/** 把 `[{name,value}]` 拼成一条 `k=v; k=v`。 */
function joinCookieObjects(items: unknown[]): string {
  const parts: string[] = []
  for (const item of items) {
    if (!isRecord(item)) {
      continue
    }
    const name = typeof item.name === 'string' ? item.name.trim() : ''
    if (name) {
      parts.push(`${name}=${typeof item.value === 'string' ? item.value : ''}`)
    }
  }

  return parts.join('; ')
}

/**
 * 按行拆 cookie。
 *
 * 关键：区分「多行一条」和「一行多条」。浏览器复制整条请求头时，
 * cookie 字段会被换行截断（`sessionid=a1;` 换行接 `sid_guard=b1;`），
 * 若按行硬拆会把一个号劈成几个废号。
 *
 * 判据只用一条硬特征：**每条 dola cookie 必含 `sessionid`**。
 *   - 含 `sessionid` → 一条新账号的开头，不粘上一条
 *   - 不含 `sessionid` → 只能是上一条的尾巴，并入最后一条
 *
 * 为什么不用「分号收尾」当截断信号：一行完整的 cookie 本身就不以
 * 分号结尾，用它判断会把「完整 cookie + 下一行」误判成折行续接。
 *
 * 为什么不让噪声行独立成条：`garbage=1` 这种行粘到上一条尾部只是多了
 * 一个无害字段（导入时由 dola 判定拦下）；若让它独立成条，反而会在
 * 预览里凭空多出一行「不是 Dola Cookie」，干扰管理员核对。
 */
function splitCookieLines(raw: string): string[] {
  // 先切行：前缀剥离要在切行后立刻做，判「是不是新账号起点」依赖
  // sessionid 键，否则首行的 `Cookie: ` 会把第一条误判成续行。
  const lines: string[] = []
  for (const rawLine of raw.split(/\r?\n/)) {
    const normalized = normalizeSingleCookie(rawLine)
    if (normalized) {
      lines.push(normalized)
    }
  }

  // 全段都没有 sessionid → 不按行拆，整段当一条处理。
  if (!lines.some((line) => hasCookieKey(line, DOLA_REQUIRED_KEYS[0]))) {
    return []
  }

  const out: string[] = []
  for (const line of lines) {
    // 续行：不含 sessionid，只能是上一条的尾巴。
    if (out.length > 0 && !hasCookieKey(line, DOLA_REQUIRED_KEYS[0])) {
      out[out.length - 1] = `${out[out.length - 1]}; ${line}`

      continue
    }

    out.push(line)
  }

  return out
}

/**
 * 归一化单条 cookie：去 `Cookie:` 前缀、去首尾引号、折叠换行为 `; `。
 */
function normalizeSingleCookie(raw: string): string {
  let value = (raw || '').trim()
  if (!value) {
    return ''
  }

  const colon = value.indexOf(':')
  if (colon > 0 && colon < 12 && value.slice(0, colon).trim().toLowerCase() === 'cookie') {
    value = value.slice(colon + 1)
  }

  value = value.replace(/^["']|["']$/g, '').trim()
  value = value.replace(/\r\n|\n|\r/g, '; ')
  value = value.replace(/\s*;\s*/g, '; ').trim()

  return value.replace(/;\s*$/, '').trim()
}

/** 判断是否为普通对象（非 null、非数组）。 */
function isRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === 'object' && value !== null && !Array.isArray(value)
}
