// 市场商品图片地址：只接受市场媒体接口的摘要路径，拼上市场地址；其他路径一律不显示。
// 市场目录卡片与插件详情页共用。图片标签需配 referrerpolicy="no-referrer"。
export function marketMedia(origin: string, path: string) {
  return /^\/api\/market\/v1\/media\/[a-f0-9]{64}$/.test(path)
    ? origin + path
    : "";
}
