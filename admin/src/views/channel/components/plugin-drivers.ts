// 插件渠道驱动：渠道页用到的纯函数。driver 字段取值为 "plugin:<插件ID>"。
import { $t } from "@/locales";
import type { PluginDriver } from "@/service/api/plugin";

export const PLUGIN_DRIVER_PREFIX = "plugin:";

export function isPluginDriver(driver: string): boolean {
  return driver.startsWith(PLUGIN_DRIVER_PREFIX);
}

function pluginIdOf(driver: string): string {
  return driver.slice(PLUGIN_DRIVER_PREFIX.length);
}

export function pluginDriverOf(
  driver: string,
  drivers: PluginDriver[],
): PluginDriver | undefined {
  if (!isPluginDriver(driver)) return undefined;
  const id = pluginIdOf(driver);
  return drivers.find((d) => d.plugin_id === id);
}

const tagged = (d: PluginDriver) =>
  `${d.spec.displayName || d.plugin_id}（${$t("plugin.driverTag")}）`;

// 只有 active 的驱动可被新渠道选用。
export function driverSelectOptions(
  drivers: PluginDriver[],
): { label: string; value: string; disabled: boolean }[] {
  return drivers.map((d) => ({
    label: tagged(d),
    value: PLUGIN_DRIVER_PREFIX + d.plugin_id,
    disabled: d.state !== "active",
  }));
}

export function driverLabel(driver: string, drivers: PluginDriver[]): string {
  const found = pluginDriverOf(driver, drivers);
  if (found) return tagged(found);
  return $t("plugin.driverNotInstalledLabel", { id: pluginIdOf(driver) });
}

const reasonKeys: Record<string, App.I18n.I18nKey> = {
  plugin_disabled: "plugin.driverReasonPluginDisabled",
  entitlement_expired: "plugin.driverReasonEntitlementExpired",
  entitlement_revoked: "plugin.driverReasonEntitlementRevoked",
  entitlement_missing: "plugin.driverReasonEntitlementMissing",
  entitlement_not_yet_valid: "plugin.driverReasonEntitlementNotYetValid",
  security_revoked: "plugin.driverReasonSecurityRevoked",
  incompatible: "plugin.driverReasonIncompatible",
  package_missing: "plugin.driverReasonPackageMissing",
  runtime_fault: "plugin.driverReasonRuntimeFault",
  not_installed: "plugin.driverReasonNotInstalled",
  not_a_driver: "plugin.driverReasonNotADriver",
};

// 驱动不可用原因的说明文字；未知原因按不兼容处理。
export function driverReasonText(reason: string): string {
  return $t(reasonKeys[reason] ?? reasonKeys.incompatible);
}

// 内置驱动和 active 的插件驱动返回空串；找不到插件按“未安装”处理；未知原因按不兼容处理。
export function driverProblem(driver: string, drivers: PluginDriver[]): string {
  if (!isPluginDriver(driver)) return "";
  const found = pluginDriverOf(driver, drivers);
  if (!found) return $t(reasonKeys.not_installed);
  if (found.state === "active") return "";
  return driverReasonText(found.reason);
}
