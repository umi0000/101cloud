<script lang="ts" setup>
import type { NetworkPoolView } from './network';

import type { NetworkBinding, Node } from '#/api/types';

import { computed, onMounted, ref } from 'vue';

import { Button, Select, Space, Table } from 'ant-design-vue';

import { networkApi } from '#/api/backend';
import { revisionTag } from '#/api/request';
import ConfirmAction from '#/components/confirm-action.vue';
import CursorPager from '#/components/cursor-pager.vue';
import StatusTag from '#/components/status-tag.vue';
import TimeText from '#/components/time-text.vue';
import { trackAccepted, useAction, useCursorList } from '#/composables/api';

import BindingDrawer from './binding-drawer.vue';

const props = defineProps<{ initialNodeId?: string; initialPoolId?: string; nodes: Node[]; pools: NetworkPoolView[] }>();

/** 筛选参数名为 pool_id；响应字段叫 network_pool_id。 */
const filters = ref<{ node_id: string | undefined; pool_id: string | undefined }>({
  node_id: props.initialNodeId,
  pool_id: props.initialPoolId,
});
const list = useCursorList<NetworkBinding>(networkApi.bindings, filters);
onMounted(() => list.load());

const nodeById = computed(() => new Map(props.nodes.map((n) => [n.id, n])));
const poolById = computed(() => new Map(props.pools.map((p) => [p.id, p])));

const columns = [
  { dataIndex: 'id', title: 'ID', width: 70 },
  { key: 'node', title: '节点' },
  { key: 'pool', title: '地址池' },
  { key: 'mode', title: '模式', width: 110 },
  { key: 'target', title: '父网卡 / Incus 网络' },
  { key: 'host', title: '宿主机通信网卡' },
  { dataIndex: 'project_name', title: '项目' },
  { key: 'status', title: '状态', width: 70 },
  { key: 'validation', title: '验证', width: 90 },
  { key: 'validated', title: '验证时间', width: 110 },
  { key: 'op', title: '操作', width: 275 },
];

type OpKind = 'delete' | 'disable' | 'enable' | 'validate';
const op = ref<null | { binding: NetworkBinding; kind: OpKind }>(null);
const opOpen = computed({
  get: () => op.value !== null,
  set: (v) => {
    if (!v) op.value = null;
  },
});
const OP_TEXT = {
  disable: { description: '停用后新实例不能再使用该网络；不影响已有实例。', title: '停用绑定' },
  enable: { description: '启用后该绑定作为网络选项提供给新实例。', title: '启用绑定' },
  validate: {
    description: '只读核对节点上的实际网络。验证期间绑定会先变为停用、待验证；完成后查看验证结果再启用。',
    title: '验证绑定',
  },
};
const opText = computed(() => {
  if (!op.value) return { description: '', title: '' };
  const { binding, kind } = op.value;
  if (kind === 'delete') {
    const node = nodeById.value.get(binding.node_id)?.name ?? `节点 #${binding.node_id}`;
    const pool = poolById.value.get(binding.network_pool_id)?.name ?? `地址池 #${binding.network_pool_id}`;
    return {
      title: `删除节点网络绑定 #${binding.id}？`,
      description: `解除 ${node} 与 ${pool} 的绑定（${binding.project_name} / ${binding.parent_interface ?? binding.incus_network_name}）。仅删除面板记录，不删除 Incus 网络，不修改宿主机网络或地址池。`,
    };
  }
  if (kind === 'enable' && binding.validation_status !== 'verified') {
    const result = binding.validation_status === 'failed' ? '上次验证失败' : '尚未通过验证';
    return {
      title: `直接启用绑定 #${binding.id}？`,
      description: `该绑定${result}。启用后可用于创建实例。请自行确认网段可达且地址不与宿主机或 DHCP 冲突。`,
    };
  }
  return OP_TEXT[kind];
});
const action = useAction();

function startOp(binding: NetworkBinding, kind: OpKind) {
  action.resetKey();
  op.value = { binding, kind };
}

async function confirmOp() {
  const current = op.value;
  if (!current) return false;
  const { binding, kind } = current;
  const w = { ifMatch: revisionTag(binding.revision) };
  if (kind === 'delete') {
    const result = await action.run((key) => networkApi.deleteBinding(binding.id, { ...w, key }), {
      onConflict: () => {
        op.value = null;
        return list.load();
      },
      success: '节点网络绑定已删除',
    });
    if (!result) return false;
    expanded.value = expanded.value.filter((id) => id !== binding.id);
    list.reset();
    return true;
  }
  if (kind === 'validate') {
    const r = await action.run((key) => networkApi.validateBinding(binding.id, { ...w, key }), {
      onConflict: list.load,
      success: '已提交验证',
    });
    if (!r) return false;
    trackAccepted(r.data, `验证网络绑定 #${binding.id}`, list.load);
  } else {
    const status = kind === 'enable' ? 'active' : 'disabled';
    const r = await action.run(() => networkApi.updateBinding(binding.id, status, w), {
      onConflict: list.load,
      success: kind === 'enable' ? '已启用' : '已停用',
    });
    if (!r) return false;
  }
  void list.load();
  return true;
}

const drawerOpen = ref(false);
const editing = ref<NetworkBinding>();
function openDrawer(binding?: NetworkBinding) {
  editing.value = binding;
  drawerOpen.value = true;
}
const expanded = ref<string[]>([]);
function toggleDetails(id: string) {
  expanded.value = expanded.value.includes(id) ? expanded.value.filter((k) => k !== id) : [...expanded.value, id];
}
</script>

<template>
  <div>
    <div class="mb-3 flex flex-wrap items-center justify-between gap-2">
      <Space wrap>
        <Select
          v-model:value="filters.node_id"
          allow-clear
          class="w-44"
          option-filter-prop="label"
          :options="nodes.map((n) => ({ label: n.name, value: n.id }))"
          placeholder="节点"
          show-search
        />
        <Select
          v-model:value="filters.pool_id"
          allow-clear
          class="w-44"
          :options="pools.map((p) => ({ label: p.name, value: p.id }))"
          placeholder="地址池"
        />
      </Space>
      <Button type="primary" @click="openDrawer()">创建绑定</Button>
    </div>
    <Table
      v-model:expanded-row-keys="expanded"
      :columns="columns"
      :data-source="list.items.value"
      :expand-icon-column-index="-1"
      :scroll="{ x: 1220 }"
      :loading="list.loading.value"
      :pagination="false"
      row-key="id"
      size="small"
    >
      <template #bodyCell="{ column, record }">
        <template v-if="column.key === 'node'">
          <RouterLink :to="`/admin/nodes/${record.node_id}`">
            {{ nodeById.get(record.node_id)?.name ?? `#${record.node_id}` }}
          </RouterLink>
        </template>
        <template v-else-if="column.key === 'pool'">
          {{ poolById.get(record.network_pool_id)?.name ?? `#${record.network_pool_id}` }}
          <span class="text-muted-foreground ml-1 font-mono text-xs">{{ poolById.get(record.network_pool_id)?.cidr }}</span>
        </template>
        <template v-else-if="column.key === 'mode'">
          <span v-if="record.mode === 'macvlan' && record.incus_network_name">托管 macvlan</span>
          <StatusTag v-else kind="networkMode" :value="record.mode" />
        </template>
        <template v-else-if="column.key === 'host'">
          {{ record.mode === 'macvlan' ? record.host_interface || '自动选择' : '—' }}
        </template>
        <template v-else-if="column.key === 'target'">
          <span class="font-mono text-xs">{{ [record.parent_interface, record.incus_network_name].filter(Boolean).join(' / ') }}</span>
          <div v-if="record.create_task_id" class="text-muted-foreground text-xs">创建任务 #{{ record.create_task_id }}</div>
        </template>
        <template v-else-if="column.key === 'status'"><StatusTag kind="simpleStatus" :value="record.status" /></template>
        <template v-else-if="column.key === 'validation'">
          <StatusTag kind="validation" :value="record.validation_status" />
        </template>
        <template v-else-if="column.key === 'validated'"><TimeText :value="record.validated_at" /></template>
        <template v-else-if="column.key === 'op'">
          <Space :size="0">
            <Button size="small" type="link" @click="startOp(record as NetworkBinding, 'validate')">验证</Button>
            <Button v-if="record.status !== 'active'" size="small" type="link" @click="startOp(record as NetworkBinding, 'enable')">
              启用
            </Button>
            <Button v-else size="small" type="link" @click="startOp(record as NetworkBinding, 'disable')">停用</Button>
            <Button v-if="record.mode === 'macvlan'" size="small" type="link" @click="openDrawer(record as NetworkBinding)">通信网卡</Button>
            <Button size="small" type="link" @click="toggleDetails(record.id)">详情</Button>
            <Button danger size="small" type="link" @click="startOp(record as NetworkBinding, 'delete')">删除</Button>
          </Space>
        </template>
      </template>
      <template #expandedRowRender="{ record }">
        <div class="text-muted-foreground mb-1 text-xs">验证详情（原样显示）· MTU {{ record.mtu ?? '—' }}</div>
        <pre class="m-0 max-h-80 overflow-auto whitespace-pre-wrap font-mono text-xs">{{
          record.validation_details ? JSON.stringify(record.validation_details, null, 2) : '—'
        }}</pre>
      </template>
    </Table>
    <CursorPager
      :has-next="list.hasNext()"
      :has-prev="list.hasPrev()"
      :loading="list.loading.value"
      :page="list.page()"
      @next="list.nextPage"
      @prev="list.prevPage"
      @refresh="list.load"
    />
    <ConfirmAction
      v-model:open="opOpen"
      :danger="op?.kind === 'delete'"
      :ok-text="op?.kind === 'delete' ? '删除绑定' : '确认'"
      :description="opText.description"
      :on-confirm="confirmOp"
      :title="opText.title"
    />
    <BindingDrawer
      v-model:open="drawerOpen"
      :binding="editing"
      :initial-node-id="filters.node_id"
      :nodes="nodes"
      :pools="pools"
      @created="list.load"
    />
  </div>
</template>
