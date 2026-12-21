import { createApp, h } from 'vue';
import { createMemoryHistory, createRouter, RouterView } from 'vue-router';
import { afterEach, expect, it, vi } from 'vitest';

import { ApiError } from '#/api/request';

import BatchLimits from './batch-limits.vue';

const api = vi.hoisted(() => ({ limits: vi.fn(), putLimits: vi.fn() }));
vi.mock('#/api/backend', () => ({
  usersApi: {
    get: async (id: string) => ({ data: { status: 'active', username: `member-${id}` } }),
    ...api,
  },
}));
vi.mock('@vben/common-ui', () => ({
  Page: (_props: unknown, { slots }: { slots: { default: () => unknown } }) => slots.default(),
}));

const first = {
  max_disk_bytes: '123456789', max_gpus: 2, max_instances: 5,
  max_memory_bytes: '234567891', max_resident_instances: 2, max_vcpus: 8,
};
const second = { ...first, max_instances: 9, max_resident_instances: 4, max_vcpus: 16 };
let cleanup: (() => void) | undefined;

afterEach(() => {
  cleanup?.();
  cleanup = undefined;
  vi.resetAllMocks();
});

async function mount() {
  const router = createRouter({
    history: createMemoryHistory(),
    routes: [{ component: BatchLimits, name: 'AdminUserBatchLimits', path: '/admin/users/batch-limits' }],
  });
  await router.push({ name: 'AdminUserBatchLimits', query: { ids: ['11', '12'] } });
  const host = document.createElement('div');
  document.body.append(host);
  const app = createApp({ render: () => h(RouterView) });
  app.use(router).mount(host);
  cleanup = () => { app.unmount(); host.remove(); };
  await vi.waitFor(() => expect(host.textContent).toContain('member-12'));
  const save = () => host.querySelector<HTMLButtonElement>('button[type="submit"]')!;
  const fill = (key: string, value: string) => {
    const input = host.querySelector<HTMLInputElement>(`#batch-${key}`)!;
    input.value = value;
    input.dispatchEvent(new Event('input', { bubbles: true }));
  };
  return { fill, host, save };
}

it('validates the merged instance limits for every user before writing any quota', async () => {
  api.limits.mockImplementation(async (id) => ({ data: id === '11' ? first : second, etag: '"rev-1"' }));
  const { fill, host, save } = await mount();
  fill('max_instances', '3');
  await vi.waitFor(() => expect(host.textContent).toContain('member-12（#12）的最大自定义实例数不能大于最大实例数'));
  expect(save().disabled).toBe(true);
  expect(api.putLimits).not.toHaveBeenCalled();
});

it('preserves exact unedited quotas and retries only the conflicted user with a refreshed ETag', async () => {
  api.limits.mockResolvedValueOnce({ data: first, etag: '"rev-1"' })
    .mockResolvedValueOnce({ data: second, etag: '"rev-2"' })
    .mockResolvedValueOnce({ data: { ...second, max_vcpus: 24 }, etag: '"rev-3"' });
  api.putLimits.mockImplementation(async (_id, data) => ({ data }));
  api.putLimits.mockImplementationOnce(async (_id, data) => ({ data })).mockRejectedValueOnce(new ApiError(412, undefined, '', null));
  const { fill, host, save } = await mount();
  expect(save().disabled).toBe(true);
  fill('max_gpus', '0');
  fill('max_memory_bytes', '1.5');
  await vi.waitFor(() => expect(save().disabled).toBe(false));
  host.querySelector('form')!.dispatchEvent(new Event('submit', { bubbles: true, cancelable: true }));
  await vi.waitFor(() => expect(host.textContent).toContain('已完成 1 位，未完成 1 位'));
  expect(host.textContent).toContain('配额已被其他操作修改');
  expect(save().disabled).toBe(true);
  const changes = { max_gpus: 0, max_memory_bytes: '1610612736' };
  expect(api.putLimits.mock.calls).toEqual([
    ['11', { ...first, ...changes }, { ifMatch: '"rev-1"' }],
    ['12', { ...second, ...changes }, { ifMatch: '"rev-2"' }],
  ]);
  [...host.querySelectorAll('button')].find((button) => button.textContent?.includes('重新读取未完成用户'))!.click();
  await vi.waitFor(() => expect(save().disabled).toBe(false));
  host.querySelector('form')!.dispatchEvent(new Event('submit', { bubbles: true, cancelable: true }));
  await vi.waitFor(() => expect(host.textContent).toContain('已完成 2 位，未完成 0 位'));
  expect(api.putLimits).toHaveBeenCalledTimes(3);
  expect(api.putLimits).toHaveBeenLastCalledWith('12', { ...second, ...changes, max_vcpus: 24 }, { ifMatch: '"rev-3"' });
});
