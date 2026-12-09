# ZCard 商城前台

商城前台使用 Vue 3、TypeScript、Vite 和 vite-ssg。官方发行版将构建产物嵌入 Go 二进制，由 ZCard 提供商城页面和同源 API。

## 本地开发

在 `storefront/` 目录执行。

```sh
pnpm install --frozen-lockfile
pnpm dev
```

开发服务默认端口为 `9528`，将 `/api` 和 `/uploads` 转发到 `127.0.0.1:8000`。先运行本地 Go 服务即可联调。检查和构建使用 `pnpm type-check` 与 `pnpm build`；构建时可用 `VITE_SSG_API` 指定预渲染使用的后端地址。

## 主题与服务页面

- Classic 是内置响应式主题，提供网格、列表与大图等商品布局，支持中英文和前台展示币种。正式部署可在后台安装和切换 ZIP 主题，主题作者使用 `pnpm build:theme` 构建主题用的 SPA。 [主题开发](../docs/themes/README.md)
- 社交服务和短信接码渠道页面有独立入口，由 `pnpm build` 一并构建。登录和回跳使用主站流程。 [渠道独立服务页面](../docs/social-service-pages.md)
- 插件可通过主程序提供的宿主加载界面。测试前台浮窗等扩展时，应使用带插件宿主的完整程序。 [插件市场](../docs/features/plugin-market.md) · [插件沙箱页面通道协议](../examples/plugins/sdk/BRIDGE_PROTOCOL.md)
