CREATE UNIQUE INDEX "walletaccount_user_id_currency" ON "wallet_accounts" ("user_id", "currency");
DROP INDEX "wallet_accounts_user_id_key";
ALTER TABLE "recharge_orders" ADD COLUMN "base_currency" character varying(3) NOT NULL DEFAULT 'CNY';
