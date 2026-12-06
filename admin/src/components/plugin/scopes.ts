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
