import { request } from "../request";

// IDs and CAS versions deliberately remain decimal strings across the wire/UI.
export interface PluginStatus {
  plugin_id: string;
  desired_enabled: boolean;
  desired_generation: string;
  observed_generation: string;
  desired_digest: string;
  observed_digest: string;
  operation_id: string;
  phase: string;
  block_reasons: string[];
  reconciliation_pending: boolean;
  uninstalled: boolean;
  approved_scopes: string[];
  runtime_available: boolean;
}
export interface PluginCommand {
  confirm_paid?: boolean;
  plugin_id: string;
  operation_id: string;
  action:
    | "import"
    | "enable"
    | "upgrade"
    | "rollback"
    | "disable"
    | "uninstall";
  target_digest: string;
  expected_generation: string;
  approved_scopes: string[];
}
export interface PluginOperation {
  operation_id: string;
  plugin_id: string;
  action: string;
  target_generation: string;
  phase: string;
  failure_code: string;
  status?: PluginStatus;
}
export interface PluginPackage {
  entitlement_mode: "free" | "paid";
  plugin_id: string;
  version: string;
  digest: string;
  scopes: string[];
}
export interface PluginConfig {
  schema_version: number;
  revision: string;
  enabled: boolean;
  allowed_level_ids: string[];
}
export interface PluginRule {
  plugin_id: string;
  product_id: string;
  required: boolean;
  requirement_revision: string;
  config?: PluginConfig;
  generation: string;
  config_valid: boolean;
  error_code: string;
}
export interface PluginSchema {
  plugin_id: string;
  generation: string;
  config_schema_json: string;
  ui_schema_json: string;
  runtime_available: boolean;
}
export interface PluginLevel {
  id: string;
  name: string;
  enabled: boolean;
}
export interface PluginImpact {
  affected_total: string;
  visible_product_ids: string[];
  truncated: boolean;
}
// 插件渠道驱动：只读接口，字段与后端 driver_http.go 一致。
export interface PluginDriver {
  plugin_id: string;
  version: string;
  state: "active" | "restricted" | "blocked";
  reason: string;
  spec: {
    displayName: string;
    instructions: string;
    credentials: {
      key: string;
      label: string;
      secret: boolean;
      required: boolean;
    }[];
    optional: string[];
  };
}
export interface PluginDriverImpact {
  connections: { id: string; name: string }[];
  open_orders_total: number;
  open_order_ids: string[];
  truncated: boolean;
}
export interface PluginFiles {
  descriptor: File;
  signature: File;
  archive: File;
}
// Go's JSON codec omits proto3 zero values. Normalize only successful DTOs;
// request failures must never manufacture an empty or disabled configuration.
export function normalizePluginRule(rule: PluginRule): PluginRule {
  return {
    ...rule,
    required: rule.required ?? false,
    config_valid: rule.config_valid ?? false,
    config: rule.config
      ? {
          ...rule.config,
          enabled: rule.config.enabled ?? false,
          allowed_level_ids: rule.config.allowed_level_ids ?? [],
        }
      : undefined,
  };
}
const root = "/api/v1/admin";
const segment = encodeURIComponent;
const product = (id: string) => `${root}/products/${segment(id)}`;
const ruleURL = (productId: string, id: string) =>
  `${product(productId)}/plugin-rules/${segment(id)}`;
export const fetchPlugins = () =>
  request<{ plugins: PluginStatus[]; instance_management_allowed: boolean }>({
    url: `${root}/plugins`,
    silentError: true,
  });
export const fetchPluginOperation = (id: string) =>
  request<PluginOperation>({
    url: `${root}/plugins/operations/${segment(id)}`,
    silentError: true,
  });
export const fetchPluginImpact = (id: string) =>
  request<PluginImpact>({
    url: `${root}/plugins/${segment(id)}/impact`,
    silentError: true,
  });
export const fetchPluginDrivers = () =>
  request<{ drivers: PluginDriver[] }>({
    url: `${root}/plugins/drivers`,
    silentError: true,
  });
export const fetchPluginDriverImpact = (id: string) =>
  request<PluginDriverImpact>({
    url: `${root}/plugins/${segment(id)}/driver-impact`,
    silentError: true,
  });
export const operatePlugin = (data: PluginCommand) =>
  request<PluginOperation>({
    url: `${root}/plugins/${segment(data.plugin_id)}/operations`,
    method: "post",
    data,
    silentError: true,
  });
function upload<T>(
  action: "inspect" | "import",
  command: PluginCommand,
  files: PluginFiles,
) {
  const data = new FormData();
  data.append("command", JSON.stringify(command));
  for (const name of ["descriptor", "signature", "archive"] as const)
    data.append(name, files[name]);
  return request<T>({
    url: `${root}/plugins/${action}`,
    method: "post",
    data,
    headers: { "Content-Type": undefined },
    timeout: 60000,
    silentError: true,
  });
}
export const inspectPlugin = (command: PluginCommand, files: PluginFiles) =>
  upload<PluginPackage>("inspect", command, files);
export const importPlugin = (command: PluginCommand, files: PluginFiles) =>
  upload<PluginOperation>("import", command, files);
export const fetchPluginContributions = (id: string) =>
  request<{ contributions: PluginSchema[]; unavailable_reasons: string[] }>({
    url: `${root}/plugins/contributions`,
    params: { product_id: id },
    silentError: true,
  });
export const fetchProductPluginRules = (id: string) =>
  request<{ rules: PluginRule[] }>({
    url: `${product(id)}/plugin-rules`,
    silentError: true,
  });
export const fetchProductPluginRule = (id: string, pluginId: string) =>
  request<PluginRule>({ url: ruleURL(id, pluginId), silentError: true });
export const fetchPluginLevels = (id: string) =>
  request<{ options: PluginLevel[] }>({
    url: `${product(id)}/plugin-level-options`,
    silentError: true,
  });
export const savePluginRule = (rule: PluginRule, config: PluginConfig) =>
  request<PluginRule>({
    url: ruleURL(rule.product_id, rule.plugin_id),
    method: "put",
    silentError: true,
    data: {
      config,
      expected_generation: rule.generation,
      expected_config_revision: rule.config?.revision,
      expected_requirement_revision: rule.requirement_revision,
      schema_version: config.schema_version,
    },
  });
export const releasePluginRule = (rule: PluginRule) =>
  request<PluginRule>({
    url: `${ruleURL(rule.product_id, rule.plugin_id)}/release`,
    method: "post",
    silentError: true,
    data: { expected_requirement_revision: rule.requirement_revision },
  });

export interface MarketEntry {
  name: string;
  descriptor: { pluginId: string; version: string; archiveSHA256: string };
  manifest: {
    entitlement: { mode: "free" | "paid" };
    scopes: string[];
    core: { minInclusive: string; maxExclusive: string };
  };
}
export interface MarketCatalog {
  catalog: { origin: string; revision: string; entries: MarketEntry[] };
  incompatible: Record<string, string>;
}
const marketRoot = `${root}/plugins/market`;
export const fetchMarketConfig = () =>
  request<{ origin: string }>({
    url: `${marketRoot}/config`,
    silentError: true,
  });
export const saveMarketConfig = (origin: string) =>
  request<{ origin: string }>({
    url: `${marketRoot}/config`,
    method: "put",
    data: { origin },
    silentError: true,
  });
export const fetchMarketCatalog = () =>
  request<MarketCatalog>({
    url: `${marketRoot}/catalog`,
    timeout: 30000,
    silentError: true,
  });
export const inspectMarketPlugin = (
  origin: string,
  version: string,
  command: PluginCommand,
) =>
  request<PluginPackage>({
    url: `${marketRoot}/inspect`,
    method: "post",
    data: { origin, version, command },
    timeout: 30000,
    silentError: true,
  });
export const installMarketPlugin = (
  origin: string,
  version: string,
  command: PluginCommand,
) =>
  request<PluginOperation>({
    url: `${marketRoot}/install`,
    method: "post",
    data: { origin, version, command },
    timeout: 30000,
    silentError: true,
  });

export interface PluginEntitlements {
  ready: boolean;
  instanceId?: string;
  issuer?: string;
  purchaseAvailable?: boolean;
  licenses?: {
    pluginId: string;
    issuer: string;
    revision: string;
    expiresAt: number;
    status: string;
  }[];
}
export const fetchPluginEntitlements = () =>
  request<PluginEntitlements>({
    url: `${root}/plugins/market/entitlements`,
    silentError: true,
  });
export const installPluginEntitlement = (data: unknown) =>
  request<PluginEntitlements>({
    url: `${root}/plugins/market/license`,
    method: "POST",
    data,
    silentError: true,
  });

export interface MarketBinding {
  state: string;
  origin: string;
  instanceId: string;
  userCode?: string;
  accountId?: string;
  accountName?: string;
  version?: string;
  expiresAt?: number;
  lastSync?: number;
  safetyCheckedAt?: number;
}
export const fetchMarketBinding = () =>
  request<MarketBinding>({ url: `${marketRoot}/binding`, silentError: true });
export const operateMarketBinding = (
  action: string,
  accountId?: string,
  confirm = false,
) =>
  request<MarketBinding>({
    url: `${marketRoot}/binding`,
    method: "POST",
    data: { action, accountId, confirm },
    timeout: 30000,
    silentError: true,
  });

export const installPluginSafetyPolicy = (data: unknown) =>
  request<PluginEntitlements>({
    url: "/api/v1/admin/plugins/market/revocations",
    method: "post",
    data,
    silentError: true,
  });

// ── 第三代插件：声明式设置、删除数据、后台界面清单与后台接口（服务端 settings_http.go、ui_http.go、route_http.go） ──

export type PluginSettingType = "text" | "number" | "switch" | "select" | "secret";
// 敏感字段只有 set（是否已设置），永远没有 value。
export interface PluginSettingField {
  key: string;
  type: PluginSettingType;
  label: string;
  required: boolean;
  default?: unknown;
  options?: { value: string; label: string }[];
  value?: unknown;
  set: boolean;
}
export interface PluginSettingsView {
  plugin_id: string;
  revision: string;
  fields: PluginSettingField[];
}
const settingsURL = (id: string) => `${root}/plugins/${segment(id)}/settings`;
export const fetchPluginSettings = (id: string) =>
  request<PluginSettingsView>({ url: settingsURL(id), silentError: true });
// 敏感字段传空串或不传表示不修改；普通字段不传表示恢复默认值。
export const savePluginSettings = (id: string, values: Record<string, unknown>) =>
  request<PluginSettingsView>({
    url: settingsURL(id),
    method: "put",
    data: { values },
    silentError: true,
  });
// 只能在插件卸载后调用（服务端校验），删除插件保存的设置与记录。
export const purgePluginData = (id: string) =>
  request<{ plugin_id: string; purged: boolean }>({
    url: `${root}/plugins/${segment(id)}/data/purge`,
    method: "post",
    silentError: true,
  });

export interface PluginUIPage {
  id: string;
  mount: string;
  entry: string;
  title: string;
  icon?: string;
  width?: number;
  height?: number;
  bridge: string[]; // 本页面可经通道调用的接口
}
export interface PluginUIPlugin {
  plugin_id: string;
  digest: string;
  pages: PluginUIPage[];
  inject: { target: string; entry: string }[]; // 只有官方签名插件才有
}
// 后台界面清单：只列正常状态的插件；需要 plugin:use。
export const fetchAdminPluginUI = () =>
  request<{ plugins: PluginUIPlugin[] }>({ url: `${root}/plugins/ui`, silentError: true });
// 声明了注入权限的已安装插件的注入资格；不能注入时 reason 为原因代码（如 official_signature_required）。需要 plugin:read。
export interface PluginInjectEligibility {
  plugin_id: string;
  eligible: boolean;
  reason: string;
}
export const fetchInjectEligibility = () =>
  request<{ plugins: PluginInjectEligibility[] }>({
    url: `${root}/plugins/inject-eligibility`,
    silentError: true,
  });
// 插件界面文件地址（同源，地址带安装包摘要）。
export const pluginUIPath = (p: PluginUIPlugin, entry: string) =>
  `/plugin-ui/${segment(p.plugin_id)}/${p.digest}/${entry.replace(/^ui\//, "")}`;
// 插件后台接口地址。调用不走共用的 request（见 components/plugin/route-call.ts）。
export const adminPluginRoutePath = (id: string, route: string) =>
  `${root}/plugins/${segment(id)}/routes/${segment(route)}`;

// ── 后台内购买：获取意向（服务端 acquisition.go；要求主站超管 + plugin:manage） ──

export type AcquisitionKind = "purchase" | "renew" | "trial";
export type AcquisitionPhase =
  | "awaiting_payment"
  | "installing"
  | "enabled"
  | "needs_confirmation"
  | "failed"
  | "expired";
// 进度对象只来自服务端；阶段只看这里，小窗消息不改变阶段。
export interface PluginAcquisition {
  id: string;
  kind: AcquisitionKind;
  pluginId: string;
  version: string;
  digest: string;
  approvedScopes: string[];
  free: boolean;
  priceRevision?: string;
  phase: AcquisitionPhase;
  reason?: string;
  newerVersion?: string;
  // 仅绑定意向（未绑定时发起，裁定 R29）绑定后解析出的该版本权限，只作展示。
  requiredScopes?: string[];
  // 仅绑定意向：小窗只登录与绑定，绑定后停在 scopes_unconfirmed，永不付款或安装。
  bindOnly?: boolean;
  orderIds?: string[];
  createdAt: number;
  expiresAt: number;
  updatedAt: number;
  bindingState?: string;
  accountName?: string;
}
// 未绑定实例的付费购买或试用不带摘要、权限与价格修订（digest 为空串、approvedScopes 为空）：
// 服务端返回“仅绑定”结账地址（bind=1），绑定后只解析权限并停在待确认（scopes_unconfirmed），
// 管理员确认后另建带摘要与权限的意向付款（裁定 R29）。
export interface AcquisitionRequest {
  pluginId: string;
  version: string;
  digest: string;
  approvedScopes: string[];
  priceRevision?: string;
  returnOrigin: string;
  kind: AcquisitionKind;
}
// checkoutUrl 可能带配对码片段：只交给小窗，不写日志、不存储。
export interface AcquisitionCreated {
  acquisition: PluginAcquisition;
  checkoutUrl?: string;
  nonce?: string;
  owned?: boolean;
}
const acquisitionRoot = `${marketRoot}/acquisitions`;
// 创建、查进度、重试都会在服务端推进一次（最长约 2 分钟），超时放宽。
const acquisitionTimeout = 130000;
export const createAcquisition = (data: AcquisitionRequest) =>
  request<AcquisitionCreated>({
    url: acquisitionRoot,
    method: "post",
    data,
    timeout: acquisitionTimeout,
    silentError: true,
  });
export const fetchAcquisitions = () =>
  request<{ items: PluginAcquisition[] }>({
    url: acquisitionRoot,
    silentError: true,
  });
export const fetchAcquisition = (id: string) =>
  request<PluginAcquisition>({
    url: `${acquisitionRoot}/${segment(id)}`,
    timeout: acquisitionTimeout,
    silentError: true,
  });
export const retryAcquisition = (id: string, orderId?: string) =>
  request<PluginAcquisition>({
    url: `${acquisitionRoot}/${segment(id)}/retry`,
    method: "post",
    data: orderId ? { orderId } : {},
    timeout: acquisitionTimeout,
    silentError: true,
  });
/** 结账小窗关闭后核对一次：等待付款时服务端越过同步节流，不重置失败或待确认的意向。 */
export const checkAcquisitionAfterPopup = (id: string) =>
  request<PluginAcquisition>({
    url: `${acquisitionRoot}/${segment(id)}/retry`,
    method: "post",
    data: { popupClosed: true },
    timeout: acquisitionTimeout,
    silentError: true,
  });
