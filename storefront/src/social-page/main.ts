import { createApp, h } from "vue";
import { createRouter, createWebHistory, RouterView } from "vue-router";
import SocialPage from "./ChannelPage.vue";
import "./style.css";
import { loadPublicConfig } from "../config";
import { applyLocaleConfig } from "../i18n";

const router = createRouter({
  history: createWebHistory("/"),
  routes: [
    {
      path: "/service-page/login",
      component: () => import("../views/Login.vue"),
      meta: { serviceAuth: true },
    },
    {
      path: "/service-page/register",
      component: () => import("../views/Register.vue"),
      meta: { serviceAuth: true },
    },
    {
      path: "/service-page/forgot-password",
      component: () => import("../views/ForgotPassword.vue"),
      meta: { serviceAuth: true },
    },
    ...["login", "register", "forgot-password"].map((name) => ({
      path: "/" + name,
      redirect: (to: { query: Record<string, unknown> }) => ({
        path: "/service-page/" + name,
        query: to.query as Record<string, string>,
      }),
    })),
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
void loadPublicConfig()
  .then((config) => applyLocaleConfig(config.entries))
  .catch(() => {});
createApp({
  render: () =>
    h(
      "div",
      {
        class: router.currentRoute.value.meta.serviceAuth ? "service-auth" : "",
      },
      [h(RouterView, { key: router.currentRoute.value.fullPath })],
    ),
})
  .use(router)
  .mount("#service-app");
