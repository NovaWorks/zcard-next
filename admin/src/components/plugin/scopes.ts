// 插件权限的中文说明；未知权限原样显示，不丢信息。
import { $t } from "@/locales";

export interface ScopeLine {
  code: string;
  text: string;
}

const NET_HOST_PREFIX = "net:host:";
const known: Record<string, App.I18n.I18nKey> = {
  "supply:adapter": "plugin.scopeSupplyAdapter",
  "net:outbound": "plugin.scopeNetOutbound",
  "order:validate": "plugin.scopeOrderValidate",
  "plugin:config:read": "plugin.scopeConfigRead",
  "storefront:member:read": "plugin.scopeMemberRead",
  "ui:inject:storefront": "plugin.scopeInjectStorefront",
  "ui:inject:admin": "plugin.scopeInjectAdmin",
};

// 需要在安装、升级、启用确认中醒目提示的权限（注入界面与会员信息）。
const warnings: Record<string, App.I18n.I18nKey> = {
  "ui:inject:storefront": "plugin.injectWarningStorefront",
  "ui:inject:admin": "plugin.injectWarningAdmin",
  "storefront:member:read": "plugin.memberReadWarning",
};

export function scopeLine(scope: string): ScopeLine {
  if (scope.startsWith(NET_HOST_PREFIX))
    return {
      code: scope,
      text: $t("plugin.scopeNetHost", { host: scope.slice(NET_HOST_PREFIX.length) }),
    };
  return { code: scope, text: known[scope] ? $t(known[scope]) : "" };
}

export const scopeLines = (scopes?: string[]): ScopeLine[] =>
  (scopes ?? []).map(scopeLine);

/** 返回需要醒目提示的权限说明（按清单顺序，去重）。 */
export const scopeWarnings = (scopes?: string[]): ScopeLine[] =>
  [...new Set(scopes ?? [])]
    .filter((code) => warnings[code])
    .map((code) => ({ code, text: $t(warnings[code]) }));
