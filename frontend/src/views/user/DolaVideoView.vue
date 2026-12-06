<template>
  <AppLayout>
    <div class="mx-auto max-w-5xl space-y-6">
      <!-- 页面头 -->
      <div>
        <h1 class="text-2xl font-bold text-gray-900 dark:text-white">
          {{ t('dolaVideo.title') }}
        </h1>
        <p class="mt-1 text-sm text-gray-500 dark:text-gray-400">
          {{ t('dolaVideo.description') }}
        </p>
      </div>

      <!-- 提交表单 -->
      <div class="card">
        <div class="space-y-4 p-6">
          <p
            v-if="!loadingKeys && dolaApiKeys.length === 0"
            class="rounded-lg bg-amber-50 px-3 py-2 text-sm text-amber-700 dark:bg-amber-900/20 dark:text-amber-400"
            data-testid="dola-no-key-hint"
          >
            {{ t('dolaVideo.form.noDolaKey') }}
          </p>

          <div class="grid gap-4 sm:grid-cols-2">
            <!-- 提交密钥 -->
            <div>
              <label class="input-label" for="dola-api-key">
                {{ t('dolaVideo.form.apiKey') }}
              </label>
              <Select
                id="dola-api-key"
                v-model="form.apiKeyId"
                :options="apiKeyOptions"
                :disabled="submitting"
                data-testid="dola-api-key"
              />
            </div>

            <!-- 模型 -->
            <div>
              <label class="input-label" for="dola-model">
                {{ t('dolaVideo.form.model') }}
              </label>
              <Select
                id="dola-model"
                v-model="form.model"
                :options="modelOptions"
                :disabled="submitting"
                @change="onModelChange"
              />
            </div>
          </div>

          <!-- 提示词 -->
          <TextArea
            v-model="form.prompt"
            :label="t('dolaVideo.form.prompt')"
            :placeholder="t('dolaVideo.form.prompt')"
            :rows="4"
            :disabled="submitting"
            data-testid="dola-prompt"
          />

          <!-- 画幅 + 时长 -->
          <div class="grid gap-4 sm:grid-cols-2">
            <div>
              <label class="input-label" for="dola-ratio">
                {{ t('dolaVideo.form.ratio') }}
              </label>
              <div class="flex flex-wrap gap-2" role="group" :aria-label="t('dolaVideo.form.ratio')">
                <button
                  v-for="ratio in currentTier?.ratios ?? []"
                  :key="ratio"
                  type="button"
                  class="rounded-lg border px-3 py-1.5 text-sm transition-colors focus:outline-none focus-visible:ring-2 focus-visible:ring-primary-500/30"
                  :class="
                    form.ratio === ratio
                      ? 'border-primary-500 bg-primary-50 text-primary-700 dark:bg-primary-900/20 dark:text-primary-300'
                      : 'border-gray-200 text-gray-600 hover:border-gray-300 dark:border-dark-700 dark:text-gray-300'
                  "
                  :disabled="submitting"
                  :data-testid="`dola-ratio-${ratio}`"
                  @click="form.ratio = ratio"
                >
                  {{ ratio }}
                </button>
              </div>
            </div>

            <div>
              <label class="input-label" for="dola-duration">
                {{ t('dolaVideo.form.duration') }}
              </label>
              <div class="flex flex-wrap gap-2" role="group" :aria-label="t('dolaVideo.form.duration')">
                <button
                  v-for="seconds in currentTier?.durations ?? []"
                  :key="seconds"
                  type="button"
                  class="rounded-lg border px-3 py-1.5 text-sm transition-colors focus:outline-none focus-visible:ring-2 focus-visible:ring-primary-500/30"
                  :class="
                    form.seconds === seconds
                      ? 'border-primary-500 bg-primary-50 text-primary-700 dark:bg-primary-900/20 dark:text-primary-300'
                      : 'border-gray-200 text-gray-600 hover:border-gray-300 dark:border-dark-700 dark:text-gray-300'
                  "
                  :disabled="submitting"
                  :data-testid="`dola-duration-${seconds}`"
                  @click="form.seconds = seconds"
                >
                  {{ t('dolaVideo.form.secondsUnit', { n: seconds }) }}
                </button>
              </div>
            </div>
          </div>

          <p class="text-xs text-gray-500 dark:text-gray-400">
            {{ t('dolaVideo.notice') }}
          </p>

          <div class="flex justify-end">
            <button
              type="button"
              class="btn btn-primary inline-flex min-w-[140px] justify-center"
              :disabled="submitting || dolaApiKeys.length === 0"
              data-testid="dola-submit"
              @click="handleSubmit"
            >
              <Icon v-if="submitting" name="refresh" size="sm" class="mr-2 animate-spin" />
              {{ submitting ? t('dolaVideo.form.submitting') : t('dolaVideo.form.submit') }}
            </button>
          </div>
        </div>
      </div>

      <!-- 剩余容量：端点不可用时整个区块隐藏（优雅降级） -->
      <div
        v-if="capacity"
        class="flex flex-wrap items-center gap-x-4 gap-y-1 rounded-lg border border-gray-200 bg-white px-4 py-3 dark:border-dark-700 dark:bg-dark-800"
        data-testid="dola-capacity"
      >
        <span class="text-sm font-medium text-gray-700 dark:text-gray-300">
          {{ t('dolaVideo.capacity.title') }}
        </span>
        <span
          v-for="item in capacity.models"
          :key="item.model"
          class="text-sm text-gray-600 dark:text-gray-400"
          data-testid="dola-capacity-model"
        >
          {{ item.available
            ? t('dolaVideo.capacity.perModel', {
                model: item.model,
                remaining: item.remaining,
                limit: item.limit,
              })
            : t('dolaVideo.capacity.exhausted') }}
          <span v-if="item.used > 0" class="text-xs text-gray-500 dark:text-gray-400">
            {{ t('dolaVideo.capacity.used', { used: item.used }) }}
          </span>
        </span>
        <span
          v-if="capacity.max_inflight > 0"
          class="text-xs text-gray-500 dark:text-gray-400"
          data-testid="dola-capacity-inflight"
        >
          {{ t('dolaVideo.capacity.inFlight', {
            in_flight: capacity.in_flight,
            max_inflight: capacity.max_inflight,
          }) }}
        </span>
        <span class="text-xs text-gray-500 dark:text-gray-400">
          {{ t('dolaVideo.capacity.resetsAtUtcMidnight') }}
        </span>
        <span v-if="capacity.day" class="text-xs text-gray-500 dark:text-gray-400">
          {{ t('dolaVideo.capacity.quotaDay') }}: {{ capacity.day }}
        </span>
        <!-- 后端直出中文阻塞原因（含在飞闸门 / 额度用尽），可直接展示 -->
        <span
          v-if="capacity.submit_blocked"
          class="w-full text-xs text-amber-600 dark:text-amber-400"
          data-testid="dola-capacity-blocked"
        >
          {{ capacity.submit_blocked_reason || t('dolaVideo.capacity.blocked') }}
        </span>
      </div>

      <!-- 任务列表 -->
      <div class="card">
        <div
          class="flex flex-wrap items-center justify-between gap-3 border-b border-gray-100 px-6 py-4 dark:border-dark-700"
        >
          <h2 class="text-lg font-semibold text-gray-900 dark:text-white">
            {{ t('dolaVideo.list.title') }}
          </h2>
          <button
            type="button"
            class="btn btn-secondary btn-sm"
            :disabled="refreshing || tasks.length === 0"
            data-testid="dola-refresh"
            @click="refreshTasks()"
          >
            <Icon name="refresh" size="sm" class="mr-1.5" :class="refreshing ? 'animate-spin' : ''" />
            {{ refreshing ? t('dolaVideo.list.refreshing') : t('dolaVideo.list.refresh') }}
          </button>
        </div>

        <div class="p-6">
          <div
            v-if="tasks.length === 0"
            class="flex min-h-[180px] flex-col items-center justify-center py-6"
            data-testid="dola-empty"
          >
            <Icon name="sparkles" size="xl" class="mb-4 h-12 w-12 text-gray-400 dark:text-dark-500" />
            <p class="text-lg font-medium text-gray-900 dark:text-gray-100">
              {{ t('dolaVideo.list.empty') }}
            </p>
            <p class="mt-1 text-sm text-gray-500 dark:text-gray-400">
              {{ t('dolaVideo.list.emptyHint') }}
            </p>
          </div>

          <ul v-else class="space-y-3">
            <li
              v-for="task in tasks"
              :key="task.id"
              class="rounded-lg border border-gray-200 bg-white p-4 dark:border-dark-700 dark:bg-dark-900"
              :data-testid="`dola-task-${task.id}`"
            >
              <div class="flex flex-wrap items-start justify-between gap-3">
                <div class="min-w-0 flex-1">
                  <div class="flex flex-wrap items-center gap-2">
                    <span
                      class="inline-block rounded px-2 py-0.5 text-xs font-medium"
                      :class="statusClass(task.status)"
                      :data-testid="`dola-task-status-${task.id}`"
                    >
                      {{ statusLabel(task.status) }}
                    </span>
                    <span class="text-sm text-gray-700 dark:text-gray-300">{{ task.model }}</span>
                    <span v-if="task.size" class="text-xs text-gray-500 dark:text-gray-400">
                      {{ task.size }}
                    </span>
                    <span v-if="task.seconds" class="text-xs text-gray-500 dark:text-gray-400">
                      {{ t('dolaVideo.form.secondsUnit', { n: task.seconds }) }}
                    </span>
                  </div>

                  <p class="mt-2 whitespace-pre-wrap break-words text-sm text-gray-700 dark:text-gray-300">
                    {{ task.prompt }}
                  </p>

                  <p class="mt-1 text-xs text-gray-500 dark:text-gray-400">
                    {{ t('dolaVideo.list.elapsed') }}: {{ formatDolaElapsed(task.created, elapsedNow) }}
                  </p>

                  <p
                    v-if="task.status === 'failed' && task.errorMessage"
                    class="mt-2 rounded bg-red-50 px-2 py-1 text-xs text-red-700 dark:bg-red-900/20 dark:text-red-400"
                    :data-testid="`dola-task-error-${task.id}`"
                  >
                    {{ t('dolaVideo.list.statusFailed') }}: {{ task.errorMessage }}
                  </p>
                </div>

                <button
                  type="button"
                  class="btn btn-secondary btn-sm flex-shrink-0"
                  :title="t('dolaVideo.list.remove')"
                  @click="removeTask(task.id)"
                >
                  <Icon name="x" size="sm" />
                </button>
              </div>

              <!-- 成片 -->
              <div v-if="task.status === 'completed'" class="mt-4">
                <video
                  v-if="task.url"
                  :src="task.url"
                  controls
                  preload="metadata"
                  class="w-full max-w-md rounded-lg bg-black"
                  :data-testid="`dola-video-${task.id}`"
                  @error="onVideoError"
                ></video>
                <p v-else class="text-sm text-amber-600 dark:text-amber-400">
                  {{ t('dolaVideo.result.noUrl') }}
                </p>

                <button
                  type="button"
                  class="btn btn-secondary btn-sm mt-3"
                  :disabled="downloadingId === task.id"
                  @click="handleDownload(task)"
                >
                  <Icon
                    :name="downloadingId === task.id ? 'refresh' : 'download'"
                    size="sm"
                    class="mr-1.5"
                    :class="downloadingId === task.id ? 'animate-spin' : ''"
                  />
                  {{ downloadingId === task.id ? t('dolaVideo.result.downloading') : t('dolaVideo.result.download') }}
                </button>
              </div>
            </li>
          </ul>
        </div>
      </div>
    </div>
  </AppLayout>
</template>

<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, reactive, ref } from 'vue'
import { useI18n } from 'vue-i18n'

import AppLayout from '@/components/layout/AppLayout.vue'
import Icon from '@/components/icons/Icon.vue'
import Select from '@/components/common/Select.vue'
import TextArea from '@/components/common/TextArea.vue'
import { keysAPI } from '@/api/keys'
import {
  fetchDolaVideoCapacity,
  getDolaVideoContent,
  getDolaVideoTask,
  saveBlob,
  submitDolaVideo,
  type DolaVideoCapacity,
  type DolaVideoStatus,
} from '@/api/dolaVideo'
import { useAppStore } from '@/stores/app'
import { useAuthStore } from '@/stores/auth'
import { extractApiErrorMessage } from '@/utils/apiError'
import type { ApiKey } from '@/types'
import {
  DOLA_VIDEO_DEFAULT_MODEL,
  DOLA_VIDEO_MODEL_TIERS,
  dolaModelTier,
  dolaRatioToSize,
  formatDolaElapsed,
  isDolaTerminalStatus,
  mergeTask,
  readStoredTasks,
  writeStoredTasks,
  type DolaVideoLocalTask,
} from '@/utils/dolaVideo'

/**
 * 轮询间隔：10 秒。
 *
 * 依据：后端 dolaPollMinInterval = 6s（service/dola_video.go），小于 6s 的
 * 轮询只会拿到库里的旧快照，不会推进上游；同时 dola 出片要 2-3 分钟，
 * 10s 足以让用户感到"在动"，又不会把上游打成高频请求。
 */
const POLL_INTERVAL_MS = 10_000

const { t } = useI18n()
const appStore = useAppStore()
const authStore = useAuthStore()

const apiKeys = ref<ApiKey[]>([])
const loadingKeys = ref(false)
const submitting = ref(false)
const refreshing = ref(false)
const downloadingId = ref('')
/** 容量端点不可用（404 / 无权限 / 未开通）时恒为 null —— 对应区块整体隐藏。 */
const capacity = ref<DolaVideoCapacity | null>(null)
const tasks = ref<DolaVideoLocalTask[]>([])
/** 耗时基准：只在挂载/手动刷新时更新，不做秒级定时器。 */
const elapsedNow = ref(Date.now())

const form = reactive({
  apiKeyId: 0,
  model: DOLA_VIDEO_DEFAULT_MODEL,
  prompt: '',
  ratio: DOLA_VIDEO_MODEL_TIERS[0].ratios[0],
  seconds: DOLA_VIDEO_MODEL_TIERS[0].durations[0],
})

let pollTimer: ReturnType<typeof setInterval> | null = null

/** 当前的模型档位；模型被改坏时为 null，表单不再渲染档位选项。 */
const currentTier = computed(() => dolaModelTier(form.model))

/** 只有 dola 分组、且状态正常的密钥才能提交 dola 视频。 */
const dolaApiKeys = computed(() =>
  apiKeys.value.filter((key) => key.status === 'active' && key.group?.platform === 'dola'),
)

// Select 用严格相等匹配选中项，value 必须与 v-model 同为 number，否则回显为占位符。
const apiKeyOptions = computed(() =>
  dolaApiKeys.value.map((key) => ({
    value: key.id,
    label: key.name || `API Key #${key.id}`,
  })),
)

const modelOptions = computed(() =>
  DOLA_VIDEO_MODEL_TIERS.map((tier) => ({ value: tier.model, label: tier.model })),
)

const selectedKey = computed(
  () => dolaApiKeys.value.find((key) => key.id === form.apiKeyId) ?? null,
)

/** 找到某条任务对应的密钥（轮询/下载必须用提交时那把 key）。 */
function keyForTask(task: DolaVideoLocalTask): ApiKey | null {
  return apiKeys.value.find((key) => key.id === task.apiKeyId) ?? null
}

function persistTasks() {
  const userId = authStore.user?.id
  if (typeof userId === 'number') {
    writeStoredTasks(userId, tasks.value)
  }
}

/** 只在有未终结任务时轮询；全部终结就停掉定时器。 */
function syncPolling() {
  const hasActive = tasks.value.some((task) => !isDolaTerminalStatus(task.status))
  if (hasActive && !pollTimer) {
    pollTimer = setInterval(() => {
      void refreshTasks(true)
    }, POLL_INTERVAL_MS)
  } else if (!hasActive && pollTimer) {
    clearInterval(pollTimer)
    pollTimer = null
  }
}

async function loadApiKeys() {
  loadingKeys.value = true
  try {
    const response = await keysAPI.list(1, 100, { status: 'active', sort_by: 'created_at', sort_order: 'desc' })
    apiKeys.value = response.items || []
    if (!dolaApiKeys.value.some((key) => key.id === form.apiKeyId)) {
      form.apiKeyId = dolaApiKeys.value[0]?.id ?? 0
    }
  } catch (error) {
    appStore.showError(extractApiErrorMessage(error, t('dolaVideo.messages.loadKeysFailed')))
  } finally {
    loadingKeys.value = false
  }
}

/**
 * 拉取容量。
 *
 * 端点是 GET /v1/videos/dola/capacity（与 /v1/videos 同组、API Key 认证）。
 * 404（非 dola 分组）/ 403 / 5xx / 网络抖动一律降级为 null：
 * 不弹错误提示，直接隐藏容量区块 —— 额度查不到不等于不能生成。
 */
async function loadCapacity() {
  const key = selectedKey.value
  if (!key) {
    capacity.value = null
    return
  }
  try {
    capacity.value = await fetchDolaVideoCapacity(key.key)
  } catch {
    capacity.value = null
  }
}

/** 逐条刷新非终态任务；终态任务不再请求，节省调用。 */
async function refreshTasks(silent = false) {
  if (!silent) refreshing.value = true
  const userId = authStore.user?.id
  if (typeof userId === 'number' && tasks.value.length === 0) {
    tasks.value = readStoredTasks(userId)
  }

  const active = tasks.value.filter((task) => !isDolaTerminalStatus(task.status))
  await Promise.all(
    active.map(async (task) => {
      const key = keyForTask(task)
      if (!key) return
      try {
        const remote = await getDolaVideoTask(key.key, task.id)
        const index = tasks.value.findIndex((item) => item.id === task.id)
        if (index !== -1) {
          tasks.value[index] = mergeTask(tasks.value[index], remote)
        }
      } catch (error) {
        // 单条失败不影响其它任务；只提示一次，避免轮询把 toast 刷屏。
        if (!silent) {
          appStore.showError(extractApiErrorMessage(error, t('dolaVideo.messages.loadTasksFailed')))
        }
      }
    }),
  )

  elapsedNow.value = Date.now()
  persistTasks()
  syncPolling()
  if (!silent) refreshing.value = false
}

async function handleSubmit() {
  const key = selectedKey.value
  if (!key) {
    appStore.showError(t('dolaVideo.form.selectKey'))
    return
  }
  if (!form.model) {
    appStore.showError(t('dolaVideo.form.selectModel'))
    return
  }
  if (!form.ratio) {
    appStore.showError(t('dolaVideo.form.selectRatio'))
    return
  }
  if (!form.prompt.trim()) {
    appStore.showError(t('dolaVideo.form.promptRequired'))
    return
  }

  const size = dolaRatioToSize(form.ratio)
  if (!size) {
    appStore.showError(t('dolaVideo.form.selectRatio'))
    return
  }

  submitting.value = true
  try {
    const task = await submitDolaVideo(key.key, {
      model: form.model,
      prompt: form.prompt.trim(),
      size,
      seconds: form.seconds,
    })

    tasks.value = [
      {
        id: task.id,
        model: task.model || form.model,
        prompt: form.prompt.trim(),
        apiKeyId: key.id,
        created: task.created || Math.floor(Date.now() / 1000),
        status: task.status,
        size: task.size || size,
        seconds: task.seconds ?? form.seconds,
      },
      ...tasks.value,
    ]
    form.prompt = ''
    persistTasks()
    syncPolling()
    appStore.showSuccess(t('dolaVideo.messages.submitted'))
    void loadCapacity()
  } catch (error) {
    appStore.showError(extractApiErrorMessage(error, t('dolaVideo.messages.submitFailed')))
  } finally {
    submitting.value = false
  }
}

async function handleDownload(task: DolaVideoLocalTask) {
  const key = keyForTask(task)
  if (!key) return
  downloadingId.value = task.id
  try {
    const blob = await getDolaVideoContent(key.key, task.id)
    saveBlob(blob, `${task.model}-${task.id}.mp4`)
  } catch (error) {
    appStore.showError(extractApiErrorMessage(error, t('dolaVideo.messages.downloadFailed')))
  } finally {
    downloadingId.value = ''
  }
}

function onVideoError() {
  appStore.showWarning(t('dolaVideo.result.playFailed'))
}

function removeTask(id: string) {
  tasks.value = tasks.value.filter((task) => task.id !== id)
  persistTasks()
  syncPolling()
  appStore.showInfo(t('dolaVideo.list.removed'))
}

function onModelChange() {
  // 时长档位是按模型定的：切到只支持 5s 的 2.0 时必须把选中的 10s 收回来。
  const tier = currentTier.value
  if (!tier) return
  if (!tier.durations.includes(form.seconds)) {
    form.seconds = tier.durations[0]
  }
  if (!tier.ratios.includes(form.ratio)) {
    form.ratio = tier.ratios[0]
  }
}

function statusLabel(status: DolaVideoStatus): string {
  switch (status) {
    case 'queued':
      return t('dolaVideo.status.queued')
    case 'in_progress':
      return t('dolaVideo.status.in_progress')
    case 'completed':
      return t('dolaVideo.status.completed')
    case 'failed':
      return t('dolaVideo.status.failed')
    default:
      return status
  }
}

function statusClass(status: DolaVideoStatus): string {
  switch (status) {
    case 'completed':
      return 'bg-green-100 text-green-700 dark:bg-green-900/20 dark:text-green-400'
    case 'failed':
      return 'bg-red-100 text-red-700 dark:bg-red-900/20 dark:text-red-400'
    case 'in_progress':
      return 'bg-blue-100 text-blue-700 dark:bg-blue-900/20 dark:text-blue-400'
    default:
      return 'bg-gray-100 text-gray-600 dark:bg-dark-700 dark:text-gray-300'
  }
}

onMounted(async () => {
  await loadApiKeys()
  const userId = authStore.user?.id
  if (typeof userId === 'number') {
    tasks.value = readStoredTasks(userId)
  }
  elapsedNow.value = Date.now()
  await loadCapacity()
  await refreshTasks(true)
})

onBeforeUnmount(() => {
  if (pollTimer) {
    clearInterval(pollTimer)
    pollTimer = null
  }
})
</script>
