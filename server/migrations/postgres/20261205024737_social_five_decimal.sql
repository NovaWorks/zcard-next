-- Modify "order_amount_lines" table
ALTER TABLE "order_amount_lines" ADD COLUMN "amount_units" bigint NOT NULL DEFAULT 0;
-- Modify "order_items" table
ALTER TABLE "order_items" ADD COLUMN "amount_units" bigint NOT NULL DEFAULT 0, ADD COLUMN "cost_units" bigint NOT NULL DEFAULT 0, ADD COLUMN "paid_units" bigint NOT NULL DEFAULT 0, ADD COLUMN "refunded_units" bigint NOT NULL DEFAULT 0;
-- Modify "orders" table
ALTER TABLE "orders" ADD COLUMN "total_units" bigint NOT NULL DEFAULT 0, ADD COLUMN "cost_units" bigint NOT NULL DEFAULT 0;
-- Modify "payments" table
ALTER TABLE "payments" ADD COLUMN "amount_units" bigint NOT NULL DEFAULT 0;
-- Modify "refund_orders" table
ALTER TABLE "refund_orders" ADD COLUMN "amount_units" bigint NOT NULL DEFAULT 0;
-- Modify "social_operations" table
ALTER TABLE "social_operations" ADD COLUMN "amount_units" bigint NOT NULL DEFAULT 0;
-- Modify "social_quotes" table
ALTER TABLE "social_quotes" ADD COLUMN "amount_units" bigint NOT NULL DEFAULT 0, ADD COLUMN "cost_units" bigint NOT NULL DEFAULT 0;
-- Modify "social_tasks" table
ALTER TABLE "social_tasks" ADD COLUMN "charged_units" bigint NOT NULL DEFAULT 0, ADD COLUMN "cost_units" bigint NOT NULL DEFAULT 0, ADD COLUMN "refunded_units" bigint NOT NULL DEFAULT 0, ADD COLUMN "retail_paid_units" bigint NOT NULL DEFAULT 0, ADD COLUMN "retail_refunded_units" bigint NOT NULL DEFAULT 0;
-- Modify "supplier_accounts" table
ALTER TABLE "supplier_accounts" ADD COLUMN "balance_remainder" bigint NOT NULL DEFAULT 0;
-- Modify "supplier_ledger_entries" table
ALTER TABLE "supplier_ledger_entries" ADD COLUMN "amount_units" bigint NOT NULL DEFAULT 0;
-- Modify "supply_orders" table
ALTER TABLE "supply_orders" ADD COLUMN "amount_units" bigint NOT NULL DEFAULT 0;
-- Modify "wallet_accounts" table
ALTER TABLE "wallet_accounts" ADD COLUMN "available_remainder" bigint NOT NULL DEFAULT 0;
-- Modify "wallet_transactions" table
ALTER TABLE "wallet_transactions" ADD COLUMN "amount_units" bigint NOT NULL DEFAULT 0, ADD COLUMN "balance_before_units" bigint NOT NULL DEFAULT 0, ADD COLUMN "balance_after_units" bigint NOT NULL DEFAULT 0;
