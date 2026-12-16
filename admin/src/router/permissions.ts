/**
 * 路由 → 后端权限点码映射（authz 声明式目录，server/internal/mods/authz/permissions.go）
 *
 * 设计：不写进 elegant/routes.ts（生成物，重生成会覆盖），而是在路由初始化与
 * 守卫两处按 route.name 查表——缺省（无条目）= 登录即可见。
 * 超管 "*" 通配在判定函数内处理。
 */

/** 路由名 → 所需权限点（任一命中即可见） */
export const ROUTE_PERMISSIONS: Record<string, string[]> = {
  home: ["dashboard:read"],
  product: ["catalog:read"],
  category: ["catalog:category_read"],
  content: ["content:read"],
  marketing: ["memberlevel:read", "coupon:read", "lottery:read"],
  inventory: ["inventory:read"],
  order: ["order:read"],
  ticket: ["ticket:read"],
  "payment-channel": ["payment:read"],
  wallet: ["wallet:read"],
  user: ["identity:user_read"],
  staff: ["identity:admin_read"],
  settings: ["settings:read"],
  channel: ["supply:read", "supplier:read", "procurement:read"],
  plugin: ["plugin:read"],
  // 插件后台页面（隐藏路由，入口在插件页）：需要 plugin:use
  "plugin-page": ["plugin:use"],
  // 市场插件详情（隐藏路由，入口在插件市场）：与“插件市场”标签相同，需要 plugin:manage
  "plugin-market": ["plugin:manage"],
};

/**
 * 判定路由对当前权限点集是否可见
 *
 * @param routeName 路由名（elegant-router name）
 * @param buttons 当前用户权限点集（profile.permissions，超管含 "*"）
 */
export function hasRoutePermission(routeName: string, buttons: string[]): boolean {
  const required = ROUTE_PERMISSIONS[routeName];
  if (!required?.length) {
    return true;
  }

  if (buttons.includes("*")) {
    return true;
  }

  return required.some((code) => buttons.includes(code));
}
