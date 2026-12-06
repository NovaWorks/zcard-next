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
      }

      if (key === "plugin-page") {
        meta.hideInMenu = true;
        meta.activeMenu = "plugin";
      }

      return meta;
    },
  });
}
