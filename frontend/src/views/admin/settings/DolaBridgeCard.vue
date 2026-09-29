<template>
  <div class="card">
    <!-- 卡片头 -->
    <div
      class="flex flex-wrap items-start justify-between gap-3 border-b border-gray-100 px-6 py-4 dark:border-dark-700"
    >
      <div class="min-w-0">
        <h2 class="text-lg font-semibold text-gray-900 dark:text-white">
          {{ t("admin.settings.dolaBridge.title") }}
        </h2>
        <p class="mt-1 text-sm text-gray-500 dark:text-gray-400">
          {{ t("admin.settings.dolaBridge.description") }}
        </p>
        <p
          class="mt-1 rounded bg-amber-50 px-2 py-1 text-xs text-amber-700 dark:bg-amber-900/20 dark:text-amber-400"
        >
          {{ t("admin.settings.dolaBridge.warning") }}
        </p>
      </div>
      <div class="flex shrink-0 gap-2">
        <button
          type="button"
          class="btn btn-secondary btn-sm"
          :disabled="loading || saving"
          data-testid="dola-bridge-test"
          @click="handleTest"
        >
          {{ t("admin.settings.dolaBridge.test") }}
        </button>
        <button
          type="button"
          class="btn btn-primary btn-sm"
          :disabled="loading || saving"
          data-testid="dola-bridge-save"
          @click="handleSave"
        >
          {{ saving ? t("common.saving") : t("common.save") }}
        </button>
      </div>
    </div>

    <!-- 卡片体 -->
    <div class="space-y-4 p-6">
      <div
        v-if="loading"
        class="flex items-center gap-2 text-gray-500 dark:text-gray-400"
      >
        <div
          class="h-4 w-4 animate-spin rounded-full border-b-2 border-primary-600"
        ></div>
        {{ t("common.loading") }}
      </div>

      <template v-else>
        <div>
          <label class="input-label" for="dola-bridge-url">
            {{ t("admin.settings.dolaBridge.url") }}
          </label>
          <input
            id="dola-bridge-url"
            v-model.trim="bridgeUrl"
            type="text"
            class="input font-mono"
            :placeholder="t('admin.settings.dolaBridge.urlPlaceholder')"
            data-testid="dola-bridge-url"
          />
          <p class="input-hint">
            {{ t("admin.settings.dolaBridge.urlHint") }}
          </p>
        </div>

        <!-- 状态徽标：让管理员一眼看出当前走的是本地签名还是桥 -->
        <div
          class="flex items-center gap-2 rounded-lg px-3 py-2 text-sm"
          :class="
            testResult
              ? testResult.ok
                ? 'bg-green-50 text-green-700 dark:bg-green-900/20 dark:text-green-400'
                : 'bg-red-50 text-red-700 dark:bg-red-900/20 dark:text-red-400'
              : 'bg-gray-50 text-gray-600 dark:bg-dark-700 dark:text-gray-400'
          "
          data-testid="dola-bridge-status"
        >
          <span>{{ testResult?.message ?? t("admin.settings.dolaBridge.notTested") }}</span>
        </div>
      </template>
    </div>
  </div>
</template>

<script setup lang="ts">
import { onMounted, ref } from "vue";
import { useI18n } from "vue-i18n";
import {
  getDolaBridge,
  updateDolaBridge,
  testDolaBridge,
  type DolaBridgeTestResult,
} from "@/api/admin/dola";
import { useAppStore } from "@/stores/app";
import { extractApiErrorMessage } from "@/utils/apiError";

const { t } = useI18n();
const appStore = useAppStore();

const loading = ref(false);
const saving = ref(false);
const bridgeUrl = ref("");
const testResult = ref<DolaBridgeTestResult | null>(null);

async function load() {
  loading.value = true;
  try {
    const settings = await getDolaBridge();
    bridgeUrl.value = settings.url;
  } catch (error) {
    appStore.showError(
      extractApiErrorMessage(error, t("admin.settings.dolaBridge.loadFailed")),
    );
  } finally {
    loading.value = false;
  }
}

async function handleSave() {
  saving.value = true;
  // 改完地址后旧的测试结论就失效了：留着会让人以为测的是新地址。
  testResult.value = null;
  try {
    const settings = await updateDolaBridge(bridgeUrl.value);
    bridgeUrl.value = settings.url;
    appStore.showSuccess(
      settings.enabled
        ? t("admin.settings.dolaBridge.enabled")
        : t("admin.settings.dolaBridge.disabled"),
    );
  } catch (error) {
    appStore.showError(
      extractApiErrorMessage(error, t("admin.settings.dolaBridge.saveFailed")),
    );
  } finally {
    saving.value = false;
  }
}

async function handleTest() {
  testResult.value = null;
  try {
    testResult.value = await testDolaBridge();
  } catch (error) {
    appStore.showError(
      extractApiErrorMessage(error, t("admin.settings.dolaBridge.testFailed")),
    );
  }
}

onMounted(load);

defineExpose({ reload: load });
</script>
