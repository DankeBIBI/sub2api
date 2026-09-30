<template>
  <BaseDialog
    :show="show"
    :title="t('admin.accounts.dola.importTitle')"
    width="wide"
    close-on-click-outside
    @close="handleClose"
  >
    <form id="dola-import-form" class="space-y-4" @submit.prevent="handleImport">
      <!-- 说明：多条 = 多账号，语义与 image2api 的批量粘贴一致 -->
      <div class="rounded-lg bg-gray-50 p-3 text-xs text-gray-600 dark:bg-dark-700/60 dark:text-dark-300">
        {{ t('admin.accounts.dola.importHint') }}
      </div>

      <!-- 粘贴区 -->
      <div>
        <label for="dola-import-text" class="input-label">
          {{ t('admin.accounts.dola.importCookieLabel') }}
        </label>
        <textarea
          id="dola-import-text"
          v-model="rawText"
          data-testid="dola-import-text"
          rows="8"
          class="input font-mono text-xs"
          :placeholder="t('admin.accounts.dola.importCookiePlaceholder')"
        ></textarea>
      </div>

      <!-- 识别预览：让管理员在点导入前就看清解析成几个号 -->
      <div
        v-if="parsedItems.length"
        class="flex flex-wrap items-center gap-2 text-xs"
        data-testid="dola-import-preview"
      >
        <span class="text-emerald-600 dark:text-emerald-400">
          {{ t('admin.accounts.dola.detectedCount', { count: parsedItems.length }) }}
        </span>
        <span
          v-if="invalidItems.length"
          class="text-amber-600 dark:text-amber-400"
        >
          {{ t('admin.accounts.dola.invalidCount', { count: invalidItems.length }) }}
        </span>
      </div>

      <!-- 逐条预览：行号 ↔ 账号名 ↔ 脱敏 cookie 前缀，便于核对 -->
      <div
        v-if="parsedItems.length"
        class="max-h-48 overflow-auto rounded-lg border border-gray-200 dark:border-dark-700"
      >
        <table class="min-w-full text-xs">
          <thead
            class="sticky top-0 bg-gray-50 text-left text-gray-500 dark:bg-dark-800 dark:text-dark-400"
          >
            <tr>
              <th class="px-3 py-2 font-medium">#</th>
              <th class="px-3 py-2 font-medium">{{ t('admin.accounts.dola.nameLabel') }}</th>
              <th class="px-3 py-2 font-medium">{{ t('admin.accounts.dola.cookieLabel') }}</th>
            </tr>
          </thead>
          <tbody>
            <tr
              v-for="(item, idx) in parsedItems"
              :key="idx"
              class="border-t border-gray-100 dark:border-dark-700"
              :class="item.valid ? '' : 'bg-amber-50/60 dark:bg-amber-900/10'"
            >
              <td class="px-3 py-1.5 font-mono text-gray-400">{{ idx + 1 }}</td>
              <td class="whitespace-nowrap px-3 py-1.5 text-gray-700 dark:text-gray-300">
                {{ item.previewName }}
              </td>
              <td class="px-3 py-1.5 font-mono text-gray-500 dark:text-dark-400">
                <span v-if="item.valid">{{ item.preview }}</span>
                <span v-else class="text-amber-600 dark:text-amber-400">
                  {{ t('admin.accounts.dola.notDolaCookie') }}
                </span>
              </td>
            </tr>
          </tbody>
        </table>
      </div>

      <!-- 账号名模板 -->
      <div class="grid grid-cols-1 gap-4 sm:grid-cols-2">
        <div>
          <label for="dola-import-name" class="input-label">
            {{ t('admin.accounts.dola.namePrefixLabel') }}
          </label>
          <input
            id="dola-import-name"
            v-model.trim="form.namePrefix"
            data-testid="dola-import-name"
            type="text"
            class="input"
            :placeholder="t('admin.accounts.dola.namePrefixPlaceholder')"
          />
          <p class="input-hint">{{ t('admin.accounts.dola.namePrefixHint') }}</p>
        </div>

        <div>
          <label for="dola-import-region" class="input-label">
            {{ t('admin.accounts.dola.region') }}
          </label>
          <input
            id="dola-import-region"
            v-model.trim="form.region"
            data-testid="dola-import-region"
            type="text"
            class="input"
          />
          <p class="input-hint">{{ t('admin.accounts.dola.regionHint') }}</p>
        </div>
      </div>

      <!-- 账号级代理 -->
      <div>
        <label for="dola-import-proxy" class="input-label">
          {{ t('admin.accounts.dola.proxyUrl') }}
        </label>
        <input
          id="dola-import-proxy"
          v-model.trim="form.proxyUrl"
          data-testid="dola-import-proxy"
          type="text"
          class="input"
          :placeholder="t('admin.accounts.dola.proxyPlaceholder')"
        />
        <p class="input-hint">{{ t('admin.accounts.dola.proxyHint') }}</p>
      </div>

      <!-- 分组：这些账号统一进同一批分组 -->
      <GroupSelector
        v-model="form.groupIds"
        :groups="groups"
        platform="dola"
        data-testid="dola-import-groups"
      />
      <p v-if="!hasGroups" class="text-xs text-amber-600 dark:text-amber-400">
        {{ t('admin.accounts.dola.groupRequired') }}
      </p>

      <!-- 结果明细 -->
      <div
        v-if="importResult"
        class="space-y-2 rounded-lg border border-gray-200 p-3 dark:border-dark-700"
        data-testid="dola-import-result"
      >
        <div
          class="text-sm"
          :class="importResult.failed > 0 ? 'text-amber-600 dark:text-amber-400' : 'text-emerald-600 dark:text-emerald-400'"
        >
          {{ t('admin.accounts.dola.importSummary', importResult) }}
        </div>
        <ul class="max-h-40 space-y-1 overflow-auto text-xs">
          <li
            v-for="item in importResult.items"
            :key="item.index"
            class="flex items-start gap-2"
          >
            <Icon
              :name="item.success ? 'check' : 'x'"
              size="xs"
              class="mt-0.5 shrink-0"
              :class="item.success ? 'text-emerald-500' : 'text-red-500'"
            />
            <span class="min-w-0 flex-1 break-words">
              <span class="font-medium text-gray-700 dark:text-gray-300">
                {{ item.name || item.preview }}
              </span>
              <span v-if="!item.success" class="text-red-500 dark:text-red-400">
                — {{ item.error }}
              </span>
              <span
                v-else-if="item.risk_state === 'risk_controlled'"
                class="text-amber-600 dark:text-amber-400"
              >
                — {{ item.risk_note }}
              </span>
            </span>
          </li>
        </ul>
      </div>
    </form>

    <template #footer>
      <div class="flex justify-end gap-3">
        <button
          class="btn btn-secondary"
          type="button"
          :disabled="submitting"
          @click="handleClose"
        >
          {{ importResult ? t('common.close') : t('common.cancel') }}
        </button>
        <button
          v-if="!importResult"
          class="btn btn-primary"
          type="submit"
          form="dola-import-form"
          :disabled="Boolean(disabledReason)"
          :title="disabledReason"
          data-testid="dola-import-submit"
        >
          {{ submitting ? t('admin.accounts.dola.importing') : t('admin.accounts.dola.doImport') }}
        </button>
        <button
          v-else
          class="btn btn-primary"
          type="button"
          data-testid="dola-import-again"
          @click="resetResult"
        >
          {{ t('admin.accounts.dola.importAgain') }}
        </button>
      </div>
    </template>
  </BaseDialog>
</template>

<script setup lang="ts">
import { computed, reactive, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import BaseDialog from '@/components/common/BaseDialog.vue'
import GroupSelector from '@/components/common/GroupSelector.vue'
import Icon from '@/components/icons/Icon.vue'
import { importDolaCookie } from '@/api/admin/dola'
import { parseDolaCookieText, dolaCookiePreview } from '@/utils/dolaImport'
import type { AdminGroup } from '@/types'

/** 解析出的单条 cookie 预览 */
interface ParsedDolaItem {
  /** 原始 cookie 串 */
  raw: string
  /** 是否含 sessionid + sid_guard（dola cookie 的判定键） */
  valid: boolean
  /** 脱敏预览 */
  preview: string
  /** 按序号推算出的账号名，仅供预览 */
  previewName: string
}

interface Props {
  show: boolean
  groups: AdminGroup[]
}

const props = defineProps<Props>()
const emit = defineEmits<{
  close: []
  imported: []
}>()

const { t } = useI18n()

const rawText = ref('')
const submitting = ref(false)
const importResult = ref<Awaited<ReturnType<typeof importDolaCookie>> | null>(null)

const form = reactive({
  namePrefix: '',
  region: 'HK',
  proxyUrl: '',
  groupIds: [] as number[]
})

/** 名称模板，空则由后端兜底为 "Dola-N" */
const namePrefix = computed(() => form.namePrefix.trim() || 'Dola')

/** 解析粘贴内容；多条 cookie = 多个账号 */
const parsedItems = computed<ParsedDolaItem[]>(() =>
  parseDolaCookieText(rawText.value).map((raw, idx) => ({
    raw,
    valid: isDolaCookie(raw),
    preview: dolaCookiePreview(raw),
    previewName: `${namePrefix.value}-${idx + 1}`
  }))
)

const invalidItems = computed(() => parsedItems.value.filter((item) => !item.valid))

const validCount = computed(() => parsedItems.value.length - invalidItems.value.length)

/** 是否有可导入的有效 cookie */
const canImport = computed(() => !submitting.value && validCount.value > 0)

/** 是否已选分组：账号必须在分组内才会被调度，没分组建出来也用不了。 */
const hasGroups = computed(() => form.groupIds.length > 0)

/** 导入按钮的禁用原因；为空表示可点。 */
const disabledReason = computed(() => {
  if (submitting.value) {
    return t('admin.accounts.dola.importing')
  }
  if (validCount.value === 0) {
    return t('admin.accounts.dola.credentialsRequired')
  }
  if (!hasGroups.value) {
    return t('admin.accounts.dola.groupRequired')
  }

  return ''
})

/** 解析出一条 cookie 是否为 dola 登录态凭据。 */
function isDolaCookie(cookie: string): boolean {
  return /(^|;\s*)sessionid=/.test(cookie) && /(^|;\s*)sid_guard=/.test(cookie)
}

/** 清空结果，回到可再次导入的状态。 */
function resetResult(): void {
  importResult.value = null
}

/** 关闭弹窗并通知外层刷新。 */
function handleClose(): void {
  if (importResult.value) {
    emit('imported')
  }

  emit('close')
}

/** 提交导入：把有效 cookie 一次性发给后端逐条建号。 */
async function handleImport(): Promise<void> {
  if (!canImport.value || !hasGroups.value) {
    return
  }

  const cookies = parsedItems.value.filter((item) => item.valid).map((item) => item.raw)

  submitting.value = true

  try {
    importResult.value = await importDolaCookie({
      cookies,
      name_prefix: namePrefix.value,
      region: form.region.trim() || undefined,
      proxy_url: form.proxyUrl.trim() || undefined,
      group_ids: form.groupIds
    })
    rawText.value = ''
    emit('imported')
  } catch {
    importResult.value = null
  } finally {
    submitting.value = false
  }
}

// 弹窗重开时清空上一次的输入与结果。
watch(
  () => props.show,
  (visible) => {
    if (!visible) {
      return
    }

    rawText.value = ''
    importResult.value = null
    form.namePrefix = ''
    form.region = 'HK'
    form.proxyUrl = ''
    form.groupIds = []
  }
)
</script>
