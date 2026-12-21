<script lang="ts" setup>
import type { Limits, LimitsInput } from '#/api/types';

import { computed, ref, watch } from 'vue';
import { onBeforeRouteLeave, onBeforeRouteUpdate, useRoute } from 'vue-router';

import { Page } from '@vben/common-ui';

import { Alert, Button, Card, Form, FormItem, InputNumber, Space, Table } from 'ant-design-vue';

import { usersApi } from '#/api/backend';
import { ApiError } from '#/api/request';
import { describeError } from '#/locales/errors';
import { formatBytes, gibToBytes } from '#/utils/format';

const route = useRoute();
const UINT32_MAX = 4_294_967_295;
const UINT64_MAX = 18_446_744_073_709_551_615n;
const fields = [
  { key: 'max_instances', label: '最大实例数', title: '实例' },
  { key: 'max_resident_instances', label: '最大自定义实例数', title: '自定义实例' },
  { key: 'max_vcpus', label: '最大 vCPU', title: 'vCPU' },
  { key: 'max_gpus', label: '最大 GPU', title: 'GPU' },
  { capacity: true, key: 'max_memory_bytes', label: '最大内存（GiB）', title: '内存' },
  { capacity: true, key: 'max_disk_bytes', label: '最大磁盘（GiB）', title: '磁盘' },
] as const;
const columns = [
  { key: 'user', title: '用户' },
  ...fields.map(({ key, title }) => ({ dataIndex: ['snapshot', 'data', key], key, title })),
  { key: 'result', title: '处理结果' },
];

type Row = {
  error: string;
  id: string;
  result?: 'saved' | 'unchanged';
  snapshot?: { data: Limits; etag: string };
  username?: string;
};
const rows = ref<Row[]>([]);
const form = ref<Partial<Record<keyof LimitsInput, number>>>({});
const loading = ref(false);
const saving = ref(false);
const pending = computed(() => rows.value.filter((row) => !row.result));
const needsReload = computed(() => pending.value.some((row) => !row.snapshot || row.error));
const completed = computed(() => rows.value.length - pending.value.length);

function errorText(error: unknown) {
  if (error instanceof ApiError && error.status === 412) return '配额已被其他操作修改，请重新读取后确认。';
  const feedback = describeError(error);
  return feedback.requestId ? `${feedback.text}（请求 ID：${feedback.requestId}）` : feedback.text;
}

async function reload() {
  if (loading.value || saving.value) return;
  loading.value = true;
  try {
    await Promise.all(pending.value.filter((row) => !row.snapshot || row.error).map(async (row) => {
      row.error = '';
      try {
        const { data: user } = await usersApi.get(row.id);
        row.username = user.username;
        if (user.status === 'deleted') {
          row.error = '用户已删除，请返回列表重新选择。';
          return;
        }
        const { data, etag } = await usersApi.limits(row.id);
        if (!etag) {
          row.error = '缺少配额版本，无法保存。';
          return;
        }
        row.snapshot = { data, etag };
      } catch (error) {
        row.error = errorText(error);
      }
    }));
  } finally {
    loading.value = false;
  }
}

watch(() => route.query.ids, (query) => {
  if (route.name !== 'AdminUserBatchLimits') return;
  const ids = [...new Set(Array.isArray(query) ? query : [query])];
  rows.value = ids.length <= 20 && ids.every((id): id is string => typeof id === 'string' && /^[1-9]\d{0,19}$/.test(id))
    ? ids.map((id) => ({ error: '', id }))
    : [];
  form.value = {};
  void reload();
}, { immediate: true });

onBeforeRouteLeave(() => !saving.value);
onBeforeRouteUpdate(() => !saving.value && !loading.value);

const patch = computed(() => {
  const changes: Partial<LimitsInput> = {};
  for (const field of fields) {
    const value = form.value[field.key];
    if (typeof value !== 'number') continue;
    if ('capacity' in field) {
      try {
        const bytes = gibToBytes(value);
        if (BigInt(bytes) > UINT64_MAX) return { error: `${field.label}超出允许范围` };
        changes[field.key] = bytes;
      } catch {
        return { error: `${field.label}必须是非负数字，最多 3 位小数` };
      }
    } else {
      if (!Number.isInteger(value) || value < 0 || value > UINT32_MAX) {
        return { error: `${field.label}必须是 0 至 ${UINT32_MAX} 的整数` };
      }
      changes[field.key] = value;
    }
  }
  return Object.keys(changes).length ? { changes } : {};
});

const plan = computed(() => {
  const changes = patch.value.changes;
  if (!changes || !pending.value.length || needsReload.value) return {};
  const updates = [];
  for (const row of pending.value) {
    if (!row.snapshot) return {};
    const { data, etag } = row.snapshot;
    const body: LimitsInput = {
      max_disk_bytes: changes.max_disk_bytes ?? data.max_disk_bytes,
      max_gpus: changes.max_gpus ?? data.max_gpus,
      max_instances: changes.max_instances ?? data.max_instances,
      max_memory_bytes: changes.max_memory_bytes ?? data.max_memory_bytes,
      max_resident_instances: changes.max_resident_instances ?? data.max_resident_instances,
      max_vcpus: changes.max_vcpus ?? data.max_vcpus,
    };
    if (body.max_resident_instances > body.max_instances) {
      return { error: `${row.username}（#${row.id}）的最大自定义实例数不能大于最大实例数。` };
    }
    updates.push({ body, etag, row, unchanged: fields.every(({ key }) => body[key] === data[key]) });
  }
  return { updates };
});

async function submit() {
  const updates = plan.value.updates;
  if (!updates || saving.value || loading.value) return;
  saving.value = true;
  try {
    for (const { body, etag, row, unchanged } of updates) {
      if (unchanged) {
        row.result = 'unchanged';
        continue;
      }
      try {
        const result = await usersApi.putLimits(row.id, body, { ifMatch: etag });
        row.result = 'saved';
        row.snapshot = { data: result.data, etag: result.etag ?? etag };
      } catch (error) {
        row.snapshot = undefined;
        row.error = errorText(error);
      }
    }
  } finally {
    saving.value = false;
  }
}
</script>

<template>
  <Page title="批量编辑配额">
    <template #extra>
      <Button :disabled="saving" @click="$router.push({ name: 'AdminUsers' })">返回用户列表</Button>
    </template>
    <Card v-if="!rows.length" size="small">
      <Alert message="请先在用户列表勾选要编辑的用户。" show-icon type="info" />
    </Card>
    <template v-else>
      <Card class="mb-4" size="small" title="设置配额">
        <Alert
          class="mb-4"
          message="只修改填写的项目，留空保留每位用户的原值。0 表示禁止新增；降低配额不会停止或删除已有实例。"
          show-icon
          type="info"
        />
        <Form layout="vertical" @submit="submit">
          <div class="grid max-w-2xl grid-cols-1 gap-x-4 sm:grid-cols-2">
            <FormItem v-for="field in fields" :key="field.key" :for="`batch-${field.key}`" :label="field.label">
              <InputNumber
                :id="`batch-${field.key}`"
                v-model:value="form[field.key]"
                class="w-full"
                :disabled="saving || !pending.length"
                :max="'capacity' in field ? undefined : UINT32_MAX"
                :min="0"
                placeholder="保持不变"
                :step="'capacity' in field ? 0.1 : 1"
              />
            </FormItem>
          </div>
          <Alert v-if="patch.error || plan.error" class="mb-3" :message="patch.error || plan.error" show-icon type="warning" />
          <Space wrap>
            <Button v-if="pending.length || saving" :disabled="!plan.updates || loading" html-type="submit" :loading="saving" type="primary">
              保存 {{ pending.length }} 位用户的配额
            </Button>
            <Button v-if="needsReload" :disabled="saving" :loading="loading" @click="reload">重新读取未完成用户</Button>
          </Space>
        </Form>
      </Card>
      <Card size="small" :title="`所选用户（${rows.length}）`">
        <Alert
          v-if="completed || (!loading && needsReload)"
          class="mb-3"
          :message="`已完成 ${completed} 位，未完成 ${pending.length} 位`"
          :description="needsReload ? '提交按用户分别保存。请重新读取未完成用户的配额、核对当前值后再提交；已完成的用户不会重复提交。' : undefined"
          show-icon
          :type="needsReload ? 'warning' : pending.length ? 'info' : 'success'"
        />
        <Table :columns="columns" :data-source="rows" :loading="loading" :pagination="false" row-key="id" :scroll="{ x: 800 }" size="small">
          <template #bodyCell="{ column, record, text }">
            <template v-if="column.key === 'user'">
              {{ record.username ?? '用户' }} <span class="text-muted-foreground text-xs">#{{ record.id }}</span>
            </template>
            <template v-else-if="column.key === 'result'">
              <span v-if="record.error" class="text-destructive">{{ record.error }}</span>
              <span v-else-if="record.result === 'saved'">已保存</span>
              <span v-else-if="record.result === 'unchanged'">无需修改</span>
              <span v-else>{{ saving ? '提交中' : '待提交' }}</span>
            </template>
            <template v-else>{{ typeof text === 'string' ? formatBytes(text) : (text ?? '—') }}</template>
          </template>
        </Table>
      </Card>
    </template>
  </Page>
</template>
