import type { RouteMeta } from "vue-router";
import ElegantVueRouter from "@elegant-router/vue/vite";
import type { RouteKey } from "@elegant-router/types";

export function setupElegantRouter() {
  return ElegantVueRouter({
    layouts: {
      base: "src/layouts/base-layout/index.vue",
      blank: "src/layouts/blank-layout/index.vue",
    },
    routePathTransformer(routeName, routePath) {
      const key = routeName as RouteKey;

      if (key === "login") {
        const modules: UnionKey.LoginModule[] = [
          "pwd-login",
          "code-login",
          "register",
          "reset-pwd",
          "bind-wechat",
        ];

        const moduleReg = modules.join("|");

        return `/login/:module(${moduleReg})?`;
      }

      // 插件后台页面：一个隐藏的动态路由承载所有插件的 admin.page（P11）
      if (key === "plugin-page") {
        return "/plugin-page/:pluginId/:pageId";
      }

      // 市场插件详情：每个插件一个后台标签（标签按完整路径区分）
      if (key === "plugin-market") {
        return "/plugin-market/:pluginId";
      }

      return routePath;
    },
    onRouteMetaGen(routeName) {
      const key = routeName as RouteKey;

      const constantRoutes: RouteKey[] = ["login", "403", "404", "500"];

      const meta: Partial<RouteMeta> = {
        title: key,
        i18nKey: `route.${key}` as App.I18n.I18nKey,
      };

      if (constantRoutes.includes(key)) {
        meta.constant = true;
      }

      if (key === "plugin") {
        meta.icon = "mdi:puzzle-outline";
        meta.order = 10.5;
        // 缓存插件页：从插件详情标签回来时保留市场筛选与已加载列表，也不整页重拉市场数据。
        meta.keepAlive = true;
      }

      if (key === "plugin-page" || key === "plugin-market") {
        meta.hideInMenu = true;
        meta.activeMenu = "plugin";
      }

      if (key === "plugin-market") {
        meta.icon = "mdi:puzzle-outline";
      }

      return meta;
    },
  });
}
