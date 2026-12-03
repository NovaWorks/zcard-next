import { createApp, h } from "vue";
import { createRouter, createWebHistory, RouterView } from "vue-router";
import SocialPage from "./ChannelPage.vue";
import "./style.css";
import "./workspace.css";
import { loadPublicConfig } from "../config";
import { applyLocaleConfig } from "../i18n";
import { initCurrency } from "../api/client";

const router = createRouter({
  history: createWebHistory("/"),
  routes: [
    ...["login", "register", "forgot-password"].flatMap((name) => [
      {
        path: "/service-page/" + name,
        redirect: (to: { query: Record<string, unknown> }) => ({
          path: "/" + name,
          query: to.query as Record<string, string>,
        }),
      },
      {
        path: "/" + name,
        beforeEnter: (to: { fullPath: string }) => {
          // Load the main storefront, including its active theme and auth UI.
          window.location.replace(to.fullPath);
          return false;
        },
        component: SocialPage,
      },
    ]),
    {
      path: "/",
      beforeEnter: () => {
        window.location.assign("/");
        return false;
      },
      component: SocialPage,
    },
    {
      path: "/member",
      beforeEnter: (to) => {
        window.location.assign(to.fullPath);
        return false;
      },
      component: SocialPage,
    },
    { path: "/:slug", component: SocialPage },
  ],
});
void initCurrency();
void loadPublicConfig()
  .then((config) => applyLocaleConfig(config.entries))
  .catch(() => {});
createApp({
  render: () => h(RouterView, { key: router.currentRoute.value.fullPath }),
})
  .use(router)
  .mount("#service-app");
