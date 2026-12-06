export default {
  dolaVideo: {
    title: 'Dola Video',
    description: 'Pick a model and aspect ratio, submit a generation, and watch it through to the finished video.',

    form: {
      apiKey: 'API Key',
      model: 'Model',
      prompt: 'Prompt',
      ratio: 'Aspect Ratio',
      duration: 'Duration',
      submit: 'Generate',
      submitting: 'Submitting…',
      cancel: 'Cancel',
      noDolaKey: 'You have no API key usable for Dola yet. Create a key in a Dola group on the "API Keys" page first.',
      selectKey: 'Select an API key first',
      selectModel: 'Select a model',
      selectRatio: 'Select an aspect ratio',
      promptRequired: 'Enter a prompt',
      secondsUnit: '{n}s',
    },

    status: {
      queued: 'Queued',
      in_progress: 'Generating',
      completed: 'Completed',
      failed: 'Failed',
    },

    capacity: {
      title: 'Remaining Capacity',
      perModel: '{model}: {remaining} / {limit} left',
      used: '{used} used',
      exhausted: 'Daily quota exhausted',
      inFlight: '{in_flight} / {max_inflight} generating',
      blocked: 'Cannot submit right now',
      resetsAtUtcMidnight: 'Resets daily at UTC 00:00',
      quotaDay: 'Quota day',
      loadFailed: 'Failed to load remaining capacity',
    },

    list: {
      title: 'My Tasks',
      empty: 'No dola video tasks yet',
      emptyHint: 'Submit a prompt and the task will show up here.',
      prompt: 'Prompt',
      created: 'Created',
      elapsed: 'Elapsed',
      refresh: 'Refresh',
      refreshing: 'Refreshing…',
      remove: 'Remove from list',
      removed: 'Removed from the list (the server task is not cancelled)',
      statusFailed: 'Failed',
    },

    result: {
      title: 'Result',
      download: 'Download video',
      downloading: 'Downloading…',
      noUrl: 'The task completed but the backend returned no playable URL. Refresh and try again.',
      playFailed: 'Playback failed. Try downloading and opening it locally.',
    },

    messages: {
      loadKeysFailed: 'Failed to load API keys',
      submitFailed: 'Failed to submit the task',
      loadTasksFailed: 'Failed to query task status',
      downloadFailed: 'Failed to download the video',
      submitted: 'Task submitted. Dola usually takes 2-3 minutes.',
      noPromptToRetry: 'No prompt available to retry with',
    },

    notice: 'Dola usually takes 2-3 minutes to render. This page polls progress automatically.',
  },
}
