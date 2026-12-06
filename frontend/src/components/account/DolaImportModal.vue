<template>
  <BaseDialog
    :show="show"
    :title="t('admin.accounts.dola.importTitle')"
    width="wide"
    close-on-click-outside
    @close="handleClose"
  >
    <form id="dola-import-form" class="space-y-4" @submit.prevent="handleImport">
      <!-- 形态对齐 image2api：管理员只贴 cookie，其余全部服务端自动决定 -->
      <div class="rounded-lg bg-gray-50 p-3 text-xs text-gray-600 dark:bg-dark-700/60 dark:text-dark-300">
        {{ t('admin.accounts.dola.importHint') }}
      </div>

      <!-- 唯一的输入项：Cookie -->
      <div>
        <label for="dola-import-text" class="input-label">
          {{ t('admin.accounts.dola.cookie') }}
        </label>
        <textarea
          id="dola-import-text"
          v-model="rawText"
          data-testid="dola-import-text"
          rows="10"
          class="input font-mono text-xs"
          :placeholder="t('admin.accounts.dola.importCookiePlaceholder')"
        ></textarea>
        <p class="input-hint">{{ t('admin.accounts.dola.importCookieHint') }}</p>
      </div>

      <!-- 识别结果：让管理员在点导入前就看清会建出几个号 -->
      <div
        v-if="parsedItems.length"
        class="flex flex-wrap items-center gap-2 text-xs"
        data-testid="dola-import-preview"
      >
        <span class="text-emerald-600 dark:text-emerald-400">
          {{ t('admin.accounts.dola.detectedCount', { count: validCount }) }}
        </span>
        <span v-if="invalidCount" class="text-amber-600 dark:text-amber-400">
          {{ t('admin.accounts.dola.invalidCount', { count: invalidCount }) }}
        </span>
      </div>

      <!-- 逐条预览：行号 ↔ 脱敏 Cookie，便于核对哪个号是哪一行 -->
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

      <!-- 服务端自动决定的事项：只做告知，不让管理员填 -->
      <dl
        v-if="validCount"
        class="space-y-1 rounded-lg bg-gray-50 p-3 text-xs text-gray-500 dark:bg-dark-700/60 dark:text-dark-400"
        data-testid="dola-import-auto"
      >
        <div class="flex gap-2">
          <dt class="shrink-0 font-medium">{{ t('admin.accounts.dola.autoNameLabel') }}</dt>
          <dd>Dola-1 … Dola-{{ validCount }}</dd>
        </div>
        <div class="flex gap-2">
          <dt class="shrink-0 font-medium">{{ t('admin.accounts.dola.autoRegionLabel') }}</dt>
          <dd>HK</dd>
        </div>
        <div class="flex gap-2">
          <dt class="shrink-0 font-medium">{{ t('admin.accounts.dola.autoGroupLabel') }}</dt>
          <dd>{{ t('admin.accounts.dola.autoGroupHint') }}</dd>
        </div>
        <div class="flex gap-2">
          <dt class="shrink-0 font-medium">{{ t('admin.accounts.dola.autoDeviceLabel') }}</dt>
          <dd>{{ t('admin.accounts.dola.autoDeviceHint') }}</dd>
        </div>
      </dl>

      <!-- 结果明细 -->
      <div
        v-if="importResult"
        class="space-y-2 rounded-lg border border-gray-200 p-3 dark:border-dark-700"
        data-testid="dola-import-result"
      >
        <div
          class="text-sm"
          :class="
            importResult.failed > 0
              ? 'text-amber-600 dark:text-amber-400'
              : 'text-emerald-600 dark:text-emerald-400'
          "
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
        <p v-if="importResult.group_name" class="text-xs text-gray-500 dark:text-dark-400">
          {{ importResult.group_name }}
        </p>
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
          :disabled="validCount === 0"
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
import { computed, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import BaseDialog from '@/components/common/BaseDialog.vue'
import Icon from '@/components/icons/Icon.vue'
import { importDolaCookie } from '@/api/admin/dola'
import { parseDolaCookieText, dolaCookiePreview } from '@/utils/dolaImport'

/** 解析出的单条 cookie 预览 */
interface ParsedDolaItem {
  /** 原始 cookie 串 */
  raw: string
  /** 是否含 sessionid + sid_guard（dola cookie 的判定键） */
  valid: boolean
  /** 脱敏预览 */
  preview: string
}

interface Props {
  show: boolean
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

/** 解析粘贴内容；多条 cookie = 多个账号 */
const parsedItems = computed<ParsedDolaItem[]>(() =>
  parseDolaCookieText(rawText.value).map((raw) => ({
    raw,
    valid: isDolaCookie(raw),
    preview: dolaCookiePreview(raw)
  }))
)

/** 合法条数（会被真正创建的账号数） */
const validCount = computed(() => parsedItems.value.filter((item) => item.valid).length)

/** 非法条数（缺 sessionid / sid_guard，会被跳过） */
const invalidCount = computed(() => parsedItems.value.length - validCount.value)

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

/**
 * 提交导入：把所有合法 cookie 一次性发给后端。
 *
 * 只传 cookie —— 名字、区域、代理、分组、设备指纹全部由服务端决定，
 * 与 image2api 的「只贴 cookie」形态一致。
 */
async function handleImport(): Promise<void> {
  if (submitting.value || validCount.value === 0) {
    return
  }

  const cookies = parsedItems.value.filter((item) => item.valid).map((item) => item.raw)

  submitting.value = true

  try {
    importResult.value = await importDolaCookie({ cookies })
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
  }
)
</script>
