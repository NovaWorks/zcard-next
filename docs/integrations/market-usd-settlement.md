# Market 专属渠道和 USD 结算

在 Market 由管理员创建并绑定专属渠道、上架供货商品、设置 Key 专属成本价。开源版在「渠道」新增 ZCard 货源，使用该采购 Key 导入商品。Market 按 Key 和绑定渠道管理采购资金，零售订单的付款和退款由开源站记账。

存量 CNY 站先备份数据库，在停止新增交易的窗口核对在途订单、充值、提现和退款。先在「系统设置 → 货币」启用 USD 并确认参考汇率，再逐个核对和迁移余额。货源原币兑 USD 的汇率须逐条确认。新版可在「系统设置 → 货币 → USD → 设为默认结算」打开迁移预检。预检列出待迁余额和旧佣金状态，旧佣金需按原币核对。

- `POST /api/v1/admin/currencies/usd-wallet-migration` 预览或执行钱包迁移，提交批次号 `batch`、用户 ID、`cny_units`、`usd_per_cny` 与 `rate_source`。每个精确单位等于原币 0.00001。
- `POST /api/v1/admin/currencies/usd-cutover` 提交审批汇率、汇率来源和逐渠道的 `connection_rates`。预检用 `preview: true`。确认预检无阻塞后用 `preview: false` 执行。
- 旧回调按原支付快照核验，旧钱包退款回到原币钱包。迟到的旧充值实收待核对。外部支付的退款按原渠道核对。
- 普通卡密 USD 订单在付款前会读取 ZCard 供货 Key 的结算币种。币种未确认时暂停付款。带供货报价的订单继续使用报价中已锁定的供货币种。历史采购仍按原请求号对账。使用专属 Key 时，渠道公开也不能把专属余额用到其他渠道。

SQLite、MySQL 和 PostgreSQL 的迁移脚本位于 `server/migrations`。本仓库的 `TestNativeSupplierCNYRefundAfterUSDCutover` 验证旧供货退款不会增加 USD 可用余额。Market 仓库的专属渠道和 USD 联调脚本覆盖两个服务之间的充值、跨渠道拒绝、出单、退款和冻结对账。
