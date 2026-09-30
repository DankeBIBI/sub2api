<template>
  <!--
    Dola 每日出片额度标记。

    上游对单个 cookie 的每日出片条数是硬上限（seedance 2.0=4、2.5=2）。
    用尽后后端会跳过该 cookie 并打上标记，次日 UTC 00:00 统计自然归零。

    只在 dola 平台渲染；非 dola 账号输出空节点，不占布局。
  -->
  <div
    v-if="visible"
    class="flex flex-col items-start gap-0.5"
    :class="exhausted ? 'text-amber-600 dark:text-amber-400' : 'text-gray-500 dark:text-gray-400'"
  >
    <span
      class="inline-flex items-center gap-1 rounded px-1.5 py-0.5 text-[10px] font-medium"
      :class="exhausted ? 'bg-amber-100 dark:bg-amber-900/30' : 'bg-gray-100 dark:bg-dark-700'"
      :title="tooltip"
      data-testid="dola-quota-badge"
    >
      <Icon name="play" size="xs" />
      {{ badgeText }}
    </span>
    <span v-if="exhausted" class="text-[10px] leading-4" data-testid="dola-quota-exhausted">
      {{ t('admin.accounts.dola.quotaExhausted') }}
    </span>
  </div>
</template>

<script setup lang="ts">
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import Icon from '@/components/icons/Icon.vue'
import type { Account } from '@/types'

/** 卡片入参 */
interface Props {
  account: Account
}

const props = defineProps<Props>()

const { t } = useI18n()

/** 是否为 dola 账号：只有 dola 才有每日出片额度概念 */
const isDola = computed(() => props.account.platform === 'dola')

/** 当日已用次数（按上游模型键） */
const usedMap = computed<Record<string, number>>(() => {
  const raw = props.account.extra?.dola_quota_used
  return raw && typeof raw === 'object' ? (raw as Record<string, number>) : {}
})

/** 每日上限（按上游模型键） */
const limitMap = computed<Record<string, number>>(() => {
  const raw = props.account.extra?.dola_quota_limits
  return raw && typeof raw === 'object' ? (raw as Record<string, number>) : {}
})

/** 当日是否已用尽：后端已算好，直接读，不在前端重复判定 */
const exhausted = computed(() => props.account.extra?.dola_quota_exhausted === true)

/** 统计日期，用于 tooltip */
const quotaDay = computed(() => props.account.extra?.dola_quota_day || '')

/** 是否展示：dola 账号且后端已回写过额度数据 */
const visible = computed(() => isDola.value && Object.keys(limitMap.value).length > 0)

/**
 * 徽标文案。
 *
 * 单模型时直接显示「2/4」；多模型时显示合计「5/6」——
 * 两个模型额度独立，用合计会误导，改成在 tooltip 里逐项列明。
 */
const badgeText = computed(() => {
  const models = Object.keys(limitMap.value)
  if (models.length === 1) {
    const model = models[0]
    return `${usedMap.value[model] ?? 0}/${limitMap.value[model]}`
  }

  const used = models.reduce((sum, model) => sum + (usedMap.value[model] ?? 0), 0)
  const limit = models.reduce((sum, model) => sum + (limitMap.value[model] ?? 0), 0)
  return `${used}/${limit}`
})

/** tooltip：逐模型列明 + 用尽时说明恢复时间 */
const tooltip = computed(() => {
  const lines = Object.keys(limitMap.value).map(
    (model) => `${model}: ${usedMap.value[model] ?? 0}/${limitMap.value[model]}`
  )
  lines.push(t('admin.accounts.dola.quotaResetsAtUtcMidnight'))
  if (quotaDay.value) {
    lines.push(`${t('admin.accounts.dola.quotaDay')}: ${quotaDay.value}`)
  }

  return lines.join('\n')
})
</script>
