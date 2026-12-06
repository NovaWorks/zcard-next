-- Add column "amount_units" to table: "order_amount_lines"
ALTER TABLE `order_amount_lines` ADD COLUMN `amount_units` integer NOT NULL DEFAULT 0;
-- Add column "available_remainder" to table: "wallet_accounts"
ALTER TABLE `wallet_accounts` ADD COLUMN `available_remainder` integer NOT NULL DEFAULT 0;
-- Add column "amount_units" to table: "wallet_transactions"
ALTER TABLE `wallet_transactions` ADD COLUMN `amount_units` integer NOT NULL DEFAULT 0;
-- Add column "balance_before_units" to table: "wallet_transactions"
ALTER TABLE `wallet_transactions` ADD COLUMN `balance_before_units` integer NOT NULL DEFAULT 0;
-- Add column "balance_after_units" to table: "wallet_transactions"
ALTER TABLE `wallet_transactions` ADD COLUMN `balance_after_units` integer NOT NULL DEFAULT 0;
-- Add column "amount_units" to table: "supplier_ledger_entries"
ALTER TABLE `supplier_ledger_entries` ADD COLUMN `amount_units` integer NOT NULL DEFAULT 0;
-- Add column "amount_units" to table: "supply_orders"
ALTER TABLE `supply_orders` ADD COLUMN `amount_units` integer NOT NULL DEFAULT 0;
-- Add column "balance_remainder" to table: "supplier_accounts"
ALTER TABLE `supplier_accounts` ADD COLUMN `balance_remainder` integer NOT NULL DEFAULT 0;
-- Add column "total_units" to table: "orders"
ALTER TABLE `orders` ADD COLUMN `total_units` integer NOT NULL DEFAULT 0;
-- Add column "cost_units" to table: "orders"
ALTER TABLE `orders` ADD COLUMN `cost_units` integer NOT NULL DEFAULT 0;
-- Add column "amount_units" to table: "payments"
ALTER TABLE `payments` ADD COLUMN `amount_units` integer NOT NULL DEFAULT 0;
-- Add column "amount_units" to table: "order_items"
ALTER TABLE `order_items` ADD COLUMN `amount_units` integer NOT NULL DEFAULT 0;
-- Add column "cost_units" to table: "order_items"
ALTER TABLE `order_items` ADD COLUMN `cost_units` integer NOT NULL DEFAULT 0;
-- Add column "paid_units" to table: "order_items"
ALTER TABLE `order_items` ADD COLUMN `paid_units` integer NOT NULL DEFAULT 0;
-- Add column "refunded_units" to table: "order_items"
ALTER TABLE `order_items` ADD COLUMN `refunded_units` integer NOT NULL DEFAULT 0;
-- Add column "amount_units" to table: "refund_orders"
ALTER TABLE `refund_orders` ADD COLUMN `amount_units` integer NOT NULL DEFAULT 0;
-- Add column "amount_units" to table: "social_operations"
ALTER TABLE `social_operations` ADD COLUMN `amount_units` integer NOT NULL DEFAULT 0;
-- Add column "amount_units" to table: "social_quotes"
ALTER TABLE `social_quotes` ADD COLUMN `amount_units` integer NOT NULL DEFAULT 0;
-- Add column "cost_units" to table: "social_quotes"
ALTER TABLE `social_quotes` ADD COLUMN `cost_units` integer NOT NULL DEFAULT 0;
-- Add column "charged_units" to table: "social_tasks"
ALTER TABLE `social_tasks` ADD COLUMN `charged_units` integer NOT NULL DEFAULT 0;
-- Add column "cost_units" to table: "social_tasks"
ALTER TABLE `social_tasks` ADD COLUMN `cost_units` integer NOT NULL DEFAULT 0;
-- Add column "refunded_units" to table: "social_tasks"
ALTER TABLE `social_tasks` ADD COLUMN `refunded_units` integer NOT NULL DEFAULT 0;
-- Add column "retail_paid_units" to table: "social_tasks"
ALTER TABLE `social_tasks` ADD COLUMN `retail_paid_units` integer NOT NULL DEFAULT 0;
-- Add column "retail_refunded_units" to table: "social_tasks"
ALTER TABLE `social_tasks` ADD COLUMN `retail_refunded_units` integer NOT NULL DEFAULT 0;
