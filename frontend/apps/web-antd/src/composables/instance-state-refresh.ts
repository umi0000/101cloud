import type { ApiResult } from '#/api/request';
import type { InstanceStateRefresh } from '#/api/types';
import type { ErrorText } from '#/locales/errors';

import { onBeforeUnmount, ref, shallowRef, watch } from 'vue';

import { newIdempotencyKey } from '#/api/request';
import { enumLabel } from '#/locales/enums';
import { describeError } from '#/locales/errors';

export function useInstanceStateRefresh(
  scope: () => null | string,
  refresh: (id: string, key: string) => Promise<ApiResult<InstanceStateRefresh>>,
  reload: (current: () => boolean) => Promise<void>,
) {
  const pending = ref(false);
  const feedback = shallowRef<{
    message: string;
    type: 'success' | 'warning';
  } | null>(null);
  const error = shallowRef<ErrorText | null>(null);
  let generation = 0;

  watch(
    scope,
    () => {
      ++generation;
      pending.value = false;
      feedback.value = null;
      error.value = null;
    },
    { flush: 'sync' },
  );
  onBeforeUnmount(() => {
    ++generation;
  });

  async function run(id: string) {
    if (!scope() || pending.value) return;
    const token = generation;
    const current = () => token === generation;
    pending.value = true;
    feedback.value = null;
    error.value = null;
    try {
      const { data } = await refresh(id, newIdempotencyKey());
      if (!current()) return;
      const observed = enumLabel('observed', data.observed_state).text;
      feedback.value = data.resolved
        ? { message: `状态已刷新。观测状态：${observed}。`, type: 'success' }
        : {
            message: `最近记录状态：${observed}。${data.reason ?? '实例状态仍待核对。'}`,
            type: 'warning',
          };
      await reload(current);
    } catch (failure) {
      if (current()) error.value = describeError(failure);
    } finally {
      if (current()) pending.value = false;
    }
  }

  return { error, feedback, pending, run };
}
