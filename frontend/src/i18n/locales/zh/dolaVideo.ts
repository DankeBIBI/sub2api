export default {
  dolaVideo: {
    title: 'Dola 视频生成',
    description: '选择模型与画幅，提交生成并查看进度与成片。',

    form: {
      apiKey: '提交密钥',
      model: '模型',
      prompt: '提示词',
      ratio: '画幅',
      duration: '时长',
      submit: '开始生成',
      submitting: '提交中…',
      cancel: '取消',
      noDolaKey: '你还没有可用于 Dola 的 API 密钥。请先到「API 密钥」页面创建一个归属于 Dola 分组的密钥。',
      selectKey: '请先选择一个 API 密钥',
      selectModel: '请选择模型',
      selectRatio: '请选择画幅',
      promptRequired: '请填写提示词',
      secondsUnit: '{n} 秒',
    },

    status: {
      queued: '排队中',
      in_progress: '生成中',
      completed: '已完成',
      failed: '失败',
    },

    capacity: {
      title: '剩余容量',
      perModel: '{model}：剩余 {remaining} / {limit}',
      used: '已用 {used}',
      exhausted: '今日额度已用尽',
      inFlight: '生成中 {in_flight} / {max_inflight}',
      blocked: '暂时无法提交',
      resetsAtUtcMidnight: '每日 UTC 00:00 重置',
      quotaDay: '统计日期',
      loadFailed: '读取剩余容量失败',
    },

    list: {
      title: '我的任务',
      empty: '还没有 dola 视频任务',
      emptyHint: '填写提示词并提交后，任务会出现在这里。',
      prompt: '提示词',
      created: '创建时间',
      elapsed: '已耗时',
      refresh: '刷新',
      refreshing: '刷新中…',
      remove: '从列表移除',
      removed: '已从列表移除（不会取消服务端任务）',
      statusFailed: '失败',
    },

    result: {
      title: '成片',
      download: '下载视频',
      downloading: '下载中…',
      noUrl: '任务已完成，但后端没有返回可播放地址，请刷新后重试。',
      playFailed: '播放失败，请尝试下载后本地打开。',
    },

    messages: {
      loadKeysFailed: '加载 API 密钥失败',
      submitFailed: '提交任务失败',
      loadTasksFailed: '查询任务状态失败',
      downloadFailed: '下载视频失败',
      submitted: '任务已提交，通常需要 2-3 分钟出片',
      noPromptToRetry: '没有可用的提示词',
    },

    notice: 'dola 出片通常需要 2-3 分钟，页面会自动轮询进度。',
  },
}
