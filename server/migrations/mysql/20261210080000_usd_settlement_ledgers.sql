ALTER TABLE `wallet_accounts` ADD UNIQUE INDEX `walletaccount_user_id_currency` (`user_id`, `currency`), DROP INDEX `user_id`;
ALTER TABLE `recharge_orders` ADD COLUMN `base_currency` varchar(3) NOT NULL DEFAULT "CNY";
