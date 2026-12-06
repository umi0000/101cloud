<script lang="ts" setup>
import type { DiskQuotaBreakdown } from '#/api/types';

import { formatBytes } from '#/utils/format';

withDefaults(defineProps<{
  adminTaskLinks?: boolean;
  blocked?: boolean;
  quota: DiskQuotaBreakdown;
  title?: string;
}>(), { title: '磁盘配额占用' });
</script>

<template>
  <section class="border-border border-t pt-3 text-sm">
    <h3 class="mb-2 font-medium">{{ title }}</h3>
    <dl class="m-0 space-y-1">
      <div class="flex flex-wrap justify-between gap-x-3"><dt>已计入 / 上限</dt><dd class="m-0 tabular-nums">{{ formatBytes(quota.used_bytes) }} / {{ formatBytes(quota.limit_bytes) }}</dd></div>
      <div class="flex flex-wrap justify-between gap-x-3"><dt>普通实例占用</dt><dd class="m-0 tabular-nums">{{ formatBytes(quota.active_bytes) }}</dd></div>
      <div class="flex flex-wrap justify-between gap-x-3"><dt>失败待回收</dt><dd class="m-0 tabular-nums">{{ formatBytes(quota.failed_awaiting_reclaim_bytes) }}</dd></div>
      <div class="flex flex-wrap justify-between gap-x-3"><dt>当前可用</dt><dd class="m-0 tabular-nums">{{ formatBytes(quota.available_bytes) }}</dd></div>
      <div v-if="quota.requested_bytes" class="flex flex-wrap justify-between gap-x-3"><dt>本次申请</dt><dd class="m-0 tabular-nums">{{ formatBytes(quota.requested_bytes) }}</dd></div>
    </dl>
    <p v-if="blocked" class="text-muted-foreground mb-0 mt-2 text-xs">{{ title === '节点磁盘容量' ? '本次申请超过节点可用容量，请调小磁盘规格或选择其他节点后重新报价。' : '本次申请超过可用配额，请调小磁盘规格、删除不再需要的实例或联系管理员调整配额。' }}</p>
    <template v-if="quota.failed_awaiting_reclaim_bytes !== '0'">
      <p class="text-muted-foreground mb-0 mt-2 text-xs">{{ adminTaskLinks ? '失败实例在确认回收前仍计入配额，请通过关联任务核对进度。' : '失败实例在确认回收前仍占用磁盘容量。可等待回收后重新报价；长期未释放请联系管理员。' }}</p>
      <details v-if="quota.instances?.length" class="mt-2">
        <summary class="cursor-pointer">查看待回收实例</summary>
        <ul class="m-0 mt-1 max-h-48 space-y-1 overflow-y-auto">
          <li v-for="item in quota.instances" :key="item.instance_id" class="break-words">
            {{ item.name }}（#{{ item.instance_id }}） · {{ formatBytes(item.disk_bytes) }}
            <RouterLink v-if="adminTaskLinks" class="ml-2 underline" :to="{ path: '/admin/tasks', query: { instance_id: item.instance_id } }">查看关联任务</RouterLink>
          </li>
        </ul>
      </details>
    </template>
  </section>
</template>
