<script lang="ts" setup>
import type { FormInstance } from 'ant-design-vue';

import type { NetworkPoolView } from './network';

import type {
  NetworkBinding,
  NetworkMode,
  Node,
  NodeInterface,
} from '#/api/types';

import { computed, ref, shallowRef, watch } from 'vue';

import {
  Alert,
  AutoComplete,
  Button,
  Checkbox,
  Drawer,
  Form,
  FormItem,
  Input,
  Select,
} from 'ant-design-vue';

import { networkApi, nodesApi } from '#/api/backend';
import { revisionTag } from '#/api/request';
import ConfirmAction from '#/components/confirm-action.vue';
import { useAction } from '#/composables/api';
import { useTaskStore } from '#/store/tasks';

import { NETWORK_NAME_RE } from './network';

const props = defineProps<{
  binding?: NetworkBinding;
  initialNodeId?: string;
  nodes: Node[];
  pools: NetworkPoolView[];
}>();
const emit = defineEmits<{ created: [] }>();
const open = defineModel<boolean>('open', { default: false });

interface BindingForm {
  create_incus_network: boolean;
  host_interface: string;
  incus_network_name: string;
  mode: NetworkMode;
  node_id: string | undefined;
  parent_interface: string;
  pool_id: string | undefined;
  project_name: string;
}

const form = ref<BindingForm>(blank());
const formRef = ref<FormInstance>();
const interfaces = shallowRef<NodeInterface[]>([]);
const confirmOpen = ref(false);
const parentOptions = computed(() =>
  interfaces.value
    .filter((i) => !i.macvlan_parent)
    .map((i) => ({ value: i.name })),
);
const hostOptions = computed(() =>
  interfaces.value
    .filter(
      (i) =>
        i.macvlan_parent === form.value.parent_interface &&
        i.macvlan_mode === 'bridge' &&
        i.up,
    )
    .map((i) => ({ value: i.name })),
);
const action = useAction();
watch(form, () => action.resetKey(), { deep: true });

function blank(): BindingForm {
  return {
    create_incus_network: false,
    host_interface: '',
    incus_network_name: '',
    mode: 'macvlan',
    node_id: undefined,
    parent_interface: '',
    pool_id: undefined,
    project_name: '',
  };
}

watch(open, (v) => {
  confirmOpen.value = false;
  if (!v) return;
  const b = props.binding;
  const initial = props.nodes.find((n) => n.id === props.initialNodeId);
  form.value = b
    ? {
        ...blank(),
        host_interface: b.host_interface ?? '',
        node_id: b.node_id,
        parent_interface: b.parent_interface ?? '',
        pool_id: b.network_pool_id,
        project_name: b.project_name,
      }
    : {
        ...blank(),
        node_id: initial?.id,
        project_name: initial?.defaults.project_name ?? '',
      };
});

const node = computed(() =>
  props.nodes.find((n) => n.id === form.value.node_id),
);

/** 选择节点后：项目默认取节点默认项目；父网卡候选来自该节点最近一次库存。 */
watch([node, open], async ([n, visible], _, onCleanup) => {
  interfaces.value = [];
  if (!visible || !n) return;
  if (!props.binding) {
    form.value.project_name = n.defaults.project_name;
    form.value.parent_interface = '';
    form.value.host_interface = '';
  }
  let stale = false;
  onCleanup(() => {
    stale = true;
  });
  try {
    const r = await nodesApi.resources(n.id);
    if (!stale)
      interfaces.value = (r.data.resources?.network_interfaces ?? []).filter(
        (i) => !i.loopback,
      );
  } catch {
    // 候选列表仅为输入辅助，取不到时手工填写
  }
});

const nodeOptions = computed(() =>
  props.nodes.map((n) => ({ label: `${n.name} #${n.id}`, value: n.id })),
);
const poolOptions = computed(() =>
  props.pools.map((p) => ({ label: `${p.name}（${p.cidr}）`, value: p.id })),
);
const modeOptions = [
  { label: 'macvlan', value: 'macvlan' },
  { label: '网桥 bridge', value: 'bridge' },
  { label: '托管网桥 managed_bridge', value: 'managed_bridge' },
];
const usesParent = computed(() => form.value.mode !== 'managed_bridge');
const preset = computed(
  () => form.value.mode === 'macvlan' && form.value.create_incus_network,
);
watch(
  () => form.value.mode,
  () => {
    form.value.create_incus_network = false;
    form.value.incus_network_name = '';
  },
);
const issue = computed(() => {
  const f = form.value;
  if (f.mode !== 'macvlan') return '';
  if (
    !props.binding &&
    interfaces.value.some(
      (i) => i.name === f.parent_interface && i.macvlan_parent,
    )
  ) {
    return '请选择上联父网卡，macvlan 子接口应填在宿主机通信网卡。';
  }
  if (f.host_interface) {
    if (
      f.host_interface === f.parent_interface ||
      f.host_interface === props.binding?.incus_network_name
    )
      return '宿主机通信网卡不能与父网卡或托管网络同名。';
    const link = interfaces.value.find((i) => i.name === f.host_interface);
    if (
      link?.macvlan_parent &&
      (link.macvlan_parent !== f.parent_interface ||
        link.macvlan_mode !== 'bridge')
    )
      return '宿主机通信网卡应为该父网卡的 bridge 模式 macvlan 子接口。';
  }
  if (
    preset.value &&
    f.incus_network_name &&
    (f.incus_network_name === f.parent_interface ||
      f.incus_network_name === f.host_interface ||
      interfaces.value.some((i) => i.name === f.incus_network_name))
  )
    return '请使用不与宿主机接口重名的 Incus 网络名。';
  return '';
});

const nameRule = (label: string) => [
  { message: `请填写${label}`, required: true },
  { message: '1–63 字符，只含字母、数字、_ - .', pattern: NETWORK_NAME_RE },
];

async function submit() {
  try {
    await formRef.value?.validate();
  } catch {
    return;
  }
  if (issue.value) return;
  if (props.binding) {
    const b = props.binding;
    const r = await action.run(
      (key) =>
        networkApi.updateHostInterface(b.id, form.value.host_interface, {
          ifMatch: revisionTag(b.revision),
          key,
        }),
      {
        onConflict: () => {
          open.value = false;
          emit('created');
        },
        success: '通信网卡已保存，请重新验证网络',
      },
    );
    if (r) {
      open.value = false;
      emit('created');
    }
  } else if (preset.value) {
    confirmOpen.value = true;
  } else {
    await create();
  }
}

async function create() {
  const f = form.value;
  if (!f.node_id || !f.pool_id) return false;
  const body = {
    mode: f.mode,
    node_id: f.node_id,
    pool_id: f.pool_id,
    project_name: f.project_name.trim(),
    ...(f.mode === 'macvlan' && f.host_interface
      ? { host_interface: f.host_interface }
      : {}),
    ...(preset.value
      ? { create_incus_network: true, incus_network_name: f.incus_network_name }
      : {}),
    ...(usesParent.value
      ? { parent_interface: f.parent_interface.trim() }
      : { incus_network_name: f.incus_network_name.trim() }),
  };
  const r = await action.run((key) => networkApi.createBinding(body, { key }), {
    success: preset.value
      ? '已提交网络创建任务，成功后可启用绑定'
      : '绑定已创建，可直接启用或先验证',
  });
  if (!r) return false;
  if (r.data.create_task_id)
    useTaskStore().track(
      r.data.create_task_id,
      `创建 Incus 网络 ${r.data.incus_network_name}`,
      () => emit('created'),
    );
  open.value = false;
  emit('created');
  return true;
}
</script>

<template>
  <Drawer
    v-model:open="open"
    destroy-on-close
    :title="binding ? `修改绑定 #${binding.id} 的通信网卡` : '创建节点网络绑定'"
    :width="520"
  >
    <Alert
      class="mb-4"
      :message="
        binding
          ? `父网卡：${binding.parent_interface}。修改通信网卡会重置验证结果，不改变启停状态。父网卡填错时需删除未使用的绑定后重建。`
          : '新绑定默认停用。使用现有父网卡直连时，无需创建托管网络。'
      "
      show-icon
      type="info"
    />
    <Form ref="formRef" layout="vertical" :model="form">
      <template v-if="!binding">
        <FormItem
          label="节点"
          name="node_id"
          :rules="[{ message: '请选择节点', required: true }]"
        >
          <Select
            v-model:value="form.node_id"
            option-filter-prop="label"
            :options="nodeOptions"
            show-search
          />
        </FormItem>
        <FormItem
          label="地址池"
          name="pool_id"
          :rules="[{ message: '请选择地址池', required: true }]"
        >
          <Select v-model:value="form.pool_id" :options="poolOptions" />
        </FormItem>
        <FormItem
          label="Incus 项目"
          name="project_name"
          :rules="nameRule('Incus 项目')"
        >
          <Input v-model:value="form.project_name" class="font-mono" />
        </FormItem>
        <FormItem extra="虚拟机不能使用 macvlan 绑定" label="模式" name="mode">
          <Select v-model:value="form.mode" :options="modeOptions" />
        </FormItem>
        <FormItem
          v-if="usesParent"
          label="父网卡"
          name="parent_interface"
          :rules="nameRule('父网卡')"
        >
          <AutoComplete
            v-model:value="form.parent_interface"
            class="font-mono"
            :options="parentOptions"
            placeholder="容器上联接口，如 enp14s0"
            @change="form.host_interface = ''"
          />
        </FormItem>
        <FormItem
          v-else
          label="Incus 网络名"
          name="incus_network_name"
          :rules="nameRule('Incus 网络名')"
        >
          <Input
            v-model:value="form.incus_network_name"
            class="font-mono"
            placeholder="如 incusbr0"
          />
        </FormItem>
      </template>
      <template v-if="form.mode === 'macvlan'">
        <FormItem
          label="宿主机通信网卡"
          name="host_interface"
          extra="用于验证和 IP 冲突探测，不作为容器父网卡。留空自动选择。"
          :rules="[
            {
              pattern: /^(?!\.{1,2}$)[\w.-]{1,15}$/,
              message: '请填写有效的接口名（最多 15 字符）',
            },
          ]"
        >
          <AutoComplete
            :value="form.host_interface"
            allow-clear
            :options="hostOptions"
            placeholder="如 macvlan0，可手动填写"
            @update:value="form.host_interface = String($event ?? '')"
          />
        </FormItem>
        <template v-if="!binding">
          <Checkbox v-model:checked="form.create_incus_network"
            >创建 Incus 托管网络</Checkbox
          >
          <p class="text-muted-foreground my-2 text-xs">
            默认直连。仅新容器需要复用 Incus 网络预设时勾选，不创建宿主机网卡。
          </p>
          <FormItem
            v-if="preset"
            label="新 Incus 网络名"
            name="incus_network_name"
            :rules="[
              {
                required: true,
                pattern: /^(?!-)[\w-]{1,15}$/,
                message:
                  '填写 1–15 位字母、数字、下划线或连字符，不能以连字符开头',
              },
            ]"
          >
            <Input
              v-model:value="form.incus_network_name"
              placeholder="如 101cloud-lan"
            />
          </FormItem>
        </template>
        <Alert v-if="issue" :message="issue" show-icon type="warning" />
      </template>
    </Form>
    <template #footer>
      <div class="flex justify-end gap-2">
        <Button @click="open = false">取消</Button>
        <Button
          :disabled="!!issue"
          :loading="action.pending.value"
          type="primary"
          @click="submit"
          >{{ binding ? '保存' : '创建' }}</Button
        >
      </div>
    </template>
  </Drawer>
  <ConfirmAction
    v-model:open="confirmOpen"
    title="在节点创建 Incus 托管网络？"
    :description="`在 ${node?.name} 的 ${form.project_name} 项目创建 ${form.incus_network_name}，父网卡 ${form.parent_interface}。不修改宿主机 IP，不启用 NAT。删除绑定不会删除该 Incus 网络。`"
    ok-text="创建网络并绑定"
    :on-confirm="create"
  />
</template>
