/**
 * 后端接口封装。路径、请求体严格对应 backend/openapi.json 与后端代码。
 * 写操作：调用方传入幂等键（一次用户意图一个）与 If-Match。
 */
import type {
  AuditLog,
  BillingDistribution,
  BillingEvents,
  BillingInstanceOptions,
  BillingInstances,
  BillingOverview,
  BillingPeriod,
  BillingTrend,
  ConsoleKind,
  ConsoleSession,
  CreditAccount,
  CreditAdjustmentResult,
  CreditEnforcement,
  CreateCustomInstance,
  CreateElasticSpec,
  ElasticQuote,
  ElasticQuoteSpec,
  CustomConfig,
  GPUAllocation,
  GPUOption,
  GPUPolicy,
  GPUPolicyConfig,
  ID,
  Image,
  ImageInput,
  ImageNode,
  ImageNodeInput,
  ImageNodesAccepted,
  ImageSource,
  ImageSourceID,
  RemoteImage,
  InitTemplate,
  InitTemplateInput,
  Instance,
  InstanceNetwork,
  InstanceStateRefresh,
  IPAddress,
  LatestMetrics,
  LedgerEntry,
  Limits,
  LimitsInput,
  Me,
  MetricsHistory,
  NetworkBinding,
  NetworkMode,
  NetworkOption,
  NetworkPool,
  Node,
  NodeConnectionInput,
  NodeGPU,
  NodeResources,
  Page,
  Plan,
  PlanInput,
  PolicyKind,
  PolicyVersion,
  PolicyVersions,
  RedemptionCode,
  RegistrationSettings,
  RegistrationSettingsInput,
  ResizeLimits,
  Resources,
  Task,
  TaskAccepted,
  UnmanagedInstance,
  User,
} from './types';
import type { ApiResult } from './request';

import { api, ApiError } from './request';
import { TaskPageSchema, TaskSchema } from './task-schema';

export type Query = Record<string, boolean | number | string | undefined>;

/** 写操作公共参数：幂等键与 If-Match。 */
export interface Write {
  ifMatch?: null | string;
  key?: string;
}

function clean(q: Query = {}): Query {
  const out: Query = {};
  for (const [k, v] of Object.entries(q)) {
    if (v !== undefined && v !== '' && v !== null) out[k] = v;
  }
  return out;
}

const list = <T>(url: string, q?: Query) =>
  api.get<Page<T>>(url, { params: clean(q) });
const detail = <T>(url: string) => api.get<T>(url);
const post = <T>(url: string, body: unknown, w: Write = {}) =>
  api.post<T>(url, { body, idempotencyKey: w.key, ifMatch: w.ifMatch });
const patch = <T>(url: string, body: unknown, w: Write) =>
  api.patch<T>(url, { body, ifMatch: w.ifMatch });
const put = <T>(url: string, body: unknown, w: Write) =>
  api.put<T>(url, { body, ifMatch: w.ifMatch });
const del = <T>(url: string, body: unknown, w: Write) =>
  api.delete<T>(url, { body, idempotencyKey: w.key, ifMatch: w.ifMatch });

function taskResult(result: ApiResult<unknown>): ApiResult<Task> {
  const parsed = TaskSchema.safeParse(result.data);
  if (!parsed.success) {
    throw new ApiError(result.status, { code: 'invalid_response', details: null, message: '任务数据格式异常，请联系管理员' }, result.requestId, null);
  }
  return { ...result, data: parsed.data };
}

/* ---------------- 认证与本人 ---------------- */

export const authApi = {
  registration: () => api.get<{ enabled: boolean }>('/auth/registration', { silentAuth: true }),
  register: (body: { email?: null | string; password: string; username: string }) =>
    api.post<User>('/auth/register', { body, silentAuth: true }),
  login: (username: string, password: string) =>
    api.post<{ csrf_token: string; user: User }>('/auth/login', {
      body: { password, username },
      silentAuth: true,
    }),
  logout: () => api.post('/auth/logout', { body: {}, silentAuth: true }),
  me: (silent = false) => api.get<Me>('/me', { silentAuth: silent }),
  changePassword: (body: { current_password: string; new_password: string }, w: Write) =>
    post<null>('/me/password', body, w),
};

/* ---------------- 普通用户：实例管理与额度 ---------------- */
/** Members may force only the explicit, fully confirmed cleanup-delete operation. */
export type MemberDeleteBody = {
  confirm_name: string;
  delete_data: true;
} & (
  | { cleanup_stuck?: never; confirm_data_loss_risk?: never; mode?: never }
  | { cleanup_stuck: true; confirm_data_loss_risk: true; mode: 'force' }
);


export const memberApi = {
  billingOverview: () => detail<BillingOverview>('/billing/overview'),
  billingEvents: (q: { period: BillingPeriod; page: number; page_size: number }) =>
    api.get<BillingEvents>('/billing/events', { params: clean(q) }),
  billingDistribution: (q: { period: BillingPeriod }) =>
    api.get<BillingDistribution>('/billing/distribution', { params: clean(q) }),
  billingTrend: (q: { period: BillingPeriod; instance_id?: ID }) =>
    api.get<BillingTrend>('/billing/trend', { params: clean(q) }),
  billingInstances: (q: { period: BillingPeriod; instance_id?: ID; search?: string; page: number; page_size: number }) =>
    api.get<BillingInstances>('/billing/instances', { params: clean(q) }),
  billingInstanceOptions: (q: { search?: string; page: number; page_size: number }) =>
    api.get<BillingInstanceOptions>('/billing/instance-options', { params: clean(q) }),
  attachGPU: (id: ID, body: Omit<AttachBody, 'fixed_uuids'>, w: Write) =>
    post<TaskAccepted>(`/instances/${id}/gpu-attachments`, body, w),
  detachGPU: (id: ID, body: { allocation_ids: ID[]; allow_live: boolean }, w: Write) =>
    post<TaskAccepted>(`/instances/${id}/gpu-detachments`, body, w),
  rebindGPU: (id: ID, body: { allocation_ids: ID[]; allow_live: boolean; max_hourly_pt: string }, w: Write) =>
    post<TaskAccepted>(`/instances/${id}/gpu-rebindings`, body, w),
  gpuPolicy: (id: ID) => detail<GPUPolicy>(`/instances/${id}/gpu-policy`),
  putGPUPolicy: (id: ID, body: GPUPolicyConfig, w: Write) =>
    put<GPUPolicy>(`/instances/${id}/gpu-policy`, body, w),
  latest: (id: ID) => detail<LatestMetrics>(`/instances/${id}/metrics/latest`),
  history: (id: ID, q: Query) => api.get<MetricsHistory>(`/instances/${id}/metrics/history`, { params: clean(q) }),
  refreshState: (id: ID, key: string) =>
    post<InstanceStateRefresh>(
      `/instances/${encodeURIComponent(id)}/refresh-state`,
      {},
      { key },
    ),
  rename: (id: ID, name: string, w: Write) => patch<Instance>(`/instances/${id}`, { name }, w),
  power: (id: ID, action: 'restart' | 'start' | 'stop', body: { mode?: 'graceful' }, w: Write) =>
    post<TaskAccepted>(`/instances/${id}/${action}`, body, w),
  delete: (id: ID, body: MemberDeleteBody, w: Write) =>
    del<TaskAccepted>(`/instances/${id}`, body, w),
  resize: (id: ID, body: { confirm_restart?: boolean; resources: Resources }, w: Write) =>
    post<TaskAccepted>(`/instances/${id}/resize`, body, w),
  resizeLimits: (id: ID) => detail<ResizeLimits>(`/instances/${id}/resize-limits`),
  tasks: async (q?: Query): Promise<ApiResult<Page<Task>>> => {
    const result = await api.get<unknown>('/tasks', { params: clean(q) });
    const parsed = TaskPageSchema.safeParse(result.data);
    if (!parsed.success) throw new ApiError(result.status, { code: 'invalid_response', details: null, message: '任务列表数据格式异常，请联系管理员' }, result.requestId, null);
    return { ...result, data: parsed.data };
  },
  create: (body: CreateElasticSpec & { policy_versions: PolicyVersions }, w: Write) =>
    post<TaskAccepted>('/instances', body, w),
  creditAccount: () => detail<CreditAccount>('/credits/account'),
  gpuAllocations: (id: ID) =>
    detail<GPUAllocation[]>(`/instances/${id}/gpu-allocations`),
  instance: (id: ID) => detail<Instance>(`/instances/${encodeURIComponent(id)}`),
  instances: (q?: Query) => list<Instance>('/instances', q),
  network: (id: ID) => detail<InstanceNetwork[]>(`/instances/${id}/network`),
  images: (q?: Query) => list<Image>('/catalog/images', q),
  networkOptions: (q?: Query) => list<NetworkOption>('/catalog/network-options', q),
  plans: (q?: Query) => list<Plan>('/catalog/plans', q),
  quote: (body: ElasticQuoteSpec, w: Write) => post<ElasticQuote>('/quotes', body, w),
  forceStopTask: async (id: ID, w: Write) =>
    taskResult(await post<unknown>(`/tasks/${encodeURIComponent(id)}/force-stop`, { confirm: true }, w)),
  task: async (id: ID): Promise<ApiResult<Task>> =>
    taskResult(await detail<unknown>(`/tasks/${encodeURIComponent(id)}`)),
};

export const memberConsoleApi = {
  create: (id: ID, body: { cols?: number; kind: ConsoleKind; rows?: number }, w: Write) =>
    post<ConsoleSession>(`/instances/${id}/console-sessions`, body, w),
  get: (id: string) => detail<ConsoleSession>(`/console-sessions/${id}`),
  close: (id: string, w: Write) => del<null>(`/console-sessions/${id}`, {}, w),
};

/* ---------------- 管理端：用户 ---------------- */

export const registrationSettingsApi = {
  get: () => detail<RegistrationSettings>('/admin/registration-settings'),
  put: (body: RegistrationSettingsInput, w: Write) =>
    api.put<RegistrationSettings>('/admin/registration-settings', {
      body,
      idempotencyKey: w.key,
      ifMatch: w.ifMatch,
    }),
};

export const usersApi = {
  create: (
    body: {
      credit_policy_version_id: ID;
      email: null | string;
      initial_password: string;
      role: 'admin' | 'user';
      username: string;
    },
    w: Write,
  ) => post<User>('/admin/users', body, w),
  get: (id: ID) => detail<User>(`/admin/users/${id}`),
  limits: (id: ID) => detail<Limits>(`/admin/users/${id}/limits`),
  list: (q?: Query) => list<User>('/admin/users', q),
  putLimits: (id: ID, body: LimitsInput, w: Write) =>
    put<Limits>(`/admin/users/${id}/limits`, body, w),
  resetPassword: (id: ID, body: { new_password: string }, w: Write) =>
    post<null>(`/admin/users/${id}/reset-password`, body, w),
  update: (
    id: ID,
    body: Partial<{
      email: null | string;
      role: 'admin' | 'user';
      status: 'active' | 'disabled';
    }>,
    w: Write,
  ) => patch<User>(`/admin/users/${id}`, body, w),
};

/* ---------------- 管理端：节点与 GPU ---------------- */

export interface NodeCreate {
  allocatable: Node['allocatable'];
  connection: NodeConnectionInput;
  defaults: Node['defaults'];
  metrics_policy_id: ID;
  name: string;
}

export const nodesApi = {
  create: (body: NodeCreate, w: Write) => post<Node>('/admin/nodes', body, w),
  drain: (id: ID, w: Write) =>
    post<TaskAccepted>(
      `/admin/nodes/${id}/drain`,
      { mode: 'prevent_new_allocations' },
      w,
    ),
  get: (id: ID) => detail<Node>(`/admin/nodes/${id}`),
  gpu: (id: ID, gpuId: ID) =>
    detail<NodeGPU>(`/admin/nodes/${id}/gpus/${gpuId}`),
  gpus: (id: ID, q?: Query) => list<NodeGPU>(`/admin/nodes/${id}/gpus`, q),
  importInstance: (
    id: ID,
    body: {
      approved_config: CustomConfig;
      incus_uuid: string;
      owner_user_id: ID;
      policy_versions: PolicyVersions;
    },
    w: Write,
  ) => post<TaskAccepted>(`/admin/nodes/${id}/instance-imports`, body, w),
  list: (q?: Query) => list<Node>('/admin/nodes', q),
  probe: (id: ID, w: Write) =>
    post<TaskAccepted>(`/admin/nodes/${id}/probe`, {}, w),
  replaceConnection: (
    id: ID,
    body: { connection: NodeConnectionInput },
    w: Write,
  ) => put<Node>(`/admin/nodes/${id}/connection`, body, w),
  resources: (id: ID) => detail<NodeResources>(`/admin/nodes/${id}/resources`),
  unmanaged: (id: ID, q?: Query) =>
    list<UnmanagedInstance>(`/admin/nodes/${id}/unmanaged-instances`, q),
  update: (
    id: ID,
    body: Partial<{
      administrative_state: Node['administrative_state'];
      allocatable: Node['allocatable'];
      metrics_policy_id: ID;
      name: string;
    }>,
    w: Write,
  ) => patch<Node>(`/admin/nodes/${id}`, body, w),
  updateGPU: (
    id: ID,
    gpuId: ID,
    body: Partial<{
      max_allocations: number;
      status: NodeGPU['status'];
    }>,
    w: Write,
  ) => patch<NodeGPU>(`/admin/nodes/${id}/gpus/${gpuId}`, body, w),
};

/* ---------------- 管理端：网络 ---------------- */

export const networkApi = {
  addAddresses: (poolId: ID, addresses: string[], w: Write) =>
    post<{ registered: string }>(
      `/admin/network-pools/${poolId}/addresses`,
      { addresses },
      w,
    ),
  addresses: (poolId: ID, q?: Query) =>
    list<IPAddress>(`/admin/network-pools/${poolId}/addresses`, q),
  binding: (id: ID) =>
    detail<NetworkBinding>(`/admin/node-network-bindings/${id}`),
  bindings: (q?: Query) =>
    list<NetworkBinding>('/admin/node-network-bindings', q),
  createBinding: (
    body: {
      create_incus_network?: boolean;
      host_interface?: string;
      incus_network_name?: string;
      mode: NetworkMode;
      node_id: ID;
      parent_interface?: string;
      pool_id: ID;
      project_name: string;
    },
    w: Write,
  ) => post<NetworkBinding>('/admin/node-network-bindings', body, w),
  createPool: (
    body: {
      cidr: string;
      dns_servers: string[];
      gateway: string;
      name: string;
      range_end: string;
      range_start: string;
    },
    w: Write,
  ) => post<NetworkPool>('/admin/network-pools', body, w),
  deleteBinding: (id: ID, w: Write) =>
    del<null>(`/admin/node-network-bindings/${id}`, {}, w),
  deletePool: (id: ID, w: Write) =>
    del<null>(`/admin/network-pools/${id}`, {}, w),
  pool: (id: ID) => detail<NetworkPool>(`/admin/network-pools/${id}`),
  pools: (q?: Query) => list<NetworkPool>('/admin/network-pools', q),
  updateBinding: (id: ID, status: 'active' | 'disabled', w: Write) =>
    patch<NetworkBinding>(`/admin/node-network-bindings/${id}`, { status }, w),
  updateHostInterface: (id: ID, host_interface: string, w: Write) =>
    patch<NetworkBinding>(`/admin/node-network-bindings/${id}`, { host_interface }, w),
  updatePool: (
    id: ID,
    body: Partial<{
      dns_servers: string[];
      gateway: string;
      name: string;
      range_start: string;
      range_end: string;
      status: 'active' | 'disabled';
    }>,
    w: Write,
  ) => patch<NetworkPool>(`/admin/network-pools/${id}`, body, w),
  validateBinding: (id: ID, w: Write) =>
    post<TaskAccepted>(`/admin/node-network-bindings/${id}/validate`, {}, w),
};

/* ---------------- 管理端：实例 ---------------- */

export type PowerMode = 'force' | 'graceful';

export interface AttachBody {
  access_mode: 'exclusive' | 'shared';
  allow_live: boolean;
  count: number;
  fixed_uuids?: string[];
  max_hourly_pt: string;
  model: null | string;
}

const ai = (id: ID, path = '') => `/admin/instances/${id}${path}`;

export const instancesApi = {
  attachGPU: (id: ID, body: AttachBody, w: Write) =>
    post<TaskAccepted>(ai(id, '/gpu-attachments'), body, w),
  createCustom: (
    body: CreateCustomInstance,
    w: Write,
  ) => post<TaskAccepted>('/admin/custom-instances', body, w),
  delete: (
    id: ID,
    body: { cleanup_stuck?: boolean; confirm_data_loss_risk?: boolean; confirm_name: string; delete_data: true; mode?: 'force' },
    w: Write,
  ) => del<TaskAccepted>(ai(id), body, w),
  detachGPU: (
    id: ID,
    body: { allocation_ids: ID[]; allow_live: boolean },
    w: Write,
  ) => post<TaskAccepted>(ai(id, '/gpu-detachments'), body, w),
  get: (id: ID) => detail<Instance>(ai(id)),
  gpuAllocations: (id: ID) =>
    detail<GPUAllocation[]>(ai(id, '/gpu-allocations')),
  gpuPolicy: (id: ID) => detail<GPUPolicy>(ai(id, '/gpu-policy')),
  putGPUPricingPolicy: (id: ID, body: { policy_version_id: ID }, w: Write) =>
    put<{ policy_versions: PolicyVersions; revision: string }>(ai(id, '/gpu-pricing-policy'), body, w),
  history: (id: ID, q: Query) =>
    api.get<MetricsHistory>(ai(id, '/metrics/history'), { params: clean(q) }),
  latest: (id: ID) => detail<LatestMetrics>(ai(id, '/metrics/latest')),
  list: (q?: Query) => list<Instance>('/admin/instances', q),
  network: (id: ID) => detail<InstanceNetwork[]>(ai(id, '/network')),
  power: (
    id: ID,
    action: 'restart' | 'start' | 'stop',
    body: { confirm_data_loss_risk?: boolean; mode?: PowerMode },
    w: Write,
  ) => post<TaskAccepted>(ai(id, `/${action}`), body, w),
  putGPUPolicy: (
    id: ID,
    body: GPUPolicyConfig & {
      allowed_user_actions?: string[];
      gpu_user_permissions?: Record<string, boolean>;
    },
    w: Write,
  ) => put<GPUPolicy>(ai(id, '/gpu-policy'), body, w),
  rebindGPU: (
    id: ID,
    body: {
      allocation_ids: ID[];
      allow_live: boolean;
      fixed_uuids?: string[];
      max_hourly_pt: string;
    },
    w: Write,
  ) => post<TaskAccepted>(ai(id, '/gpu-rebindings'), body, w),
  refreshState: (id: ID, key: string) =>
    post<InstanceStateRefresh>(
      ai(encodeURIComponent(id), '/refresh-state'),
      {},
      { key },
    ),
  rename: (id: ID, name: string, w: Write) =>
    patch<Instance>(ai(id), { name }, w),
  resize: (
    id: ID,
    body: { confirm_restart?: boolean; resources: Resources },
    w: Write,
  ) => post<TaskAccepted>(ai(id, '/resize'), body, w),
  resizeLimits: (id: ID) => detail<ResizeLimits>(ai(id, '/resize-limits')),
};

/* ---------------- 管理端：控制台 ---------------- */

export const consoleApi = {
  close: (sessionId: string, w: Write) =>
    del<null>(`/admin/console-sessions/${sessionId}`, {}, w),
  create: (
    instanceId: ID,
    body: { cols?: number; kind: ConsoleKind; rows?: number },
    w: Write,
  ) => post<ConsoleSession>(ai(instanceId, '/console-sessions'), body, w),
  get: (sessionId: string) =>
    detail<ConsoleSession>(`/admin/console-sessions/${sessionId}`),
};

/* ---------------- 管理端：产品目录 ---------------- */

export const catalogApi = {
  createImage: (body: ImageInput, w: Write) => post<Image>('/admin/images', body, w),
  imageSources: () => detail<{ items: ImageSource[] }>('/admin/image-sources'),
  remoteImages: (nodeId: ID, sourceId: ImageSourceID, q: Query = {}) =>
    api.get<{ items: RemoteImage[] }>(`/admin/nodes/${nodeId}/remote-images`, { params: clean({ ...q, source_id: sourceId }) }),
  imageNodes: (id: ID) => detail<{ items: ImageNode[] }>(`/admin/images/${id}/nodes`),
  prepareImageNodes: (id: ID, nodes: ImageNodeInput[], w: Write) =>
    post<ImageNodesAccepted>(`/admin/images/${id}/nodes`, { nodes }, w),
  createPlan: (body: PlanInput, w: Write) =>
    post<Plan>('/admin/plans', body, w),
  createTemplate: (body: InitTemplateInput, w: Write) =>
    post<InitTemplate>('/admin/init-templates', body, w),
  gpuOptions: (q?: Query) => list<GPUOption>('/admin/catalog/gpu-options', q),
  image: (id: ID) => detail<Image>(`/admin/images/${id}`),
  images: (q?: Query) => list<Image>('/admin/images', q),
  networkOptions: (q: Query) =>
    list<NetworkOption>('/catalog/network-options', q),
  plan: (id: ID) => detail<Plan>(`/admin/plans/${id}`),
  plans: (q?: Query) => list<Plan>('/admin/plans', q),
  enablePlan: (id: ID, w: Write) =>
    post<Plan>(`/admin/plans/${id}/enable`, {}, w),
  publishTemplate: (id: ID, w: Write) =>
    post<InitTemplate>(`/admin/init-templates/${id}/publish`, {}, w),
  disablePlan: (id: ID, w: Write) =>
    post<Plan>(`/admin/plans/${id}/disable`, {}, w),
  retireTemplate: (id: ID, w: Write) =>
    post<InitTemplate>(`/admin/init-templates/${id}/retire`, {}, w),
  template: (id: ID) => detail<InitTemplate>(`/admin/init-templates/${id}`),
  templates: (q?: Query) => list<InitTemplate>('/admin/init-templates', q),
  updateImage: (
    id: ID,
    body: Partial<{ properties: Image['properties']; status: Image['status'] }>,
    w: Write,
  ) => patch<Image>(`/admin/images/${id}`, body, w),
  updatePlan: (
    id: ID,
    body: Partial<PlanInput>,
    w: Write,
  ) => patch<Plan>(`/admin/plans/${id}`, body, w),
  /** 后端只接受草稿模板的 name/script/parameter_schema/timeout_seconds/phase。 */
  updateTemplate: (
    id: ID,
    body: Partial<Omit<InitTemplateInput, 'code' | 'version'>>,
    w: Write,
  ) => patch<InitTemplate>(`/admin/init-templates/${id}`, body, w),
};

/* ---------------- 管理端：政策 ---------------- */

const pv = (kind: PolicyKind, path = '') =>
  `/admin/policies/${kind}/versions${path}`;

export const policiesApi = {
  create: (
    kind: PolicyKind,
    body: { code: string; config: Record<string, unknown>; version: string },
    w: Write,
  ) => post<PolicyVersion>(pv(kind), body, w),
  get: (kind: PolicyKind, id: ID) => detail<PolicyVersion>(pv(kind, `/${id}`)),
  list: (kind: PolicyKind, q?: Query) => list<PolicyVersion>(pv(kind), q),
  remove: (kind: PolicyKind, id: ID, w: Write) =>
    del<null>(pv(kind, `/${id}`), {}, w),
  update: (
    kind: PolicyKind,
    id: ID,
    config: Record<string, unknown>,
    w: Write,
  ) => patch<PolicyVersion>(pv(kind, `/${id}`), { config }, w),
};

/* ---------------- 管理端：财务 ---------------- */

export const financeApi = {
  createAccount: (body: { policy_version_id: ID; user_id: ID }, w: Write) =>
    post<CreditAccount>('/admin/credit-accounts', body, w),
  account: (id: ID) => detail<CreditAccount>(`/admin/credit-accounts/${id}`),
  accounts: (q?: Query) => list<CreditAccount>('/admin/credit-accounts', q),
  adjust: (
    id: ID,
    body: { amount_pt: string; expires_at: null | string },
    w: Write,
  ) =>
    post<CreditAdjustmentResult>(
      `/admin/credit-accounts/${id}/adjustments`,
      body,
      w,
    ),
  codes: (q?: Query) => list<RedemptionCode>('/admin/redemption-codes', q),
  createCodes: (
    body: {
      amount_pt: string;
      count: number;
      expires_at: string;
      max_redemptions: number;
    },
    w: Write,
  ) =>
    post<{
      codes_revealable?: boolean;
      items?: RedemptionCode[];
      record_ids?: ID[];
    }>('/admin/redemption-codes', body, w),
  disableCode: (id: ID, w: Write) =>
    post<RedemptionCode>(`/admin/redemption-codes/${id}/disable`, {}, w),
  enforcement: (id: ID) =>
    detail<CreditEnforcement>(`/admin/credit-enforcements/${id}`),
  enforcements: (q?: Query) =>
    list<CreditEnforcement>('/admin/credit-enforcements', q),
  extend: (id: ID, body: { shutdown_deadline: string }, w: Write) =>
    post<CreditEnforcement>(`/admin/credit-enforcements/${id}/extend`, body, w),
  ledger: (q?: Query) => list<LedgerEntry>('/admin/credit-ledger', q),
  reconcileEnforcement: (id: ID, w: Write) =>
    post<TaskAccepted>(`/admin/credit-enforcements/${id}/reconcile`, {}, w),
  switchPolicy: (id: ID, body: { policy_version_id: ID }, w: Write) =>
    patch<CreditAccount>(`/admin/credit-accounts/${id}`, body, w),
};

/* ---------------- 管理端：任务与审计 ---------------- */

export const opsApi = {
  audit: (q?: Query) => list<AuditLog>('/admin/audit-logs', q),
  forceStopTask: async (id: ID, w: Write) =>
    taskResult(await post<unknown>(`/admin/tasks/${encodeURIComponent(id)}/force-stop`, { confirm: true }, w)),
  reconcile: (id: ID, w: Write) =>
    post<TaskAccepted>(`/admin/tasks/${id}/reconcile`, {}, w),
  task: async (id: ID): Promise<ApiResult<Task>> =>
    taskResult(await detail<unknown>(`/admin/tasks/${encodeURIComponent(id)}`)),
  tasks: async (q?: Query): Promise<ApiResult<Page<Task>>> => {
    const result = await api.get<unknown>('/admin/tasks', { params: clean(q) });
    const parsed = TaskPageSchema.safeParse(result.data);
    if (!parsed.success) {
      throw new ApiError(result.status, { code: 'invalid_response', details: null, message: '任务列表数据格式异常，请联系管理员' }, result.requestId, null);
    }
    return { ...result, data: parsed.data };
  },
};

/** 取完游标分页的全部项（用于下拉选项等小集合，最多 pages 页）。 */
export async function listAll<T>(
  fetcher: (q: Query) => Promise<ApiResult<Page<T>>>,
  q: Query = {},
  pages = 10,
): Promise<T[]> {
  const out: T[] = [];
  let cursor: string | undefined;
  for (let i = 0; i < pages; i++) {
    const r = await fetcher({ ...q, cursor, limit: 100 });
    out.push(...r.data.items);
    if (!r.data.next_cursor) break;
    cursor = r.data.next_cursor;
  }
  return out;
}
